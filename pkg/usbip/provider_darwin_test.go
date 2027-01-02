//go:build darwin && cgo

// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package usbip

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"gotest.tools/v3/assert"
	"gotest.tools/v3/poll"
)

// grantedHost has two granted devices. To open one fails with openErr, if any.
func grantedHost(t *testing.T, openErr ...error) (*HostProvider, *fakeHost, []DeviceInfo) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("LIMA_HOME", home)
	inst := filepath.Join(home, "vm1")
	assert.NilError(t, os.Mkdir(inst, 0o700))
	old := diskutil
	t.Cleanup(func() { diskutil = old })
	diskutil = func(context.Context, string, string) ([]byte, error) { return nil, nil }

	infos := []DeviceInfo{
		{BusID: testBusid, Vendor: 0x0403, Product: 0x6015, RegistryID: 1},
		{BusID: "2-0x02100000", Vendor: 0x0403, Product: 0x6015, RegistryID: 2},
	}
	p, h := newFakeProvider(inst, errors.Join(openErr...), infos...)
	assert.NilError(t, WriteAllowlist(inst, []AllowEntry{EntryFor(infos[0]), EntryFor(infos[1])}))
	return p, h, infos
}

func dropGrant(t *testing.T, p *HostProvider, info DeviceInfo) {
	t.Helper()
	assert.NilError(t, UpdateAllowlist(p.instDir, func(l []AllowEntry) []AllowEntry { return RemoveEntry(l, EntryFor(info)) }))
}

func TestProviderServesGrantedDeviceOnly(t *testing.T) {
	// The same model twice, so only the busid tells them apart.
	p, h, infos := grantedHost(t)
	dropGrant(t, p, infos[1])
	var calls []string
	diskutil = func(_ context.Context, verb, disk string) ([]byte, error) {
		assert.Equal(t, h.opens, 0, "%s after the open", verb)
		calls = append(calls, verb+" "+disk)
		return nil, nil
	}

	list, err := p.Devices()
	assert.NilError(t, err)
	assert.DeepEqual(t, list, infos[:1])

	// The guest picks the busid, so it must not reach a path before it matches a granted device.
	for busid, want := range map[string]string{infos[1].BusID: "not permitted", "/../../evil": "not found on host"} {
		_, err = p.Open(busid)
		assert.ErrorContains(t, err, want)
		path, err := lockPath(busid)
		assert.NilError(t, err)
		_, err = os.Stat(path)
		assert.Assert(t, os.IsNotExist(err), path)
	}
	assert.Equal(t, len(calls), 0)

	d, err := p.Open(testBusid)
	assert.NilError(t, err)
	assert.DeepEqual(t, calls, []string{"unmountDisk disk0"})
	name, _ := Holder(testBusid)
	assert.Equal(t, name, "vm1")
	assert.NilError(t, d.Close())
}

// Unmounting a disk in Open may take longer than the handshake.
func TestSlowUnmountStillGetsReply(t *testing.T) {
	setHandshakeWait(t, 200*time.Millisecond)
	p, _, _ := grantedHost(t)
	diskutil = func(context.Context, string, string) ([]byte, error) {
		time.Sleep(2 * handshakeWait)
		return nil, nil
	}
	c, status, done := importBusid(t, NewServer(p), testBusid)
	assert.Equal(t, status, uint32(0))
	assert.NilError(t, c.Close())
	assert.NilError(t, sessionEnd(t, done))
}

