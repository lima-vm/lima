// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package hostagent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gotest.tools/v3/assert"
	is "gotest.tools/v3/assert/cmp"

	"github.com/lima-vm/lima/v2/pkg/driver"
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

type fakeRunDriver struct {
	driver.Driver
	startErr    error
	sshSetupErr error
	stopCalls   int
}

func (d *fakeRunDriver) Start(context.Context) (chan error, error) {
	if d.startErr != nil {
		return nil, d.startErr
	}
	return make(chan error, 1), nil
}

func (d *fakeRunDriver) AdditionalSetupForSSH(context.Context) error {
	return d.sshSetupErr
}

func (d *fakeRunDriver) Stop(context.Context) error {
	d.stopCalls++
	return nil
}

func TestRunStopsDriverOnStartupError(t *testing.T) {
	disabled := false
	t.Run("stops started driver when AdditionalSetupForSSH fails", func(t *testing.T) {
		wantErr := errors.New("ssh setup failed")
		drv := &fakeRunDriver{sshSetupErr: wantErr}
		a := &HostAgent{
			instDir: t.TempDir(),
			instConfig: &limatype.LimaYAML{
				HostResolver: limatype.HostResolver{
					Enabled: &disabled,
				},
			},
			driver:   drv,
			eventEnc: json.NewEncoder(io.Discard),
		}

		err := a.Run(t.Context())
		assert.Assert(t, errors.Is(err, wantErr))
		assert.Equal(t, drv.stopCalls, 1)
	})

	t.Run("does not stop driver when Start itself fails", func(t *testing.T) {
		wantErr := errors.New("start failed")
		drv := &fakeRunDriver{startErr: wantErr}
		a := &HostAgent{
			instDir: t.TempDir(),
			instConfig: &limatype.LimaYAML{
				HostResolver: limatype.HostResolver{
					Enabled: &disabled,
				},
			},
			driver:   drv,
			eventEnc: json.NewEncoder(io.Discard),
		}

		err := a.Run(t.Context())
		assert.Assert(t, errors.Is(err, wantErr))
		assert.Equal(t, drv.stopCalls, 0)
	})
}
