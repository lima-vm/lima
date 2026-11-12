// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package driverutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/driver"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/lockutil"
)

func TestValidateSnapshotTag(t *testing.T) {
	tests := []struct {
		tag     string
		wantErr bool
	}{
		{tag: "base"},
		{tag: "snap-1"},
		{tag: "", wantErr: true},
		{tag: ".", wantErr: true},
		{tag: "..", wantErr: true},
		{tag: "../evil", wantErr: true},
		{tag: "a/b", wantErr: true},
		{tag: "/abs", wantErr: true},
		{tag: `a\b`, wantErr: true},
		{tag: "a b", wantErr: true},
		{tag: "a\tb", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%q", tt.tag), func(t *testing.T) {
			err := validateSnapshotTag(tt.tag)
			if tt.wantErr {
				assert.ErrorContains(t, err, "invalid snapshot tag")
				return
			}
			assert.NilError(t, err)
		})
	}
}

// stoppedInstance returns a stopped instance whose boot disk contains "v1".
func stoppedInstance(t *testing.T) *limatype.Instance {
	t.Helper()
	inst := &limatype.Instance{
		Dir:    t.TempDir(),
		Status: limatype.StatusStopped,
		Config: &limatype.LimaYAML{VMType: new(limatype.VZ)},
	}
	assert.NilError(t, os.WriteFile(filepath.Join(inst.Dir, filenames.Disk), []byte("v1"), 0o644))
	return inst
}

func TestDiskSnapshot(t *testing.T) {
	inst := stoppedInstance(t)
	disk := filepath.Join(inst.Dir, filenames.Disk)

	snapshots, err := ListDiskSnapshots(inst)
	assert.NilError(t, err)
	assert.Equal(t, len(snapshots), 0)

	assert.NilError(t, CreateDiskSnapshot(inst, "base"))
	assert.ErrorContains(t, CreateDiskSnapshot(inst, "base"), "already exists")
	snapshots, err = ListDiskSnapshots(inst)
	assert.NilError(t, err)
	assert.DeepEqual(t, snapshots, []driver.Snapshot{{ID: "base", Tag: "base"}})

	// Writing to the disk must not change the snapshot, and applying it must restore the old content.
	assert.NilError(t, os.WriteFile(disk, []byte("v2"), 0o644))
	assert.NilError(t, ApplyDiskSnapshot(inst, "base"))
	b, err := os.ReadFile(disk)
	assert.NilError(t, err)
	assert.Equal(t, string(b), "v1")

	assert.NilError(t, DeleteDiskSnapshot(inst, "base"))
	snapshots, err = ListDiskSnapshots(inst)
	assert.NilError(t, err)
	assert.Equal(t, len(snapshots), 0)
	assert.ErrorContains(t, ApplyDiskSnapshot(inst, "base"), `snapshot "base"`)
	assert.ErrorContains(t, DeleteDiskSnapshot(inst, "base"), `snapshot "base"`)
}

func TestDiskSnapshotRequiresStoppedInstance(t *testing.T) {
	inst := stoppedInstance(t)
	assert.NilError(t, CreateDiskSnapshot(inst, "base"))

	inst.Status = limatype.StatusRunning
	const want = `vz disk snapshots require a stopped instance (status "Running")`
	assert.ErrorContains(t, CreateDiskSnapshot(inst, "other"), want)
	assert.ErrorContains(t, ApplyDiskSnapshot(inst, "base"), want)
	assert.ErrorContains(t, DeleteDiskSnapshot(inst, "base"), want)

	// Listing works on a running instance.
	snapshots, err := ListDiskSnapshots(inst)
	assert.NilError(t, err)
	assert.Equal(t, len(snapshots), 1)
}

func TestDiskSnapshotExtraFiles(t *testing.T) {
	inst := stoppedInstance(t)
	write := func(name, content string) {
		t.Helper()
		assert.NilError(t, os.WriteFile(filepath.Join(inst.Dir, name), []byte(content), 0o644))
	}
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(inst.Dir, name))
		assert.NilError(t, err)
		return string(b)
	}

	// "aux" does not exist yet, so the snapshot does not have it.
	write("efi", "e1")
	assert.NilError(t, CreateDiskSnapshot(inst, "base", "efi", "aux"))
	_, err := os.Stat(filepath.Join(inst.Dir, snapshotsDirName, "base", "aux"))
	assert.Assert(t, errors.Is(err, os.ErrNotExist))

	write(filenames.Disk, "v2")
	write("efi", "e2")
	write("aux", "a2")
	assert.NilError(t, ApplyDiskSnapshot(inst, "base", "efi", "aux"))
	assert.Equal(t, read(filenames.Disk), "v1")
	assert.Equal(t, read("efi"), "e1")
	// The snapshot is older than "aux", so applying it removes "aux".
	_, err = os.Stat(filepath.Join(inst.Dir, "aux"))
	assert.Assert(t, errors.Is(err, os.ErrNotExist))
}

