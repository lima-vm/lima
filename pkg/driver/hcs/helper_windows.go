// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package hcs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"github.com/Microsoft/go-winio"
	"github.com/Microsoft/hcsshim/hcn"
	"github.com/sirupsen/logrus"

	"github.com/lima-vm/lima/v2/pkg/limayaml"
)

const (
	// hcsTimeoutInfinite corresponds to Win32 INFINITE.
	hcsTimeoutInfinite uint32 = 0xFFFFFFFF

	// These flags are not exported by the hcn package.
	netFlagEnableDNS     hcn.NetworkFlags = 1
	netFlagEnableDHCP    hcn.NetworkFlags = 2
	netFlagIsolateSwitch hcn.NetworkFlags = 32

	networkAddressPrefix = "192.168.10.0/24"
	networkGateway       = "192.168.10.1"
)

type computeSystemProperties struct {
	State string `json:"State"`
	// RuntimeID is the Hyper-V VM GUID. It is the VM identifier used to
	// address the guest over an HvSocket (VSOCK) connection from the host.
	// The JSON field name intentionally uses "RuntimeId" to match the HCS schema.
	RuntimeID string `json:"RuntimeId,omitempty"`
}

var errNotFound = errors.New("not found")

// getComputeSystemProperties obtains the properties of a compute system.
func getComputeSystemProperties(ctx context.Context, id string) (*computeSystemProperties, error) {
	system, err := hcsOpenComputeSystem(ctx, id, syscall.GENERIC_ALL)
	if err != nil {
		return nil, errNotFound
	}
	defer hcsCloseComputeSystem(system)

	op, err := hcsCreateOperation()
	if err != nil {
		return nil, fmt.Errorf("failed to create an HCS operation: %w", err)
	}
	defer hcsCloseOperation(op)

	if err := hcsGetComputeSystemProperties(ctx, system, op, "{}"); err != nil {
		return nil, fmt.Errorf("failed to get compute system properties: %w", err)
	}

	result, err := hcsWait(op, "hcsGetComputeSystemProperties", nil)
	if err != nil {
		return nil, fmt.Errorf("failed to get compute system properties: %w (result=%s)", err, result)
	}

	var properties computeSystemProperties
	if err := json.Unmarshal([]byte(result), &properties); err != nil {
		return nil, fmt.Errorf("failed to decode compute system properties: %w", err)
	}

	return &properties, nil
}

// getComputeSystemState obtains the state of a compute system.
func getComputeSystemState(ctx context.Context, id string) (string, error) {
	properties, err := getComputeSystemProperties(ctx, id)
	if err != nil {
		return "", err
	}
	return properties.State, nil
}

// buildVMConfig returns the HCS compute system configuration document.
// When vsockPort is non-zero, an HvSocket service is added to the VM device
// configuration so the host can reach the guest agent over VSOCK. A zero
// value leaves the configuration without any HvSocket device.
func buildVMConfig(
	diskPath, isoPath, endpointID, macAddress, serialPipe string,
	cpus int, memoryMiB int64, vsockPort int,
) (string, error) {
	devices := map[string]any{
		"Scsi": map[string]any{
			"Primary disk": map[string]any{
				"Attachments": map[string]any{
					"0": map[string]any{
						"Type": "VirtualDisk",
						"Path": diskPath,
					},
				},
			},
			"cidata": map[string]any{
				"Attachments": map[string]any{
					"0": map[string]any{
						"Type": "Iso",
						"Path": isoPath,
					},
				},
			},
		},
		"ComPorts": map[string]any{
			"0": map[string]any{
				"NamedPipe": serialPipe,
			},
		},
		"NetworkAdapters": map[string]any{
			endpointID: map[string]any{
				"EndpointId": endpointID,
				"MacAddress": macAddress,
			},
		},
	}
	if vsockPort > 0 {
		devices["HvSocket"] = map[string]any{
			"HvSocketConfig": map[string]any{
				"ServiceTable": map[string]any{
					winio.VsockServiceID(uint32(vsockPort)).String(): map[string]any{},
				},
			},
		}
	}

	config := map[string]any{
		"SchemaVersion": map[string]any{
			"Major": 2,
			"Minor": 1,
		},
		"Owner":                             "Lima",
		"ShouldTerminateOnLastHandleClosed": true,
		"VirtualMachine": map[string]any{
			"Chipset": map[string]any{
				"Uefi": map[string]any{
					"Console": "ComPort1",
					"BootThis": map[string]any{
						"DevicePath": "Primary disk",
						"DiskNumber": 0,
						"DeviceType": "ScsiDrive",
					},
				},
			},
			"ComputeTopology": map[string]any{
				"Memory": map[string]any{
					"Backing":  "Virtual",
					"SizeInMB": memoryMiB,
				},
				"Processor": map[string]any{
					"Count": cpus,
				},
			},
			"Devices": devices,
		},
	}

	configBytes, err := json.Marshal(config)
	if err != nil {
		return "", err
	}

	return string(configBytes), nil
}

