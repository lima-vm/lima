// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package networks

import (
	"net"
	"os"
	"path/filepath"
	"testing"

	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
)

func TestFillDefault(t *testing.T) {
	cfg, err := fillDefaults(Config{})
	assert.NilError(t, err)

	userNet := cfg.Networks[ModeUserV2]
	assert.Equal(t, userNet.Mode, ModeUserV2)
	assert.Equal(t, userNet.Interface, "")
	assert.DeepEqual(t, userNet.NetMask, net.ParseIP("255.255.255.0"))
	assert.DeepEqual(t, userNet.Gateway, net.ParseIP("192.168.104.1"))
	assert.DeepEqual(t, userNet.DHCPEnd, net.IP{})
}

func TestFillDefaultWithV2(t *testing.T) {
	cfg := Config{Networks: map[string]Network{
		"user-v2": {Mode: ModeUserV2},
	}}
	cfg, err := fillDefaults(cfg)
	assert.NilError(t, err)

	userNet := cfg.Networks[ModeUserV2]
	assert.Equal(t, userNet.Mode, ModeUserV2)
	assert.Equal(t, userNet.Interface, "")
	assert.DeepEqual(t, userNet.NetMask, net.ParseIP("255.255.255.0"))
	assert.DeepEqual(t, userNet.Gateway, net.ParseIP("192.168.104.1"))
	assert.DeepEqual(t, userNet.DHCPEnd, net.IP{})
}

func TestDefaultConfigFromTemplateFile(t *testing.T) {
	// A networks.TEMPLATE.yaml in the templates directory takes precedence
	// over the embedded copy.
	dir := t.TempDir()
	t.Setenv("LIMA_TEMPLATES_PATH", dir)
	content := `
paths:
  socketVMNet: "{{.SocketVMNet}}"
  varRun: {{.VarRun}}
  sudoers: {{.Sudoers}}
group: {{.Group}}
networks:
  user-v2:
    mode: user-v2
    gateway: 192.168.77.1
    netmask: 255.255.255.0
`
	assert.NilError(t, os.WriteFile(filepath.Join(dir, filenames.NetworksTemplate), []byte(content), 0o644))
	cfg, err := DefaultConfig()
	assert.NilError(t, err)
	assert.DeepEqual(t, cfg.Networks[ModeUserV2].Gateway, net.ParseIP("192.168.77.1"))
}

func TestDefaultConfigEmbeddedFallback(t *testing.T) {
	// No template file in the (empty) templates directory: the embedded copy is used.
	t.Setenv("LIMA_TEMPLATES_PATH", t.TempDir())
	cfg, err := DefaultConfig()
	assert.NilError(t, err)
	assert.DeepEqual(t, cfg.Networks[ModeUserV2].Gateway, net.ParseIP("192.168.104.1"))
}

func TestFillDefaultWithV2AndGateway(t *testing.T) {
	cfg := Config{Networks: map[string]Network{
		"user-v2": {Mode: ModeUserV2, Gateway: net.ParseIP("192.168.105.1")},
	}}
	cfg, err := fillDefaults(cfg)
	assert.NilError(t, err)

	userNet := cfg.Networks[ModeUserV2]
	assert.Equal(t, userNet.Mode, ModeUserV2)
	assert.Equal(t, userNet.Interface, "")
	assert.DeepEqual(t, userNet.NetMask, net.IP{})
	assert.DeepEqual(t, userNet.Gateway, net.ParseIP("192.168.105.1"))
	assert.DeepEqual(t, userNet.DHCPEnd, net.IP{})
}
