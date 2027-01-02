//go:build darwin && !no_vz

// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package vz

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Code-Hex/vz/v4"
	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
)

func TestWaitForStopped(t *testing.T) {
	t.Run("returns nil after the VM has stopped", func(t *testing.T) {
		l := &LimaVzDriver{machine: &virtualMachineWrapper{}}
		go func() {
			l.machine.mu.Lock()
			l.machine.stopped = true
			l.machine.mu.Unlock()
		}()
		assert.NilError(t, l.waitForStopped(10*time.Second))
	})

	t.Run("returns an error when the VM is still running", func(t *testing.T) {
		l := &LimaVzDriver{machine: &virtualMachineWrapper{}}
		assert.ErrorContains(t, l.waitForStopped(600*time.Millisecond), "timeout")
	})
}

func TestStartSignalsFailReleasesSSHWait(t *testing.T) {
	signals := newStartSignals()
	l := &LimaVzDriver{waitSSHLocalPortAccessible: signals.sshPortAccessible}
	driverErr := errors.New("driver failed")
	go signals.fail(driverErr)

	setupDone := make(chan error, 1)
	go func() { setupDone <- l.AdditionalSetupForSSH(t.Context()) }()
	select {
	case err := <-setupDone:
		assert.NilError(t, err)
	case <-time.After(10 * time.Second):
		assert.Assert(t, false, "AdditionalSetupForSSH still waits after the driver failed")
	}
	assert.Equal(t, <-signals.errCh, driverErr)
}

func TestRemovePIDFile(t *testing.T) {
	dir := t.TempDir()
	l := &LimaVzDriver{
		Instance: &limatype.Instance{
			Dir:    dir,
			Config: &limatype.LimaYAML{VMType: new(limatype.VZ)},
		},
	}
	pidFile := filepath.Join(dir, filenames.PIDFile(limatype.VZ))
	assert.NilError(t, os.WriteFile(pidFile, []byte("42\n"), 0o644))

	l.removePIDFile()
	_, err := os.Stat(pidFile)
	assert.Assert(t, errors.Is(err, os.ErrNotExist))

	// Removing a PID file that does not exist is not an error.
	l.removePIDFile()
}

func TestGVisorNetstackOptsHostLoopback(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		inst := &limatype.Instance{Dir: t.TempDir(), Config: &limatype.LimaYAML{NetworkOpts: limatype.NetworkOpts{HostLoopback: new(enabled)}}}
		assert.Equal(t, gvisorNetstackOpts(inst, "", "").DisableHostLoopback, !enabled)
	}
}

func TestValidateRejectsHostLoopbackFalseWithUserV2(t *testing.T) {
	t.Setenv("LIMA_HOME", t.TempDir())
	cfg := &limatype.LimaYAML{
		Firmware:    limatype.Firmware{LegacyBIOS: new(false)},
		NetworkOpts: limatype.NetworkOpts{HostLoopback: new(false)},
		Networks:    []limatype.Network{{Lima: "user-v2"}},
	}
	l := &LimaVzDriver{Instance: &limatype.Instance{Config: cfg}}
	assert.ErrorContains(t, l.Validate(t.Context()), "not supported with a `user-v2` network")
}

func TestCanRunGUI(t *testing.T) {
	for display, want := range map[string]bool{"vz": true, "default": true, "headless": false, "none": false} {
		l := &LimaVzDriver{Instance: &limatype.Instance{Config: &limatype.LimaYAML{Video: limatype.Video{Display: new(display)}}}}
		assert.Equal(t, l.canRunGUI(), want, display)
	}
}

func TestHasGraphicsDevice(t *testing.T) {
	for display, want := range map[string]bool{"vz": true, "default": true, "headless": true, "none": false} {
		got, err := hasGraphicsDevice(display)
		assert.NilError(t, err, display)
		assert.Equal(t, got, want, display)
	}
	_, err := hasGraphicsDevice("vnc")
	assert.ErrorContains(t, err, "unexpected video display")
}

func TestFillConfigVideoSize(t *testing.T) {
	t.Setenv("LIMA_HOME", t.TempDir())
	for _, tc := range []struct {
		video                 string
		wantWidth, wantHeight int
	}{
		{`{}`, 1920, 1200},
		{`{"width": 2560}`, 2560, 1200},
		{`{"width": 2560, "height": 1440}`, 2560, 1440},
	} {
		cfg, err := limayaml.Load(t.Context(), []byte(`{"vmType": "vz", "video": `+tc.video+`}`), filepath.Join(t.TempDir(), "lima.yaml"))
		assert.NilError(t, err)
		assert.NilError(t, fillConfig(cfg))
		assert.Equal(t, *cfg.Video.Width, tc.wantWidth)
		assert.Equal(t, *cfg.Video.Height, tc.wantHeight)
	}
}

func TestMacOSInstallError(t *testing.T) {
	installFailed := &vz.NSError{Domain: vzErrorDomain, Code: int(vz.ErrorInstallationFailed)}
	limitExceeded := &vz.NSError{Domain: vzErrorDomain, Code: int(vz.ErrorVirtualMachineLimitExceeded)}
	otherErr := errors.New("installation failed")
	for _, tc := range []struct {
		err      error
		display  string
		wantHint bool
	}{
		{installFailed, "none", true},
		{installFailed, "headless", false},
		{installFailed, "default", false},
		{installFailed, "vz", false},
		{limitExceeded, "none", false},
		{otherErr, "none", false},
	} {
		err := macOSInstallError(tc.err, tc.display)
		assert.Assert(t, errors.Is(err, tc.err), "%v, %s", tc.err, tc.display)
		assert.Equal(t, strings.Contains(err.Error(), "hint:"), tc.wantHint, "%v, %s", tc.err, tc.display)
	}
}

func TestInspectStatusSuspended(t *testing.T) {
	dir := t.TempDir()
	vmType := limatype.VZ
	inst := &limatype.Instance{
		Dir:    dir,
		Config: &limatype.LimaYAML{VMType: &vmType},
	}
	l := &LimaVzDriver{Instance: inst}

	// No state file -> empty status (falls back to PID inspection).
	assert.Equal(t, l.InspectStatus(t.Context(), inst), "")

	// State file present and no PIDs -> StatusSuspended.
	statePath := filepath.Join(dir, filenames.VzMachineState)
	assert.NilError(t, os.WriteFile(statePath, []byte("state"), 0o600))
	assert.Equal(t, l.InspectStatus(t.Context(), inst), string(limatype.StatusSuspended))

	// StatusBroken -> does not overwrite with StatusSuspended.
	inst.Status = limatype.StatusBroken
	assert.Equal(t, l.InspectStatus(t.Context(), inst), "")

	// HostAgentPID present -> does not report StatusSuspended.
	inst.Status = limatype.StatusUnknown
	inst.HostAgentPID = 12345
	assert.Equal(t, l.InspectStatus(t.Context(), inst), "")
}
