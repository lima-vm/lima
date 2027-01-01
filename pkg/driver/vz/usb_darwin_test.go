//go:build darwin && !no_vz

// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package vz

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
	"github.com/lima-vm/lima/v2/pkg/registry"
	"github.com/lima-vm/lima/v2/pkg/usbip"
)

// fakeListener returns an Accept error for a nil conn, as vz does.
type fakeListener struct {
	net.Listener // only Accept is used
	conns        chan net.Conn
}

func (l *fakeListener) Accept() (net.Conn, error) {
	c := <-l.conns
	if c == nil {
		return nil, errors.New("accept failed")
	}
	return c, nil
}

func (l *fakeListener) Close() error {
	close(l.conns)
	return nil
}

// rootConn has a reserved source port, as a conn from root in the guest does.
type rootConn struct{ net.Conn }

func (rootConn) SourcePort() uint32 { return 1023 }

type userConn struct{ net.Conn }

func (userConn) SourcePort() uint32 { return 1024 }

// Only root in the guest can bind a source port below 1024. Other conns are closed and take no slot.
func TestAcceptUSBIP(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &fakeListener{conns: make(chan net.Conn)}
		stop := serveUSBIP(t.Context(), l, usbip.NewServer(nil), func() {})
		defer stop()
		served := func(wrap func(net.Conn) net.Conn) (guest net.Conn, ok bool) {
			guest, srv := net.Pipe()
			assert.NilError(t, guest.SetReadDeadline(time.Now().Add(time.Millisecond)))
			l.conns <- wrap(srv)
			_, err := guest.Read(make([]byte, 1))
			return guest, errors.Is(err, os.ErrDeadlineExceeded)
		}
		root := func(c net.Conn) net.Conn { return rootConn{c} }

		l.conns <- nil // an accept error does not end the loop
		for range maxUSBIPConns {
			_, ok := served(func(c net.Conn) net.Conn { return userConn{c} })
			assert.Assert(t, !ok, "served an unprivileged port")
		}
		_, ok := served(func(c net.Conn) net.Conn { return c })
		assert.Assert(t, !ok, "served a conn with no source port to check")

		var guest net.Conn
		for range maxUSBIPConns {
			guest, ok = served(root)
			assert.Assert(t, ok)
		}
		_, ok = served(root)
		assert.Assert(t, !ok, "served more than %d conns", maxUSBIPConns)
		assert.NilError(t, guest.Close())
		synctest.Wait()
		_, ok = served(root)
		assert.Assert(t, ok, "a closed conn kept its slot")
	})
}

// slowProvider keeps a session busy until end is closed.
type slowProvider struct {
	usbip.Provider // only Devices is used
	end            chan struct{}
}

func (p slowProvider) Devices() ([]usbip.DeviceInfo, error) {
	<-p.end
	return nil, nil
}

// The hostagent exits after the stop, so it must wait for the sessions, but not for a hung one.
func TestServeUSBIPStop(t *testing.T) {
	for name, tc := range map[string]struct{ session, want time.Duration }{
		"session drains": {4 * time.Second, 4 * time.Second},
		"session hangs":  {time.Hour, usbipStopTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := &fakeListener{conns: make(chan net.Conn)}
				p := slowProvider{end: make(chan struct{})}
				handBacks := 0
				stop := serveUSBIP(t.Context(), l, usbip.NewServer(p), func() { handBacks++ })
				guest, srv := net.Pipe()
				l.conns <- rootConn{srv}
				_, err := guest.Write([]byte{0x01, 0x11, 0x80, 0x05, 0, 0, 0, 0}) // OP_REQ_DEVLIST
				assert.NilError(t, err)
				synctest.Wait()

				start := time.Now()
				time.AfterFunc(tc.session, func() { close(p.end) })
				stop()
				assert.Equal(t, time.Since(start), tc.want)
				stop() // Stop and RunGUI may both call it
				synctest.Wait()
				assert.Equal(t, handBacks, 1)
				<-p.end
			})
		})
	}
}

