// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

func newTestDiskCreateCommand(t *testing.T, size, format string) *cobra.Command {
	t.Helper()
	cmd := &cobra.Command{}
	cmd.Flags().String("size", "", "")
	cmd.Flags().String("format", "qcow2", "")
	assert.NilError(t, cmd.Flags().Set("size", size))
	assert.NilError(t, cmd.Flags().Set("format", format))
	cmd.SetContext(t.Context())
	return cmd
}

func TestDiskCreateActionRejectsNonPositiveSize(t *testing.T) {
	for _, size := range []string{"0", "0B", "0GiB"} {
		t.Run(size, func(t *testing.T) {
			t.Setenv("LIMA_HOME", t.TempDir())
			err := diskCreateAction(newTestDiskCreateCommand(t, size, "qcow2"), []string{"dzero"})
			assert.ErrorContains(t, err, "must be greater than 0")
			diskDir, dirErr := store.DiskDir("dzero")
			assert.NilError(t, dirErr)
			_, statErr := os.Stat(diskDir)
			assert.ErrorIs(t, statErr, fs.ErrNotExist)
		})
	}
}

func TestDiskDeleteActionForceUninspectableDisk(t *testing.T) {
	t.Run("corrupt datadisk requires force", func(t *testing.T) {
		t.Setenv("LIMA_HOME", t.TempDir())
		diskDir, err := store.DiskDir("badqcow")
		assert.NilError(t, err)
		assert.NilError(t, os.MkdirAll(diskDir, 0o755))
		qcow2Header := make([]byte, 72)
		copy(qcow2Header, "QFI\xfb\x00\x00\x00\x02")
		qcow2Header[23] = 16
		assert.NilError(t, os.WriteFile(filepath.Join(diskDir, filenames.DataDisk), qcow2Header, 0o644))

		cmd := newTestDiskDeleteCommand(t)
		assert.Assert(t, diskDeleteAction(cmd, []string{"badqcow"}) != nil)
		_, statErr := os.Stat(diskDir)
		assert.NilError(t, statErr)

		forceCmd := newTestDiskDeleteCommand(t)
		assert.NilError(t, forceCmd.Flags().Set("force", "true"))
		assert.NilError(t, diskDeleteAction(forceCmd, []string{"badqcow"}))
		_, statErr = os.Stat(diskDir)
		assert.ErrorIs(t, statErr, fs.ErrNotExist)
	})

	t.Run("missing datadisk removed with force", func(t *testing.T) {
		t.Setenv("LIMA_HOME", t.TempDir())
		diskDir, err := store.DiskDir("emptydir")
		assert.NilError(t, err)
		assert.NilError(t, os.MkdirAll(diskDir, 0o755))

		forceCmd := newTestDiskDeleteCommand(t)
		assert.NilError(t, forceCmd.Flags().Set("force", "true"))
		assert.NilError(t, diskDeleteAction(forceCmd, []string{"emptydir"}))
		_, statErr := os.Stat(diskDir)
		assert.ErrorIs(t, statErr, fs.ErrNotExist)
	})

	t.Run("nonexistent and invalid names with force", func(t *testing.T) {
		t.Setenv("LIMA_HOME", t.TempDir())
		forceCmd := newTestDiskDeleteCommand(t)
		assert.NilError(t, forceCmd.Flags().Set("force", "true"))
		assert.NilError(t, diskDeleteAction(forceCmd, []string{"nonexistent"}))
		assert.ErrorContains(t, diskDeleteAction(forceCmd, []string{"../bad"}), "identifier")
	})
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
	// `nonexistent` is skipped with a warning, so it must not reach the joined error.
	assert.Assert(t, !strings.Contains(err.Error(), "nonexistent"), "a non-existent disk should be skipped, not accumulated")

	for _, unlocked := range []string{ok1Dir, ok2Dir} {
		_, statErr := os.Lstat(filepath.Join(unlocked, filenames.InUseBy))
		assert.Assert(t, os.IsNotExist(statErr), "%s should have been unlocked", unlocked)
	}
}

func newTestDiskUnlockCommand(t *testing.T) *cobra.Command {
	t.Helper()
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	return cmd
}

func TestDiskListActionDates(t *testing.T) {
	limaHome := t.TempDir()
	t.Setenv("LIMA_HOME", limaHome)

	diskDir := createTestDisk(t, "disk1", "")
	dataDisk := filepath.Join(diskDir, filenames.DataDisk)
	modTime := time.Now().Add(-3 * 24 * time.Hour).UTC().Truncate(time.Second)
	assert.NilError(t, os.Chtimes(dataDisk, modTime, modTime))

	var tableBuf bytes.Buffer
	tableCmd := newDiskListCommand()
	tableCmd.SetOut(&tableBuf)
	tableCmd.SetContext(t.Context())
	assert.NilError(t, diskListAction(tableCmd, nil))
	tableOut := tableBuf.String()
	assert.Assert(t, strings.Contains(tableOut, "CREATED"), tableOut)
	assert.Assert(t, strings.Contains(tableOut, "MODIFIED"), tableOut)
	assert.Assert(t, strings.Contains(tableOut, "3 days ago"), tableOut)

	var jsonBuf bytes.Buffer
	jsonCmd := newDiskListCommand()
	jsonCmd.SetOut(&jsonBuf)
	jsonCmd.SetContext(t.Context())
	assert.NilError(t, jsonCmd.Flags().Set("json", "true"))
	assert.NilError(t, diskListAction(jsonCmd, nil))
	var got store.Disk
	assert.NilError(t, json.Unmarshal(jsonBuf.Bytes(), &got))
	assert.Assert(t, got.Modified != nil)
	assert.Assert(t, got.Modified.Equal(modTime))
}
