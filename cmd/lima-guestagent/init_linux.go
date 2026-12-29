// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"

	"github.com/lima-vm/lima/v2/pkg/guestagent/pid1"
)

// maybeRunInit runs the init when the guest agent is started by the kernel as /init in the initrd.
func maybeRunInit() {
	if os.Getpid() == 1 {
		pid1.Run()
	}
}
