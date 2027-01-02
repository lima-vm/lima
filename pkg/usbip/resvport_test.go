// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package usbip

import (
	"syscall"
	"testing"

	"gotest.tools/v3/assert"
)

// The host serves only ports below 1024, and other services use those below 512.
func TestBindReserved(t *testing.T) {
	tried := map[uint32]bool{}
	assert.NilError(t, bindReserved(func(port uint32) error {
		assert.Assert(t, port >= 512 && port <= 1023, "port %d", port)
		tried[port] = true
		if len(tried) == 512 {
			return nil
		}
		return syscall.EADDRINUSE
	}))
	assert.Equal(t, len(tried), 512)
}
