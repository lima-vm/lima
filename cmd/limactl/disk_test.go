// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/spf13/cobra"
	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/store"
)

func TestDiskDeleteActionBatchErrorAccumulation(t *testing.T) {
	limaHome := t.TempDir()
	t.Setenv("LIMA_HOME", limaHome)

	inst1Dir := filepath.Join(limaHome, "inst1")
	assert.NilError(t, os.MkdirAll(inst1Dir, 0o755))
	disk1Dir, err := store.DiskDir("disk1")
	assert.NilError(t, err)
	assert.NilError(t, os.MkdirAll(disk1Dir, 0o755))
	assert.NilError(t, os.WriteFile(filepath.Join(disk1Dir, filenames.DataDisk), make([]byte, 1024), 0o644))
	assert.NilError(t, os.Symlink(inst1Dir, filepath.Join(disk1Dir, filenames.InUseBy)))

	inst2Dir := filepath.Join(limaHome, "inst2")
	assert.NilError(t, os.MkdirAll(inst2Dir, 0o755))
	disk2Dir, err := store.DiskDir("disk2")
	assert.NilError(t, err)
	assert.NilError(t, os.MkdirAll(disk2Dir, 0o755))
	assert.NilError(t, os.WriteFile(filepath.Join(disk2Dir, filenames.DataDisk), make([]byte, 1024), 0o644))
	assert.NilError(t, os.Symlink(inst2Dir, filepath.Join(disk2Dir, filenames.InUseBy)))

	cmd := newTestDiskDeleteCommand(t)

	err = diskDeleteAction(cmd, []string{"disk1", "disk2"})
	assert.Assert(t, err != nil, "diskDeleteAction should return accumulated errors")
	assert.ErrorContains(t, err, "disk1")
	assert.ErrorContains(t, err, "disk2")
}

func newTestDiskDeleteCommand(t *testing.T) *cobra.Command {
	t.Helper()
	cmd := &cobra.Command{}
	cmd.Flags().BoolP("force", "f", false, "")
	cmd.SetContext(t.Context())
	return cmd
}

func createTestDisk(t *testing.T, name, inUseByInstanceDir string) string {
	t.Helper()
	diskDir, err := store.DiskDir(name)
	assert.NilError(t, err)
	assert.NilError(t, os.MkdirAll(diskDir, 0o755))
	assert.NilError(t, os.WriteFile(filepath.Join(diskDir, filenames.DataDisk), make([]byte, 1024), 0o644))
	if inUseByInstanceDir != "" {
		assert.NilError(t, os.Symlink(inUseByInstanceDir, filepath.Join(diskDir, filenames.InUseBy)))
	}
	return diskDir
}

func TestDiskDeleteActionBatchMixedSuccessAndFailure(t *testing.T) {
	limaHome := t.TempDir()
	t.Setenv("LIMA_HOME", limaHome)

	instDir := filepath.Join(limaHome, "inst1")
	assert.NilError(t, os.MkdirAll(instDir, 0o755))

	lockedDir := createTestDisk(t, "locked1", instDir)
	ok1Dir := createTestDisk(t, "ok1", "")
	ok2Dir := createTestDisk(t, "ok2", "")

	err := diskDeleteAction(newTestDiskDeleteCommand(t), []string{"locked1", "ok1", "../bad", "ok2", "nonexistent"})
	assert.Assert(t, err != nil, "diskDeleteAction should return accumulated errors")
	assert.ErrorContains(t, err, "locked1")
	assert.ErrorContains(t, err, "../bad")

	for _, removed := range []string{ok1Dir, ok2Dir} {
		_, statErr := os.Stat(removed)
		assert.Assert(t, os.IsNotExist(statErr), "%s should have been deleted", removed)
	}
	_, statErr := os.Stat(lockedDir)
	assert.NilError(t, statErr, "locked disk directory should still exist")
}

