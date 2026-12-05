// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"net"
	"path/filepath"
	"runtime"
	"testing"
)

func TestListenGuestAgentProxy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix socket test")
	}

	t.Run("missing socket", func(t *testing.T) {
		socketPath := filepath.Join(t.TempDir(), "ga.sock")
		listener, err := listenGuestAgentProxy(t.Context(), socketPath)
		if err != nil {
			t.Fatalf("listen with no existing socket: %v", err)
		}
		_ = listener.Close()
	})

	t.Run("stale socket", func(t *testing.T) {
		socketPath := filepath.Join(t.TempDir(), "ga.sock")
		staleListener, err := net.Listen("unix", socketPath)
		if err != nil {
			t.Fatalf("create stale socket: %v", err)
		}
		if err := staleListener.Close(); err != nil {
			t.Fatalf("close stale listener: %v", err)
		}

		listener, err := listenGuestAgentProxy(t.Context(), socketPath)
		if err != nil {
			t.Fatalf("listen after removing stale socket: %v", err)
		}
		_ = listener.Close()
	})
}
