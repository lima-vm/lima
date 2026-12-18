// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

//go:build darwin && arm64 && !no_vz

package vz

import (
	"errors"
	"fmt"
	"os"
	"runtime"

	"github.com/coreos/go-semver/semver"
	"github.com/sirupsen/logrus"

	"github.com/lima-vm/lima/v2/pkg/osutil"
)

type vzStateMachine interface {
	CanPause() bool
	Pause() error
	SaveMachineStateToPath(string) error
	Resume() error
	CanStop() bool
	Stop() error
	RestoreMachineStateFromURL(string) error
}

func canSuspend() bool {
	ver, err := osutil.ProductVersion()
	if err != nil {
		return false
	}
	return !ver.LessThan(*semver.New("14.0.0"))
}

func suspendVM(machine *virtualMachineWrapper, statePath string) error {
	if machine == nil || machine.VirtualMachine == nil {
		return errors.New("vz machine is not running")
	}
	return suspendMachine(machine, statePath)
}

func suspendMachine(machine vzStateMachine, statePath string) error {
	if !canSuspend() {
		return fmt.Errorf("suspend is not supported on vz driver for %s on this macOS version (requires macOS 14+)", runtime.GOARCH)
	}
	if machine == nil {
		return errors.New("vz machine is not running")
	}
	if !machine.CanPause() {
		return errors.New("vz machine cannot be paused in its current state")
	}
	tmpPath := statePath + ".tmp"
	if err := os.Remove(tmpPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("failed to remove stale temporary machine state %#q: %w", tmpPath, err)
	}
	defer func() {
		_ = os.Remove(tmpPath)
	}()

	logrus.Info("Pausing VZ machine")
	if err := machine.Pause(); err != nil {
		return fmt.Errorf("failed to pause vz machine: %w", err)
	}

	logrus.Infof("Saving VZ machine state to %#q", tmpPath)
	if err := machine.SaveMachineStateToPath(tmpPath); err != nil {
		return rollbackPause(machine, tmpPath, statePath, false, fmt.Errorf("failed to save vz machine state: %w", err))
	}

	if !machine.CanStop() {
		return rollbackPause(machine, tmpPath, statePath, true, errors.New("vz machine cannot be stopped after saving state"))
	}

	logrus.Info("Stopping VZ machine after saving state")
	if err := machine.Stop(); err != nil {
		return rollbackPause(machine, tmpPath, statePath, true, fmt.Errorf("failed to stop vz machine after saving state: %w", err))
	}

	if err := os.Rename(tmpPath, statePath); err != nil {
		return fmt.Errorf("failed to publish vz machine state %#q: %w", statePath, err)
	}
	return nil
}

func rollbackPause(machine vzStateMachine, tmpPath, statePath string, saveComplete bool, cause error) error {
	resumeErr := machine.Resume()
	if resumeErr == nil {
		return cause
	}
	if saveComplete {
		// Preserve the saved state if the VM could neither stop nor resume.
		if renameErr := os.Rename(tmpPath, statePath); renameErr != nil {
			logrus.WithError(renameErr).Warnf("Failed to preserve machine state file %#q", statePath)
		}
	}
	return errors.Join(cause, fmt.Errorf("failed to resume vz machine: %w", resumeErr))
}

func resumeVM(machine vzStateMachine, statePath string) error {
	if !canSuspend() {
		return fmt.Errorf("resume is not supported on vz driver for %s on this macOS version (requires macOS 14+)", runtime.GOARCH)
	}
	if machine == nil {
		return errors.New("vz machine is not initialized")
	}
	tmpPath := statePath + ".tmp"
	if err := os.Rename(statePath, tmpPath); err != nil {
		return fmt.Errorf("failed to stage vz machine state %#q for restore: %w", statePath, err)
	}

	logrus.Infof("Resuming VZ machine state from %#q", statePath)
	if err := machine.RestoreMachineStateFromURL(tmpPath); err != nil {
		if renameErr := os.Rename(tmpPath, statePath); renameErr != nil {
			logrus.WithError(renameErr).Warnf("Failed to restore machine state file %#q", statePath)
		}
		return fmt.Errorf("failed to restore vz machine state from %#q: %w", statePath, err)
	}
	if err := machine.Resume(); err != nil {
		if renameErr := os.Rename(tmpPath, statePath); renameErr != nil {
			logrus.WithError(renameErr).Warnf("Failed to restore machine state file %#q", statePath)
		}
		return fmt.Errorf("failed to resume restored vz machine: %w", err)
	}
	if err := os.Remove(tmpPath); err != nil {
		logrus.WithError(err).Warnf("Failed to remove restored machine state file %#q", tmpPath)
	}
	return nil
}
