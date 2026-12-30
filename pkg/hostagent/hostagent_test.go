// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package hostagent

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"gotest.tools/v3/assert"
	is "gotest.tools/v3/assert/cmp"

	"github.com/lima-vm/lima/v2/pkg/hostagent/events"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
)

func TestUpdateSSHAddressRewritesSSHConfig(t *testing.T) {
	a := &HostAgent{
		instDir:        t.TempDir(),
		instName:       "test",
		instSSHAddress: "127.0.0.1",
		sshLocalPort:   22,
		sshOpts:        []string{"User=test"},
	}
	// New writes ssh.config before a driver with DynamicSSHAddress knows the address.
	assert.NilError(t, writeSSHConfigFile("ssh", a.instName, a.instDir, a.instSSHAddress, a.sshLocalPort, a.sshOpts))

	assert.NilError(t, a.updateSSHAddress("192.168.10.81"))

	b, err := os.ReadFile(filepath.Join(a.instDir, filenames.SSHConfig))
	assert.NilError(t, err)
	assert.Check(t, is.Contains(string(b), "Hostname 192.168.10.81\n"))
	assert.Check(t, !strings.Contains(string(b), "127.0.0.1"), string(b))
}

func TestWriteSSHConfigFileAtomic(t *testing.T) {
	instDir := t.TempDir()
	sshConfigPath := filepath.Join(instDir, filenames.SSHConfig)

	assert.NilError(t, writeSSHConfigFile("ssh", "test", instDir, "127.0.0.1", 22, []string{"User=test"}))
	oldInfo, err := os.Stat(sshConfigPath)
	assert.NilError(t, err)
	if runtime.GOOS != "windows" {
		assert.Equal(t, oldInfo.Mode().Perm(), os.FileMode(0o600))
	}

	assert.NilError(t, writeSSHConfigFile("ssh", "test", instDir, "192.168.10.81", 2222, []string{"User=test"}))
	newInfo, err := os.Stat(sshConfigPath)
	assert.NilError(t, err)
	if runtime.GOOS != "windows" {
		assert.Equal(t, newInfo.Mode().Perm(), os.FileMode(0o600))
		assert.Assert(t, !os.SameFile(oldInfo, newInfo), "expected ssh.config to be replaced atomically via rename")
	}

	b, err := os.ReadFile(sshConfigPath)
	assert.NilError(t, err)
	assert.Check(t, is.Contains(string(b), "Hostname 192.168.10.81\n"))
	assert.Check(t, is.Contains(string(b), "Port 2222\n"))

	entries, err := os.ReadDir(instDir)
	assert.NilError(t, err)
	assert.Equal(t, len(entries), 1)
	assert.Equal(t, entries[0].Name(), filenames.SSHConfig)
}

func TestEmitEventDoesNotRepeatOneShotFields(t *testing.T) {
	var buf bytes.Buffer
	a := &HostAgent{eventEnc: json.NewEncoder(&buf)}
	a.emitCloudInitProgressEvent(t.Context(), &events.CloudInitProgress{LogLine: "line"})
	a.emitVsockEvent(t.Context(), &events.VsockEvent{Type: events.VsockEventStarted})
	a.emitPortForwardEvent(t.Context(), &events.PortForwardEvent{Type: events.PortForwardEventForwarding, Protocol: "tcp"})
	a.emitRequirementProgress(t.Context(), &events.RequirementProgress{Step: 1, Total: 1})
	a.emitCloudInitProgressEvent(t.Context(), &events.CloudInitProgress{Completed: true})

	dec := json.NewDecoder(&buf)
	for _, field := range []string{"cloudInitProgress", "vsock", "portForward", "requirementProgress", "cloudInitProgress"} {
		var ev struct {
			Status map[string]json.RawMessage `json:"status"`
		}
		assert.NilError(t, dec.Decode(&ev))
		assert.Check(t, is.DeepEqual(slices.Sorted(maps.Keys(ev.Status)), []string{field}), "fields of the %s event", field)
	}
}