func TestDiskSnapshotKeepsPinnedHostKey(t *testing.T) {
	// The guest keeps its SSH host keys on the disk, so a snapshot keeps the pinned key
	// along with the disk, also without extraFiles, as for krunkit.
	inst := stoppedInstance(t)
	knownHosts := filepath.Join(inst.Dir, filenames.SSHKnownHosts)
	readKnownHosts := func() string {
		t.Helper()
		b, err := os.ReadFile(knownHosts)
		assert.NilError(t, err)
		return string(b)
	}

	// No key is pinned before the first boot, so the snapshot gets an empty file, which pins no key.
	assert.NilError(t, CreateDiskSnapshot(inst, "pre"))
	b, err := os.ReadFile(filepath.Join(inst.Dir, snapshotsDirName, "pre", filenames.SSHKnownHosts))
	assert.NilError(t, err)
	assert.Equal(t, string(b), "")
	assert.NilError(t, os.WriteFile(knownHosts, []byte("k1"), 0o600))
	assert.NilError(t, CreateDiskSnapshot(inst, "base"))

	assert.NilError(t, os.WriteFile(knownHosts, []byte("k2"), 0o600))
	assert.NilError(t, ApplyDiskSnapshot(inst, "base"))
	assert.Equal(t, readKnownHosts(), "k1")

	// Applying the snapshot from before the first boot unpins the key, so that the next
	// start pins the new host key of the guest instead of refusing it.
	assert.NilError(t, ApplyDiskSnapshot(inst, "pre"))
	assert.Equal(t, readKnownHosts(), "")

	// A snapshot created by an older version of Lima has no copy of the pinned key,
	// so applying it keeps the pinned key.
	assert.NilError(t, os.Remove(filepath.Join(inst.Dir, snapshotsDirName, "base", filenames.SSHKnownHosts)))
	assert.NilError(t, os.WriteFile(knownHosts, []byte("k3"), 0o600))
	assert.NilError(t, ApplyDiskSnapshot(inst, "base"))
	assert.Equal(t, readKnownHosts(), "k3")
}

func TestCreateDiskSnapshotMigratesLegacyDisk(t *testing.T) {
	// An instance created by Lima before v2.1 has only `diffdisk` until it is started again.
	inst := stoppedInstance(t)
	assert.NilError(t, os.Rename(filepath.Join(inst.Dir, filenames.Disk), filepath.Join(inst.Dir, filenames.DiffDiskLegacy)))

	assert.NilError(t, CreateDiskSnapshot(inst, "base"))
	target, err := os.Readlink(filepath.Join(inst.Dir, filenames.Disk))
	assert.NilError(t, err)
	assert.Equal(t, target, filenames.DiffDiskLegacy)
	b, err := os.ReadFile(filepath.Join(inst.Dir, snapshotsDirName, "base", filenames.Disk))
	assert.NilError(t, err)
	assert.Equal(t, string(b), "v1")
}

func TestApplyDiskSnapshotWaitsForInstanceLock(t *testing.T) {
	inst := stoppedInstance(t)
	disk := filepath.Join(inst.Dir, filenames.Disk)
	assert.NilError(t, CreateDiskSnapshot(inst, "base"))
	assert.NilError(t, os.WriteFile(disk, []byte("v2"), 0o644))

	done := make(chan error, 1)
	assert.NilError(t, lockutil.WithDirLock(inst.Dir, func() error {
		go func() { done <- ApplyDiskSnapshot(inst, "base") }()
		select {
		case err := <-done:
			return errors.Join(errors.New("the apply did not wait for the instance lock"), err)
		case <-time.After(200 * time.Millisecond):
		}
		b, err := os.ReadFile(disk)
		assert.NilError(t, err)
		assert.Equal(t, string(b), "v2")
		return nil
	}))
	assert.NilError(t, <-done)
	b, err := os.ReadFile(disk)
	assert.NilError(t, err)
	assert.Equal(t, string(b), "v1")
}

func TestApplyDiskSnapshotKeepsDiskSymlink(t *testing.T) {
	// In instances created by older versions of Lima, `disk` is a symlink to `diffdisk`.
	inst := stoppedInstance(t)
	disk := filepath.Join(inst.Dir, filenames.Disk)
	diffDisk := filepath.Join(inst.Dir, filenames.DiffDiskLegacy)
	assert.NilError(t, os.Rename(disk, diffDisk))
	assert.NilError(t, os.Symlink(filenames.DiffDiskLegacy, disk))

	assert.NilError(t, CreateDiskSnapshot(inst, "base"))
	fi, err := os.Lstat(filepath.Join(inst.Dir, snapshotsDirName, "base", filenames.Disk))
	assert.NilError(t, err)
	assert.Assert(t, fi.Mode().IsRegular(), "the snapshot must have a copy of the disk, not of the symlink")

	assert.NilError(t, os.WriteFile(disk, []byte("v2"), 0o644))
	assert.NilError(t, ApplyDiskSnapshot(inst, "base"))
	target, err := os.Readlink(disk)
	assert.NilError(t, err)
	assert.Equal(t, target, filenames.DiffDiskLegacy)
	b, err := os.ReadFile(diffDisk)
	assert.NilError(t, err)
	assert.Equal(t, string(b), "v1")
	leftovers, err := filepath.Glob(filepath.Join(inst.Dir, "*.snap-tmp"))
	assert.NilError(t, err)
	assert.Equal(t, len(leftovers), 0)
}
