// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package cidata

import (
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"testing"

	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/iso9660util"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/networks"
)

func fakeLookupIP(_ string) []net.IP {
	return []net.IP{net.IPv4(127, 0, 0, 0)}
}

func TestSetupEnv(t *testing.T) {
	netLookupIP = fakeLookupIP
	urlMustParse := func(urlStr string) *url.URL {
		u, err := url.Parse(urlStr)
		assert.NilError(t, err)
		return u
	}

	httpProxyCases := []*url.URL{
		urlMustParse("http://127.0.0.1"),
		urlMustParse("http://127.0.0.1:8080"),
		urlMustParse("https://127.0.0.1:8080"),
		urlMustParse("sock4://127.0.0.1:8080"),
		urlMustParse("sock5://127.0.0.1:8080"),
		urlMustParse("http://127.0.0.1:8080/"),
		urlMustParse("http://127.0.0.1:8080/path"),
		urlMustParse("http://localhost:8080"),
		urlMustParse("http://localhost:8080/"),
		urlMustParse("http://localhost:8080/path"),
		urlMustParse("http://docker.for.mac.localhost:8080"),
		urlMustParse("http://docker.for.mac.localhost:8080/"),
		urlMustParse("http://docker.for.mac.localhost:8080/path"),
	}

	for _, httpProxy := range httpProxyCases {
		t.Run(httpProxy.Host, func(t *testing.T) {
			envKey := "http_proxy"
			envValue := httpProxy.String()
			envs, err := setupEnv(map[string]string{envKey: envValue}, false, true, networks.SlirpGateway)
			assert.NilError(t, err)
			assert.Equal(t, envs[envKey], strings.ReplaceAll(envValue, httpProxy.Hostname(), networks.SlirpGateway))
		})
	}
}

func TestSetupInvalidEnv(t *testing.T) {
	envKey := "http_proxy"
	envValue := "://localhost:8080"
	envs, err := setupEnv(map[string]string{envKey: envValue}, false, true, networks.SlirpGateway)
	assert.NilError(t, err)
	assert.Equal(t, envs[envKey], envValue)
}

func TestAppendProvisionEntries(t *testing.T) {
	scriptBoot := "Write-Host boot"
	scriptSystem := "Write-Host system"
	contentData := "hello"
	exprYQ := ".foo=1"
	provisions := []limatype.Provision{
		{Mode: limatype.ProvisionModeBoot, Script: &scriptBoot},
		{Mode: limatype.ProvisionModeSystem, Script: &scriptSystem},
		{Mode: limatype.ProvisionModeData, ProvisionData: limatype.ProvisionData{Content: &contentData}},
		{Mode: limatype.ProvisionModeYQ, Expression: &exprYQ},
	}

	layout, err := appendProvisionEntries(nil, provisions)
	assert.NilError(t, err)
	// Boot file is not added into the ISO file.
	assert.Assert(t, !hasEntryPath(layout, "provision.boot/00000000"))
	assert.Assert(t, hasEntryPath(layout, "provision.data/00000002"))
	assert.Assert(t, hasEntryPath(layout, "provision.yq/00000003"))

	gotData, err := readEntry(layout, "provision.data/00000002")
	assert.NilError(t, err)
	assert.Equal(t, gotData, contentData)
}

func hasEntryPath(layout []iso9660util.Entry, path string) bool {
	for _, e := range layout {
		if e.Path == path {
			return true
		}
	}
	return false
}

func readEntry(layout []iso9660util.Entry, path string) (string, error) {
	for _, e := range layout {
		if e.Path != path {
			continue
		}
		b, err := io.ReadAll(e.Reader)
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	return "", fmt.Errorf("entry not found: %s", path)
}

func TestAppendDriverBootScripts(t *testing.T) {
	layout := []iso9660util.Entry{
		{Path: "boot.Linux/00-check.sh", Reader: strings.NewReader("built-in")},
		{Path: "boot.Linux/05-other.sh", Reader: strings.NewReader("other")},
	}
	layout, err := appendDriverBootScripts(layout, map[string][]byte{
		"boot.Linux/00-check.sh": []byte("driver"),
		"boot.Linux/99-new.sh":   []byte("new"),
	})
	assert.NilError(t, err)
	assert.Equal(t, len(layout), 3)

	content, err := readEntry(layout, "boot.Linux/00-check.sh")
	assert.NilError(t, err)
	assert.Equal(t, content, "driver")

	content, err = readEntry(layout, "boot.Linux/99-new.sh")
	assert.NilError(t, err)
	assert.Equal(t, content, "new")

	layout, err = appendDriverBootScripts([]iso9660util.Entry{
		{Path: "boot.Linux/00-check.sh", Reader: strings.NewReader("built-in")},
	}, map[string][]byte{
		"00-check.sh":            []byte("alias"),
		"boot.Linux/00-check.sh": []byte("full"),
		"check.sh":               []byte("alias"),
		"boot.Linux/check.sh":    []byte("full"),
	})
	assert.NilError(t, err)
	assert.Equal(t, len(layout), 2)
	for _, p := range []string{"boot.Linux/00-check.sh", "boot.Linux/check.sh"} {
		content, err = readEntry(layout, p)
		assert.NilError(t, err)
		assert.Equal(t, content, "full")
	}

	layout, err = appendDriverBootScripts([]iso9660util.Entry{
		{Path: "boot.Linux/00-check.sh", Reader: strings.NewReader("built-in")},
	}, map[string][]byte{"00-check.sh": []byte("alias")})
	assert.NilError(t, err)
	assert.Equal(t, len(layout), 1)
	content, err = readEntry(layout, "boot.Linux/00-check.sh")
	assert.NilError(t, err)
	assert.Equal(t, content, "alias")

	_, err = appendDriverBootScripts(nil, map[string][]byte{"a/b/c.sh": nil})
	assert.ErrorContains(t, err, "invalid boot script filename")
}