// Nothing else mounts the volumes again, and the hostagent exits soon after a VM stop.
func TestFailedOpenRemountsDisks(t *testing.T) {
	all := []string{"unmountDisk disk4", "unmountDisk disk5", "mountDisk disk4", "mountDisk disk5"}
	for name, tc := range map[string]struct {
		stop           bool          // the VM stops during the unmount of disk5
		revoke         bool          // a Revoke empties the lock file then
		lost           string        // the device loses this disk during the unmount of the other one
		unmount, mount time.Duration // how long diskutil needs for disk5 and disk4
		unmountErr     error
		openErr        []error
		want           []string
		took           time.Duration
	}{
		"unmount refused": {unmountErr: errors.New("busy"), want: all},
		// Another device may have the name disk4 now.
		"disk lost":                    {lost: "disk4", unmountErr: errors.New("busy"), want: []string{all[0], all[1], all[3]}},
		"disk lost before its unmount": {lost: "disk5", want: []string{all[0], all[2]}},
		// Killed, so macOS may still be unmounting disk5.
		"unmount hangs":       {unmount: time.Hour, want: all[:3], took: time.Minute},
		"stop, unmount hangs": {stop: true, unmount: time.Hour, want: all[:3], took: stopUnmountWait},
		"stop, mount hangs":   {stop: true, mount: time.Hour, want: all, took: handBackRemountWait},
		"open fails":          {openErr: []error{errors.New("no interface")}, want: all},
		// Revoke waits less long than a stuck diskutil may take.
		"revoke, unmount hangs": {revoke: true, unmount: time.Hour, want: all[:3], took: revokePoll + stopUnmountWait},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, h, _ := grantedHost(t, tc.openErr...)
				h.ports[0].disks = []string{"disk4", "disk5"}
				var calls []string
				diskutil = func(ctx context.Context, verb, disk string) ([]byte, error) {
					call := verb + " " + disk
					calls = append(calls, call)
					if call == "unmountDisk disk5" && tc.stop {
						p.HandBack()
					}
					if call == "unmountDisk disk5" && tc.revoke {
						path, err := lockPath(testBusid)
						assert.NilError(t, err)
						assert.NilError(t, os.Truncate(path, 0))
					}
					if verb == "unmountDisk" && tc.lost != "" && tc.lost != disk {
						h.ports[0].disks = []string{disk}
					}
					select {
					case <-time.After(map[string]time.Duration{"unmountDisk disk5": tc.unmount, "mountDisk disk4": tc.mount}[call]):
					case <-ctx.Done():
						return nil, ctx.Err()
					}
					if call == "unmountDisk disk5" {
						return nil, tc.unmountErr
					}
					return nil, nil
				}
				start := time.Now()
				_, err := p.Open(testBusid)
				assert.Assert(t, err != nil)
				assert.DeepEqual(t, calls, tc.want)
				assert.Equal(t, time.Since(start), tc.took)
				_, held := Holder(testBusid)
				assert.Assert(t, !held)
			})
		})
	}
}

func TestCloseHandsDeviceBack(t *testing.T) {
	mounted := func() bool { return true }
	for name, tc := range map[string]struct {
		before  func(t *testing.T, p *HostProvider, h *fakeHost, info DeviceInfo)
		reenums int
		grant   uint64 // registry ID that the grant names in the end
		remount bool
	}{
		"guest ends session": {func(*testing.T, *HostProvider, *fakeHost, DeviceInfo) {}, 1, 101, false},
		"replugged":          {func(_ *testing.T, _ *HostProvider, h *fakeHost, _ DeviceInfo) { h.replug(0) }, 0, 1, false},
		"detached":           {func(t *testing.T, p *HostProvider, _ *fakeHost, info DeviceInfo) { t.Helper(); dropGrant(t, p, info) }, 1, 0, false},
		// A re-enumeration would lose the dirty cache. Without one, macOS does not mount what Open unmounted.
		"volume mounted again": {func(_ *testing.T, _ *HostProvider, h *fakeHost, _ DeviceInfo) { h.ports[0].dev.mounted = mounted }, 0, 1, true},
		// Another device may have the old name now.
		"disk has a new name": {func(_ *testing.T, _ *HostProvider, h *fakeHost, _ DeviceInfo) {
			h.ports[0].dev.mounted = mounted
			h.ports[0].disks = []string{"disk9"}
		}, 0, 1, false},
	} {
		t.Run(name, func(t *testing.T) {
			p, h, infos := grantedHost(t)
			var calls []string
			diskutil = func(_ context.Context, verb, disk string) ([]byte, error) {
				_, held := Holder(testBusid)
				assert.Assert(t, held, "%s without the lock", verb)
				calls = append(calls, verb+" "+disk)
				return nil, nil
			}
			d, err := p.Open(testBusid)
			assert.NilError(t, err)
			tc.before(t, p, h, infos[0])
			assert.NilError(t, d.Close())

			_, held := Holder(testBusid)
			assert.Assert(t, !held)
			assert.Equal(t, int(fakeStats().reenums), tc.reenums)
			want := []string{"unmountDisk disk0"}
			if tc.remount {
				want = append(want, "mountDisk disk0")
			}
			assert.DeepEqual(t, calls, want)
			assert.Assert(t, h.asked[0] && !slices.Contains(h.asked[1:], true), "Open lists mounted disks, the hand-back all of them")

			grants := []AllowEntry{EntryFor(infos[1])}
			if tc.grant != 0 {
				infos[0].RegistryID = tc.grant
				grants = []AllowEntry{EntryFor(infos[0]), EntryFor(infos[1])}
			}
			list, err := ReadAllowlist(p.instDir)
			assert.NilError(t, err)
			assert.DeepEqual(t, list, grants)
		})
	}
}

