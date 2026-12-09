// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package limayaml

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sirupsen/logrus"
	logrustest "github.com/sirupsen/logrus/hooks/test"
	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
)

func TestHostResolverHostsTemplates(t *testing.T) {
	limaHome := t.TempDir()
	t.Setenv("LIMA_HOME", limaHome)
	const config = `
param:
  Domain: internal
hostResolver:
  hosts:
    server: "lima-{{ .Name }}.internal"
    parameter: "{{.Name}}.{{.Param.Domain}}"
    user: "{{.User}}-{{.UID}}.internal"
    static: host.lima.internal
    ipv4: 192.0.2.1
    ipv6: "2001:db8::1"
`
	for _, name := range []string{"server1", "server2"} {
		t.Run(name, func(t *testing.T) {
			y, err := Load(t.Context(), []byte(config), filepath.Join(limaHome, name, filenames.LimaYAML))
			assert.NilError(t, err)
			assert.DeepEqual(t, y.HostResolver.Hosts, map[string]string{
				"server":    "lima-" + name + ".internal",
				"parameter": name + ".internal",
				"user":      currentUser.Username + "-" + currentUser.Uid + ".internal",
				"static":    "host.lima.internal",
				"ipv4":      "192.0.2.1",
				"ipv6":      "2001:db8::1",
			})
		})
	}
}

func TestHostResolverHostsTemplateErrors(t *testing.T) {
	limaHome := t.TempDir()
	t.Setenv("LIMA_HOME", limaHome)
	for _, tc := range []struct {
		name  string
		value string
		want  string
		warn  bool
	}{
		{"parse error", "lima-{{ .Name }.internal", "lima-{{ .Name }.internal", true},
		{"execution error", "lima-{{ .Name.Missing }}.internal", "lima-{{ .Name.Missing }}.internal", true},
		{"unknown variable", "lima-{{ .Missing }}.internal", "lima-<no value>.internal", false},
		{"unknown parameter", "lima-{{ .Param.Missing }}.internal", "lima-<no value>.internal", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hook := logrustest.NewGlobal()
			defer hook.Reset()
			config := fmt.Sprintf("hostResolver:\n  hosts:\n    server: %q\n", tc.value)
			y, err := Load(t.Context(), []byte(config), filepath.Join(limaHome, "server1", filenames.LimaYAML))
			assert.NilError(t, err)
			assert.Equal(t, y.HostResolver.Hosts["server"], tc.want)
			var warned bool
			for _, entry := range hook.AllEntries() {
				if strings.Contains(entry.Message, "hostResolver.hosts") {
					assert.Equal(t, entry.Level, logrus.WarnLevel)
					assert.Assert(t, entry.Data[logrus.ErrorKey] != nil)
					warned = true
				}
			}
			assert.Equal(t, warned, tc.warn)
		})
	}
}

func TestHostResolverHostsMerge(t *testing.T) {
	limaHome := t.TempDir()
	t.Setenv("LIMA_HOME", limaHome)
	configDir := filepath.Join(limaHome, filenames.ConfigDir)
	assert.NilError(t, os.Mkdir(configDir, 0o755))
	const defaults = `
param:
  Domain: default
hostResolver:
  hosts:
    default: "default-{{.Name}}.{{.Param.Domain}}"
    instanceWins: "default-{{.Name}}.internal"
    overrideWins: "default-{{.Name}}.internal"
    staticWins: "default-{{.Name}}.internal"
`
	const instance = `
param:
  Domain: instance
hostResolver:
  hosts:
    instance: "instance-{{.Name}}.{{.Param.Domain}}"
    instanceWins: "instance-{{.Name}}.internal"
    overrideWins: "instance-{{.Name}}.internal"
    staticWins: "instance-{{.Name}}.internal"
`
	const overrides = `
param:
  Domain: override
hostResolver:
  hosts:
    override: "override-{{.Name}}.{{.Param.Domain}}"
    overrideWins: "override-{{.Name}}.internal"
    staticWins: 192.0.2.1
`
	assert.NilError(t, os.WriteFile(filepath.Join(configDir, filenames.Default), []byte(defaults), 0o644))
	assert.NilError(t, os.WriteFile(filepath.Join(configDir, filenames.Override), []byte(overrides), 0o644))
	y, err := Load(t.Context(), []byte(instance), filepath.Join(limaHome, "server1", filenames.LimaYAML))
	assert.NilError(t, err)
	assert.DeepEqual(t, y.HostResolver.Hosts, map[string]string{
		"default":      "default-server1.override",
		"instance":     "instance-server1.override",
		"override":     "override-server1.override",
		"instanceWins": "instance-server1.internal",
		"overrideWins": "override-server1.internal",
		"staticWins":   "192.0.2.1",
	})
}

func TestHostResolverHostsEmpty(t *testing.T) {
	limaHome := t.TempDir()
	t.Setenv("LIMA_HOME", limaHome)
	for _, config := range []string{"", "hostResolver: {}", "hostResolver: {hosts: {}}", "hostResolver: {hosts: null}"} {
		t.Run(config, func(t *testing.T) {
			y, err := Load(t.Context(), []byte(config), filepath.Join(limaHome, "server1", filenames.LimaYAML))
			assert.NilError(t, err)
			assert.Equal(t, len(y.HostResolver.Hosts), 0)
		})
	}
}
