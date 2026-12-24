// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os/exec"
	"strings"
	"testing"

	"gotest.tools/v3/assert"
)

func TestGenerateLaunchdPlist(t *testing.T) {
	plist, err := generateLaunchdPlist("/opt/lima&<tools>/bin/lima-guestagent", 2222, true)
	assert.NilError(t, err)
	assert.Assert(t, strings.Contains(string(plist), "<string>--vsock-port</string>\n        <string>2222</string>\n        <string>--debug</string>"))
	assert.Assert(t, strings.Contains(string(plist), "<string>/opt/lima&amp;&lt;tools&gt;/bin/lima-guestagent</string>"))
	cmd := exec.CommandContext(t.Context(), "/usr/bin/plutil", "-lint", "-")
	cmd.Stdin = strings.NewReader(string(plist))
	out, err := cmd.CombinedOutput()
	assert.NilError(t, err, "%s", out)
}
