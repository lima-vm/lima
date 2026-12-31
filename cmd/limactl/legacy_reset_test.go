//go:build no_vz

// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/spf13/cobra"
)

func TestReviewFactoryResetMissingDriver(t *testing.T) {
	home, err := os.MkdirTemp("", "reset-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	t.Setenv("LIMA_HOME", home)
	dir := filepath.Join(home, "vm")
	if err = os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{filenames.LimaYAML: "vmType: vz\nmountType: virtiofs\nimages: [{location: /}]\nplain: true\n", filenames.LimaVersion: "2.3.0\n", filenames.CloudConfig: "# old global config sentinel\n"}
	for name, content := range files {
		if err = os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	if err = factoryResetAction(cmd, []string{"vm"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, filenames.CloudConfig))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) == files[filenames.CloudConfig] {
		t.Fatal("factory-reset returned success but retained stale cloud-config.yaml")
	}
	t.Log("cloud-config.yaml regenerated without the VZ driver")
}
