// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"testing"

	"gotest.tools/v3/assert"
)

func TestGuestAgentMsgSizeCaps(t *testing.T) {
	// Parity with the external-driver client (pkg/driver/external/client).
	assert.Equal(t, maxMsgSize, 16<<20)
	// Port-list RPCs (GetInfo/GetEvents) get a larger but finite cap so a
	// guest listening on every port does not break.
	assert.Equal(t, maxPortListMsgSize, 64<<20)
	assert.Check(t, maxPortListMsgSize > maxMsgSize)
}