func TestDiskDeleteActionSuccessAndSingleFailure(t *testing.T) {
	limaHome := t.TempDir()
	t.Setenv("LIMA_HOME", limaHome)

	instDir := filepath.Join(limaHome, "inst1")
	assert.NilError(t, os.MkdirAll(instDir, 0o755))

	ok1Dir := createTestDisk(t, "ok1", "")
	ok2Dir := createTestDisk(t, "ok2", "")
	lockedDir := createTestDisk(t, "locked1", instDir)

	assert.NilError(t, diskDeleteAction(newTestDiskDeleteCommand(t), []string{"ok1", "ok2"}))
	for _, removed := range []string{ok1Dir, ok2Dir} {
		_, statErr := os.Stat(removed)
		assert.Assert(t, os.IsNotExist(statErr), "%s should have been deleted", removed)
	}

	err := diskDeleteAction(newTestDiskDeleteCommand(t), []string{"locked1"})
	assert.ErrorContains(t, err, "locked1")
	_, statErr := os.Stat(lockedDir)
	assert.NilError(t, statErr, "locked disk directory should still exist")
}

func TestDiskUnlockActionBatchMixedSuccessAndFailure(t *testing.T) {
	limaHome := t.TempDir()
	t.Setenv("LIMA_HOME", limaHome)

	// No lima.yaml, so store.Inspect fails and the disks count as safe to unlock.
	ghostDir := filepath.Join(limaHome, "ghost")
	assert.NilError(t, os.MkdirAll(ghostDir, 0o755))

	ok1Dir := createTestDisk(t, "ok1", ghostDir)
	ok2Dir := createTestDisk(t, "ok2", ghostDir)

	// "../bad" fails identifier validation inside InspectDisk, which is the error
	// that used to end the loop before the later disks were reached.
	err := diskUnlockAction(newTestDiskUnlockCommand(t), []string{"ok1", "../bad", "ok2", "nonexistent"})
	assert.Assert(t, err != nil, "diskUnlockAction should return accumulated errors")
	assert.ErrorContains(t, err, "../bad")

	for _, unlocked := range []string{ok1Dir, ok2Dir} {
		_, statErr := os.Lstat(filepath.Join(unlocked, filenames.InUseBy))
		assert.Assert(t, os.IsNotExist(statErr), "%s should have been unlocked", unlocked)
	}
}

func TestDiskUnlockActionContinuesAfterUnlockFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a read-only directory does not stop os.Remove on Windows")
	}
	limaHome := t.TempDir()
	t.Setenv("LIMA_HOME", limaHome)

	ghostDir := filepath.Join(limaHome, "ghost")
	assert.NilError(t, os.MkdirAll(ghostDir, 0o755))

	ok1Dir := createTestDisk(t, "ok1", ghostDir)
	badDir := createTestDisk(t, "bad", ghostDir)
	ok2Dir := createTestDisk(t, "ok2", ghostDir)

	// A read-only disk directory makes os.Remove of the in_use_by symlink fail while
	// datadisk stays readable, so InspectDisk succeeds and Unlock is the step that errors.
	assert.NilError(t, os.Chmod(badDir, 0o500))
	t.Cleanup(func() {
		_ = os.Chmod(badDir, 0o700)
	})

	err := diskUnlockAction(newTestDiskUnlockCommand(t), []string{"ok1", "bad", "ok2"})
	assert.Assert(t, err != nil, "diskUnlockAction should return accumulated errors")
	assert.ErrorContains(t, err, "bad")

	for _, unlocked := range []string{ok1Dir, ok2Dir} {
		_, statErr := os.Lstat(filepath.Join(unlocked, filenames.InUseBy))
		assert.Assert(t, os.IsNotExist(statErr), "%s should have been unlocked", unlocked)
	}
	_, statErr := os.Lstat(filepath.Join(badDir, filenames.InUseBy))
	assert.NilError(t, statErr, "the disk that failed to unlock should still be locked")
}

func newTestDiskUnlockCommand(t *testing.T) *cobra.Command {
	t.Helper()
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	return cmd
}