// The hostagent exits when RunGUI returns, even if Stop still runs. Runtime grants end with the VM.
func TestRunGUIStopsUSBIP(t *testing.T) {
	inst := &limatype.Instance{Dir: t.TempDir(), Config: &limatype.LimaYAML{
		Video: limatype.Video{Display: new("none")},
		USB:   limatype.USB{Devices: []limatype.USBDevice{{Name: "uart", VendorID: "0403", ProductID: "6015", BusAddr: "1-0x01200000"}}},
	}}
	grant := usbip.EntryFor(usbip.DeviceInfo{Vendor: 0x403, Product: 0x6015, BusID: "1-0x01100000"})
	assert.NilError(t, usbip.WriteAllowlist(inst.Dir, []usbip.AllowEntry{grant}))
	d := &usbDriver{LimaVzDriver: &LimaVzDriver{Instance: inst}}
	assert.ErrorContains(t, d.RunGUI(t.Context()), "not supported") // USB never started

	stopped := false
	d.usbip = func() { stopped = true }
	assert.ErrorContains(t, d.RunGUI(t.Context()), "not supported")
	assert.Assert(t, stopped)
	got, err := usbip.ReadAllowlist(inst.Dir)
	assert.NilError(t, err)
	assert.DeepEqual(t, got, []usbip.AllowEntry{{Name: "uart", VendorID: "0403", ProductID: "6015", BusAddr: "1-0x01200000"}})
}

// Without the wrapper, the VM would start with no USB/IP server.
func TestUSBDriverConfigure(t *testing.T) {
	_, d, _ := registry.Get("vz")
	dir := t.TempDir()
	cfg, err := limayaml.Load(t.Context(), []byte("{images: [{location: /}], vmType: vz, mountType: virtiofs, "+
		`usb: {enabled: false, devices: [{vendorID: "0403", productID: "6015"}]}}`), filepath.Join(dir, "lima.yaml"))
	assert.NilError(t, err)
	cd, err := d.Configure(t.Context(), &limatype.Instance{Dir: dir, Config: cfg})
	assert.NilError(t, err)
	_, ok := cd.Driver.(*usbDriver)
	assert.Assert(t, ok)

	assert.Assert(t, !usbEnabled(cfg))
	cfg.USB.Enabled = new(true)
	assert.Assert(t, usbEnabled(cfg))
}

func TestUSBIPBootScript(t *testing.T) {
	scripts, err := New().BootScripts(t.Context())
	assert.NilError(t, err)
	script := string(scripts["boot.Linux/34-usbip-attach.sh"])

	stubs := map[string]string{
		"lima-guestagent": `echo "ga $*" >>"$LOG"`,
		"modprobe":        `echo modprobe >>"$LOG"; [ -e "$DIR/module" ]`,
		"timeout":         `echo "timeout $1" >>"$LOG"; shift; exec "$@"`,
		"apt-get":         `echo "apt-get $1" >>"$LOG"; [ "$1" != update ] || exit 100; touch "$DIR/module"`,
	}
	for name, tc := range map[string]struct {
		osRelease string
		module    bool
		want      string
	}{
		"module present":       {"ID=ubuntu", true, "modprobe"},
		"ubuntu, update fails": {"ID=ubuntu", false, "modprobe,timeout 120,apt-get update,apt-get install,modprobe"},
		"no module":            {"ID=debian", false, "modprobe"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			files := map[string]string{"os-release": tc.osRelease}
			if tc.module {
				files["module"] = ""
			}
			assert.NilError(t, os.Mkdir(filepath.Join(dir, "bin"), 0o755))
			for stub, body := range stubs {
				files["bin/"+stub] = "#!/bin/sh\n" + body + "\n"
			}
			for file, body := range files {
				assert.NilError(t, os.WriteFile(filepath.Join(dir, file), []byte(body), 0o755))
			}
			log := filepath.Join(dir, "log")
			cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", strings.ReplaceAll(script, "/etc/os-release", filepath.Join(dir, "os-release")))
			cmd.Env = []string{
				"PATH=" + filepath.Join(dir, "bin") + ":/usr/bin:/bin", "DIR=" + dir, "LOG=" + log,
				"LIMA_CIDATA_GUEST_INSTALL_PREFIX=" + dir, "LIMA_CIDATA_SKIP_DEFAULT_DEPENDENCY_RESOLUTION=",
			}
			out, err := cmd.CombinedOutput()
			assert.NilError(t, err, string(out))
			calls, err := os.ReadFile(log)
			assert.NilError(t, err)
			assert.Equal(t, strings.ReplaceAll(strings.TrimSpace(string(calls)), "\n", ","), "ga usb probe,"+tc.want+",ga usb attach --all")
		})
	}
}
