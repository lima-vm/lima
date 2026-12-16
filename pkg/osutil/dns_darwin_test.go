// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package osutil

import (
	"testing"

	"gotest.tools/v3/assert"
)

func TestProxySettingsFromSCUtil(t *testing.T) {
	out := `<dictionary> {
  ExceptionsList : <array> {
    0 : *.local
    1 : 169.254/16
  }
  FTPPassive : 1
  HTTPEnable : 1
  HTTPPort : 8080
  HTTPProxy : proxy.example.com
  HTTPSEnable : 1
  HTTPSPort : 8443
  HTTPSProxy : secure.example.com
  HTTPSUser : alice
  FTPEnable : 1
  FTPPort : 0
  FTPProxy : ftp.example.com
  __SCOPED__ : <dictionary> {
    en0 : <dictionary> {
      HTTPEnable : 1
      HTTPPort : 3128
      HTTPProxy : scoped.example.com
    }
  }
}
`
	assert.DeepEqual(t, proxySettingsFromSCUtil(out), map[string]string{
		"ftp_proxy":  "http://ftp.example.com",
		"http_proxy": "http://proxy.example.com:8080",
	})
	disabled := "<dictionary> {\n  HTTPEnable : 0\n  HTTPPort : 8080\n  HTTPProxy : proxy.example.com\n}\n"
	assert.DeepEqual(t, proxySettingsFromSCUtil(disabled), map[string]string{})
	assert.DeepEqual(t, proxySettingsFromSCUtil("<dictionary> {\n  FTPPassive : 1\n}\n"), map[string]string{})
	assert.DeepEqual(t, proxySettingsFromSCUtil("  No such key\n"), map[string]string{})
}
