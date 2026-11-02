// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package hostagent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gotest.tools/v3/assert"
	is "gotest.tools/v3/assert/cmp"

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

func TestPickTCPDNSLocalPortSkipsSSHPort(t *testing.T) {
	const sshLocalPort = 60022
	ports := []int{sshLocalPort, sshLocalPort, 5353}
	freeTCP := func() (int, error) {
		port := ports[0]
		ports = ports[1:]
		return port, nil
	}
	port, err := pickTCPDNSLocalPort(sshLocalPort, freeTCP)
	assert.NilError(t, err)
	assert.Equal(t, port, 5353)
}

func TestPickTCPDNSLocalPortGivesUp(t *testing.T) {
	const sshLocalPort = 60022
	freeTCP := func() (int, error) { return sshLocalPort, nil }
	_, err := pickTCPDNSLocalPort(sshLocalPort, freeTCP)
	assert.ErrorContains(t, err, "other than the SSH port 60022")
}
