//go:build darwin && cgo

// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/dirnames"
	"github.com/lima-vm/lima/v2/pkg/usbip"
)

const uartBusid = "1-0x01100000"

var uart = usbip.DeviceInfo{Vendor: 0x403, Product: 0x6015, ProductName: "UART", BusID: uartBusid}

func newUSBTestInstance(t *testing.T, devices ...limatype.USBDevice) *limatype.Instance {
	t.Helper()
	home, err := filepath.EvalSymlinks(os.Getenv("LIMA_HOME"))
	assert.NilError(t, err)
	inst := &limatype.Instance{Name: "vm1", Dir: filepath.Join(home, "vm1"), Config: &limatype.LimaYAML{
		GuestInstallPrefix: new("/usr/local"),
		USB:                limatype.USB{Devices: devices},
	}}
	assert.NilError(t, os.Mkdir(inst.Dir, 0o755))
	return inst
}

// holdDevice flocks the lock file as a hostagent does.
func holdDevice(t *testing.T, holder string) (lockPath string, release func()) {
	t.Helper()
	dir, err := dirnames.LimaUSBIPDir()
	assert.NilError(t, err)
	assert.NilError(t, os.MkdirAll(dir, 0o700))
	lockPath = filepath.Join(dir, uartBusid+".lock")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o600)
	assert.NilError(t, err)
	assert.NilError(t, unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB))
	_, err = f.WriteString(holder)
	assert.NilError(t, err)
	t.Cleanup(func() { _ = f.Close() })
	return lockPath, func() { _ = f.Close() }
}

