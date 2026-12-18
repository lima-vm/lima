// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package driverutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"

	"github.com/lima-vm/lima/v2/pkg/driver"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/lockutil"
	"github.com/lima-vm/lima/v2/pkg/osutil"
)

// snapshotsDirName is the directory in the instance directory that holds
// one directory per snapshot, such as snapshots/<tag>/disk.
const snapshotsDirName = "snapshots"

// snapshotFiles returns the files that a snapshot keeps: the boot disk, and the files in the
// instance directory that have to match it. Those are the SSH host key pinned for the guest,
// as the guest keeps its host keys on the disk, and extraFiles, such as an EFI variable store.
func snapshotFiles(extraFiles []string) []string {
	return append([]string{filenames.Disk, filenames.SSHKnownHosts}, extraFiles...)
}

// CreateDiskSnapshot snapshots a stopped instance with clonefile(2). It clones the boot disk,
// and each of the other snapshotFiles that exists, into snapshots/<tag>/ in the instance directory.
// When no SSH host key is pinned yet, as before the first boot, the snapshot gets an empty
// ssh.known_hosts, which pins no key.
// The clones have to be on the same APFS volume as the instance directory; if clonefile
// fails, the snapshot fails instead of falling back to a full copy.
func CreateDiskSnapshot(inst *limatype.Instance, tag string, extraFiles ...string) error {
	if err := requireStopped(inst); err != nil {
		return err
	}
	if err := validateSnapshotTag(tag); err != nil {
		return err
	}
	// The lock keeps a concurrent create or apply from changing the files in between the clones.
	return lockutil.WithDirLock(inst.Dir, func() error {
		return createDiskSnapshot(inst, tag, extraFiles)
	})
}

func createDiskSnapshot(inst *limatype.Instance, tag string, extraFiles []string) error {
	// An instance created by Lima before v2.1 has `diffdisk` instead of `disk` until it is started again.
	if err := MigrateDiskLayout(inst.Dir); err != nil {
		return err
	}
	destDir := filepath.Join(inst.Dir, snapshotsDirName, tag)
	if _, err := os.Stat(destDir); err == nil {
		return fmt.Errorf("snapshot %q already exists", tag)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Join(inst.Dir, snapshotsDirName), 0o755); err != nil {
		return err
	}
	// Clone into a directory owned by this call and rename it into place, so a
	// failure only cleans up that directory and a concurrent create of the same
	// tag fails on the rename.
	tmpDir, err := os.MkdirTemp(inst.Dir, "."+tag+"-")
	if err != nil {
		return err
	}
	for i, name := range snapshotFiles(extraFiles) {
		src := filepath.Join(inst.Dir, name)
		if i > 0 && !osutil.FileExists(src) {
			continue
		}
		dst := filepath.Join(tmpDir, name)
		if err := unix.Clonefile(src, dst, 0); err != nil {
			_ = os.RemoveAll(tmpDir)
			return fmt.Errorf("clonefile %#q to %#q: %w", src, dst, err)
		}
	}
	if knownHosts := filepath.Join(tmpDir, filenames.SSHKnownHosts); !osutil.FileExists(knownHosts) {
		if err := os.WriteFile(knownHosts, nil, 0o600); err != nil {
			_ = os.RemoveAll(tmpDir)
			return err
		}
	}
	if err := os.Rename(tmpDir, destDir); err != nil {
		_ = os.RemoveAll(tmpDir)
		return fmt.Errorf("rename %#q to %#q: %w", tmpDir, destDir, err)
	}
	warnPartialSnapshot(inst)
	return nil
}

// ApplyDiskSnapshot restores the boot disk of a stopped instance from the snapshot, along
// with each of the other snapshotFiles that the snapshot has. Each of extraFiles that the
// snapshot does not have is removed, such as the EFI variable store of a snapshot taken
// before the first boot, so that the next start creates it again. A snapshot created by an
// older version of Lima has no copy of the pinned SSH host key; applying it keeps the key.
func ApplyDiskSnapshot(inst *limatype.Instance, id string, extraFiles ...string) error {
	if err := requireStopped(inst); err != nil {
		return err
	}
	if err := validateSnapshotTag(id); err != nil {
		return err
	}
	// The lock keeps two applies from mixing the files of two snapshots, as they use the same temporary files.
	return lockutil.WithDirLock(inst.Dir, func() error {
		return applyDiskSnapshot(inst, id, extraFiles)
	})
}

