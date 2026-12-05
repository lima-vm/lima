// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"gotest.tools/v3/assert"
)

func newGuestAgentSocketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "lima-ga-")
	assert.NilError(t, err)
	t.Cleanup(func() {
		_ = os.RemoveAll(dir)
	})
	return filepath.Join(dir, "ga.sock")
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
