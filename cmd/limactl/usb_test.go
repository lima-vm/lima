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
