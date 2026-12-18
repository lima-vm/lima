// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package iso9660util

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/diskfs/go-diskfs/backend/file"
	"github.com/diskfs/go-diskfs/filesystem/iso9660"
	"gotest.tools/v3/assert"
)

func TestWriteJoliet(t *testing.T) {
	isoPath := filepath.Join(t.TempDir(), "cidata.iso")
	layout := []Entry{
		{Path: "meta-data", Reader: strings.NewReader("instance-id: test\n")},
		{Path: "boot/05-lima-mounts.sh", Reader: strings.NewReader("#!/bin/sh\n")},
	}
	assert.NilError(t, Write(isoPath, "cidata", layout, WithJoliet()))

	label, err := Label(isoPath)
	assert.NilError(t, err)
	// Label returns the whole 32-byte field, which go-diskfs pads with NUL bytes.
	assert.Equal(t, strings.TrimRight(label, "\x00"), "cidata")

	f, err := os.Open(isoPath)
	assert.NilError(t, err)
	defer f.Close()
	fi, err := f.Stat()
	assert.NilError(t, err)
	// macOS refuses to attach an image that does not end on a sector boundary.
	assert.Equal(t, fi.Size()%2048, int64(0))

	fs, err := iso9660.Read(file.New(f, true), fi.Size(), 0, 0)
	assert.NilError(t, err)
	// Without Rock Ridge, the long, lowercase names come from the Joliet tree.
	for dir, want := range map[string][]string{
		".":    {"boot", "meta-data"},
		"boot": {"05-lima-mounts.sh"},
	} {
		entries, err := fs.ReadDir(dir)
		assert.NilError(t, err)
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		assert.DeepEqual(t, names, want)
	}
}
