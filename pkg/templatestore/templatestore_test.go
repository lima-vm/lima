// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package templatestore

import (
	"os"
	"path/filepath"
	"testing"

	"gotest.tools/v3/assert"
)

func TestReadOptionalNotFound(t *testing.T) {
	t.Setenv("LIMA_TEMPLATES_PATH", t.TempDir())
	b, err := ReadOptional("_default/containerd")
	assert.NilError(t, err)
	assert.Equal(t, len(b), 0)

	// Read still reports the missing template as an error.
	_, err = Read("_default/containerd")
	assert.ErrorContains(t, err, "not found")
}

func TestReadOptionalFound(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LIMA_TEMPLATES_PATH", dir)
	subDir := filepath.Join(dir, "_default")
	assert.NilError(t, os.MkdirAll(subDir, 0o755))
	assert.NilError(t, os.WriteFile(filepath.Join(subDir, "containerd.yaml"), []byte("containerd: {}\n"), 0o644))
	b, err := ReadOptional("_default/containerd")
	assert.NilError(t, err)
	assert.Equal(t, string(b), "containerd: {}\n")
}

func TestReadInvalidName(t *testing.T) {
	_, err := Read("../outside")
	assert.ErrorContains(t, err, "must not contain")
	_, err = ReadOptional("../outside")
	assert.ErrorContains(t, err, "must not contain")
}

func TestTemplatesExcludesTEMPLATEFiles(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LIMA_TEMPLATES_PATH", dir)
	assert.NilError(t, os.WriteFile(filepath.Join(dir, "default.yaml"), []byte("{}\n"), 0o644))
	assert.NilError(t, os.WriteFile(filepath.Join(dir, "networks.TEMPLATE.yaml"), []byte("{}\n"), 0o644))
	templates, err := Templates()
	assert.NilError(t, err)
	assert.Equal(t, len(templates), 1)
	assert.Equal(t, templates[0].Name, "default")
}
