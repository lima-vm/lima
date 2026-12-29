// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package hcs

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Microsoft/go-winio"
	"github.com/Microsoft/go-winio/pkg/guid"
	"github.com/Microsoft/hcsshim/hcn"
	"github.com/docker/go-units"
	"github.com/lima-vm/go-qcow2reader/image/qcow2"
	"github.com/lima-vm/go-qcow2reader/image/raw"
	"github.com/lima-vm/go-qcow2reader/image/vhdx"
	"github.com/sirupsen/logrus"

	"github.com/lima-vm/lima/v2/pkg/driver"
	"github.com/lima-vm/lima/v2/pkg/driverutil"
	"github.com/lima-vm/lima/v2/pkg/freeport"
	"github.com/lima-vm/lima/v2/pkg/iso9660util"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
	"github.com/lima-vm/lima/v2/pkg/reflectutil"
)

// vsockPortFilename is the file in the instance directory that stores the
// VSOCK port allocated for the HCS driver.
//
// The port has to be persisted because limactl and hostagent create separate
// driver instances. If the port were allocated only in one process, the
// hostagent would not see it, the HvSocket device would not be configured,
// and the guest agent would not be reachable over VSOCK.
const vsockPortFilename = "vsock.port"

var knownYamlProperties = []string{
	"AdditionalDisks",
	"Arch",
	"Audio",
	"CACertificates",
	"Containerd",
	"CopyToHost",
	"CPUs",
	"CPUType",
	"Disk",
	"DNS",
	"Env",
	"Firmware",
	"GuestInstallPrefix",
	"HostResolver",
	"Images",
	"Memory",
	"Message",
	"MinimumLimaVersion",
	"Mounts",
	"MountType",
	"MountTypesUnsupported",
	"MountInotify",
	"NestedVirtualization",
	"NetworkOpts",
	"Networks",
	"OS",
	"Param",
	"Plain",
	"PortForwards",
	"Probes",
	"PropagateProxyEnv",
	"Provision",
	"SSH",
	"TimeZone",
	"TPM",
	"UpgradePackages",
	"User",
	"Video",
	"VMType",
	"VMOpts",
}

const Enabled = true

type LimaHcsDriver struct {
	Instance *limatype.Instance

	SSHLocalPort       int
	vSockPort          int
	vsockPortAllocator func() (int, error)

	system         hcsSystem
	serialListener net.Listener
	sshAddress     string
}

var _ driver.Driver = (*LimaHcsDriver)(nil)

func New() *LimaHcsDriver {
	return &LimaHcsDriver{
		vsockPortAllocator: freeport.VSock,
	}
}

func (l *LimaHcsDriver) Configure(ctx context.Context, inst *limatype.Instance) (*driver.ConfiguredDriver, error) {
	cfg := inst.Config
	if cfg.VMType == nil {
		cfg.VMType = new(limatype.HCS)
	}
	if cfg.MountType == nil {
		cfg.MountType = new(limatype.REVSSHFS)
	}
	if err := validateConfig(ctx, cfg); err != nil {
		return nil, err
	}

	l.Instance = inst
	l.SSHLocalPort = inst.SSHLocalPort
	l.restoreOrAllocateVsockPort()

	return &driver.ConfiguredDriver{
		Driver: l,
	}, nil
}

