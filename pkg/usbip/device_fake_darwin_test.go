// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

//go:build darwin && cgo

package usbip

import (
	"context"
	"errors"
	"runtime"
	"syscall"
	"testing"
	"time"

	"gotest.tools/v3/assert"
	"gotest.tools/v3/poll"
)

const exclusiveAccess = 0xe00002c5

var (
	setConfig1 = [8]byte{0x00, reqSetConfiguration, 1}
	getDesc    = [8]byte{0x80, 0x06, 0, 0x03, 0, 0, 255, 0}
)

func waitBlocked(t *testing.T) {
	t.Helper()
	poll.WaitOn(t, func(poll.LogT) poll.Result {
		if fakeStats().blocked > 0 {
			return poll.Success()
		}
		return poll.Continue("call not blocked yet")
	}, poll.WithDelay(time.Millisecond))
}

// Interface 1 shows up only after SET_CONFIGURATION, as macOS makes the interfaces late.
func TestTransferReachesPipe(t *testing.T) {
	g := newFakeDevice(2)
	fakeSetVisible(1)
	_, err := g.Control(t.Context(), setConfig1, nil)
	assert.NilError(t, err)
	_, err = g.Transfer(t.Context(), 3, true, nil)
	assert.ErrorContains(t, err, "no interface provides endpoint")

	fakeSetVisible(2)
	for _, tc := range []struct {
		ep         uint8
		in         bool
		intf, pipe int
	}{{1, true, 0, 1}, {2, false, 0, 2}, {3, true, 1, 1}, {4, false, 1, 2}} {
		_, err := g.Transfer(t.Context(), tc.ep, tc.in, make([]byte, 8))
		assert.NilError(t, err)
		s := fakeStats()
		assert.Equal(t, int(s.lastIntf), tc.intf)
		assert.Equal(t, int(s.lastPipe), tc.pipe)
		assert.Equal(t, int(s.lastSize), 8)
	}
	assert.Equal(t, int(fakeStats().opens), 2)
	assert.NilError(t, g.Close())
	assert.Equal(t, int(fakeStats().finalReleases), 2) // or macOS cannot take the interfaces back
}

func TestZeroPacketReachesPipe(t *testing.T) {
	g := newFakeDevice(1)
	_, err := g.Control(t.Context(), setConfig1, nil)
	assert.NilError(t, err)
	h := urbHeader{Direction: dirOut, Ep: 2, TransferFlags: urbZeroPacket, TransferBufferLength: 64}
	status, actual, _ := doSubmit(t.Context(), g, h, make([]byte, 64))
	assert.Equal(t, status, int32(0))
	assert.Equal(t, actual, int32(64))
	s := fakeStats()
	assert.Equal(t, int(s.writes), 2)
	assert.Equal(t, int(s.lastSize), 0)
	assert.NilError(t, g.Close())
}

func TestSetInterfaceChangesPipes(t *testing.T) {
	g := newFakeDevice(1)
	_, err := g.Control(t.Context(), setConfig1, nil)
	assert.NilError(t, err)
	_, err = g.Control(t.Context(), [8]byte{0x01, reqSetInterface, 1}, nil)
	assert.NilError(t, err)
	assert.Equal(t, int(fakeStats().lastAlt), 1)
	_, err = g.Transfer(t.Context(), 1, true, nil)
	assert.ErrorContains(t, err, "no interface provides endpoint", "alt 1 has no 0x81")
	_, err = g.Transfer(t.Context(), 9, true, nil)
	assert.NilError(t, err)
	assert.NilError(t, g.Close())
}

// macOS must clear the halt itself, or its data toggle no longer matches the device's.
func TestClearHalt(t *testing.T) {
	g := newFakeDevice(2)
	_, err := g.Control(t.Context(), setConfig1, nil)
	assert.NilError(t, err)
	for _, ep := range []byte{0x83, 0x8f} { // the device must judge the second one, which macOS does not know
		_, err = g.Control(t.Context(), [8]byte{0x02, reqClearFeature, 0, 0, ep}, nil)
		assert.NilError(t, err)
	}
	s := fakeStats()
	assert.Equal(t, int(s.clears), 1)
	assert.Equal(t, int(s.lastIntf), 1)
	assert.Equal(t, int(s.lastPipe), 1)
	assert.Equal(t, int(s.requests), 1)
	assert.NilError(t, g.Close())
}

