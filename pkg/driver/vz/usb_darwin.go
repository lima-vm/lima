//go:build darwin && !no_vz

// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package vz

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/lima-vm/lima/v2/pkg/driver"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/lockutil"
	"github.com/lima-vm/lima/v2/pkg/usbip"
)

// maxUSBIPConns is twice vhci's default 16 ports; raise it if a guest needs more.
const maxUSBIPConns = 32

// usbipStopTimeout bounds a stop with a hung device. A session takes up to 5 s to end, and an import that still
// unmounts a disk up to 4 s. Each takes up to 4 s more if a disk must be mounted on the host again.
// All of them run at the same time.
const usbipStopTimeout = 10 * time.Second

// usbDriver runs the USB/IP server for the VM's lifetime, so vm_darwin.go needs no USB/IP code.
type usbDriver struct {
	*LimaVzDriver
	usbip func()
}

func (d *usbDriver) Configure(ctx context.Context, inst *limatype.Instance) (*driver.ConfiguredDriver, error) {
	cd, err := d.LimaVzDriver.Configure(ctx, inst)
	if err != nil {
		return nil, err
	}
	cd.Driver = d
	return cd, nil
}

func (d *usbDriver) Start(ctx context.Context) (chan error, error) {
	errCh, err := d.LimaVzDriver.Start(ctx)
	if err != nil {
		return nil, err
	}
	if d.usbip, err = d.machine.startUSBIPServer(ctx, d.Instance); err != nil {
		logrus.WithError(err).Warn("Failed to start USB/IP passthrough server")
	}
	return errCh, nil
}

// Stop ends USB only once the VM stopped, as the guest may still write to a USB disk while it shuts down.
func (d *usbDriver) Stop(ctx context.Context) error {
	err := d.LimaVzDriver.Stop(ctx)
	if err == nil {
		d.stopUSBIP()
	}
	return err
}

// RunGUI returns once the VM stopped or its window closed. The hostagent then exits without waiting for Stop.
func (d *usbDriver) RunGUI(ctx context.Context) error {
	err := d.LimaVzDriver.RunGUI(ctx)
	d.stopUSBIP()
	return err
}

func (d *usbDriver) stopUSBIP() {
	if d.usbip == nil {
		return
	}
	d.usbip()
	if err := seedAllowlist(d.Instance); err != nil {
		logrus.WithError(err).Warn("Failed to reset USB/IP allowlist")
	}
}

func usbEnabled(cfg *limatype.LimaYAML) bool {
	return cfg.USB.Enabled != nil && *cfg.USB.Enabled && !*cfg.Plain && *cfg.OS == limatype.LINUX
}

func (m *virtualMachineWrapper) startUSBIPServer(ctx context.Context, inst *limatype.Instance) (func(), error) {
	if !usbEnabled(inst.Config) {
		return nil, nil
	}

	if err := seedAllowlist(inst); err != nil {
		return nil, fmt.Errorf("seeding usbip allowlist: %w", err)
	}
	if hosts, err := usbip.List(); err == nil {
		warnUnmatchedDevices(hosts, inst.Config.USB.Devices)
	}
	provider := usbip.NewProvider(inst.Dir)

	socketDevices := m.SocketDevices()
	if len(socketDevices) == 0 {
		return nil, errors.New("no vsock device available for USB/IP passthrough")
	}
	listener, err := socketDevices[0].Listen(usbip.VsockPort)
	if err != nil {
		return nil, fmt.Errorf("listening on vsock port %d: %w", usbip.VsockPort, err)
	}

	stop := serveUSBIP(ctx, listener, usbip.NewServer(provider), provider.HandBack)
	logrus.Infof("usbip: serving allowlisted USB devices on vsock port %d", usbip.VsockPort)
	return stop, nil
}

// serveUSBIP returns a stop function that waits until all devices are handed back,
// as nothing can do that once the hostagent exited.
func serveUSBIP(ctx context.Context, l net.Listener, s *usbip.Server, handBack func()) (stop func()) {
	// The server outlives ctx: only usbDriver may end it.
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	context.AfterFunc(ctx, func() { _ = l.Close() })
	done := make(chan struct{})
	go func() {
		defer close(done)
		acceptUSBIP(ctx, l, s)
	}()

	// Stop and RunGUI may both call it, and both must wait.
	return sync.OnceFunc(func() {
		cancel()
		handedBack := make(chan struct{})
		go func() {
			defer close(handedBack)
			// First, so that the sessions do not wait for their devices to come back to macOS.
			handBack()
			<-done
		}()
		select {
		case <-handedBack:
		case <-time.After(usbipStopTimeout):
			logrus.Warnf("usbip: USB devices still in use after %s; replug any that macOS does not show", usbipStopTimeout)
		}
	})
}

// acceptUSBIP does not use acceptloop.Serve, which ends at an error it does not know. vz fails Accept
// once for each guest connection it cannot open, and its NSError hides the errno, even EMFILE.
// Accept blocks after that, so the loop needs no backoff.
// It returns once its sessions ended too.
func acceptUSBIP(ctx context.Context, l net.Listener, s *usbip.Server) {
	slots := make(chan struct{}, maxUSBIPConns)
	var sessions sync.WaitGroup
	defer sessions.Wait()
	for {
		conn, err := l.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			logrus.WithError(err).Warn("usbip: vsock accept error")
			continue
		}
		// Linux lets only root bind a source port below 1024, so other guest users get no session and no slot.
		if c, ok := conn.(interface{ SourcePort() uint32 }); !ok || c.SourcePort() > 1023 {
			logrus.Debug("usbip: refused a connection from an unprivileged guest port")
			_ = conn.Close()
			continue
		}
		select {
		case slots <- struct{}{}:
		default:
			logrus.Debug("usbip: too many connections")
			_ = conn.Close()
			continue
		}
		sessions.Go(func() {
			defer func() { <-slots }()
			defer conn.Close()
			stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
			defer stop()
			err := s.Serve(ctx, conn)
			if err != nil && ctx.Err() == nil && !errors.Is(err, usbip.ErrDeviceGone) {
				logrus.WithError(err).Warn("usbip: session ended")
			}
		})
	}
}

// YAML alone, so runtime grants end with the VM.
func seedAllowlist(inst *limatype.Instance) error {
	return lockutil.WithDirLock(inst.Dir, func() error {
		return usbip.WriteAllowlist(inst.Dir, usbip.ConfigEntries(inst.Config.USB.Devices))
	})
}

func warnUnmatchedDevices(hosts []usbip.DeviceInfo, devs []limatype.USBDevice) {
	for _, want := range usbip.ConfigEntries(devs) {
		if !slices.ContainsFunc(hosts, func(h usbip.DeviceInfo) bool {
			return usbip.Allowed([]usbip.AllowEntry{want}, usbip.EntryFor(h))
		}) {
			logrus.Warnf("usbip: no host USB device matches usb.devices entry %s:%s", want.VendorID, want.ProductID)
		}
	}
}
