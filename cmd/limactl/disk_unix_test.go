//go:build unix

// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/store"
)

// TestDiskImportCopyFailure checks that a failed copy fails the import and removes the disk
// directory that it created. Under umask 0o222 the import creates a read-only disk directory,
// and the copy into it fails. umask is process-global, so the test must not run in parallel.
func TestDiskImportCopyFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write into a read-only directory")
	}
	t.Setenv("LIMA_HOME", t.TempDir())
	diskDir, err := store.DiskDir("imported")
	assert.NilError(t, err)
	assert.NilError(t, os.MkdirAll(filepath.Dir(diskDir), 0o755))
	source := filepath.Join(t.TempDir(), "source.raw")
	assert.NilError(t, os.WriteFile(source, make([]byte, 4096), 0o644))

	saved := syscall.Umask(0o222)
	err = diskImportAction(nil, []string{"imported", source})
	syscall.Umask(saved)

	assert.ErrorIs(t, err, fs.ErrPermission)
	_, err = os.Stat(diskDir)
	assert.ErrorIs(t, err, fs.ErrNotExist)
}

// TestDiskUnlockActionContinuesAfterUnlockFailure checks that a disk that cannot be unlocked
// does not stop the disks named after it. A read-only disk directory makes os.Remove of the
// in_use_by symlink fail while datadisk stays readable, so InspectDisk succeeds and Unlock is
// the step that errors.
func TestDiskUnlockActionContinuesAfterUnlockFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write into a read-only directory")
	}
	limaHome := t.TempDir()
	t.Setenv("LIMA_HOME", limaHome)

	// No lima.yaml, so store.Inspect fails and the disks count as safe to unlock.
	ghostDir := filepath.Join(limaHome, "ghost")
	assert.NilError(t, os.MkdirAll(ghostDir, 0o755))

	ok1Dir := createTestDisk(t, "ok1", ghostDir)
	badDir := createTestDisk(t, "bad", ghostDir)
	ok2Dir := createTestDisk(t, "ok2", ghostDir)

	assert.NilError(t, os.Chmod(badDir, 0o500))
	t.Cleanup(func() {
		_ = os.Chmod(badDir, 0o700)
	})

	err := diskUnlockAction(newTestDiskUnlockCommand(t), []string{"ok1", "bad", "ok2"})
	assert.ErrorIs(t, err, fs.ErrPermission)
	assert.ErrorContains(t, err, "failed to unlock disk `bad`")

	for _, unlocked := range []string{ok1Dir, ok2Dir} {
		_, statErr := os.Lstat(filepath.Join(unlocked, filenames.InUseBy))
		assert.Assert(t, os.IsNotExist(statErr), "%s should have been unlocked", unlocked)
	}
	_, statErr := os.Lstat(filepath.Join(badDir, filenames.InUseBy))
	assert.NilError(t, statErr, "the disk that failed to unlock should still be locked")
}

// TestDiskImportDirectoryMode checks that the import creates the disk directory, and the
// _disks directory holding it, with the owner-only mode that `limactl disk create` uses:
// a disk holds whatever the guest wrote to it, so an imported one must be no more readable
// than a created one.
func TestDiskImportDirectoryMode(t *testing.T) {
	t.Setenv("LIMA_HOME", t.TempDir())
	diskDir, err := store.DiskDir("imported")
	assert.NilError(t, err)
	source := filepath.Join(t.TempDir(), "source.raw")
	assert.NilError(t, os.WriteFile(source, make([]byte, 4096), 0o644))

	assert.NilError(t, diskImportAction(nil, []string{"imported", source}))

	for _, dir := range []string{filepath.Dir(diskDir), diskDir} {
		st, err := os.Stat(dir)
		assert.NilError(t, err)
		assert.Equal(t, st.Mode().Perm(), fs.FileMode(0o700), "mode of %s", dir)
	}
}
