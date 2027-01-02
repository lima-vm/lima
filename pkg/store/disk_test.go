// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
)

func TestDiskLockForInstance(t *testing.T) {
	t.Run("unlocked disk", func(t *testing.T) {
		diskDir := t.TempDir()
		instanceDir := t.TempDir()
		disk := &Disk{Name: "testdisk", Dir: diskDir}

		assert.NilError(t, disk.LockForInstance(instanceDir))
		target, err := os.Readlink(filepath.Join(diskDir, filenames.InUseBy))
		assert.NilError(t, err)
		assert.Equal(t, target, instanceDir)
	})

	t.Run("locked by same instance (stale lock)", func(t *testing.T) {
		diskDir := t.TempDir()
		instanceDir := t.TempDir()
		disk := &Disk{
			Name:        "testdisk",
			Dir:         diskDir,
			Instance:    filepath.Base(instanceDir),
			InstanceDir: instanceDir,
		}
		// Simulate stale lock from previous run
		assert.NilError(t, os.Symlink(instanceDir, filepath.Join(diskDir, filenames.InUseBy)))

		// LockForInstance should auto-unlock and re-lock
		assert.NilError(t, disk.LockForInstance(instanceDir))
		target, err := os.Readlink(filepath.Join(diskDir, filenames.InUseBy))
		assert.NilError(t, err)
		assert.Equal(t, target, instanceDir)
	})

	t.Run("locked by different instance", func(t *testing.T) {
		diskDir := t.TempDir()
		otherDir := t.TempDir()
		disk := &Disk{
			Name:        "testdisk",
			Dir:         diskDir,
			Instance:    filepath.Base(otherDir),
			InstanceDir: otherDir,
		}
		assert.NilError(t, os.Symlink(otherDir, filepath.Join(diskDir, filenames.InUseBy)))

		newInstanceDir := t.TempDir()
		err := disk.LockForInstance(newInstanceDir)
		assert.ErrorContains(t, err, "in use by instance")
	})
}

func TestDiskLockFile(t *testing.T) {
	t.Setenv("LIMA_HOME", t.TempDir())
	diskDir, err := DiskDir("data")
	assert.NilError(t, err)
	assert.NilError(t, os.MkdirAll(diskDir, 0o700))
	assert.NilError(t, os.WriteFile(filepath.Join(diskDir, filenames.DataDisk), make([]byte, 512), 0o600))
	inUseBy := filepath.Join(diskDir, filenames.InUseBy)
	instanceDir := t.TempDir()
	otherDir := t.TempDir()

	assert.NilError(t, createLockFile(instanceDir, inUseBy))
	assert.ErrorIs(t, createLockFile(otherDir, inUseBy), fs.ErrExist)

	disk, err := InspectDisk("data", nil)
	assert.NilError(t, err)
	assert.Equal(t, disk.InstanceDir, instanceDir)
	assert.ErrorContains(t, disk.LockForInstance(otherDir), "in use by instance")
	assert.NilError(t, disk.LockForInstance(instanceDir))

	assert.NilError(t, disk.Unlock())
	disk, err = InspectDisk("data", nil)
	assert.NilError(t, err)
	assert.Equal(t, disk.Instance, "")
}

// TestDiskUnlockWhileReadingLockFile can fail only on Windows, because other systems let you delete an open file.
func TestDiskUnlockWhileReadingLockFile(t *testing.T) {
	disk := &Disk{Dir: t.TempDir()}
	inUseBy := filepath.Join(disk.Dir, filenames.InUseBy)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	defer wg.Wait()
	defer close(stop)
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
				_, _ = readLock(inUseBy)
			}
		}
	})
	for range 200 {
		assert.NilError(t, createLockFile(t.Name(), inUseBy))
		assert.NilError(t, disk.Unlock())
	}
}
