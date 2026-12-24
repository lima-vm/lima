// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package hostagent

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gotest.tools/v3/assert"
	is "gotest.tools/v3/assert/cmp"

	"github.com/lima-vm/lima/v2/pkg/limatype"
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

func TestRequirementsWhenGuestReadyNotified(t *testing.T) {
	descriptions := func(reqs []requirement) []string {
		var ds []string
		for _, r := range reqs {
			ds = append(ds, r.description)
		}
		return ds
	}
	newAgent := func(portForwards ...limatype.PortForward) *HostAgent {
		return &HostAgent{
			guestReadyNotified: true,
			instConfig: &limatype.LimaYAML{
				Plain:        new(true),
				OS:           new(limatype.LINUX),
				PortForwards: portForwards,
			},
		}
	}

	a := newAgent()
	assert.Assert(t, is.Len(a.essentialRequirements(), 0))
	assert.Assert(t, is.Len(a.finalRequirements(), 0))

	// Static port forwards are set up through the SSH ControlMaster.
	a = newAgent(limatype.PortForward{Static: true, GuestPort: 80, HostPort: 8080})
	assert.DeepEqual(t, descriptions(a.essentialRequirements()), []string{"Persistent SSH ControlMaster"})
}
