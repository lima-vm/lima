// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

//go:build darwin && !arm64 && !no_vz

package vz

import (
	"fmt"
	"runtime"

	"github.com/Code-Hex/vz/v4"
)

func canSuspend() bool {
	return false
}

func suspendVM(_ *virtualMachineWrapper, _ string) error {
	return fmt.Errorf("suspend is not supported on vz driver for architecture %s", runtime.GOARCH)
}

func resumeVM(_ *vz.VirtualMachine, _ string) error {
	return fmt.Errorf("resume is not supported on vz driver for architecture %s", runtime.GOARCH)
}