func applyDiskSnapshot(inst *limatype.Instance, id string, extraFiles []string) error {
	snapDir := filepath.Join(inst.Dir, snapshotsDirName, id)
	if _, err := os.Stat(filepath.Join(snapDir, filenames.Disk)); err != nil {
		return fmt.Errorf("snapshot %q: %w", id, err)
	}
	// Clone all the files first, and only rename the clones into place after all of
	// them succeeded, so that a failed clone leaves the instance unchanged.
	type clone struct{ tmp, dst string }
	var clones []clone
	var missing []string
	defer func() {
		for _, c := range clones {
			_ = os.Remove(c.tmp) // already gone if the rename succeeded
		}
	}()
	for i, name := range snapshotFiles(extraFiles) {
		src := filepath.Join(snapDir, name)
		if i > 0 && !osutil.FileExists(src) {
			if name != filenames.SSHKnownHosts {
				missing = append(missing, filepath.Join(inst.Dir, name))
			}
			continue
		}
		dst, err := resolveSymlink(filepath.Join(inst.Dir, name))
		if err != nil {
			return err
		}
		tmp := dst + ".snap-tmp"
		_ = os.Remove(tmp)
		if err := unix.Clonefile(src, tmp, 0); err != nil {
			return fmt.Errorf("clonefile %#q to %#q: %w", src, tmp, err)
		}
		clones = append(clones, clone{tmp: tmp, dst: dst})
	}
	for _, c := range clones {
		if err := os.Rename(c.tmp, c.dst); err != nil {
			return err
		}
	}
	for _, path := range missing {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	warnPartialSnapshot(inst)
	return nil
}

// resolveSymlink returns the file that path points to when path is a symlink, such as
// the `disk` -> `diffdisk` link of an instance created by an older version of Lima,
// so that applying a snapshot replaces that file and keeps the link.
func resolveSymlink(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if errors.Is(err, os.ErrNotExist) {
		return path, nil
	}
	return resolved, err
}

// DeleteDiskSnapshot deletes a snapshot of a stopped instance.
func DeleteDiskSnapshot(inst *limatype.Instance, id string) error {
	if err := requireStopped(inst); err != nil {
		return err
	}
	if err := validateSnapshotTag(id); err != nil {
		return err
	}
	dir := filepath.Join(inst.Dir, snapshotsDirName, id)
	return lockutil.WithDirLock(inst.Dir, func() error {
		if _, err := os.Stat(dir); err != nil {
			return fmt.Errorf("snapshot %q: %w", id, err)
		}
		return os.RemoveAll(dir)
	})
}

// ListDiskSnapshots lists the snapshots created by CreateDiskSnapshot.
func ListDiskSnapshots(inst *limatype.Instance) ([]driver.Snapshot, error) {
	entries, err := os.ReadDir(filepath.Join(inst.Dir, snapshotsDirName))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	snapshots := make([]driver.Snapshot, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		tag := entry.Name()
		snapshots = append(snapshots, driver.Snapshot{ID: tag, Tag: tag})
	}
	return snapshots, nil
}

func requireStopped(inst *limatype.Instance) error {
	if inst == nil || inst.Config == nil || inst.Config.VMType == nil {
		return errors.New("instance is not configured")
	}
	if inst.Status != limatype.StatusStopped {
		return fmt.Errorf("%s disk snapshots require a stopped instance (status %q)", *inst.Config.VMType, inst.Status)
	}
	return nil
}

func validateSnapshotTag(tag string) error {
	if tag == "." || tag == ".." || tag != filepath.Base(tag) || strings.Contains(tag, `\`) {
		return fmt.Errorf("invalid snapshot tag %q", tag)
	}
	for _, r := range tag {
		if unicode.IsSpace(r) {
			return fmt.Errorf("invalid snapshot tag %q", tag)
		}
	}
	return nil
}

func warnPartialSnapshot(inst *limatype.Instance) {
	if len(inst.Config.AdditionalDisks) == 0 {
		return
	}
	names := make([]string, len(inst.Config.AdditionalDisks))
	for i, d := range inst.Config.AdditionalDisks {
		names[i] = d.Name
	}
	logrus.Warnf("%s snapshot covers only the boot disk; additional disks not included: %s", *inst.Config.VMType, strings.Join(names, ", "))
}
