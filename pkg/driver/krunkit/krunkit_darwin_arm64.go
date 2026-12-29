// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package krunkit

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/docker/go-units"
	"github.com/inetaf/tcpproxy"
	"github.com/lima-vm/go-qcow2reader/image/raw"
	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"

	"github.com/lima-vm/lima/v2/pkg/acceptloop"
	"github.com/lima-vm/lima/v2/pkg/driver/vz"
	"github.com/lima-vm/lima/v2/pkg/imgutil/proxyimgutil"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
	"github.com/lima-vm/lima/v2/pkg/networks"
	"github.com/lima-vm/lima/v2/pkg/networks/usernet"
	"github.com/lima-vm/lima/v2/pkg/store"
)

const logLevelInfo = "3"

// Cmdline constructs the command line arguments for krunkit based on the instance configuration.
func Cmdline(inst *limatype.Instance) (*exec.Cmd, error) {
	memBytes, err := units.RAMInBytes(*inst.Config.Memory)
	if err != nil {
		return nil, err
	}

	args := []string{
		// Memory in MiB
		"--memory", strconv.FormatInt(memBytes/units.MiB, 10),
		"--cpus", fmt.Sprintf("%d", *inst.Config.CPUs),
		"--device", fmt.Sprintf("virtio-serial,logFilePath=%s", filepath.Join(inst.Dir, filenames.SerialLog)),
		"--krun-log-level", logLevelInfo,
		// The REST service is only used to ask the guest to shut down (see Stop).
		"--restful-uri", "unix://" + filepath.Join(inst.Dir, restfulSock),

		// First virtio-blk device is the boot disk
		"--device", fmt.Sprintf("virtio-blk,path=%s,format=raw", filepath.Join(inst.Dir, filenames.Disk)),
		"--device", fmt.Sprintf("virtio-blk,path=%s", filepath.Join(inst.Dir, filenames.CIDataISO)),
		"--device", fmt.Sprintf("virtio-vsock,port=%d,socketURL=%s,connect", vSockPort, filepath.Join(inst.Dir, filenames.GuestAgentSock)),
	}

	if inst.Config.SSH.OverVsock != nil && *inst.Config.SSH.OverVsock {
		sshVsockPath := filepath.Join(inst.Dir, sshVsockSock)
		args = append(args, "--device", fmt.Sprintf("virtio-vsock,port=22,socketURL=%s,connect", sshVsockPath))
	}

	// Add additional disks
	if len(inst.Config.AdditionalDisks) > 0 {
		ctx := context.Background()
		diskUtil := proxyimgutil.NewDiskUtil(ctx)
		for _, d := range inst.Config.AdditionalDisks {
			disk, derr := store.InspectDisk(d.Name, d.FSType)
			if derr != nil {
				return nil, fmt.Errorf("failed to load disk %#q: %w", d.Name, derr)
			}
			if lerr := disk.LockForInstance(inst.Dir); lerr != nil {
				return nil, fmt.Errorf("failed to attach disk %#q: %w", d.Name, lerr)
			}
			extraDiskPath := filepath.Join(disk.Dir, filenames.DataDisk)
			logrus.Infof("Mounting disk %#q on %#q", disk.Name, disk.MountPoint)
			if cerr := diskUtil.Convert(ctx, raw.Type, extraDiskPath, extraDiskPath, nil, true); cerr != nil {
				return nil, fmt.Errorf("failed to convert extra disk %#q to raw: %w", extraDiskPath, cerr)
			}
			args = append(args, "--device", fmt.Sprintf("virtio-blk,path=%s,format=raw", extraDiskPath))
		}
	}

	// Network commands
	var networkArgs []string
	if limayaml.NetworkEnabled(inst.Config) {
		networkArgs, err = buildNetworkArgs(inst)
	} else {
		networkArgs = disconnectedNetworkArgs(inst)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to build network arguments: %w", err)
	}

	// File sharing commands
	if *inst.Config.MountType == limatype.VIRTIOFS {
		for _, mount := range inst.Config.Mounts {
			if _, err := os.Stat(mount.Location); errors.Is(err, os.ErrNotExist) {
				if err := os.MkdirAll(mount.Location, 0o750); err != nil {
					return nil, err
				}
			}
			tag := limayaml.MountTag(mount.Location, *mount.MountPoint)
			mountArg := fmt.Sprintf("virtio-fs,sharedDir=%s,mountTag=%s", mount.Location, tag)
			args = append(args, "--device", mountArg)
		}
	}

	args = append(args, networkArgs...)

	if inst.Config.NestedVirtualization != nil && *inst.Config.NestedVirtualization {
		args = append(args, "--nested")
	}

	return exec.CommandContext(context.Background(), vmType, args...), nil
}

