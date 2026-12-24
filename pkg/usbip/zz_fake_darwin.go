// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

//go:build darwin && cgo

// This file is only for tests, but cgo is not allowed in _test.go files. limactl and lima-driver-vz link without it.

package usbip

/*
#include <IOKit/IOKitLib.h>
#include <IOKit/usb/IOUSBLib.h>
#include <mach/mach.h>
#include <pthread.h>
#include <signal.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include <unistd.h>

#pragma clang diagnostic ignored "-Wdeprecated-declarations"

// Interface n, alt a has pipe 1 = IN n*2+1+a*8 and pipe 2 = OUT n*2+2+a*8.
// Interface 0 alt 0 is the FT231X shape: 0x81 and 0x02.
typedef struct {
    IOUSBInterfaceInterface300 *vt;
    UInt8 num, alt;
    int refs, open;
} FakeIntf;

typedef struct {
    IOUSBDeviceInterface320 *vt;
    int reenumerated;
} FakeDev;

typedef struct {
    IOReturn ioRet, openRet, devOpenRet;
    UInt32 ctrlDone;
    int block, unblock, blocked, aborted, missAborts, slowAbortUs;
    int aborts, opens, closes, clears, requests, writes, reenums, setConfigs;
    int lastAlt, lastIntf, lastPipe, lastSize;
    int completionTimeout, afterRelease, finalReleases;
    int numNubs, visible, curConfig;
} FakeState;

static pthread_mutex_t mu = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t cond = PTHREAD_COND_INITIALIZER;
FakeState fakeState;
static sigset_t ioMask;
static FakeIntf *nubs[8];

static IOUSBInterfaceInterface300 intfVt;

static void newNubs(int n) {
    fakeState.numNubs = n;
    for (int i = 0; i < n; i++) {
        // Never freed, so a call on a released object is counted, not a crash.
        nubs[i] = calloc(1, sizeof(FakeIntf));
        nubs[i]->vt = &intfVt;
        nubs[i]->num = i;
    }
}

static void enter(void *self) {
    pthread_mutex_lock(&mu);
    if (((FakeIntf *)self)->refs <= 0) fakeState.afterRelease++;
}

// Called locked. If a block is armed, waits for an abort (1), a timeout (2) or fakeUnblock (0).
// A timeout runs at 1/10 of real time, so tests stay quick but a busy machine does not hit it early.
static int waitIfBlocked(UInt32 timeoutMs) {
    pthread_sigmask(SIG_BLOCK, NULL, &ioMask);
    if (!fakeState.block) return 0;
    fakeState.block = 0;
    fakeState.blocked++;
    pthread_cond_broadcast(&cond);
    struct timespec dl;
    clock_gettime(CLOCK_REALTIME, &dl);
    long ns = dl.tv_nsec + timeoutMs * 100000L;
    dl.tv_sec += ns / 1000000000L;
    dl.tv_nsec = ns % 1000000000L;
    int timedOut = 0;
    while (!fakeState.unblock && !fakeState.aborted && !timedOut) {
        if (timeoutMs) timedOut = pthread_cond_timedwait(&cond, &mu, &dl) != 0;
        else pthread_cond_wait(&cond, &mu);
    }
    int r = fakeState.aborted ? 1 : timedOut ? 2 : 0;
    fakeState.blocked--;
    fakeState.aborted = fakeState.unblock = 0;
    return r;
}

static void abortBlocked(void) {
    if (fakeState.missAborts > 0) {
        fakeState.missAborts--;
    } else if (fakeState.blocked) {
        fakeState.aborted = 1;
        pthread_cond_broadcast(&cond);
    }
}

static ULONG intfAddRef(void *self) {
    pthread_mutex_lock(&mu);
    ULONG r = ++((FakeIntf *)self)->refs;
    pthread_mutex_unlock(&mu);
    return r;
}

static ULONG intfRelease(void *self) {
    pthread_mutex_lock(&mu);
    ULONG r = --((FakeIntf *)self)->refs;
    if (r == 0) fakeState.finalReleases++;
    pthread_mutex_unlock(&mu);
    return r;
}

static IOReturn intfOpen(void *self) {
    enter(self);
    FakeIntf *i = self;
    IOReturn ret = fakeState.openRet ? fakeState.openRet : i->open ? kIOReturnExclusiveAccess : kIOReturnSuccess;
    if (!ret) {
        i->open = 1;
        i->alt = 0;
        fakeState.opens++;
    }
    pthread_mutex_unlock(&mu);
    return ret;
}

static IOReturn intfClose(void *self) {
    enter(self);
    ((FakeIntf *)self)->open = 0;
    fakeState.closes++;
    pthread_mutex_unlock(&mu);
    return kIOReturnSuccess;
}

static IOReturn intfNumber(void *self, UInt8 *num) {
    *num = ((FakeIntf *)self)->num;
    return kIOReturnSuccess;
}

static IOReturn intfNumEndpoints(void *self, UInt8 *n) {
    *n = 2;
    return kIOReturnSuccess;
}

static IOReturn intfPipeProps(void *self, UInt8 ref, UInt8 *dir, UInt8 *num, UInt8 *type, UInt16 *mps, UInt8 *interval) {
    FakeIntf *i = self;
    *dir = ref == 1 ? kUSBIn : kUSBOut;
    *num = i->num * 2 + ref + i->alt * 8;
    *type = kUSBBulk;
    *mps = 1024; // the scaled "full" size, which ZLP logic must not use
    *interval = 0;
    return kIOReturnSuccess;
}

static IOReturn intfAltSetting(void *self, UInt8 *alt) {
    *alt = ((FakeIntf *)self)->alt;
    return kIOReturnSuccess;
}

static IOReturn intfEndpointProps(void *self, UInt8 alt, UInt8 num, UInt8 dir, UInt8 *type, UInt16 *mps, UInt8 *interval) {
    *type = kUSBBulk;
    *mps = 64;
    *interval = 0;
    return kIOReturnSuccess;
}

static IOReturn intfSetAlt(void *self, UInt8 alt) {
    enter(self);
    fakeState.lastAlt = alt;
    ((FakeIntf *)self)->alt = alt;
    pthread_mutex_unlock(&mu);
    return kIOReturnSuccess;
}

static IOReturn pipeIO(void *self, UInt8 ref, UInt32 size, int write) {
    enter(self);
    FakeIntf *i = self;
    fakeState.writes += write;
    fakeState.lastIntf = i->num;
    fakeState.lastPipe = ref;
    fakeState.lastSize = size;
    IOReturn ret = i->open ? fakeState.ioRet : kIOReturnNotOpen;
    if (waitIfBlocked(0)) ret = kIOReturnAborted;
    pthread_mutex_unlock(&mu);
    return ret;
}

static IOReturn intfRead(void *self, UInt8 ref, void *buf, UInt32 *size) {
    return pipeIO(self, ref, *size, 0);
}

static IOReturn intfWrite(void *self, UInt8 ref, void *buf, UInt32 size) {
    return pipeIO(self, ref, size, 1);
}

static IOReturn intfAbort(void *self, UInt8 ref) {
    enter(self);
    fakeState.aborts++;
    abortBlocked();
    int slow = fakeState.slowAbortUs;
    pthread_mutex_unlock(&mu);
    if (slow) {
        usleep(slow);
        enter(self);
        pthread_mutex_unlock(&mu);
    }
    return kIOReturnSuccess;
}

static IOReturn intfClear(void *self, UInt8 ref) {
    enter(self);
    fakeState.lastIntf = ((FakeIntf *)self)->num;
    fakeState.lastPipe = ref;
    fakeState.clears++;
    pthread_mutex_unlock(&mu);
    return kIOReturnSuccess;
}

static IOUSBInterfaceInterface300 intfVt = {
    .AddRef = intfAddRef,
    .Release = intfRelease,
    .USBInterfaceOpen = intfOpen,
    .USBInterfaceClose = intfClose,
    .GetInterfaceNumber = intfNumber,
    .GetNumEndpoints = intfNumEndpoints,
    .GetPipeProperties = intfPipeProps,
    .GetAlternateSetting = intfAltSetting,
    .GetEndpointProperties = intfEndpointProps,
    .SetAlternateInterface = intfSetAlt,
    .ReadPipe = intfRead,
    .WritePipe = intfWrite,
    .AbortPipe = intfAbort,
    .ClearPipeStallBothEnds = intfClear,
};

static IOReturn devOpen(void *self) {
    pthread_mutex_lock(&mu);
    pthread_sigmask(SIG_BLOCK, NULL, &ioMask);
    IOReturn ret = fakeState.devOpenRet;
    pthread_mutex_unlock(&mu);
    return ret;
}

static IOReturn devSpeed(void *self, UInt8 *speed) {
    *speed = kUSBDeviceSpeedFull;
    return kIOReturnSuccess;
}

static IOReturn devClose(void *self) { return kIOReturnSuccess; }

static IOReturn devReEnum(void *self, UInt32 options) {
    pthread_mutex_lock(&mu);
    pthread_sigmask(SIG_BLOCK, NULL, &ioMask);
    fakeState.reenums++;
    ((FakeDev *)self)->reenumerated = 1;
    pthread_mutex_unlock(&mu);
    return kIOReturnSuccess;
}

static int fakeTookReEnum(IOUSBDeviceInterface320 **dev) {
    pthread_mutex_lock(&mu);
    int r = ((FakeDev *)dev)->reenumerated;
    ((FakeDev *)dev)->reenumerated = 0;
    pthread_mutex_unlock(&mu);
    return r;
}

static ULONG devRelease(void *self) { return 0; }

static IOReturn devSetConfig(void *self, UInt8 cfg) {
    pthread_mutex_lock(&mu);
    fakeState.setConfigs++;
    fakeState.curConfig = cfg;
    newNubs(cfg ? fakeState.numNubs : 0);
    pthread_mutex_unlock(&mu);
    return kIOReturnSuccess;
}

static IOReturn devGetConfig(void *self, UInt8 *cfg) {
    pthread_mutex_lock(&mu);
    *cfg = fakeState.curConfig;
    pthread_mutex_unlock(&mu);
    return kIOReturnSuccess;
}

static IOReturn devRequest(void *self, IOUSBDevRequestTO *req) {
    pthread_mutex_lock(&mu);
    fakeState.requests++;
    fakeState.completionTimeout = req->completionTimeout;
    int w = waitIfBlocked(req->completionTimeout);
    IOReturn ret = w == 1 ? kIOReturnAborted : w == 2 ? kIOUSBTransactionTimeout : kIOReturnSuccess;
    if (!ret) {
        req->wLenDone = fakeState.ctrlDone;
        if (req->pData) memset(req->pData, 0xa5, fakeState.ctrlDone < req->wLength ? fakeState.ctrlDone : req->wLength);
    }
    pthread_mutex_unlock(&mu);
    return ret;
}

// As in the plugin, an unopened device never reaches the kernel.
static IOReturn devAbortZero(void *self) {
    pthread_mutex_lock(&mu);
    IOReturn ret = fakeState.devOpenRet ? kIOReturnNotOpen : kIOReturnSuccess;
    if (!ret) abortBlocked();
    pthread_mutex_unlock(&mu);
    return ret;
}

static IOUSBDeviceInterface320 devVt = {
    .Release = devRelease,
    .USBDeviceOpen = devOpen,
    .USBDeviceClose = devClose,
    .USBDeviceReEnumerate = devReEnum,
    .GetDeviceSpeed = devSpeed,
    .SetConfiguration = devSetConfig,
    .GetConfiguration = devGetConfig,
    .DeviceRequestTO = devRequest,
    .USBDeviceAbortPipeZero = devAbortZero,
};

// Never freed, like the nubs.
static IOUSBDeviceInterface320 **fakeDev(void) {
    FakeDev *d = calloc(1, sizeof(FakeDev));
    d->vt = &devVt;
    return (IOUSBDeviceInterface320 **)d;
}

static void fakeReset(int n) {
    pthread_mutex_lock(&mu);
    memset(&fakeState, 0, sizeof(fakeState));
    newNubs(n);
    fakeState.visible = n;
    pthread_mutex_unlock(&mu);
}

static int fakeVisible(void) {
    pthread_mutex_lock(&mu);
    int n = fakeState.visible < fakeState.numNubs ? fakeState.visible : fakeState.numNubs;
    pthread_mutex_unlock(&mu);
    return n;
}

// A nub yields a new plugin reference, like IOCreatePlugInInterfaceForService.
static IOUSBInterfaceInterface300 **fakeNub(int i) {
    pthread_mutex_lock(&mu);
    FakeIntf *n = nubs[i];
    n->refs++;
    pthread_mutex_unlock(&mu);
    return (IOUSBInterfaceInterface300 **)n;
}

// A real send right, so IOObjectRelease and IOObjectIsEqualTo work as on a service.
static mach_port_t fakeService(void) {
    mach_port_t p = 0;
    mach_port_allocate(mach_task_self(), MACH_PORT_RIGHT_RECEIVE, &p);
    mach_port_insert_right(mach_task_self(), p, (mach_port_t)p, MACH_MSG_TYPE_MAKE_SEND);
    return p;
}

static void fakeRetainService(mach_port_t p) {
    mach_port_mod_refs(mach_task_self(), p, MACH_PORT_RIGHT_SEND, 1);
}

static int fakeServiceRefs(mach_port_t p) {
    mach_port_urefs_t n = 0;
    mach_port_get_refs(mach_task_self(), p, MACH_PORT_RIGHT_SEND, &n);
    return n;
}

static void fakeLock(void) { pthread_mutex_lock(&mu); }

static void fakeUnlock(void) { pthread_mutex_unlock(&mu); }

static void fakeUnblock(void) {
    pthread_mutex_lock(&mu);
    fakeState.unblock = 1;
    pthread_cond_broadcast(&cond);
    pthread_mutex_unlock(&mu);
}

static int fakeIOMaskHas(int sig) {
    pthread_mutex_lock(&mu);
    int r = sigismember(&ioMask, sig);
    pthread_mutex_unlock(&mu);
    return r;
}

static int fakeThreadMaskHas(int sig) {
    sigset_t cur;
    pthread_sigmask(SIG_BLOCK, NULL, &cur);
    return sigismember(&cur, sig);
}
*/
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