func TestControlTimeLimit(t *testing.T) {
	g := newFakeDevice(0)
	fakeSetCtrlDone(18)
	n, err := g.Control(t.Context(), getDesc, make([]byte, 255))
	assert.NilError(t, err)
	assert.Equal(t, n, 18)
	assert.Equal(t, int(fakeStats().completionTimeout), 0, "an abort can end it")

	// No abort can end a request to a device that a macOS driver holds.
	g.opened = false
	fakeSetDevOpenRet(exclusiveAccess)
	fakeArmBlock(0)
	_, err = g.Control(t.Context(), getDesc, make([]byte, 255))
	assert.ErrorIs(t, err, urbErrno(errnoETIME))
	limit := time.Duration(fakeStats().completionTimeout) * time.Millisecond
	assert.Assert(t, limit < supersedeWait && limit < revokeWait, "limit %s", limit)
}

// A SET_CONFIGURATION that cannot reopen the device would take away the abort route of a request in flight.
func TestControlRequestsDoNotOverlap(t *testing.T) {
	g := newFakeDevice(1)
	t.Cleanup(fakeUnblock)
	g.reconfigure = func(uint8) error {
		t.Error("SET_CONFIGURATION ran beside another request")
		return nil
	}
	fakeArmBlock(0)
	ctx, cancel := context.WithCancel(t.Context())
	hung := make(chan error, 1)
	go func() {
		_, err := g.Control(ctx, getDesc, make([]byte, 255))
		hung <- err
	}()
	waitBlocked(t)

	// It waits, but not longer than its context.
	waiting, stop := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer stop()
	_, err := g.Control(waiting, setConfig1, nil)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	// The other endpoints do not wait.
	assert.Equal(t, g.OutMaxPacket(2), 0)

	cancel()
	assert.ErrorContains(t, <-hung, "0xe00002eb")
	assert.NilError(t, g.Close())
}

// SetConfiguration ends the macOS drivers, and that loses what a mounted volume has not written yet.
func TestSetConfigurationKeepsMacOSDrivers(t *testing.T) {
	for name, take := range map[string]func(g *iokitDevice){
		"volume mounted":       func(g *iokitDevice) { g.mounted = func() bool { return true } },
		"held by macOS driver": func(g *iokitDevice) { g.opened = false },
	} {
		t.Run(name, func(t *testing.T) {
			g := newFakeDevice(1)
			take(g)
			g.reconfigure = func(uint8) error { t.Error("reconfigured"); return nil }
			fakeSetCurConfig(1)
			fakeSetRets(0, exclusiveAccess) // the interfaces are taken too, which is no error
			_, err := g.Control(t.Context(), setConfig1, nil)
			assert.NilError(t, err)

			// The last two must not reach a device that ignores the high bytes.
			for _, setup := range [][8]byte{{0, reqSetConfiguration, 2}, {0, reqSetConfiguration, 1, 1}, {0, reqSetConfiguration, 1, 0, 0, 1}} {
				status, _, _ := doSubmit(t.Context(), g, urbHeader{Direction: dirOut, Setup: setup}, nil)
				assert.Equal(t, status, int32(-errnoEPIPE))
			}
			assert.Equal(t, int(fakeStats().setConfigs), 0)
			assert.Equal(t, int(fakeStats().requests), 0)
		})
	}
}

