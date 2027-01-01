// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package usbip

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
)

// Replaced in tests.
var diskutil = func(ctx context.Context, verb, disk string) ([]byte, error) {
	return exec.CommandContext(ctx, "diskutil", verb, "/dev/"+disk).CombinedOutput()
}

// unmountDisks unmounts the host volumes of a granted device: setConfiguration skips a mounted one, as
// dropping it loses its dirty cache. diskutil flushes them, refuses while a file is open, and needs no root.
// macOS mounts them again when the session ends and the device re-enumerates.
// Without a re-enumeration, remountDisks does it.
func unmountDisks(stop context.Context, disks []string, left func() []string, busid string) error {
	// Open has no context; the timeout keeps a stuck diskutil from holding the import. All disks share it,
	// so several LUNs cannot add up to minutes. limactl must wait longer than this.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	// A VM stop leaves diskutil stopUnmountWait to end, as a disk whose unmount was killed is left alone below.
	defer context.AfterFunc(stop, func() { time.AfterFunc(stopUnmountWait, cancel) })()
	for i, disk := range disks {
		// A new unmount could be killed soon, so none starts after the stop.
		if stop.Err() != nil {
			remountDisks(stop, disks[:i], left, busid, remountWait)
			return errStopped
		}
		// Unplugged during an earlier unmount, so another device may have the name.
		if !slices.Contains(left(), disk) {
			remountDisks(stop, disks[:i], left, busid, remountWait)
			return fmt.Errorf("unmount /dev/%s of usb device %s on the host: %w", disk, busid, ErrDeviceGone)
		}
		out, err := diskutil(ctx, "unmountDisk", disk)
		// One busy volume fails the disk after its idle ones are unmounted, so mount it again too.
		tried, detail := disks[:i+1], ": "+strings.TrimSpace(string(out))
		switch {
		case err == nil && stop.Err() == nil:
			logrus.Infof("usbip: unmounted the host volumes of /dev/%s for usb device %s", disk, busid)
			continue
		case err == nil:
			// The output reports a success.
			err, detail = errStopped, ""
		case ctx.Err() != nil:
			// After a kill macOS may still be unmounting it, so leave it alone.
			tried = disks[:i]
			logrus.Warnf("usbip: the volumes of /dev/%s of usb device %s may stay unmounted on the host: "+
				"mount them in Disk Utility or plug the device in again", disk, busid)
		}
		remountDisks(stop, tried, left, busid, remountWait)
		return fmt.Errorf("unmount /dev/%s of usb device %s on the host: %w%s", disk, busid, err, detail)
	}
	return nil
}

const (
	// For a refused import.
	remountWait = 10 * time.Second
	// For a hand-back. Revoke waits for it, so revokeWait counts it.
	handBackRemountWait = 4 * time.Second
	// For a diskutil that still unmounts when the VM stops. The remount follows, and the driver's stop
	// waits for both.
	stopUnmountWait = 4 * time.Second
)

var errStopped = errors.New("the VM stops")

// remountDisks undoes unmountDisks if the device does not re-enumerate, as nothing else mounts them again.
// A VM stop leaves it handBackRemountWait.
// left lists the disks that the device still has: the others are gone, and another device may have their names.
func remountDisks(stop context.Context, disks []string, left func() []string, busid string, timeout time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	defer context.AfterFunc(stop, func() { time.AfterFunc(handBackRemountWait, cancel) })()
	for _, disk := range disks {
		if !slices.Contains(left(), disk) {
			continue
		}
		if out, err := diskutil(ctx, "mountDisk", disk); err != nil {
			logrus.WithError(err).Warnf("usbip: mounting /dev/%s of usb device %s on the host again failed: %s",
				disk, busid, strings.TrimSpace(string(out)))
		}
	}
}