func ensureNetwork(name string) (*hcn.HostComputeNetwork, error) {
	network, err := hcn.GetNetworkByName(name)
	if err == nil {
		return network, nil
	}

	if !hcn.IsNotFoundError(err) {
		return nil, fmt.Errorf("failed to look up the HCN network %#q: %w", name, err)
	}

	network = &hcn.HostComputeNetwork{
		Name:          name,
		SchemaVersion: hcn.V2SchemaVersion(),
		Type:          hcn.ICS,
		Flags:         netFlagEnableDNS | netFlagEnableDHCP | hcn.EnableNonPersistent | netFlagIsolateSwitch,
		Ipams: []hcn.Ipam{{
			Type: "Static",
			Subnets: []hcn.Subnet{{
				IpAddressPrefix: networkAddressPrefix,
				Routes: []hcn.Route{{
					NextHop:           networkGateway,
					DestinationPrefix: "0.0.0.0/0",
				}},
			}},
		}},
	}

	return network.Create()
}

func ensureEndpoint(network *hcn.HostComputeNetwork, name, instDir string) (*hcn.HostComputeEndpoint, error) {
	endpoint, err := hcn.GetEndpointByName(name)
	if err == nil {
		if endpoint.HostComputeNetwork != network.Id {
			return nil, fmt.Errorf("endpoint %#q already exists on a different network", name)
		}
		return endpoint, nil
	}
	if !hcn.IsNotFoundError(err) {
		return nil, err
	}

	endpoint = &hcn.HostComputeEndpoint{
		Name:               name,
		SchemaVersion:      hcn.V2SchemaVersion(),
		HostComputeNetwork: network.Id,
		MacAddress:         hnsMACAddress(instDir),
	}

	return endpoint.Create()
}

func networkName(instName string) string {
	return "lima-" + instName + "-net"
}

func endpointName(instName string) string {
	return "lima-" + instName + "-ep"
}

// hnsMACAddress converts MAC address notation saved in limayaml struct to the one HNS expects.
func hnsMACAddress(instDir string) string {
	return strings.ToUpper(strings.ReplaceAll(limayaml.MACAddress(instDir), ":", "-"))
}

// createComputeSystem creates (but does not start) an HCS compute system.
func createComputeSystem(_ context.Context, id, config string) (hcsSystem, error) {
	system, err := hcsCreateComputeSystem(id, config)
	if err != nil {
		return 0, fmt.Errorf("create compute system error: %w", err)
	}

	return system, nil
}

func startComputeSystem(_ context.Context, system hcsSystem) error {
	return hcsStartComputeSystem(system)
}

func terminateComputeSystem(_ context.Context, system hcsSystem) error {
	return hcsTerminateComputeSystem(system)
}

// serveSerial accepts connections from the guest port.
// It appends everything it reads to logPath and return when ln is closed.
func serveSerial(ln net.Listener, logPath string) {
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		logrus.WithError(err).Errorf("failed to open the serial log %#q", logPath)
		return
	}
	defer f.Close()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			logrus.WithError(err).Warn("failed to accept a serial connection")
			return
		}
		logrus.Debugf("serial: the guest connected to %s", ln.Addr())
		if _, err := io.Copy(f, conn); err != nil {
			logrus.WithError(err).Debug("serial: copy finished with an error")
		}
		conn.Close()
	}
}

func execFsutil(ctx context.Context, disk string) error {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "fsutil", "sparse", "setflag", disk, "0")
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to run %v: stdout=%#q, stderr=%#q: %w", cmd.Args, stdout.String(), stderr.String(), err)
	}
	return nil
}
