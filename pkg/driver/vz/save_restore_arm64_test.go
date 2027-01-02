// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

//go:build darwin && arm64 && !no_vz

package vz

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"gotest.tools/v3/assert"
)

type fakeVZStateMachine struct {
	canPause   bool
	canStop    bool
	pauseErr   error
	saveErr    error
	resumeErr  error
	stopErr    error
	restoreErr error

	calls []string
}

func (f *fakeVZStateMachine) CanPause() bool { return f.canPause }
func (f *fakeVZStateMachine) CanStop() bool  { return f.canStop }

func (f *fakeVZStateMachine) Pause() error {
	f.calls = append(f.calls, "Pause")
	return f.pauseErr
}

func (f *fakeVZStateMachine) SaveMachineStateToPath(path string) error {
	f.calls = append(f.calls, "Save")
	if f.saveErr != nil {
		return f.saveErr
	}
	return os.WriteFile(path, []byte("saved"), 0o600)
}

func (f *fakeVZStateMachine) Resume() error {
	f.calls = append(f.calls, "Resume")
	return f.resumeErr
}

func (f *fakeVZStateMachine) Stop() error {
	f.calls = append(f.calls, "Stop")
	return f.stopErr
}

func (f *fakeVZStateMachine) RestoreMachineStateFromURL(_ string) error {
	f.calls = append(f.calls, "Restore")
	return f.restoreErr
}

func TestSuspendVMNilMachine(t *testing.T) {
	err := suspendVM(nil, filepath.Join(t.TempDir(), "state"))
	assert.ErrorContains(t, err, "not running")
}

func TestSuspendMachine(t *testing.T) {
	if !canSuspend() {
		t.Skip("host macOS version is below 14.0")
	}

	t.Run("success", func(t *testing.T) {
		statePath := filepath.Join(t.TempDir(), "vz-machine-state")
		// Pre-create stale file to verify it is removed before saving.
		assert.NilError(t, os.WriteFile(statePath, []byte("stale"), 0o600))

		m := &fakeVZStateMachine{canPause: true, canStop: true}
		assert.NilError(t, suspendMachine(m, statePath))
		assert.DeepEqual(t, m.calls, []string{"Pause", "Save", "Stop"})
		data, err := os.ReadFile(statePath)
		assert.NilError(t, err)
		assert.Equal(t, string(data), "saved")
	})

	t.Run("cannot pause", func(t *testing.T) {
		m := &fakeVZStateMachine{canPause: false}
		err := suspendMachine(m, filepath.Join(t.TempDir(), "vz-machine-state"))
		assert.ErrorContains(t, err, "cannot be paused")
		assert.Equal(t, len(m.calls), 0)
	})

	t.Run("save failure rolls back with resume", func(t *testing.T) {
		statePath := filepath.Join(t.TempDir(), "vz-machine-state")
		m := &fakeVZStateMachine{canPause: true, canStop: true, saveErr: errors.New("disk full")}
		err := suspendMachine(m, statePath)
		assert.ErrorContains(t, err, "disk full")
		assert.DeepEqual(t, m.calls, []string{"Pause", "Save", "Resume"})
		_, statErr := os.Stat(statePath)
		assert.Assert(t, errors.Is(statErr, os.ErrNotExist))
		_, tmpErr := os.Stat(statePath + ".tmp")
		assert.Assert(t, errors.Is(tmpErr, os.ErrNotExist))
	})

	t.Run("cannot stop rolls back and removes state", func(t *testing.T) {
		statePath := filepath.Join(t.TempDir(), "vz-machine-state")
		m := &fakeVZStateMachine{canPause: true, canStop: false}
		err := suspendMachine(m, statePath)
		assert.ErrorContains(t, err, "cannot be stopped")
		assert.DeepEqual(t, m.calls, []string{"Pause", "Save", "Resume"})
		_, statErr := os.Stat(statePath)
		assert.Assert(t, errors.Is(statErr, os.ErrNotExist))
		_, tmpErr := os.Stat(statePath + ".tmp")
		assert.Assert(t, errors.Is(tmpErr, os.ErrNotExist))
	})

	t.Run("stop failure rolls back with resume", func(t *testing.T) {
		statePath := filepath.Join(t.TempDir(), "vz-machine-state")
		m := &fakeVZStateMachine{canPause: true, canStop: true, stopErr: errors.New("stop failed")}
		err := suspendMachine(m, statePath)
		assert.ErrorContains(t, err, "stop failed")
		assert.DeepEqual(t, m.calls, []string{"Pause", "Save", "Stop", "Resume"})
		_, statErr := os.Stat(statePath)
		assert.Assert(t, errors.Is(statErr, os.ErrNotExist))
		_, tmpErr := os.Stat(statePath + ".tmp")
		assert.Assert(t, errors.Is(tmpErr, os.ErrNotExist))
	})

	t.Run("stop failure and resume failure preserves state", func(t *testing.T) {
		statePath := filepath.Join(t.TempDir(), "vz-machine-state")
		m := &fakeVZStateMachine{
			canPause:  true,
			canStop:   true,
			stopErr:   errors.New("stop failed"),
			resumeErr: errors.New("resume failed"),
		}
		err := suspendMachine(m, statePath)
		assert.ErrorContains(t, err, "stop failed")
		assert.ErrorContains(t, err, "resume failed")
		assert.DeepEqual(t, m.calls, []string{"Pause", "Save", "Stop", "Resume"})
		_, statErr := os.Stat(statePath)
		assert.NilError(t, statErr)
	})
}

