// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

//go:build darwin && cgo

//nolint:gocritic // cgo rewrites this file, and uncheckedInlineErr then misfires.
package usbip

// #include <IOKit/IOKitLib.h>
import "C"

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/sirupsen/logrus"
)

// A hand-back takes up to this long, after as long again if Devices waits for another one in front of it.
// Without a re-enumeration, it takes handBackRemountWait instead. Revoke waits for all of it, so revokeWait counts it.
var reenumerateWait = 2 * time.Second

// How often an import that unmounts disks looks for a Revoke. The unmount then gets stopUnmountWait and the
// remount handBackRemountWait, which revokeWait covers.
const revokePoll = 250 * time.Millisecond

// HostProvider serves the host devices that the allowlist of one instance permits.
type HostProvider struct {
	instDir string

	// Read-locked while a device is handed back, for up to reenumerateWait. Meanwhile it is missing or its grant
	// is outdated, and a booting guest asks only once, so Devices takes the write lock.
	handBacks sync.RWMutex
	// Done once the VM stops: no grant is needed again, and no device is opened.
	stop     context.Context
	handBack context.CancelFunc

	// Replaced by the fake backend.
	services func() ([]C.io_service_t, error)
	info     func(svc C.io_service_t) (DeviceInfo, bool)
	disks    func(svc C.io_service_t, mountedOnly bool) []string
	conn     func(busid string) portConn
	open     func(svc C.io_service_t, info DeviceInfo) (*iokitDevice, error)
}

var _ Provider = (*HostProvider)(nil)

func NewProvider(instDir string) *HostProvider {
	stop, handBack := context.WithCancel(context.Background())
	return &HostProvider{
		instDir: instDir, stop: stop, handBack: handBack,
		services: usbServices, info: readInfo, disks: usbDisks, conn: readPortConn, open: openService,
	}
}

func (p *HostProvider) Devices() ([]DeviceInfo, error) {
	p.handBacks.Lock()
	defer p.handBacks.Unlock()
	allow, err := ReadAllowlist(p.instDir)
	if err != nil {
		return nil, err
	}
	if len(allow) == 0 {
		return nil, nil
	}
	hosts, err := list(p.services, p.info)
	return slices.DeleteFunc(hosts, func(h DeviceInfo) bool { return !Allowed(allow, EntryFor(h)) }), err
}

func (p *HostProvider) Open(busid string) (Device, error) {
	// An import that waited for the session it replaces gets here after the stop.
	if p.stop.Err() != nil {
		return nil, errStopped
	}
	svcs, err := p.services()
	if err != nil {
		return nil, err
	}
	defer releaseServices(svcs)
	for _, svc := range svcs {
		info, ok := p.info(svc)
		if !ok || info.BusID != busid {
			continue
		}
		// Before the lock too, so a VM with no grant cannot touch another VM's lock.
		if err := checkGrant(p.instDir, info); err != nil {
			return nil, err
		}
		// Only now is busid safe in a path: the guest sent it, but it matched the host's.
		holder := RealName(p.instDir)
		lock, err := lockGranted(p.instDir, holder, info)
		if err != nil {
			return nil, err
		}
		disks := p.disks(svc, true)
		// Asked again before each mount. The opened device retains svc, so the hand-back can ask too.
		left := func() []string { return p.disks(svc, false) }
		// A Revoke empties the lock file and waits only revokeWait, so it ends the setup as a VM stop does.
		revoked := func() bool { return readHolder(lock) != holder }
		setup, cancel := context.WithCancel(p.stop)
		defer cancel()
		go func() {
			for !revoked() {
				select {
				case <-setup.Done():
					return
				case <-time.After(revokePoll):
				}
			}
			cancel()
		}()
		ended := func() error {
			if revoked() {
				return fmt.Errorf("usb device %s was detached during its import", busid)
			}
			if p.stop.Err() != nil {
				return errStopped
			}
			return nil
		}
		err = unmountDisks(setup, disks, left, busid)
		// Without a disk nothing asked, and the last unmount may have ended just before.
		end := ended()
		if err == nil && end != nil {
			remountDisks(setup, disks, left, busid, remountWait)
		}
		if err := cmp.Or(end, err); err != nil {
			_ = lock.Close()
			return nil, err
		}
		g, err := p.open(svc, info)
		if err != nil {
			remountDisks(setup, disks, left, busid, remountWait)
			_ = lock.Close()
			return nil, err
		}
		conn := p.conn(busid) // here, so that a later replug always changes it
		d := &lockedDevice{
			Device: g, lock: lock, holder: holder,
			reenumerate: func() {
				p.handBacks.RLock()
				back := g.reenumerate()
				if back {
					p.moveGrant(info, conn)
				}
				p.handBacks.RUnlock()
				// Before Close frees the lock, or the next session would find its volumes mounted.
				if !back {
					remountDisks(p.stop, disks, left, busid, handBackRemountWait)
				}
			},
		}
		// Ended during the open, so hand the device back.
		if err := ended(); err != nil {
			_ = d.Close()
			return nil, err
		}
		return d, nil
	}
	return nil, fmt.Errorf("usb device %s not found on host", busid)
}

