// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

//go:build darwin && cgo

// This file is only for tests, but cgo is not allowed in _test.go files. limactl and lima-driver-vz link without it.

package usbip

// #include "zz_fake_darwin.h"
import "C"

import (
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"time"
)

func newFakeDevice(n int) *iokitDevice {
	C.fakeReset(C.int(n))
	return &iokitDevice{
		ptr:    C.fakeDev(),
		opened: true,
		nubs: func() []**C.IOUSBInterfaceInterface300 {
			var intfs []**C.IOUSBInterfaceInterface300
			for i := range C.fakeVisible() {
				intfs = append(intfs, C.fakeNub(i))
			}
			return intfs
		},
		services:    func() ([]C.io_service_t, error) { return nil, errors.New("no fake registry") },
		mounted:     func() bool { return false },
		reconfigure: func(uint8) error { return errors.New("no fake IOUSBHost") },
		control:     make(chan struct{}, 1),
		ifaces:      map[uint8]**C.IOUSBInterfaceInterface300{},
		pipes:       map[uint8]pipe{},
		refused:     map[uint8]bool{},
	}
}

func fakeService() C.io_service_t { return C.fakeService() }

func fakeServiceRefs(svc C.io_service_t) int { return int(C.fakeServiceRefs(svc)) }

// fakeRegistry makes enumeration return err, or svcs retained as IOIteratorNext does.
func (g *iokitDevice) fakeRegistry(err error, svcs ...C.io_service_t) {
	g.services = func() ([]C.io_service_t, error) {
		for _, svc := range svcs {
			C.fakeRetainService(svc)
		}
		return svcs, err
	}
}

// fakeHost is a registry that follows re-enumerations. A device gets registry ID + 100 with each new entry.
type fakeHost struct {
	mu    sync.Mutex
	away  int // how many enumerations miss a device after its re-enumeration
	opens int
	asked []bool // mountedOnly of each disk listing
	ports []*fakePort
	infos map[C.io_service_t]DeviceInfo // old entries too
}

type fakePort struct {
	svc      C.io_service_t
	dev      *iokitDevice // set while svc is open
	away     int
	disks    []string // below the device now; they go when its macOS drivers do
	connects uint64   // as the real port counts them: a replug is one, a re-enumeration is none
}

func (h *fakeHost) services() ([]C.io_service_t, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var svcs []C.io_service_t
	for _, p := range h.ports {
		if p.dev != nil && C.fakeTookReEnum(p.dev.ptr) != 0 {
			h.renew(p)
			p.away = h.away
		}
		if p.away > 0 {
			p.away--
			continue
		}
		C.fakeRetainService(p.svc)
		svcs = append(svcs, p.svc)
	}
	return svcs, nil
}

func (h *fakeHost) renew(p *fakePort) {
	info := h.infos[p.svc]
	info.RegistryID += 100
	p.svc, p.dev = fakeService(), nil
	h.infos[p.svc] = info
}

func (h *fakeHost) replug(port int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.renew(h.ports[port])
	h.ports[port].connects++
	h.ports[port].away = 0
}

// newFakeProvider has a host with infos attached, where device i has the mounted disk<i>.
// To open one fails with openErr, if not nil.
func newFakeProvider(instDir string, openErr error, infos ...DeviceInfo) (*HostProvider, *fakeHost) {
	h := &fakeHost{away: 3, infos: map[C.io_service_t]DeviceInfo{}}
	for _, info := range infos {
		svc := fakeService()
		h.ports = append(h.ports, &fakePort{svc: svc, disks: []string{fmt.Sprintf("disk%d", len(h.ports))}})
		h.infos[svc] = info
	}
	port := func(svc C.io_service_t) int {
		return slices.IndexFunc(h.ports, func(p *fakePort) bool { return p.svc == svc })
	}
	p := NewProvider(instDir)
	p.services = h.services
	p.info = func(svc C.io_service_t) (DeviceInfo, bool) {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.infos[svc], true
	}
	p.conn = func(busid string) portConn {
		h.mu.Lock()
		defer h.mu.Unlock()
		i := slices.IndexFunc(h.ports, func(p *fakePort) bool { return h.infos[p.svc].BusID == busid })
		return portConn{uint64(i + 1), h.ports[i].connects}
	}
	p.disks = func(svc C.io_service_t, mountedOnly bool) []string {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.asked = append(h.asked, mountedOnly)
		if i := port(svc); i >= 0 {
			return slices.Clone(h.ports[i].disks)
		}
		return nil
	}
	p.open = func(svc C.io_service_t, info DeviceInfo) (*iokitDevice, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.opens++
		g := newFakeDevice(1)
		C.fakeRetainService(svc)
		g.info, g.service, g.services = info, svc, h.services
		h.ports[port(svc)].dev = g
		return g, openErr
	}
	return p, h
}

// A pthread mutex must be unlocked by the thread that locked it.
func fakeLocked(fn func(f *C.FakeState)) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	C.fakeLock()
	defer C.fakeUnlock()
	fn(&C.fakeState)
}

func fakeSetDevOpenRet(ret uint32) {
	fakeLocked(func(f *C.FakeState) { f.devOpenRet = C.IOReturn(int32(ret)) })
}

func fakeStats() (s C.FakeState) {
	fakeLocked(func(f *C.FakeState) { s = *f })
	return s
}

func fakeSetCurConfig(cfg int) { fakeLocked(func(f *C.FakeState) { f.curConfig = C.int(cfg) }) }

func fakeSetRets(io, open uint32) {
	fakeLocked(func(f *C.FakeState) { f.ioRet, f.openRet = C.IOReturn(int32(io)), C.IOReturn(int32(open)) })
}

func fakeSetCtrlDone(n uint32) { fakeLocked(func(f *C.FakeState) { f.ctrlDone = C.UInt32(n) }) }

func fakeSetVisible(n int) { fakeLocked(func(f *C.FakeState) { f.visible = C.int(n) }) }

// fakeArmBlock makes the next pipe or control call block, ignoring the first missAborts aborts.
func fakeArmBlock(missAborts int) {
	fakeLocked(func(f *C.FakeState) { f.block, f.missAborts = 1, C.int(missAborts) })
}

func fakeSetMissAborts(n int) { fakeLocked(func(f *C.FakeState) { f.missAborts = C.int(n) }) }

// Long enough to outlast the call it aborts.
func fakeSetSlowAbort(d time.Duration) {
	fakeLocked(func(f *C.FakeState) { f.slowAbortUs = C.int(d.Microseconds()) })
}

func fakeUnblock() { C.fakeUnblock() }

// fakeIOBlocked reports whether the last blocking call ran with sig blocked.
func fakeIOBlocked(sig syscall.Signal) bool { return C.fakeIOMaskHas(C.int(sig)) == 1 }

func fakeThreadBlocks(sig syscall.Signal) bool { return C.fakeThreadMaskHas(C.int(sig)) == 1 }
