// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package usbip

import (
	"context"
	"fmt"
	"os/exec"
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
func unmountDisks(disks []string, busid string) error {
	// Open has no context; the timeout keeps a stuck diskutil from holding the import. All disks share it,
	// so several LUNs cannot add up to minutes. limactl must wait longer than this.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for i, disk := range disks {
		out, err := diskutil(ctx, "unmountDisk", disk)
		if err != nil {
			tried := disks[:i]
			if ctx.Err() == nil {
				// One busy volume fails the disk after its idle ones are unmounted. After a timeout
				// macOS may still be unmounting it, so leave it alone.
				tried = disks[:i+1]
			}
			remountDisks(tried, busid, remountWait)
			return fmt.Errorf("unmount /dev/%s of usb device %s on the host: %w: %s", disk, busid, err, strings.TrimSpace(string(out)))
		}
		logrus.Infof("usbip: unmounted the host volumes of /dev/%s for usb device %s", disk, busid)
	}
	return nil
}

const (
	// For a refused import.
	remountWait = 10 * time.Second
	// For a hand-back. Revoke waits for it, after up to 1 s for the Gone poll and 4 s for the drain,
	// so the sum must stay below revokeWait.
	handBackRemountWait = 4 * time.Second
)

// remountDisks undoes unmountDisks if the device does not re-enumerate, as nothing else mounts them again.
func remountDisks(disks []string, busid string, timeout time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	for _, disk := range disks {
		if out, err := diskutil(ctx, "mountDisk", disk); err != nil {
			logrus.WithError(err).Warnf("usbip: mounting /dev/%s of usb device %s on the host again failed: %s",
				disk, busid, strings.TrimSpace(string(out)))
		}
	}
}