// endOnRevoke releases the lock once limactl empties it, as a session's Gone poll does.
func endOnRevoke(lockPath string, release func()) {
	go func() {
		for {
			if fi, err := os.Stat(lockPath); err == nil && fi.Size() == 0 {
				release()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
}

func stubGuest(t *testing.T, fn func() (string, error)) (calls *[]string) {
	t.Helper()
	old := guestCommand
	t.Cleanup(func() { guestCommand = old })
	calls = &[]string{}
	guestCommand = func(_ context.Context, _ *limatype.Instance, command string) (string, error) {
		*calls = append(*calls, command)
		return fn()
	}
	return calls
}

// The guest command must not run: its failure would roll back the session of the holder.
func TestAttachHeldDeviceFailsBeforeGuest(t *testing.T) {
	t.Setenv("LIMA_HOME", t.TempDir())
	inst := newUSBTestInstance(t)
	calls := stubGuest(t, func() (string, error) { return "", nil })
	holdDevice(t, "vm1")
	assert.ErrorContains(t, attachDevice(t.Context(), inst, uart, ""), `already attached to instance "vm1"`)
	assert.Equal(t, len(*calls), 0)
	list, err := usbip.ReadAllowlist(inst.Dir)
	assert.NilError(t, err)
	assert.Equal(t, len(list), 0, "refused attach wrote a grant")
}

func TestAttachWritesGrantBeforeGuest(t *testing.T) {
	t.Setenv("LIMA_HOME", t.TempDir())
	inst := newUSBTestInstance(t)
	calls := stubGuest(t, func() (string, error) {
		list, err := usbip.ReadAllowlist(inst.Dir)
		assert.NilError(t, err)
		assert.Equal(t, len(list), 1, "guest ran before the grant")
		return "", nil
	})
	assert.NilError(t, attachDevice(t.Context(), inst, uart, "serial"))
	assert.DeepEqual(t, *calls, []string{"sudo timeout 110 /usr/local/bin/lima-guestagent usb attach --busid " + uartBusid})
	list, err := usbip.ReadAllowlist(inst.Dir)
	assert.NilError(t, err)
	assert.Equal(t, list[0].Name, "serial")
	assert.Equal(t, list[0].BusID, uartBusid)
}

func TestAttachRollsBack(t *testing.T) {
	t.Setenv("LIMA_HOME", t.TempDir())
	inst := newUSBTestInstance(t)
	// SSH can die after the import worked, which leaves a session to end.
	stubGuest(t, func() (string, error) {
		endOnRevoke(holdDevice(t, "vm1"))
		return "\x1b[31mhost refused\x1b[0m\n", errors.New("exit 1")
	})
	for _, seed := range [][]usbip.AllowEntry{
		{{Name: "uart", VendorID: "0403", ProductID: "6015", BusAddr: uartBusid}},
		{{VendorID: "0403", ProductID: "6015"}, {VendorID: "0403", ProductID: "6015", BusAddr: uartBusid, Denied: true}},
	} {
		assert.NilError(t, usbip.WriteAllowlist(inst.Dir, seed))
		err := attachDevice(t.Context(), inst, uart, "")
		assert.ErrorContains(t, err, "host refused")
		assert.Assert(t, !strings.Contains(err.Error(), "\x1b"), "control chars reached the terminal")
		list, err := usbip.ReadAllowlist(inst.Dir)
		assert.NilError(t, err)
		assert.DeepEqual(t, list, seed)
		_, held := usbip.Holder(uartBusid)
		assert.Assert(t, !held, "session outlived the rollback")
	}
}

func TestAttachAfterDetach(t *testing.T) {
	for name, tc := range map[string]struct {
		devices []limatype.USBDevice
		// returns is whether a guest reboot imports the device after a replug.
		returns bool
	}{
		"busAddr":     {[]limatype.USBDevice{{VendorID: "0403", ProductID: "6015", BusAddr: uartBusid}}, true},
		"wildcard":    {[]limatype.USBDevice{{VendorID: "0403", ProductID: "6015"}}, true},
		"not in YAML": {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("LIMA_HOME", t.TempDir())
			inst := newUSBTestInstance(t, tc.devices...)
			dev := uart
			dev.RegistryID = 1
			allowed := func() bool {
				list, err := usbip.ReadAllowlist(inst.Dir)
				assert.NilError(t, err)
				return usbip.Allowed(list, usbip.EntryFor(dev))
			}
			assert.NilError(t, usbip.WriteAllowlist(inst.Dir, usbip.ConfigEntries(tc.devices)))
			stubGuest(t, func() (string, error) { return "", nil })
			assert.NilError(t, attachDevice(t.Context(), inst, dev, ""))

			lockPath, release := holdDevice(t, "vm1")
			endOnRevoke(lockPath, func() {
				assert.Check(t, !allowed(), "the guest can import it again before detach ends")
				usbip.NewProvider(inst.Dir).Unplugged(dev) // as the server does when the session ends
				release()
			})
			assert.NilError(t, detachDevice(inst, []usbip.DeviceInfo{dev}, "", "403", "6015"))
			_, held := usbip.Holder(uartBusid)
			assert.Assert(t, !held)
			assert.Assert(t, !allowed(), "guest root can import it again")

			assert.NilError(t, attachDevice(t.Context(), inst, dev, ""))
			assert.Assert(t, allowed())
			usbip.NewProvider(inst.Dir).Unplugged(dev)
			dev.RegistryID = 2
			assert.Equal(t, allowed(), tc.returns)
		})
	}
}

func TestDetachLeavesOtherDevices(t *testing.T) {
	t.Setenv("LIMA_HOME", t.TempDir())
	inst := newUSBTestInstance(t)
	twin := uart
	twin.BusID = "1-0x01200000"
	grants := []usbip.AllowEntry{usbip.EntryFor(twin), usbip.EntryFor(uart)}
	assert.NilError(t, usbip.WriteAllowlist(inst.Dir, grants))
	assert.ErrorContains(t, detachDevice(inst, nil, "", "0403", "6015"), "multiple devices")

	holdDevice(t, "vm2")
	assert.NilError(t, detachDevice(inst, []usbip.DeviceInfo{uart}, uartBusid, "", ""))
	holder, _ := usbip.Holder(uartBusid)
	assert.Equal(t, holder, "vm2")
	list, err := usbip.ReadAllowlist(inst.Dir)
	assert.NilError(t, err)
	assert.DeepEqual(t, list, grants[:1])
}

// The session names its holder as on disk, but macOS also finds the instance by a name in other case.
func TestDetachCommand(t *testing.T) {
	t.Setenv("LIMA_HOME", t.TempDir())
	inst := newUSBTestInstance(t)
	assert.NilError(t, os.WriteFile(filepath.Join(inst.Dir, "lima.yaml"), []byte("{vmType: vz, images: [{location: /}]}"), 0o644))
	assert.NilError(t, usbip.WriteAllowlist(inst.Dir, []usbip.AllowEntry{usbip.EntryFor(uart)}))
	endOnRevoke(holdDevice(t, "vm1"))
	name := "VM1"
	if _, err := os.Stat(filepath.Join(filepath.Dir(inst.Dir), name)); err != nil {
		name = "vm1" // case-sensitive volume
	}
	cmd := newUsbDetachCommand()
	cmd.SetArgs([]string{name, uartBusid})
	assert.NilError(t, cmd.Execute())
	_, held := usbip.Holder(uartBusid)
	assert.Assert(t, !held)
}

func TestUSBListJSON(t *testing.T) {
	t.Setenv("LIMA_HOME", t.TempDir())
	inst := newUSBTestInstance(t)
	grant := usbip.EntryFor(uart)
	grant.Name = "serial"
	assert.NilError(t, usbip.WriteAllowlist(inst.Dir, []usbip.AllowEntry{grant}))
	holdDevice(t, "vm1")
	free := usbip.DeviceInfo{Vendor: 0x1111, Product: 0x2222, BusID: "2-0x02100000", VendorName: "ACME"}

	var out bytes.Buffer
	assert.NilError(t, writeUSBList(&out, []usbip.DeviceInfo{uart, free}, nil, true))
	assert.Equal(t, out.String(), `{"busid":"1-0x01100000","vendorID":"0403","productID":"6015","vendor":"","product":"UART","name":"serial","attachedTo":"vm1"}
{"busid":"2-0x02100000","vendorID":"1111","productID":"2222","vendor":"ACME","product":"","name":"","attachedTo":""}
`)
}

// The guest controls the output and when the command ends.
func TestBoundedOutput(t *testing.T) {
	out, err := boundedOutput(t.Context(), "sh", "-c", fmt.Sprintf("head -c %d /dev/zero; exit 3", 4*guestOutputLimit))
	assert.ErrorContains(t, err, "exit status 3")
	assert.Equal(t, len(out), guestOutputLimit)

	old := guestTimeout
	t.Cleanup(func() { guestTimeout = old })
	guestTimeout = 5 * time.Second
	// A backgrounded ssh control master keeps the pipes open, which is no failure.
	_, err = boundedOutput(t.Context(), "sh", "-c", "sleep 30 &")
	assert.NilError(t, err)

	guestTimeout = 100 * time.Millisecond
	_, err = boundedOutput(t.Context(), "sleep", "30")
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}
