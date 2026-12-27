// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package instance

import (
	"os"
	"path/filepath"
	"testing"

	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/store"
)

func TestStopForciblyKeepsOtherInstancesDiskLocks(t *testing.T) {
	limaHome := t.TempDir()
	t.Setenv("LIMA_HOME", limaHome)

	instDir := filepath.Join(limaHome, "stopped")
	otherDir := filepath.Join(limaHome, "other")
	assert.NilError(t, os.Mkdir(instDir, 0o755))
	assert.NilError(t, os.Mkdir(otherDir, 0o755))
	// The alias stands in for a name typed in another case on a case-insensitive filesystem.
	aliasDir := filepath.Join(limaHome, "alias")
	assert.NilError(t, os.Symlink(instDir, aliasDir))

	inst := &limatype.Instance{Name: "stopped", Dir: instDir}
	disks := []struct{ name, holder, want string }{
		{"own", instDir, ""},
		{"own-alias", aliasDir, ""},
		{"holder-gone", filepath.Join(limaHome, "gone"), ""},
		{"shared", otherDir, otherDir},
	}
	for _, d := range disks {
		diskDir, err := store.DiskDir(d.name)
		assert.NilError(t, err)
		assert.NilError(t, os.MkdirAll(diskDir, 0o755))
		assert.NilError(t, os.WriteFile(filepath.Join(diskDir, filenames.DataDisk), make([]byte, 1024), 0o644))
		assert.NilError(t, (&store.Disk{Dir: diskDir}).Lock(d.holder))
		inst.AdditionalDisks = append(inst.AdditionalDisks, limatype.Disk{Name: d.name})
	}

	StopForcibly(inst)

	for _, d := range disks {
		disk, err := store.InspectDisk(d.name, nil)
		assert.NilError(t, err)
		assert.Check(t, disk.InstanceDir == d.want, "disk %q: lock holder is %q, want %q", d.name, disk.InstanceDir, d.want)
	}
}
