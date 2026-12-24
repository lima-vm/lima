// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package driverutil

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/limatype"
)

// A driver older than Lima drops the config fields that it does not know from its response.
func TestInspectStatusKeepsConfig(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script")
	}
	resp, err := (&limatype.Instance{Name: "foo", Status: limatype.StatusRunning, Config: &limatype.LimaYAML{}}).MarshalJSON()
	assert.NilError(t, err)
	encoded, err := json.Marshal(resp)
	assert.NilError(t, err)
	driver := filepath.Join(t.TempDir(), "lima-driver-fake")
	script := fmt.Sprintf("#!/bin/sh\ncat >/dev/null\necho '%s'\n", encoded)
	assert.NilError(t, os.WriteFile(driver, []byte(script), 0o755))

	inst := &limatype.Instance{
		Name:   "foo",
		Config: &limatype.LimaYAML{NetworkOpts: limatype.NetworkOpts{Enabled: new(false)}},
	}
	status, err := handleInspectStatusAction(t.Context(), inst, driver)
	assert.NilError(t, err)
	assert.Equal(t, status, string(limatype.StatusRunning))
	assert.Assert(t, inst.Config.NetworkOpts.Enabled != nil)
	assert.Equal(t, *inst.Config.NetworkOpts.Enabled, false)
}