// Both the re-enumerated device and one that is plugged in instead get a new registry entry at the same busid.
func TestReplugDuringHandBackEndsGrant(t *testing.T) {
	for name, tc := range map[string]struct {
		unknownPort bool
		replug      func(h *fakeHost) // runs after Close checked that the device is still the granted one
	}{
		"before re-enumeration": {false, func(h *fakeHost) { h.replug(0) }},
		"after re-enumeration": {false, func(h *fakeHost) {
			h.away = math.MaxInt // so the re-enumerated device is not back before the replug
			time.AfterFunc(100*time.Millisecond, func() { h.replug(0) })
		}},
		"unknown port": {true, func(h *fakeHost) { h.replug(0) }},
	} {
		t.Run(name, func(t *testing.T) {
			p, h, _ := grantedHost(t)
			if tc.unknownPort {
				p.conn = func(string) portConn { return portConn{} }
			}
			d, err := p.Open(testBusid)
			assert.NilError(t, err)
			l := d.(*lockedDevice)
			reenumerate := l.reenumerate
			l.reenumerate = func() { tc.replug(h); reenumerate() }
			assert.NilError(t, d.Close())
			_, err = p.Open(testBusid)
			assert.ErrorContains(t, err, "not permitted")
		})
	}
}

// A rebooted guest imports its device again while the old session still runs.
func TestRebootedGuestKeepsDevice(t *testing.T) {
	for name, tc := range map[string]struct {
		before func(t *testing.T, p *HostProvider, h *fakeHost, info DeviceInfo)
		status uint32
		opens  int
	}{
		"same device": {func(*testing.T, *HostProvider, *fakeHost, DeviceInfo) {}, 0, 1},
		// macOS drivers have these two, so Open must unmount the volumes and try again.
		"not opened": {func(_ *testing.T, _ *HostProvider, h *fakeHost, _ DeviceInfo) { h.ports[0].dev.opened = false }, 0, 2},
		"volume mounted again": {func(_ *testing.T, _ *HostProvider, h *fakeHost, _ DeviceInfo) {
			h.ports[0].dev.mounted = func() bool { return true }
		}, 0, 2},
		"replugged, allowed by the YAML": {func(t *testing.T, p *HostProvider, h *fakeHost, _ DeviceInfo) {
			t.Helper()
			assert.NilError(t, WriteAllowlist(p.instDir, []AllowEntry{{VendorID: "0403", ProductID: "6015"}}))
			h.replug(0)
		}, 0, 2},
		"detached": {func(t *testing.T, p *HostProvider, _ *fakeHost, info DeviceInfo) { t.Helper(); dropGrant(t, p, info) }, 1, 1},
		"VM stops": {func(_ *testing.T, p *HostProvider, _ *fakeHost, _ DeviceInfo) { p.HandBack() }, 1, 1},
	} {
		t.Run(name, func(t *testing.T) {
			p, h, infos := grantedHost(t)
			s := NewServer(p)
			_, status, done1 := importBusid(t, s, testBusid)
			assert.Equal(t, status, uint32(0))
			tc.before(t, p, h, infos[0])
			c2, status, done2 := importBusid(t, s, testBusid)
			assert.Equal(t, status, tc.status)
			_ = sessionEnd(t, done1)
			assert.Equal(t, h.opens, tc.opens)

			assert.NilError(t, c2.Close())
			_ = sessionEnd(t, done2)
			_, held := Holder(testBusid)
			assert.Assert(t, !held)
		})
	}
}

// A guest asks only once, so it must not miss a device that is on its way back.
func TestGuestWaitsForHandBack(t *testing.T) {
	for name, ask := range map[string]func(t *testing.T, p *HostProvider, s *Server){
		"list": func(t *testing.T, p *HostProvider, _ *Server) {
			t.Helper()
			list, err := p.Devices()
			assert.NilError(t, err)
			assert.Equal(t, len(list), 2)
		},
		"import": func(t *testing.T, _ *HostProvider, s *Server) {
			t.Helper()
			c, status, done := importBusid(t, s, testBusid)
			assert.Equal(t, status, uint32(0))
			assert.NilError(t, c.Close())
			assert.NilError(t, sessionEnd(t, done))
		},
	} {
		t.Run(name, func(t *testing.T) {
			p, _, _ := grantedHost(t)
			s := NewServer(p)
			c, status, done := importBusid(t, s, testBusid)
			assert.Equal(t, status, uint32(0))
			assert.NilError(t, c.Close())
			poll.WaitOn(t, func(poll.LogT) poll.Result {
				if fakeStats().reenums > 0 {
					return poll.Success()
				}
				return poll.Continue("not re-enumerated yet")
			}, poll.WithDelay(time.Millisecond))
			ask(t, p, s)
			assert.NilError(t, sessionEnd(t, done))
		})
	}
}

// At VM stop, slow devices must not add up: the hostagent exits before the last ones are handed back.
func TestStopEndsHandBackWait(t *testing.T) {
	p, h, _ := grantedHost(t)
	d, err := p.Open(testBusid)
	assert.NilError(t, err)
	h.away = math.MaxInt
	start := time.Now()
	time.AfterFunc(50*time.Millisecond, p.HandBack)
	assert.NilError(t, d.Close())
	assert.Assert(t, time.Since(start) < reenumerateWait/2)
	assert.Equal(t, int(fakeStats().reenums), 1)
}
