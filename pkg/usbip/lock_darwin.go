// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package usbip

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lima-vm/lima/v2/pkg/limatype/dirnames"
	"github.com/lima-vm/lima/v2/pkg/lockutil"
)

// A revoked session ends within 1 s for the Gone poll and 5 s for a control request that cannot be aborted, which
// outlasts the drain of 2 * drainMax. Its hand-back then waits up to reenumerateWait for another one, and takes up
// to handBackRemountWait: 12 s in all.
var revokeWait = 15 * time.Second

func lockPath(busid string) (string, error) {
	dir, err := dirnames.LimaUSBIPDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, busid+".lock"), nil
}

func readHolder(f *os.File) string {
	var buf [256]byte
	n, _ := f.ReadAt(buf[:], 0)
	return string(buf[:n])
}

// The kernel drops the flock at process death.
// The lock is per LIMA_HOME, so two LIMA_HOMEs can still race for one device.
func lockBusid(busid, holder string) (*os.File, error) {
	path, err := lockPath(busid)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	// The file stays after release: unlinking it could let two instances lock different inodes.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	// A Holder probe takes the lock for an instant, so one miss proves nothing.
	for range 5 {
		// With the directory locked, Revoke cannot empty the file of a holder that it did not check.
		err = lockutil.WithDirLock(filepath.Dir(path), func() error {
			if err := lockutil.Flock(f, unix.LOCK_EX|unix.LOCK_NB); err != nil {
				return err
			}
			if err := f.Truncate(0); err != nil {
				return err
			}
			_, err := f.WriteAt([]byte(holder), 0)
			return err
		})
		if !errors.Is(err, unix.EWOULDBLOCK) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if errors.Is(err, unix.EWOULDBLOCK) {
		err = fmt.Errorf("usb device %s is held by instance %q", busid, readHolder(f))
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func checkGrant(instDir string, info DeviceInfo) error {
	allow, err := ReadAllowlist(instDir)
	if err != nil {
		return err
	}
	if !Allowed(allow, EntryFor(info)) {
		return fmt.Errorf("usb device %s not permitted by allowlist", info.BusID)
	}
	return nil
}

// Revoke's caller drops the grant before Revoke reads the holder. This locks before it checks the grant,
// so one side sees the other.
func lockGranted(instDir, holder string, info DeviceInfo) (*os.File, error) {
	lock, err := lockBusid(info.BusID, holder)
	if err != nil {
		return nil, err
	}
	if err := checkGrant(instDir, info); err != nil {
		_ = lock.Close()
		return nil, err
	}
	return lock, nil
}

// RealName is the on-disk spelling of an instance dir: APFS opens vm1 as VM1 too, and holders compare by name.
func RealName(dir string) string {
	base, parent := filepath.Base(dir), filepath.Dir(dir)
	want, err := os.Stat(dir)
	if err != nil {
		return base
	}
	entries, _ := os.ReadDir(parent)
	for _, e := range entries {
		if !strings.EqualFold(e.Name(), base) {
			continue
		}
		if fi, err := os.Stat(filepath.Join(parent, e.Name())); err == nil && os.SameFile(fi, want) {
			return e.Name()
		}
	}
	return base
}

// Holder trusts the flock: a name in a free file is stale.
func Holder(busid string) (name string, held bool) {
	path, err := lockPath(busid)
	if err != nil {
		return "", false
	}
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	if lockutil.Flock(f, unix.LOCK_SH|unix.LOCK_NB) == nil {
		return "", false
	}
	return readHolder(f), true
}

// Revoke ends the session through its Gone poll and waits for the release.
func Revoke(busid, holder string) error {
	path, err := lockPath(busid)
	if err != nil {
		return err
	}
	revoked := false
	err = lockutil.WithDirLock(filepath.Dir(path), func() error {
		if name, held := Holder(busid); !held || name != holder {
			return nil
		}
		revoked = true
		return os.Truncate(path, 0)
	})
	// No directory, so nothing was ever locked.
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !revoked {
		return err
	}
	for deadline := time.Now().Add(revokeWait); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		// The file stays empty until the revoked session ends, so a name is the next holder.
		if name, held := Holder(busid); !held || name != "" {
			return nil
		}
	}
	return fmt.Errorf("device %s still held after %s", busid, revokeWait)
}

type lockedDevice struct {
	Device
	lock        *os.File
	holder      string
	reenumerate func()
}

// Revoke empties the lock file, so the session ends as if unplugged.
func (d *lockedDevice) Gone() bool {
	return readHolder(d.lock) != d.holder || d.Device.Gone()
}

// Close gives the device back to the macOS drivers, which match it only after a re-enumeration.
func (d *lockedDevice) Close() error {
	defer d.lock.Close()
	if !d.Device.Gone() {
		d.reenumerate()
	}
	return d.Device.Close()
}
