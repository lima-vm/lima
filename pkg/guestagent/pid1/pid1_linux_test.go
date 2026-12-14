// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package pid1

import (
	"testing"

	"golang.org/x/sys/unix"
	"gotest.tools/v3/assert"
)

func TestIsHost(t *testing.T) {
	assert.Assert(t, isHost(&unix.SockaddrVM{CID: unix.VMADDR_CID_HOST, Port: 1234}))
	assert.Assert(t, !isHost(&unix.SockaddrVM{CID: unix.VMADDR_CID_LOCAL, Port: 1234}))
	assert.Assert(t, !isHost(&unix.SockaddrVM{CID: 3, Port: 1234}))
	assert.Assert(t, !isHost(&unix.SockaddrInet4{Port: 1234}))
	assert.Assert(t, !isHost(nil))
}
