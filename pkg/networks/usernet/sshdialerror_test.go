// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package usernet

import (
	"bytes"
	"log"
	"testing"

	"gotest.tools/v3/assert"
)

func TestSSHDialErrorFilter(t *testing.T) {
	var buf bytes.Buffer
	logger := log.New(&sshDialErrorFilter{Writer: &buf}, "", log.LstdFlags)

	logger.Printf("tcpproxy: for incoming conn 127.0.0.1:57211, error dialing %q: connection was refused", "192.168.5.15:22")
	assert.Equal(t, buf.String(), "")

	for _, msg := range []string{
		`tcpproxy: for incoming conn 127.0.0.1:57211, error dialing "127.0.0.1:8080": connection was refused`,
		`tcpproxy: for incoming conn 127.0.0.1:22, error dialing "127.0.0.1:2222": connection was refused`,
		`http: TLS handshake error`,
	} {
		buf.Reset()
		logger.Print(msg)
		assert.Assert(t, bytes.Contains(buf.Bytes(), []byte(msg)))
	}
}
