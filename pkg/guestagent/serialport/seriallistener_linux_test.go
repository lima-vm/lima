// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package serialport

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"gotest.tools/v3/assert"
)

func TestListenNonexistentReturnsOpError(t *testing.T) {
	dev := filepath.Join(t.TempDir(), "nonexistent")
	ln, err := Listen(dev)
	assert.Assert(t, ln == nil)
	assert.Assert(t, err != nil)

	var opErr *net.OpError
	assert.Assert(t, errors.As(err, &opErr))
	assert.Equal(t, opErr.Op, "dial")
	assert.Equal(t, opErr.Net, "virtio")
	assert.Assert(t, opErr.Source != nil)
	assert.Equal(t, opErr.Source.String(), "virtio-port:"+dev)
}

func TestSerialListenerCloseIdempotentAndClosesPort(t *testing.T) {
	r, w, err := os.Pipe()
	assert.NilError(t, err)
	t.Cleanup(func() {
		_ = r.Close()
		_ = w.Close()
	})

	ln := &SerialListener{
		conn: &SerialConn{
			serialDevice: "/dev/virtio-ports/test",
			port:         &Port{f: r},
		},
	}

	assert.NilError(t, ln.Close())

	// Underlying port file descriptor must be closed.
	buf := make([]byte, 1)
	_, readErr := r.Read(buf)
	assert.Assert(t, errors.Is(readErr, os.ErrClosed))

	// Second Close must be idempotent.
	assert.NilError(t, ln.Close())

	// Accept and Addr must reflect closed state.
	_, acceptErr := ln.Accept()
	assert.Assert(t, errors.Is(acceptErr, syscall.EINVAL))
	assert.Assert(t, ln.Addr() == nil)
}

func TestSerialListenerCloseNilConn(t *testing.T) {
	var ln SerialListener
	assert.Assert(t, errors.Is(ln.Close(), syscall.EINVAL))
}