// disconnectedNetworkArgs returns the arguments for a network device that is connected to nothing.
// The caller has to pass the file of [newDiscardSocket] as the first one of [exec.Cmd.ExtraFiles].
//
// Omitting the network device would not isolate the guest: libkrun then enables TSI, which lets the
// guest's root open INET sockets on the host over vsock, including to the host's loopback, even with
// a stock guest kernel. krunkit (as of v1.3.2) has no flag to disable TSI.
func disconnectedNetworkArgs(inst *limatype.Instance) []string {
	// The first extra file is always the file descriptor 3.
	return []string{"--device", "virtio-net,type=unixgram,fd=3,mac=" + limayaml.MACAddress(inst.Dir)}
}

// newDiscardSocket returns a datagram socket that never receives anything.
// What is sent to it is discarded, until closeAll is called.
// closeAll has to be called when the socket is no longer used, as reading from a datagram socket
// does not end when the other side is closed.
func newDiscardSocket() (f *os.File, closeAll func(), err error) {
	syscall.ForkLock.RLock()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err == nil {
		unix.CloseOnExec(fds[0])
		unix.CloseOnExec(fds[1])
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create a socket pair: %w", err)
	}
	f = os.NewFile(uintptr(fds[0]), "discard")
	// Closing a file interrupts reading from it only when it is non-blocking.
	if err := unix.SetNonblock(fds[1], true); err != nil {
		_ = f.Close()
		_ = unix.Close(fds[1])
		return nil, nil, fmt.Errorf("failed to set a socket to non-blocking: %w", err)
	}
	peer := os.NewFile(uintptr(fds[1]), "discard-peer")
	done := make(chan struct{})
	go func() {
		defer close(done)
		// Keep reading, as libkrun retries forever when the socket buffer is full.
		_, err := io.Copy(io.Discard, peer)
		logrus.WithError(err).Debug("Stopped discarding the packets from the guest")
	}()
	return f, func() {
		_ = f.Close()
		_ = peer.Close()
		<-done
	}, nil
}

func buildNetworkArgs(inst *limatype.Instance) ([]string, error) {
	var args []string

	// Configure default usernetwork with limayaml.MACAddress(inst.Dir) for eth0 interface
	firstUsernetIndex := limayaml.FirstUsernetIndex(inst.Config)
	if firstUsernetIndex == -1 {
		// slirp network using gvisor netstack
		krunkitSock, err := usernet.SockWithDirectory(inst.Dir, "", usernet.FDSock)
		if err != nil {
			return nil, err
		}
		client, err := vz.PassFDToUnix(krunkitSock)
		if err != nil {
			return nil, err
		}

		args = append(args, "--device", fmt.Sprintf("virtio-net,type=unixgram,fd=%d,mac=%s", client.Fd(), limayaml.MACAddress(inst.Dir)))
	}

	for _, nw := range inst.Networks {
		var sock string
		var mac string
		if nw.Lima != "" {
			nwCfg, err := networks.LoadConfig()
			if err != nil {
				return nil, err
			}
			switch nw.Lima {
			case networks.ModeUserV2:
				sock, err = usernet.Sock(nw.Lima, usernet.QEMUSock)
				if err != nil {
					return nil, err
				}
				mac = limayaml.MACAddress(inst.Dir)
			case networks.ModeShared, networks.ModeBridged:
				socketVMNetInstalled, err := nwCfg.IsDaemonInstalled(networks.SocketVMNet)
				if err != nil {
					return nil, err
				}
				if !socketVMNetInstalled {
					return nil, errors.New("socket_vmnet is not installed")
				}
				sock, err = networks.Sock(nw.Lima)
				if err != nil {
					return nil, err
				}
				mac = nw.MACAddress
			default:
				return nil, fmt.Errorf("invalid network spec %+v", nw)
			}
		} else if nw.Socket != "" {
			sock = nw.Socket
			mac = nw.MACAddress
		} else {
			return nil, fmt.Errorf("invalid network spec %+v", nw)
		}

		device := fmt.Sprintf("virtio-net,type=unixstream,path=%s,mac=%s", sock, mac)
		args = append(args, "--device", device)
	}

	if len(args) == 0 {
		return args, errors.New("no socket_vmnet networks defined")
	}

	return args, nil
}