func TestResumeVM(t *testing.T) {
	if !canSuspend() {
		t.Skip("host macOS version is below 14.0")
	}

	t.Run("nil machine preserves state file", func(t *testing.T) {
		statePath := filepath.Join(t.TempDir(), "vz-machine-state")
		assert.NilError(t, os.WriteFile(statePath, []byte("saved"), 0o600))

		err := resumeVM(nil, statePath)
		assert.ErrorContains(t, err, "not initialized")
		_, statErr := os.Stat(statePath)
		assert.NilError(t, statErr)
	})

	t.Run("success removes state file", func(t *testing.T) {
		statePath := filepath.Join(t.TempDir(), "vz-machine-state")
		assert.NilError(t, os.WriteFile(statePath, []byte("saved"), 0o600))

		m := &fakeVZStateMachine{}
		assert.NilError(t, resumeVM(m, statePath))
		assert.DeepEqual(t, m.calls, []string{"Restore", "Resume"})
		_, err := os.Stat(statePath)
		assert.Assert(t, errors.Is(err, os.ErrNotExist))
		_, tmpErr := os.Stat(statePath + ".tmp")
		assert.Assert(t, errors.Is(tmpErr, os.ErrNotExist))
	})

	t.Run("restore failure preserves state file", func(t *testing.T) {
		statePath := filepath.Join(t.TempDir(), "vz-machine-state")
		assert.NilError(t, os.WriteFile(statePath, []byte("saved"), 0o600))

		m := &fakeVZStateMachine{restoreErr: errors.New("invalid argument")}
		err := resumeVM(m, statePath)
		assert.ErrorContains(t, err, "invalid argument")
		assert.DeepEqual(t, m.calls, []string{"Restore"})
		_, statErr := os.Stat(statePath)
		assert.NilError(t, statErr)
	})

	t.Run("resume failure preserves state file", func(t *testing.T) {
		statePath := filepath.Join(t.TempDir(), "vz-machine-state")
		assert.NilError(t, os.WriteFile(statePath, []byte("saved"), 0o600))

		m := &fakeVZStateMachine{resumeErr: errors.New("resume failed")}
		err := resumeVM(m, statePath)
		assert.ErrorContains(t, err, "resume failed")
		assert.DeepEqual(t, m.calls, []string{"Restore", "Resume"})
		_, statErr := os.Stat(statePath)
		assert.NilError(t, statErr)
	})
}