// IOUSBLib's SetConfiguration lets macOS drivers take the device again, so it is only the fallback.
func TestSetConfigurationFallback(t *testing.T) {
	for name, tc := range map[string]struct {
		err        error
		cancel     bool
		status     int32
		setConfigs int
	}{
		"not needed": {nil, false, 0, 0},
		"refused":    {urbErrno(errnoEPROTO), false, 0, 1},
		"timeout":    {urbErrno(errnoETIME), false, -errnoETIME, 0},
		"cancelled":  {urbErrno(errnoEPROTO), true, -errnoECONNRESET, 0},
	} {
		t.Run(name, func(t *testing.T) {
			g := newFakeDevice(1)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			g.reconfigure = func(uint8) error {
				if tc.cancel {
					cancel()
				}
				return tc.err
			}
			status, _, _ := doSubmit(ctx, g, urbHeader{Direction: dirOut, Setup: setConfig1}, nil)
			assert.Equal(t, status, tc.status)
			assert.Equal(t, int(fakeStats().setConfigs), tc.setConfigs)
			assert.Equal(t, len(g.ifaces) == 1, tc.status == 0, "claimed")
			assert.NilError(t, g.Close())
		})
	}
}

func TestTransferErrorStatus(t *testing.T) {
	for _, tc := range []struct {
		ret    uint32
		status int32
		clears int
	}{
		{0xe000404f, -errnoEPIPE, 0},     // a device stall is the guest's to clear
		{0xe00002e8, -errnoEOVERFLOW, 1}, // but this leaves only the macOS pipe halted
		{0xe00002c0, -errnoENODEV, 0},
	} {
		g := newFakeDevice(1)
		_, err := g.Control(t.Context(), setConfig1, nil)
		assert.NilError(t, err)
		fakeSetRets(tc.ret, 0)
		status, _, _ := doSubmit(t.Context(), g, urbHeader{Direction: dirIn, Ep: 1}, nil)
		assert.Equal(t, status, tc.status, "0x%08x", tc.ret)
		assert.Equal(t, int(fakeStats().clears), tc.clears, "0x%08x", tc.ret)
		assert.NilError(t, g.Close())
	}
}

func TestReenumerate(t *testing.T) {
	for name, tc := range map[string]struct {
		before func(t *testing.T, g *iokitDevice)
		want   bool
	}{
		"open":                 {func(*testing.T, *iokitDevice) {}, true},
		"volume mounted":       {func(_ *testing.T, g *iokitDevice) { g.mounted = func() bool { return true } }, false},
		"held by macOS driver": {func(_ *testing.T, g *iokitDevice) { g.opened = false }, false},
		// SET_CONFIGURATION took the macOS drivers away, so only a re-enumeration brings them back.
		"taken during SET_CONFIGURATION, free again": {func(t *testing.T, g *iokitDevice) {
			t.Helper()
			fakeSetDevOpenRet(exclusiveAccess)
			assert.ErrorContains(t, g.reconfigure(1), "IOKit 0x") // no service, so IOUSBHost refuses
			assert.Assert(t, fakeIOBlocked(syscall.SIGURG))
			assert.Assert(t, !g.opened)
			fakeSetDevOpenRet(0)
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			g, err := newDevice(0, newFakeDevice(1).ptr, DeviceInfo{})
			assert.NilError(t, err)
			g.mounted = func() bool { return false }
			tc.before(t, g)
			assert.Equal(t, g.reenumerate(), tc.want)
			assert.Equal(t, fakeStats().reenums == 1, tc.want)
			assert.Assert(t, !tc.want || fakeIOBlocked(syscall.SIGURG))
			assert.NilError(t, g.Close())
		})
	}
}

// Go's own SIGURG would abort a blocking IOKit call.
func TestBlockingCallsMaskSignals(t *testing.T) {
	for name, call := range map[string]func(*iokitDevice) error{
		"read": func(g *iokitDevice) error {
			_, err := g.Transfer(t.Context(), 1, true, nil)
			return err
		},
		"control": func(g *iokitDevice) error {
			_, err := g.Control(t.Context(), getDesc, nil)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newFakeDevice(1)
			_, err := g.Control(t.Context(), setConfig1, nil)
			assert.NilError(t, err)
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			assert.NilError(t, call(g))
			assert.Assert(t, fakeIOBlocked(syscall.SIGURG))
			assert.Assert(t, !fakeIOBlocked(syscall.SIGSEGV))
			assert.Assert(t, !fakeThreadBlocks(syscall.SIGURG), "mask not restored")
			assert.NilError(t, g.Close())
		})
	}
}