// Reuse refuses a device that macOS drivers still have, so that Open unmounts its volumes and tries to open it again.
// After the VM stop it refuses every device, as Open does.
func (p *HostProvider) Reuse(dev Device) bool {
	d, ok := dev.(*lockedDevice)
	if !ok || p.stop.Err() != nil || d.Gone() || checkGrant(p.instDir, d.Info()) != nil {
		return false
	}
	g, ok := d.Device.(*iokitDevice)
	if !ok {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	// Reopen here, or Close would re-enumerate the device away from the Open that follows.
	return g.reopenLocked() && !g.mounted()
}

// HandBack says that the VM stops. From here on, a session that ends does not wait for its device to come back,
// and Open ends: it mounts again what it unmounted.
func (p *HostProvider) HandBack() {
	p.handBack()
}

// moveGrant waits for the re-enumerated device and points its runtime grant at the new registry entry.
// Only a grant for the old entry moves, so one that detach removed stays removed.
// A device that is plugged into the same port during the wait has a new registry entry too. Only the port tells
// the two apart: conn, read in Open, is outdated then, so the grant stays behind, as it does when conn is unknown.
// This assumes that the port counts a connection before the new entry can be seen.
func (p *HostProvider) moveGrant(old DeviceInfo, conn portConn) {
	for deadline := time.Now().Add(reenumerateWait); time.Now().Before(deadline); time.Sleep(abortRetry) {
		// The grants end with the VM, and with many devices the waits would outlast the stop.
		if p.stop.Err() != nil {
			return
		}
		// An error leaves hosts empty, so the next round tries again.
		hosts, _ := list(p.services, p.info)
		i := slices.IndexFunc(hosts, func(h DeviceInfo) bool { return h.BusID == old.BusID && h.RegistryID != old.RegistryID })
		if i < 0 {
			continue
		}
		same := conn != (portConn{}) && p.conn(old.BusID) == conn
		err := UpdateAllowlist(p.instDir, func(entries []AllowEntry) []AllowEntry {
			for j, e := range entries {
				if e.BusID != old.BusID || e.RegistryID != old.RegistryID {
					continue
				}
				if same {
					entries[j].RegistryID = hosts[i].RegistryID
				} else {
					logrus.Warnf("usbip: no proof that usb device %s stayed plugged in, so its runtime grant has ended", old.BusID)
				}
			}
			return entries
		})
		if err != nil {
			logrus.WithError(err).Warnf("usbip: renewing grant for %s failed", old.BusID)
		}
		return
	}
	logrus.Warnf("usbip: usb device %s did not come back to the host within %s", old.BusID, reenumerateWait)
}

// Unplugged keeps a grant for another registry entry: that device was plugged into the port since.
func (p *HostProvider) Unplugged(gone DeviceInfo) {
	err := UpdateAllowlist(p.instDir, func(list []AllowEntry) []AllowEntry {
		return slices.DeleteFunc(list, func(e AllowEntry) bool { return e.BusID == gone.BusID && e.RegistryID == gone.RegistryID })
	})
	if err != nil {
		logrus.WithError(err).Warnf("usbip: dropping grant for %s failed", gone.BusID)
	}
}
