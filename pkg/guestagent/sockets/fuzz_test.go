// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package sockets

import (
	"encoding/binary"
	"strings"
	"testing"
)

func FuzzParseProcNet(f *testing.F) {
	f.Add([]byte("  sl  local_address rem_address   st\n   0: 0100007F:8AEF 00000000:0000 0A\n"))
	f.Fuzz(func(_ *testing.T, b []byte) {
		_, _ = parseProcNet(strings.NewReader(string(b)), TCP, binary.LittleEndian)
	})
}
