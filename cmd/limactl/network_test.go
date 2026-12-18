// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
	"github.com/sirupsen/logrus"
	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/networks"
)

func setupTestNetworksConfig(t *testing.T, initialYAML string) string {
	t.Helper()
	t.Setenv("LIMA_HOME", t.TempDir())
	cfgPath, err := networks.ConfigFile()
	assert.NilError(t, err)
	assert.NilError(t, os.MkdirAll(filepath.Dir(cfgPath), 0o755))
	assert.NilError(t, os.WriteFile(cfgPath, []byte(initialYAML), 0o644))

	origLoader := loadNetworksConfig
	loadNetworksConfig = func() (networks.Config, error) {
		var cfg networks.Config
		b, err := os.ReadFile(cfgPath)
		if err != nil {
			return cfg, err
		}
		if err := yaml.Unmarshal(b, &cfg); err != nil {
			return cfg, err
		}
		if cfg.Networks == nil {
			cfg.Networks = make(map[string]networks.Network)
		}
		return cfg, nil
	}
	t.Cleanup(func() {
		loadNetworksConfig = origLoader
	})
	return cfgPath
}

func TestNetworkCreateValidation(t *testing.T) {
	const baseYAML = `networks:
  user-v2:
    mode: user-v2
    gateway: 192.168.104.1
    netmask: 255.255.255.0
`

	t.Run("rejects unsupported mode", func(t *testing.T) {
		cfgPath := setupTestNetworksConfig(t, baseYAML)
		cmd := newNetworkCreateCommand()
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
		cmd.SetContext(t.Context())
		cmd.SetArgs([]string{"badmode", "--mode", "invalid", "--gateway", "192.168.99.1/24"})
		err := cmd.Execute()
		assert.ErrorContains(t, err, "invalid network mode `invalid`")

		b, readErr := os.ReadFile(cfgPath)
		assert.NilError(t, readErr)
		assert.Equal(t, string(b), baseYAML)
	})

	t.Run("rejects invalid network names", func(t *testing.T) {
		for _, badName := range []string{"", "bad name", `bad"name`} {
			cfgPath := setupTestNetworksConfig(t, baseYAML)
			cmd := newNetworkCreateCommand()
			cmd.SilenceUsage = true
			cmd.SilenceErrors = true
			cmd.SetContext(t.Context())
			cmd.SetArgs([]string{badName, "--gateway", "192.168.98.1/24"})
			err := cmd.Execute()
			assert.ErrorContains(t, err, "invalid network name")

			b, readErr := os.ReadFile(cfgPath)
			assert.NilError(t, readErr)
			assert.Equal(t, string(b), baseYAML)
		}
	})

	t.Run("rejects invalid bridged interface", func(t *testing.T) {
		cfgPath := setupTestNetworksConfig(t, baseYAML)
		cmd := newNetworkCreateCommand()
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
		cmd.SetContext(t.Context())
		cmd.SetArgs([]string{"bridge1", "--mode", networks.ModeBridged, "--interface", "en0 --bad"})
		err := cmd.Execute()
		assert.ErrorContains(t, err, "invalid interface")

		b, readErr := os.ReadFile(cfgPath)
		assert.NilError(t, readErr)
		assert.Equal(t, string(b), baseYAML)
	})

	t.Run("creates valid user-v2 and bridged networks", func(t *testing.T) {
		setupTestNetworksConfig(t, baseYAML)

		cmd := newNetworkCreateCommand()
		cmd.SetContext(t.Context())
		cmd.SetArgs([]string{"custom1", "--mode", networks.ModeUserV2, "--gateway", "192.168.97.1/24"})
		assert.NilError(t, cmd.Execute())

		cmd2 := newNetworkCreateCommand()
		cmd2.SetContext(t.Context())
		cmd2.SetArgs([]string{"bridge1", "--mode", networks.ModeBridged, "--interface", "en0"})
		assert.NilError(t, cmd2.Execute())

		cfg, err := loadNetworksConfig()
		assert.NilError(t, err)
		assert.Equal(t, cfg.Networks["custom1"].Mode, networks.ModeUserV2)
		assert.Equal(t, cfg.Networks["custom1"].Gateway.String(), "192.168.97.1")
		assert.Equal(t, cfg.Networks["bridge1"].Mode, networks.ModeBridged)
		assert.Equal(t, cfg.Networks["bridge1"].Interface, "en0")
	})
}

func TestNetworkDeleteWarnsOnNonExistent(t *testing.T) {
	const baseYAML = `networks:
  foo:
    mode: user-v2
    gateway: 192.168.104.1
    netmask: 255.255.255.0
`

	t.Run("warns and skips write when all targets are missing", func(t *testing.T) {
		cfgPath := setupTestNetworksConfig(t, baseYAML)
		var logBuf bytes.Buffer
		origOut := logrus.StandardLogger().Out
		logrus.SetOutput(&logBuf)
		t.Cleanup(func() { logrus.SetOutput(origOut) })

		cmd := newNetworkDeleteCommand()
		cmd.SetContext(t.Context())
		cmd.SetArgs([]string{"--force", "does-not-exist"})
		assert.NilError(t, cmd.Execute())
		assert.Assert(t, strings.Contains(logBuf.String(), "Ignoring non-existent network `does-not-exist`"), "got logs: %s", logBuf.String())

		b, err := os.ReadFile(cfgPath)
		assert.NilError(t, err)
		assert.Equal(t, string(b), baseYAML)
	})

	t.Run("warns on missing network while deleting existing network", func(t *testing.T) {
		setupTestNetworksConfig(t, baseYAML)
		var logBuf bytes.Buffer
		origOut := logrus.StandardLogger().Out
		logrus.SetOutput(&logBuf)
		t.Cleanup(func() { logrus.SetOutput(origOut) })

		cmd := newNetworkDeleteCommand()
		cmd.SetContext(t.Context())
		cmd.SetArgs([]string{"--force", "missing", "foo"})
		assert.NilError(t, cmd.Execute())
		assert.Assert(t, strings.Contains(logBuf.String(), "Ignoring non-existent network `missing`"), "got logs: %s", logBuf.String())

		cfg, err := loadNetworksConfig()
		assert.NilError(t, err)
		_, ok := cfg.Networks["foo"]
		assert.Equal(t, ok, false)
	})
}
