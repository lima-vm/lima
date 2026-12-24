// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/djherbis/times"
	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
)

func TestFormatTimeSince(t *testing.T) {
	now := time.Date(2026, time.December, 23, 12, 0, 0, 0, time.UTC)

	assert.Equal(t, formatTimeSince(nil, now), "-")
	zero := time.Time{}
	assert.Equal(t, formatTimeSince(&zero, now), "-")

	threeDaysAgo := now.Add(-3 * 24 * time.Hour)
	assert.Equal(t, formatTimeSince(&threeDaysAgo, now), "3 days ago")

	future := now.Add(5 * time.Minute)
	assert.Equal(t, formatTimeSince(&future, now), "Less than a second ago")
}

type fakeTimespec struct {
	hasBirth bool
	birth    time.Time
	mod      time.Time
}

func (f fakeTimespec) ModTime() time.Time    { return f.mod }
func (f fakeTimespec) AccessTime() time.Time { return f.mod }
func (f fakeTimespec) ChangeTime() time.Time { return f.mod }
func (f fakeTimespec) BirthTime() time.Time  { return f.birth }
func (f fakeTimespec) HasChangeTime() bool   { return false }
func (f fakeTimespec) HasBirthTime() bool    { return f.hasBirth }

var _ times.Timespec = fakeTimespec{}

func TestValidBirthTime(t *testing.T) {
	_, ok := validBirthTime(fakeTimespec{hasBirth: false, birth: time.Now()})
	assert.Assert(t, !ok)

	_, ok = validBirthTime(fakeTimespec{hasBirth: true, birth: time.Unix(0, 0)})
	assert.Assert(t, !ok)

	winEpoch := time.Date(1601, time.January, 1, 0, 0, 0, 0, time.UTC)
	_, ok = validBirthTime(fakeTimespec{hasBirth: true, birth: winEpoch})
	assert.Assert(t, !ok)

	valid := time.Date(2026, time.December, 23, 12, 0, 0, 0, time.UTC)
	got, ok := validBirthTime(fakeTimespec{hasBirth: true, birth: valid})
	assert.Assert(t, ok)
	assert.Assert(t, got.Equal(valid))
}

func TestStatCreatedAndModifiedUsesLatestDiskMtime(t *testing.T) {
	instDir := t.TempDir()
	diskPath := filepath.Join(instDir, filenames.Disk)
	assert.NilError(t, os.WriteFile(diskPath, []byte("disk"), 0o600))

	older := time.Date(2026, time.December, 10, 10, 0, 0, 0, time.UTC)
	newer := time.Date(2026, time.December, 20, 15, 30, 0, 0, time.UTC)
	assert.NilError(t, os.Chtimes(diskPath, newer, newer))
	assert.NilError(t, os.Chtimes(instDir, older, older))

	created, modified := statCreatedAndModified(instDir, diskPath)
	assert.Assert(t, modified != nil)
	assert.Assert(t, modified.Equal(newer), "expected disk mtime %v, got %v", newer, *modified)
	if created != nil {
		assert.Assert(t, !created.IsZero())
	}
}

func TestInspectAndInspectDiskTimestamps(t *testing.T) {
	limaHome := t.TempDir()
	t.Setenv("LIMA_HOME", limaHome)

	instDir := filepath.Join(limaHome, "testinst")
	assert.NilError(t, os.MkdirAll(instDir, 0o700))
	yamlPath := filepath.Join(instDir, filenames.LimaYAML)
	assert.NilError(t, os.WriteFile(yamlPath, []byte("images:\n- location: /dev/null\n"), 0o600))
	diskPath := filepath.Join(instDir, filenames.Disk)
	assert.NilError(t, os.WriteFile(diskPath, []byte("disk"), 0o600))
	diskMtime := time.Date(2026, time.December, 22, 8, 0, 0, 0, time.UTC)
	assert.NilError(t, os.Chtimes(diskPath, diskMtime, diskMtime))
	dirMtime := time.Date(2026, time.December, 15, 8, 0, 0, 0, time.UTC)
	assert.NilError(t, os.Chtimes(yamlPath, dirMtime, dirMtime))
	assert.NilError(t, os.Chtimes(instDir, dirMtime, dirMtime))

	inst, err := Inspect(t.Context(), "testinst")
	assert.NilError(t, err)
	assert.Assert(t, inst.Modified != nil)
	assert.Assert(t, inst.Modified.Equal(diskMtime), "expected %v, got %v", diskMtime, *inst.Modified)

	raw, err := json.Marshal(inst)
	assert.NilError(t, err)
	var decoded map[string]any
	assert.NilError(t, json.Unmarshal(raw, &decoded))
	modStr, ok := decoded["modified"].(string)
	assert.Assert(t, ok, "expected modified field in JSON")
	parsed, err := time.Parse(time.RFC3339Nano, modStr)
	assert.NilError(t, err)
	assert.Assert(t, parsed.Equal(diskMtime))

	diskDir, err := DiskDir("testdisk")
	assert.NilError(t, err)
	assert.NilError(t, os.MkdirAll(diskDir, 0o700))
	dataDisk := filepath.Join(diskDir, filenames.DataDisk)
	assert.NilError(t, os.WriteFile(dataDisk, make([]byte, 1024), 0o600))
	assert.NilError(t, os.Chtimes(dataDisk, diskMtime, diskMtime))
	assert.NilError(t, os.Chtimes(diskDir, dirMtime, dirMtime))

	disk, err := InspectDisk("testdisk", nil)
	assert.NilError(t, err)
	assert.Assert(t, disk.Modified != nil)
	assert.Assert(t, disk.Modified.Equal(diskMtime), "expected %v, got %v", diskMtime, *disk.Modified)
}