// restoreOrAllocateVsockPort restores the VSOCK port from the instance
// directory if it was already allocated, or allocates a new port and
// persists it there.
//
// An allocation failure is logged as a warning rather than returned as an
// error, so that subcommands such as "list" and "delete" are not blocked by
// an inability to allocate a port. If the port is unavailable, GuestAgentConn
// returns nil and the hostagent falls back to SSH forwarding.
func (l *LimaHcsDriver) restoreOrAllocateVsockPort() {
	portPath := filepath.Join(l.Instance.Dir, vsockPortFilename)

	data, err := os.ReadFile(portPath)
	if err == nil {
		if p, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && p > 0 {
			l.vSockPort = p
			logrus.Debugf("HCS: restored VSOCK port %d from %s", p, portPath)
			return
		}
		logrus.Warnf("HCS: ignoring invalid VSOCK port file %s", portPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		logrus.Warnf("HCS: failed to read VSOCK port file %s: %v", portPath, err)
		return
	}

	allocator := l.vsockPortAllocator
	if allocator == nil {
		allocator = freeport.VSock
	}
	port, err := allocator()
	if err != nil {
		logrus.Warnf("HCS: failed to allocate a VSOCK port: %v", err)
		return
	}
	if port <= 0 {
		logrus.Warnf("HCS: invalid VSOCK port allocated: %d", port)
		return
	}

	if err := os.WriteFile(portPath, []byte(fmt.Sprintf("%d\n", port)), 0o600); err != nil {
		logrus.Warnf("HCS: failed to persist VSOCK port %d to %s: %v", port, portPath, err)
		return
	}

	l.vSockPort = port
	logrus.Debugf("HCS: allocated and persisted VSOCK port %d at %s", port, portPath)
}

func (l *LimaHcsDriver) Validate(ctx context.Context) error {
	// Configure, which deletion also uses, runs validateConfig, so this start-time check is here.
	if cfg := l.Instance.Config; cfg != nil && cfg.NetworkOpts.HostLoopback != nil && !*cfg.NetworkOpts.HostLoopback {
		return fmt.Errorf("field `networkOpts.hostLoopback: false` is not supported for vmType: %s", limatype.HCS)
	}
	if cfg := l.Instance.Config; cfg != nil && !limayaml.NetworkEnabled(cfg) {
		return fmt.Errorf("field `networkOpts.enabled: false` is not supported for vmType: %s", limatype.HCS)
	}
	return validateConfig(ctx, l.Instance.Config)
}

func validateConfig(_ context.Context, cfg *limatype.LimaYAML) error {
	if cfg == nil {
		return errors.New("configuration is nil")
	}
	if len(cfg.BlockDevices) > 0 {
		return fmt.Errorf("field `blockDevices` is not supported for vmType: %s", limatype.HCS)
	}
	if cfg.VMType != nil {
		if unknown := reflectutil.UnknownNonEmptyFields(cfg, knownYamlProperties...); len(unknown) > 0 {
			logrus.Warnf("Ignoring: vmType %s: %+v", *cfg.VMType, unknown)
		}
	}

	if cfg.OS != nil && *cfg.OS == limatype.WINDOWS {
		return errors.New("currently Windows guest OS is only supported on QEMU")
	}

	if !limatype.IsNativeArch(*cfg.Arch) {
		return fmt.Errorf("unsupported arch: %#q", *cfg.Arch)
	}

	if cfg.TPM != nil && *cfg.TPM {
		return errors.New("field `tpm` is not supported on HCS driver")
	}

	if cfg.VMType != nil {
		// TODO: revise this list for HCS
		if cfg.Mounts != nil {
			for i, mount := range cfg.Mounts {
				if unknown := reflectutil.UnknownNonEmptyFields(mount, "Location",
					"MountPoint",
					"Writable",
					"SSHFS",
				); len(unknown) > 0 {
					logrus.Warnf("Ignoring: vmType %s: mounts[%d]: %+v", *cfg.VMType, i, unknown)
				}
			}
		}

		if cfg.Networks != nil {
			for i, network := range cfg.Networks {
				if unknown := reflectutil.UnknownNonEmptyFields(network); len(unknown) > 0 {
					logrus.Warnf("Ignoring: vmType %s: networks[%d]: %+v", *cfg.VMType, i, unknown)
				}
			}
		}

		if cfg.Audio.Device != nil {
			audioDevice := *cfg.Audio.Device
			if audioDevice != "" {
				logrus.Warnf("Ignoring: vmType %s: `audio.device`: %+v", *cfg.VMType, audioDevice)
			}
		}

		if cfg.HostResolver.Enabled == nil {
			cfg.HostResolver.Enabled = new(false)
		}
		if *cfg.HostResolver.Enabled {
			return errors.New("the HCS driver does not support HostResolver.Enabled")
		}
	}

	return nil
}

func (l *LimaHcsDriver) BootScripts(_ context.Context) (map[string][]byte, error) {
	return nil, nil
}

func (l *LimaHcsDriver) InspectStatus(ctx context.Context, inst *limatype.Instance) string {
	inst.SSHLocalPort = 22
	state, err := getComputeSystemState(ctx, "lima-"+inst.Name)
	if err != nil {
		if errors.Is(err, errNotFound) {
			inst.Status = limatype.StatusUnknown
			return string(inst.Status)
		}
		inst.Status = limatype.StatusBroken
		inst.Errors = append(inst.Errors, fmt.Errorf("failed to inspect HCS sompute system: %w", err))
		return string(inst.Status)
	}
	if state == "Running" {
		inst.Status = limatype.StatusRunning
		e, err := hcn.GetEndpointByName(endpointName(inst.Name))
		if err != nil {
			logrus.Errorf("failed to get HCN endpoint: %s", err.Error())
			inst.Status = limatype.StatusBroken
			return string(inst.Status)
		}
		ips := e.IpConfigurations
		if len(ips) == 0 {
			logrus.Errorf("the HCN endpoint for instance %#q does not have an IP address yet", inst.Name)
			inst.Status = limatype.StatusBroken
			return string(inst.Status)
		}
		ip := ips[0]
		l.sshAddress = ip.IpAddress
		inst.SSHAddress = ip.IpAddress
	} else {
		inst.Status = limatype.StatusStopped
	}
	return string(inst.Status)
}

func (l *LimaHcsDriver) Delete(_ context.Context) error {
	if endpoint, err := hcn.GetEndpointByName(endpointName(l.Instance.Name)); err == nil {
		if err := endpoint.Delete(); err != nil {
			return fmt.Errorf("failed to delete the HCN endpoint: %w", err)
		}
	}
	if network, err := hcn.GetNetworkByName(networkName(l.Instance.Name)); err == nil {
		if err := network.Delete(); err != nil {
			return fmt.Errorf("failed to delete the HCN network: %w", err)
		}
	}

	if err := os.Remove(filepath.Join(l.Instance.Dir, vsockPortFilename)); err != nil && !errors.Is(err, os.ErrNotExist) {
		logrus.Warnf("HCS: failed to remove VSOCK port file: %v", err)
	}

	return nil
}

func (l *LimaHcsDriver) Start(ctx context.Context) (chan error, error) {
	inst := l.Instance
	diskPath := filepath.Join(inst.Dir, filenames.Disk) + ".vhdx"
	isoPath := filepath.Join(inst.Dir, filenames.CIDataISO)

	network, err := ensureNetwork(networkName(inst.Name))
	if err != nil {
		return nil, err
	}
	endpoint, err := ensureEndpoint(network, endpointName(inst.Name), inst.Dir)
	if err != nil {
		return nil, err
	}

	pipeName := `\\.\pipe\lima-` + inst.Name + `-com1`
	ln, err := winio.ListenPipe(pipeName, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to listen on %#q: %w", pipeName, err)
	}
	l.serialListener = ln
	go serveSerial(ln, filepath.Join(inst.Dir, filenames.SerialLog))

	vmID := "lima-" + inst.Name
	for _, p := range []string{diskPath, isoPath} {
		if err := hcsGrantVMAccess(vmID, p); err != nil {
			return nil, fmt.Errorf("failed to grant VM access to %#q: %w", p, err)
		}
	}

	memBytes, err := units.RAMInBytes(*inst.Config.Memory)
	if err != nil {
		return nil, err
	}
	config, err := buildVMConfig(diskPath, isoPath, endpoint.Id, endpoint.MacAddress, pipeName, *inst.Config.CPUs, memBytes>>20, l.vSockPort)
	if err != nil {
		return nil, err
	}
	logrus.Debugf("HCS compute system config: %s", config)

	system, err := createComputeSystem(ctx, "lima-"+inst.Name, config)
	if err != nil {
		return nil, err
	}
	l.system = system
	if err := startComputeSystem(ctx, system); err != nil {
		return nil, err
	}

	for i := range 50 {
		endpoint, err = hcn.GetEndpointByName(endpointName(inst.Name))
		if err != nil {
			logrus.Warnf("failed in GetEndpointByName: %s", err.Error())
			time.Sleep(2 * time.Second)
			continue
		}
		if len(endpoint.IpConfigurations) == 0 {
			if i == 49 {
				return nil, fmt.Errorf("HNS did not assign an IP address to the endpoint %#q", endpoint.Name)
			}
			time.Sleep(2 * time.Second)
			continue
		}
		l.sshAddress = endpoint.IpConfigurations[0].IpAddress
		logrus.Infof("HCS: the guest is expected to get %s (MAC %s)", l.sshAddress, endpoint.MacAddress)
		break
	}

	errCh := make(chan error, 1)
	go func() {
		result, waitErr := hcsWaitForComputeSystemExit(ctx, system, hcsTimeoutInfinite)
		if waitErr != nil {
			errCh <- fmt.Errorf("HCS compute system exited: %w (result=%s)", waitErr, result)
			return
		}
		errCh <- nil
	}()
	return errCh, nil
}

func (l *LimaHcsDriver) RunGUI(_ context.Context) error {
	return fmt.Errorf("RunGUI is not supported for the given driver '%s' and display '%s'", "hcs", *l.Instance.Config.Video.Display)
}

func (l *LimaHcsDriver) Stop(ctx context.Context) error {
	if l.system == 0 {
		return nil
	}
	if err := terminateComputeSystem(ctx, l.system); err != nil {
		return err
	}
	if l.serialListener != nil {
		_ = l.serialListener.Close()
	}

	if endpoint, err := hcn.GetEndpointByName(endpointName(l.Instance.Name)); err == nil {
		if err = endpoint.Delete(); err != nil {
			return fmt.Errorf("failed to delete the HCN endpoint: %w", err)
		}
	}

	if network, err := hcn.GetNetworkByName(networkName(l.Instance.Name)); err == nil {
		if err := network.Delete(); err != nil {
			return fmt.Errorf("failed to delete the HCN network %w", err)
		}
	}

	return nil
}

// GuestAgentConn returns a direct connection to the guest agent over VSOCK,
// or nil if the driver has no VSOCK port configured.
// HCS exposes the guest agent through an HvSocket service, addressed using
// the guest's runtime ID. The mdlayher/vsock package does not natively
// support VSOCK on Windows, so the winio library is used instead.
func (l *LimaHcsDriver) GuestAgentConn(ctx context.Context) (net.Conn, string, error) {
	// No VSOCK port means the driver has no direct guest agent transport.
	// Let the host agent fall back to its forwarding path.
	if l.vSockPort == 0 {
		return nil, "", nil
	}

	properties, err := getComputeSystemProperties(ctx, "lima-"+l.Instance.Name)
	if err != nil {
		return nil, "", fmt.Errorf("failed to get the runtime ID of the compute system: %w", err)
	}
	runtimeID, err := guid.FromString(properties.RuntimeID)
	if err != nil {
		return nil, "", fmt.Errorf("failed to parse the compute system runtime ID %#q: %w", properties.RuntimeID, err)
	}

	sockAddr := &winio.HvsockAddr{
		VMID:      runtimeID,
		ServiceID: winio.VsockServiceID(uint32(l.vSockPort)),
	}
	conn, err := winio.Dial(ctx, sockAddr)
	if err != nil {
		return nil, "", fmt.Errorf("failed to dial the guest agent over vsock: %w", err)
	}

	logrus.Debugf("HCS guest agent connected over VSOCK (port %d)", l.vSockPort)
	return conn, "vsock", nil
}

func (l *LimaHcsDriver) Info(_ context.Context) driver.Info {
	var info driver.Info
	info.Name = "hcs"
	if l.Instance != nil {
		info.InstanceDir = l.Instance.Dir
	}
	info.VsockPort = l.vSockPort

	info.Features = driver.DriverFeatures{
		DynamicSSHAddress:    true,
		StaticSSHPort:        true,
		SkipSocketForwarding: true,
		NoCloudInit:          false,
		CanRunGUI:            false,
		// HCS natively uses VHDX only, RAW and QCOW2 are added here to avoid the default conversion to RAW.
		SupportedImageFormats: []string{string(raw.Type), string(qcow2.Type), string(vhdx.Type)},
	}
	return info
}

func (l *LimaHcsDriver) SSHAddress(_ context.Context) (string, error) {
	if l.sshAddress == "" {
		return "", errors.New("the SSH address is not known yet")
	}
	return l.sshAddress, nil
}

func (l *LimaHcsDriver) Create(_ context.Context) error {
	return nil
}

func (l *LimaHcsDriver) CreateDisk(ctx context.Context) error {
	disk := filepath.Join(l.Instance.Dir, filenames.Disk)
	_, err := os.Stat(disk)
	diskExisted := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if !diskExisted {
		image := filepath.Join(l.Instance.Dir, filenames.Image)
		isISO, err := iso9660util.IsISO9660(image)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if isISO {
			// driverutil.EnsureDisk would split an ISO image into `iso` plus an empty
			// disk, but HCS attaches only the VHDX disk and `cidata.iso`.
			return fmt.Errorf("the HCS driver cannot boot from the ISO 9660 image %#q; use a disk image instead", image)
		}
	}
	if err := driverutil.EnsureDisk(ctx, l.Instance.Dir, *l.Instance.Config.Disk, vhdx.Type); err != nil {
		return err
	}
	if !diskExisted {
		if err := execFsutil(ctx, disk); err != nil {
			return fmt.Errorf("failed to clear the sparse flag on %#q: %w", disk, err)
		}
	}
	link := disk + ".vhdx"
	if _, err := os.Stat(link); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Link(disk, link)
}

func (l *LimaHcsDriver) ChangeDisplayPassword(_ context.Context, _ string) error {
	return nil
}

func (l *LimaHcsDriver) DisplayConnection(_ context.Context) (string, error) {
	return "", nil
}

func (l *LimaHcsDriver) CreateSnapshot(_ context.Context, _ string) error {
	return errUnimplemented
}

func (l *LimaHcsDriver) ApplySnapshot(_ context.Context, _ string) error {
	return errUnimplemented
}

func (l *LimaHcsDriver) DeleteSnapshot(_ context.Context, _ string) error {
	return errUnimplemented
}

func (l *LimaHcsDriver) ListSnapshots(_ context.Context) ([]driver.Snapshot, error) {
	return nil, errUnimplemented
}

// ForwardGuestAgent reports whether the host agent should forward the guest agent socket.
func (l *LimaHcsDriver) ForwardGuestAgent(_ context.Context) bool {
	return l.vSockPort == 0
}

func (l *LimaHcsDriver) AdditionalSetupForSSH(_ context.Context) error {
	return nil
}
