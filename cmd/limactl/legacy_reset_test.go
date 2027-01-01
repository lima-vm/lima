//go:build no_vz

// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
)

func TestReviewFactoryResetMissingDriver(t *testing.T) {
	home := t.TempDir()
	t.Setenv("LIMA_HOME", home)
	dir := filepath.Join(home, "vm")
	assert.NilError(t, os.Mkdir(dir, 0o700))
	files := map[string]string{filenames.LimaYAML: "vmType: vz\nmountType: virtiofs\nimages: [{location: /}]\nplain: true\n", filenames.LimaVersion: "2.3.0\n", filenames.CloudConfig: "# old global config sentinel\n"}
	for name, content := range files {
		assert.NilError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	assert.NilError(t, factoryResetAction(cmd, []string{"vm"}))
	data, err := os.ReadFile(filepath.Join(dir, filenames.CloudConfig))
	assert.NilError(t, err)
	assert.Assert(t, string(data) != files[filenames.CloudConfig], "factory-reset returned success but retained stale cloud-config.yaml")
	t.Log("cloud-config.yaml regenerated without the VZ driver")
}