// SET_CONFIGURATION drops an interface while a read on it runs, and the read's abort can outlast the read.
func TestInterfaceOutlivesReadAndAbort(t *testing.T) {
	g := newFakeDevice(1)
	_, err := g.Control(t.Context(), setConfig1, nil)
	assert.NilError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fakeArmBlock(1 << 30)
	read := make(chan error, 1)
	go func() {
		_, err := g.Transfer(ctx, 1, true, make([]byte, 8))
		read <- err
	}()
	waitBlocked(t)

	_, err = g.Control(t.Context(), setConfig1, nil)
	assert.NilError(t, err)
	s := fakeStats()
	assert.Equal(t, int(s.closes), 1)
	assert.Equal(t, int(s.finalReleases), 0, "interface released under a running read")

	const slow = 100 * time.Millisecond
	fakeSetSlowAbort(slow)
	cancel()
	poll.WaitOn(t, func(poll.LogT) poll.Result {
		if fakeStats().aborts > 0 {
			return poll.Success()
		}
		return poll.Continue("no abort yet")
	}, poll.WithDelay(time.Millisecond))
	fakeSetMissAborts(0) // the first abort came too early, so only a second one ends the read
	select {
	case err := <-read:
		assert.ErrorContains(t, err, "0xe00002eb")
	case <-time.After(5 * time.Second):
		assert.Assert(t, false, "read still blocked")
	}
	time.Sleep(slow + abortRetry)
	s = fakeStats()
	assert.Equal(t, int(s.afterRelease), 0, "abort still running after the release")
	assert.Equal(t, int(s.finalReleases), 1)
	assert.NilError(t, g.Close())
}

func TestDeviceInfoFromRegistry(t *testing.T) {
	// From ioreg -p IOUSB -l on a real FT231X.
	nums := map[string]uint32{"idVendor": 1027, "idProduct": 24597, "bDeviceClass": 0, "locationID": 17825792, "USB Address": 1}
	strs := map[string]string{"USB Vendor Name": "FTDI", "USB Product Name": "FT231X\x1b USB\n UART"}
	num := func(key string) (uint32, bool) { v, ok := nums[key]; return v, ok }
	str := func(key string) string { return strs[key] }

	info, ok := deviceInfo(num, str)
	assert.Assert(t, ok)
	assert.DeepEqual(t, info, DeviceInfo{
		BusNum: 1, DevNum: 1, BusID: "1-0x01100000",
		Vendor: 0x0403, Product: 0x6015, VendorName: "FTDI", ProductName: "FT231X USB UART",
	})

	nums["bDeviceClass"] = 9
	_, ok = deviceInfo(num, str)
	assert.Assert(t, !ok, "hub")
}

func TestGoneByRegistryIdentity(t *testing.T) {
	g := newFakeDevice(1)
	g.service = fakeService()
	other := fakeService()
	g.fakeRegistry(nil, other, g.service)
	assert.Assert(t, !g.Gone())
	g.fakeRegistry(errors.New("no port"))
	assert.Assert(t, !g.Gone(), "enumeration failed")
	g.fakeRegistry(nil, other, fakeService())
	assert.Assert(t, g.Gone(), "replugged in place")
	assert.Equal(t, fakeServiceRefs(g.service), 1, "lookup leaked")
}

func TestNewDevice(t *testing.T) {
	for name, tc := range map[string]struct {
		openRet    uint32
		ok, opened bool
	}{
		"open":                 {0, true, true},
		"held by macOS driver": {exclusiveAccess, true, false},
		"open failure":         {0xe00002bc, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			dev, svc := newFakeDevice(1).ptr, fakeService()
			fakeSetDevOpenRet(tc.openRet)
			g, err := newDevice(svc, dev, DeviceInfo{})
			assert.Equal(t, err == nil, tc.ok, "%v", err)
			if err == nil {
				assert.Equal(t, g.opened, tc.opened)
				assert.Equal(t, g.Info().Speed, uint32(usbipSpeedFull))
				assert.Equal(t, fakeServiceRefs(svc), 2, "device must keep its own reference")
				assert.NilError(t, g.Close())
			}
			assert.Equal(t, fakeServiceRefs(svc), 1)
		})
	}
}
