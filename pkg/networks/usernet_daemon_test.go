// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package networks

import (
	"os"
	"path/filepath"
	"testing"

	"gotest.tools/v3/assert"
)

// rootOwnedExecutable returns a system binary that passes validateExecutablePath,
// or skips the test when the host has none.
func rootOwnedExecutable(t *testing.T) string {
	t.Helper()
	p, err := filepath.EvalSymlinks("/usr/bin/true")
	if err != nil {
		t.Skipf("no /usr/bin/true: %v", err)
	}
	if err := validateExecutablePath(p); err != nil {
		t.Skipf("%q is not usable as a root-owned executable here: %v", p, err)
	}
	return p
}

// setLibexecLima makes libexecLima return dirs for the duration of the test.
func setLibexecLima(t *testing.T, dirs ...string) {
	t.Helper()
	orig := libexecLima
	libexecLima = func() ([]string, error) { return dirs, nil }
	t.Cleanup(func() { libexecLima = orig })
}

func TestUsernetDaemon(t *testing.T) {
	dir := t.TempDir()
	assert.NilError(t, os.WriteFile(filepath.Join(dir, UsernetDaemonPrefix+"vpn"), []byte("#!/bin/sh\n"), 0o755))
	setLibexecLima(t, dir)

	cases := []struct {
		name       string
		network    Network
		wantErr    string
		skipAsRoot bool
	}{
		{name: "built-in", network: Network{Mode: ModeUserV2}},
		{name: "path", network: Network{Mode: ModeUserV2, Daemon: "/usr/local/libexec/vpn"}, wantErr: "not a valid plugin name"},
		{name: "parent", network: Network{Mode: ModeUserV2, Daemon: "../vpn"}, wantErr: "not a valid plugin name"},
		{name: "missing", network: Network{Mode: ModeUserV2, Daemon: "other"}, wantErr: "not found"},
		{name: "wrong mode", network: Network{Mode: ModeShared, Daemon: "vpn"}, wantErr: "only supported for mode"},
		{name: "not root-owned", network: Network{Mode: ModeUserV2, Daemon: "vpn"}, wantErr: "is not owned by", skipAsRoot: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.skipAsRoot && os.Geteuid() == 0 {
				t.Skip("every file is effectively root-owned when running as root")
			}
			cfg := Config{Networks: map[string]Network{"test": tc.network}}
			got, err := cfg.UsernetDaemon("test")
			if tc.wantErr != "" {
				assert.ErrorContains(t, err, tc.wantErr)
				return
			}
			assert.NilError(t, err)
			assert.Equal(t, got, "")
		})
	}
}

func TestUsernetDaemonPath(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	want := filepath.Join(second, UsernetDaemonPrefix+"vpn")
	assert.NilError(t, os.WriteFile(want, []byte("#!/bin/sh\n"), 0o755))
	setLibexecLima(t, first, second)

	got, err := usernetDaemonPath("vpn")
	assert.NilError(t, err)
	assert.Equal(t, got, want)
}

func TestValidateExecutablePath(t *testing.T) {
	exe := rootOwnedExecutable(t)
	assert.NilError(t, validateExecutablePath(exe))
	assert.ErrorContains(t, validateExecutablePath(filepath.Dir(exe)), "not an executable regular file")
}

func TestUsernetDaemonUndefinedNetwork(t *testing.T) {
	_, err := (&Config{}).UsernetDaemon("test")
	assert.ErrorContains(t, err, "is not defined")
}
