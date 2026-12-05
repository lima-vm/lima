// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"net"
	"path/filepath"
	"runtime"
	"testing"

	"gotest.tools/v3/assert"
)

func newGuestAgentSocketPath(t *testing.T) string {
	t.Helper()
	// macOS' default TMPDIR is too long for a Unix socket path.
	t.Setenv("TMPDIR", "/tmp")
	return filepath.Join(t.TempDir(), "ga.sock")
}

func TestListenGuestAgentProxy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix socket test")
	}

	t.Run("missing socket", func(t *testing.T) {
		socketPath := newGuestAgentSocketPath(t)
		listener, err := listenGuestAgentProxy(t.Context(), socketPath)
		assert.NilError(t, err)
		assert.NilError(t, listener.Close())
	})

	t.Run("stale socket", func(t *testing.T) {
		socketPath := newGuestAgentSocketPath(t)
		var lc net.ListenConfig
		staleListener, err := lc.Listen(t.Context(), "unix", socketPath)
		assert.NilError(t, err)
		assert.NilError(t, staleListener.Close())

		listener, err := listenGuestAgentProxy(t.Context(), socketPath)
		assert.NilError(t, err)
		assert.NilError(t, listener.Close())
	})
}
