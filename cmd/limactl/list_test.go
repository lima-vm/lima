// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
)

func TestListJSONLongLine(t *testing.T) {
	limaHome := t.TempDir()
	t.Setenv("LIMA_HOME", limaHome)
	// The provisioning script makes the JSON line of "build" longer than 64 KiB.
	script := "#!/bin/sh\n" + strings.Repeat("echo setting up service\n", 4000)
	for name, limaYAML := range map[string]string{
		"build": "images:\n- location: /dev/null\nprovision:\n- mode: system\n  script: " + strconv.Quote(script) + "\n",
		"web":   "images:\n- location: /dev/null\n",
	} {
		instDir := filepath.Join(limaHome, name)
		assert.NilError(t, os.Mkdir(instDir, 0o700))
		assert.NilError(t, os.WriteFile(filepath.Join(instDir, filenames.LimaYAML), []byte(limaYAML), 0o600))
	}

	var stdout bytes.Buffer
	cmd := newListCommand()
	cmd.SetOut(&stdout)
	cmd.SetArgs([]string{"--json", "build", "web"})
	assert.NilError(t, cmd.ExecuteContext(t.Context()))

	var names []string
	for line := range strings.Lines(stdout.String()) {
		var inst limatype.Instance
		assert.NilError(t, json.Unmarshal([]byte(line), &inst))
		names = append(names, inst.Name)
		if inst.Name == "build" {
			assert.Assert(t, len(line) > 64*1024)
			assert.Equal(t, *inst.Config.Provision[0].Script, script)
		}
	}
	assert.DeepEqual(t, names, []string{"build", "web"})
}
