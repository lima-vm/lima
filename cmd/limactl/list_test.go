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
	"time"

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

func TestListDatesAndAllFields(t *testing.T) {
	limaHome := t.TempDir()
	t.Setenv("LIMA_HOME", limaHome)

	instDir := filepath.Join(limaHome, "inst1")
	assert.NilError(t, os.Mkdir(instDir, 0o700))
	yamlPath := filepath.Join(instDir, filenames.LimaYAML)
	assert.NilError(t, os.WriteFile(yamlPath, []byte("images:\n- location: /dev/null\n"), 0o600))
	diskPath := filepath.Join(instDir, filenames.Disk)
	assert.NilError(t, os.WriteFile(diskPath, []byte("disk"), 0o600))
	modTime := time.Now().Add(-3 * 24 * time.Hour).UTC().Truncate(time.Second)
	assert.NilError(t, os.Chtimes(yamlPath, modTime, modTime))
	assert.NilError(t, os.Chtimes(diskPath, modTime, modTime))

	var tableBuf bytes.Buffer
	cmd := newListCommand()
	cmd.SetOut(&tableBuf)
	cmd.SetArgs([]string{})
	assert.NilError(t, cmd.ExecuteContext(t.Context()))
	header, _, _ := strings.Cut(tableBuf.String(), "\n")
	assert.DeepEqual(t, strings.Fields(header), []string{"NAME", "STATUS", "VMTYPE", "ARCH", "CPUS", "MEMORY", "DISK", "CREATED", "MODIFIED"})
	assert.Assert(t, strings.Contains(tableBuf.String(), "3 days ago"), tableBuf.String())

	var allBuf bytes.Buffer
	allCmd := newListCommand()
	allCmd.SetOut(&allBuf)
	allCmd.SetArgs([]string{"--all-fields"})
	assert.NilError(t, allCmd.ExecuteContext(t.Context()))
	allHeader, _, _ := strings.Cut(allBuf.String(), "\n")
	assert.DeepEqual(t, strings.Fields(allHeader), []string{"NAME", "STATUS", "SSH", "VMTYPE", "ARCH", "CPUS", "MEMORY", "DISK", "CREATED", "MODIFIED", "DIR"})

	var fieldsBuf bytes.Buffer
	fieldsCmd := newListCommand()
	fieldsCmd.SetOut(&fieldsBuf)
	fieldsCmd.SetArgs([]string{"--list-fields"})
	assert.NilError(t, fieldsCmd.ExecuteContext(t.Context()))
	assert.Assert(t, strings.Contains(fieldsBuf.String(), "Created\n"), fieldsBuf.String())
	assert.Assert(t, strings.Contains(fieldsBuf.String(), "Modified\n"), fieldsBuf.String())

	var jsonBuf bytes.Buffer
	jsonCmd := newListCommand()
	jsonCmd.SetOut(&jsonBuf)
	jsonCmd.SetArgs([]string{"--json"})
	assert.NilError(t, jsonCmd.ExecuteContext(t.Context()))
	var decoded map[string]any
	assert.NilError(t, json.Unmarshal(jsonBuf.Bytes(), &decoded))
	modStr, ok := decoded["modified"].(string)
	assert.Assert(t, ok, "expected modified field in JSON")
	parsed, err := time.Parse(time.RFC3339Nano, modStr)
	assert.NilError(t, err)
	assert.Assert(t, parsed.Equal(modTime))
}