// startUsernet returns a nil client when networking is disabled.
func startUsernet(ctx context.Context, inst *limatype.Instance) (*usernet.Client, context.CancelFunc, error) {
	if !limayaml.NetworkEnabled(inst.Config) {
		return nil, nil, nil
	}
	if firstUsernetIndex := limayaml.FirstUsernetIndex(inst.Config); firstUsernetIndex != -1 {
		return usernet.NewClientByName(inst.Config.Networks[firstUsernetIndex].Lima), nil, nil
	}
	// Start a in-process gvisor-tap-vsock
	endpointSock, err := usernet.SockWithDirectory(inst.Dir, "", usernet.EndpointSock)
	if err != nil {
		return nil, nil, err
	}
	krunkitSock, err := usernet.SockWithDirectory(inst.Dir, "", usernet.FDSock)
	if err != nil {
		return nil, nil, err
	}
	os.RemoveAll(endpointSock)
	os.RemoveAll(krunkitSock)
	ctx, cancel := context.WithCancel(ctx)
	err = usernet.StartGVisorNetstack(ctx, &usernet.GVisorNetstackOpts{
		MTU:      1500,
		Endpoint: endpointSock,
		FdSocket: krunkitSock,
		Async:    true,
		DefaultLeases: map[string]string{
			networks.SlirpIPAddress: limayaml.MACAddress(inst.Dir),
		},
		Subnet: networks.SlirpNetwork,
	})
	if err != nil {
		defer cancel()
		return nil, nil, err
	}
	subnetIP, _, err := net.ParseCIDR(networks.SlirpNetwork)
	return usernet.NewClient(endpointSock, subnetIP), cancel, err
}

// readVsockSSHBanner checks that the guest sshd answers over vsock.
// krunkit accepts the host-side unix socket even when nothing listens on the guest vsock port,
// so a successful dial alone does not prove that sshd is reachable.
func readVsockSSHBanner(ctx context.Context, unixSockPath string) error {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", unixSockPath)
	if err != nil {
		return err
	}
	defer conn.Close()
	readDeadline := time.Now().Add(3 * time.Second)
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(readDeadline) {
		readDeadline = deadline
	}
	if err := conn.SetReadDeadline(readDeadline); err != nil {
		return err
	}
	r := bufio.NewReader(io.LimitReader(conn, 8192))
	for {
		line, err := r.ReadString('\n')
		if strings.HasPrefix(line, "SSH-") {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// startVsockForwarder is like serveVsockForwarder, but fails if the guest sshd is not listening on vsock yet.
func startVsockForwarder(ctx context.Context, unixSockPath, hostAddress string) error {
	// The cloud-init bootcmd starts sshd-vsock.socket before sshd.service, so no retry is needed.
	if err := readVsockSSHBanner(ctx, unixSockPath); err != nil {
		return fmt.Errorf("no SSH banner on %q: %w", unixSockPath, err)
	}
	return serveVsockForwarder(ctx, unixSockPath, hostAddress)
}

// serveVsockForwarder starts listening on hostAddress and forwards to unixSockPath.
func serveVsockForwarder(ctx context.Context, unixSockPath, hostAddress string) error {
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp", hostAddress)
	if err != nil {
		return err
	}
	logrus.Infof("Started krunkit vsock forwarder: %s -> %s", hostAddress, unixSockPath)
	go func() {
		err := acceptloop.Serve(ctx, l, func(conn net.Conn) {
			p := tcpproxy.DialProxy{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "unix", unixSockPath)
				},
				OnDialError: func(src net.Conn, err error) {
					// Expected while krunkit is starting without a network.
					logrus.WithError(err).Debug("Failed to dial the vsock port")
					_ = src.Close()
				},
			}
			p.HandleConn(conn)
		})
		if err != nil {
			logrus.WithError(err).Errorf("Stopped krunkit vsock forwarder: %s -> %s", hostAddress, unixSockPath)
		}
	}()
	return nil
}
