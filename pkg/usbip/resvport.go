// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package usbip

import (
	"errors"
	"math/rand/v2"
	"syscall"
)

// Like rresvport, ports below 512 stay free for services such as sshd on vsock port 22.
const firstReservedPort, reservedPorts = 512, 512

// bindReserved binds one of the ports that Linux lets only root bind.
// The host serves no other source port, so unprivileged guest processes cannot import.
// A closed vsock socket can hold its port for 8 s more, and vhci holds one per device.
// The start is random, because the host may still hold a connection from before a guest reboot.
func bindReserved(bind func(port uint32) error) error {
	start := rand.Uint32N(reservedPorts)
	for i := range uint32(reservedPorts) {
		if err := bind(firstReservedPort + (start+i)%reservedPorts); !errors.Is(err, syscall.EADDRINUSE) {
			return err
		}
	}
	return syscall.EADDRINUSE
}
