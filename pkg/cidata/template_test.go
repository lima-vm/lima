// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package cidata

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/cidata/cloudinittypes"
	"github.com/lima-vm/lima/v2/pkg/iso9660util"
	"github.com/lima-vm/lima/v2/pkg/limatype"
)

var defaultRemoveDefaults = false

func TestConfig(t *testing.T) {
	args := &TemplateArgs{
		Name:    "default",
		User:    "foo",
		UID:     501,
		Comment: "Foo",
		Home:    "/home/foo.guest",
		Shell:   "/bin/bash",
		SSHPubKeys: []string{
			"ssh-rsa dummy foo@example.com",
		},
		MountType: "reverse-sshfs",
	}
	config, err := ExecuteTemplateCloudConfig(args)
	assert.NilError(t, err)
	t.Log(string(config))
	assert.Assert(t, !strings.Contains(string(config), "ca_certs:"))
	assert.Assert(t, !strings.Contains(string(config), "mounts:"))
}

func TestConfigSSHKeepHostKeys(t *testing.T) {
	const path = "/etc/cloud/cloud.cfg.d/99_lima_ssh_keep_host_keys.cfg"
	for _, tc := range []struct {
		os       string
		expected bool
	}{
		{os: "Linux", expected: true},
		{os: "FreeBSD", expected: false},
		{os: "Darwin", expected: false},
	} {
		t.Run(tc.os, func(t *testing.T) {
			args := &TemplateArgs{
				Name:        "default",
				OS:          tc.os,
				BootScripts: true,
				User:        "foo",
				UID:         501,
				Home:        "/home/foo.guest",
				Shell:       "/bin/bash",
				SSHPubKeys:  []string{"ssh-rsa dummy foo@example.com"},
				MountType:   "reverse-sshfs",
			}
			config, err := ExecuteTemplateCloudConfig(args)
			assert.NilError(t, err)
			var userData cloudinittypes.UserData
			assert.NilError(t, yaml.Unmarshal(config, &userData))
			idx := slices.IndexFunc(userData.WriteFiles, func(f cloudinittypes.WriteFile) bool { return f.Path == path })
			assert.Equal(t, idx >= 0, tc.expected)
			if tc.expected {
				assert.Equal(t, userData.WriteFiles[idx].Content, "ssh_deletekeys: false\n")
			}
		})
	}
}

func TestConfigLockPasswd(t *testing.T) {
	for _, tc := range []struct {
		os               string
		passwordlessSudo bool
		wantLockPasswd   string
		wantPasswd       string
	}{
		{os: "Linux", passwordlessSudo: true, wantLockPasswd: "true", wantPasswd: ""},
		{os: "Linux", passwordlessSudo: false, wantLockPasswd: "false", wantPasswd: ""},
		{os: "FreeBSD", passwordlessSudo: true, wantLockPasswd: "false", wantPasswd: "*"},
		{os: "FreeBSD", passwordlessSudo: false, wantLockPasswd: "false", wantPasswd: ""},
		{os: "Darwin", passwordlessSudo: true, wantLockPasswd: "", wantPasswd: ""},
	} {
		t.Run(fmt.Sprintf("%s/passwordlessSudo=%v", tc.os, tc.passwordlessSudo), func(t *testing.T) {
			args := &TemplateArgs{
				Name:             "default",
				OS:               tc.os,
				PasswordlessSudo: tc.passwordlessSudo,
				User:             "foo",
				UID:              501,
				Home:             "/home/foo.guest",
				Shell:            "/bin/sh",
				SSHPubKeys:       []string{"ssh-rsa dummy foo@example.com"},
				MountType:        "reverse-sshfs",
			}
			config, err := ExecuteTemplateCloudConfig(args)
			assert.NilError(t, err)
			var userData cloudinittypes.UserData
			assert.NilError(t, yaml.Unmarshal(config, &userData))
			assert.Equal(t, len(userData.Users), 1)
			assert.Equal(t, userData.Users[0].LockPasswd, tc.wantLockPasswd)
			assert.Equal(t, userData.Users[0].Passwd, tc.wantPasswd)
		})
	}
}

func TestConfigCACerts(t *testing.T) {
	args := &TemplateArgs{
		Name:    "default",
		User:    "foo",
		UID:     501,
		Comment: "Foo",
		Home:    "/home/foo.guest",
		Shell:   "/bin/bash",
		SSHPubKeys: []string{
			"ssh-rsa dummy foo@example.com",
		},
		MountType: "reverse-sshfs",
		CACerts: CACerts{
			RemoveDefaults: &defaultRemoveDefaults,
		},
	}
	config, err := ExecuteTemplateCloudConfig(args)
	assert.NilError(t, err)
	t.Log(string(config))
	assert.Assert(t, strings.Contains(string(config), "ca_certs:"))
}

var defaultMounts = []Mount{
	{MountPoint: "/home/foo.guest", Tag: "mount0", Type: "virtiofs", Options: "ro"},
	{MountPoint: "/tmp/lima", Tag: "mount1", Type: "virtiofs"},
}

func TestConfigMounts(t *testing.T) {
	args := &TemplateArgs{
		Name:    "default",
		User:    "foo",
		UID:     501,
		Comment: "Foo",
		Home:    "/home/foo.guest",
		Shell:   "/bin/bash",
		SSHPubKeys: []string{
			"ssh-rsa dummy foo@example.com",
		},
		MountType: "virtiofs", // override
		Mounts:    defaultMounts,
	}
	config, err := ExecuteTemplateCloudConfig(args)
	assert.NilError(t, err)
	t.Log(string(config))
	assert.Assert(t, strings.Contains(string(config), "mounts:"))
}

func TestConfigMountsNone(t *testing.T) {
	args := &TemplateArgs{
		Name:    "default",
		User:    "foo",
		UID:     501,
		Comment: "Foo",
		Home:    "/home/foo.guest",
		Shell:   "/bin/bash",
		SSHPubKeys: []string{
			"ssh-rsa dummy foo@example.com",
		},
		MountType: "virtiofs", // override
		Mounts:    []Mount{},
	}
	config, err := ExecuteTemplateCloudConfig(args)
	assert.NilError(t, err)
	t.Log(string(config))
	assert.Assert(t, !strings.Contains(string(config), "mounts:"))
}

func TestTemplate(t *testing.T) {
	args := &TemplateArgs{
		Name:  "default",
		User:  "foo",
		UID:   501,
		Home:  "/home/foo.guest",
		Shell: "/bin/bash",
		SSHPubKeys: []string{
			"ssh-rsa dummy foo@example.com",
		},
		Mounts: []Mount{
			{MountPoint: "/Users/dummy"},
			{MountPoint: "/Users/dummy/lima"},
		},
		MountType: "reverse-sshfs",
		CACerts: CACerts{
			RemoveDefaults: &defaultRemoveDefaults,
			Trusted:        []Cert{},
		},
	}
	layout, err := ExecuteTemplateCIDataISO(args)
	assert.NilError(t, err)
	for _, f := range layout {
		t.Logf("=== %#q ===", f.Path)
		b, err := io.ReadAll(f.Reader)
		assert.NilError(t, err)
		t.Log(string(b))
		if f.Path == "user-data" {
			// mounted later
			assert.Assert(t, !strings.Contains(string(b), "mounts:"))
			// ca_certs:
			assert.Assert(t, !strings.Contains(string(b), "trusted:"))
		}
	}
}

func TestTemplateDisks(t *testing.T) {
	args := &TemplateArgs{
		Name:  "default",
		User:  "foo",
		UID:   501,
		Home:  "/home/foo.guest",
		Shell: "/bin/bash",
		SSHPubKeys: []string{
			"ssh-rsa dummy foo@example.com",
		},
		MountType: "reverse-sshfs",
		CACerts: CACerts{
			RemoveDefaults: &defaultRemoveDefaults,
		},
		Disks: []Disk{
			{Name: "data", Device: "vdb", Format: true, FSType: "ext4", Mount: true, MountPoint: "/data"},
			{Name: "extra", Device: "vdc", Format: false, Mount: false},
		},
	}
	layout, err := ExecuteTemplateCIDataISO(args)
	assert.NilError(t, err)
	var found bool
	for _, f := range layout {
		if f.Path != "lima.env" {
			continue
		}
		found = true
		b, err := io.ReadAll(f.Reader)
		assert.NilError(t, err)
		env := string(b)
		assert.Assert(t, strings.Contains(env, "LIMA_CIDATA_DISK_0_MOUNT=true"), env)
		assert.Assert(t, strings.Contains(env, "LIMA_CIDATA_DISK_0_MOUNTPOINT=/data"), env)
		assert.Assert(t, strings.Contains(env, "LIMA_CIDATA_DISK_1_MOUNT=false"), env)
		// A nil MountPoint renders as empty; the guest script falls back to /mnt/lima-<name>.
		assert.Assert(t, strings.Contains(env, "LIMA_CIDATA_DISK_1_MOUNTPOINT=\n"), env)
	}
	assert.Assert(t, found, "lima.env not found in layout")
}

func TestTemplate9p(t *testing.T) {
	args := &TemplateArgs{
		Name:  "default",
		User:  "foo",
		UID:   501,
		Home:  "/home/foo.guest",
		Shell: "/bin/bash",
		SSHPubKeys: []string{
			"ssh-rsa dummy foo@example.com",
		},
		Mounts: []Mount{
			{Tag: "mount0", MountPoint: "/Users/dummy", Type: "9p", Options: "ro,trans=virtio"},
			{Tag: "mount1", MountPoint: "/Users/dummy/lima", Type: "9p", Options: "rw,trans=virtio"},
		},
		MountType: "9p",
		CACerts: CACerts{
			RemoveDefaults: &defaultRemoveDefaults,
		},
	}
	layout, err := ExecuteTemplateCIDataISO(args)
	assert.NilError(t, err)
	for _, f := range layout {
		t.Logf("=== %#q ===", f.Path)
		b, err := io.ReadAll(f.Reader)
		assert.NilError(t, err)
		t.Log(string(b))
		if f.Path == "user-data" {
			// mounted at boot
			assert.Assert(t, strings.Contains(string(b), "mounts:"))
		}
	}
}

func TestTemplateGuestOSVersion(t *testing.T) {
	args := &TemplateArgs{
		Name:                "default",
		User:                "foo",
		UID:                 501,
		Home:                "/home/foo.guest",
		Shell:               "/bin/bash",
		SSHPubKeys:          []string{"ssh-rsa dummy foo@example.com"},
		MountType:           "reverse-sshfs",
		OS:                  "Darwin",
		GuestOSVersion:      "27.0.0",
		GuestOSBuildVersion: "26A428",
	}
	limaEnv := renderLimaEnv(t, args)
	assert.Assert(t, strings.Contains(limaEnv, "LIMA_CIDATA_GUEST_OS_VERSION=27.0.0\n"))
	assert.Assert(t, strings.Contains(limaEnv, "LIMA_CIDATA_GUEST_OS_BUILD_VERSION=26A428\n"))

	// Emitted empty when unknown, like the other optional LIMA_CIDATA_* vars.
	args.GuestOSVersion = ""
	args.GuestOSBuildVersion = ""
	limaEnv = renderLimaEnv(t, args)
	assert.Assert(t, strings.Contains(limaEnv, "LIMA_CIDATA_GUEST_OS_VERSION=\n"))
	assert.Assert(t, strings.Contains(limaEnv, "LIMA_CIDATA_GUEST_OS_BUILD_VERSION=\n"))
}

func renderLimaEnv(t *testing.T, args *TemplateArgs) string {
	t.Helper()
	layout, err := ExecuteTemplateCIDataISO(args)
	assert.NilError(t, err)
	idx := slices.IndexFunc(layout, func(f iso9660util.Entry) bool { return f.Path == "lima.env" })
	assert.Assert(t, idx >= 0, "lima.env not found in cidata layout")
	b, err := io.ReadAll(layout[idx].Reader)
	assert.NilError(t, err)
	return string(b)
}

// TestTemplateNICRename is a regression test for
// https://github.com/lima-vm/lima/issues/4792 (Ubuntu 26.04 first-boot NIC
// rename race, LP: #2136392): user-data must contain the rename/wait bootcmd,
// and network-config must keep set-name and emit "optional: true" only when
// the internal_netplanOptional param is set (it must never reach non-netplan distros,
// where it renders as RequiredForOnline=no and breaks wait-online).
func TestTemplateNICRename(t *testing.T) {
	args := &TemplateArgs{
		Name:         "default",
		User:         "foo",
		UID:          501,
		Home:         "/home/foo.guest",
		Shell:        "/bin/bash",
		SSHPubKeys:   []string{"ssh-rsa dummy foo@example.com"},
		MountType:    "reverse-sshfs",
		OS:           "Linux",
		SlirpNICName: "eth0",
		Networks: []Network{
			{MACAddress: "52:55:55:12:34:56", Interface: "eth0", Metric: 200},
			{MACAddress: "52:55:55:ab:cd:ef", Interface: "lima0", Metric: 300},
		},
	}
	for _, optional := range []bool{false, true} {
		if optional {
			args.Param = map[string]string{"internal_netplanOptional": "true"}
		}
		layout, err := ExecuteTemplateCIDataISO(args)
		assert.NilError(t, err)
		files := make(map[string]string)
		for _, f := range layout {
			b, err := io.ReadAll(f.Reader)
			assert.NilError(t, err)
			files[f.Path] = string(b)
		}
		assert.Assert(t, strings.Contains(files["user-data"], "52:55:55:12:34:56=eth0"))
		assert.Assert(t, strings.Contains(files["user-data"], "52:55:55:ab:cd:ef=lima0"))
		assert.Assert(t, strings.Contains(files["network-config"], "set-name: eth0"))
		assert.Equal(t, strings.Contains(files["network-config"], "optional: true"), optional)
	}
}

func TestTemplateSSHOverVsock(t *testing.T) {
	for _, tc := range []struct {
		vmType    string
		overVsock bool
		want      bool
	}{
		{vmType: "krunkit", overVsock: true, want: true},
		{vmType: "krunkit", overVsock: false, want: false},
		{vmType: "vz", overVsock: true, want: false},
	} {
		t.Run(fmt.Sprintf("%s/overVsock=%v", tc.vmType, tc.overVsock), func(t *testing.T) {
			args := &TemplateArgs{
				Name:         "default",
				User:         "foo",
				UID:          501,
				Home:         "/home/foo.guest",
				Shell:        "/bin/bash",
				SSHPubKeys:   []string{"ssh-rsa dummy foo@example.com"},
				MountType:    "virtiofs",
				OS:           "Linux",
				VMType:       tc.vmType,
				SSHOverVsock: tc.overVsock,
			}
			config, err := ExecuteTemplateCloudConfig(args)
			assert.NilError(t, err)
			var userData cloudinittypes.UserData
			assert.NilError(t, yaml.Unmarshal(config, &userData))
			hasCmd := slices.ContainsFunc(userData.BootCmd, func(cmd string) bool {
				return strings.Contains(cmd, "systemctl start --no-block sshd-vsock.socket")
			})
			assert.Equal(t, hasCmd, tc.want)
		})
	}
}

func TestExecuteTemplateWindowsISO(t *testing.T) {
	testCases := []struct {
		name                        string
		args                        *TemplateArgs
		expectedAutounattendStrings []string
		expectedFirstLogonStrings   []string
	}{
		{
			name: "windows server 2025",
			args: &TemplateArgs{
				Name:                   "windows",
				UID:                    501,
				Home:                   "/home/foo.guest",
				Shell:                  "powershell.exe",
				SSHPubKeys:             []string{"ssh-rsa dummy foo@example.com"},
				Arch:                   limatype.X8664,
				User:                   "windows-user",
				WindowsInitialPassword: "dummy-password",
				TPM:                    true,
				IsWindowsServer:        true,
			},
			expectedAutounattendStrings: []string{
				`<Path>E:\viostor\2k25\amd64</Path>`,
				`<Username>windows-user</Username>`,
				`<Value>dummy-password</Value>`,
				`<Type>EFI</Type>`,
				`<Value>1</Value>`,
			},
			expectedFirstLogonStrings: []string{
				`$logfile = "C:\Users\windows-user\lima-setup.log"`,
			},
		},
		{
			name: "windows 11 x86_64",
			args: &TemplateArgs{
				Name:                   "windows",
				UID:                    501,
				Home:                   "/home/foo.guest",
				Shell:                  "powershell.exe",
				SSHPubKeys:             []string{"ssh-rsa dummy foo@example.com"},
				Arch:                   limatype.X8664,
				User:                   "windows-user",
				WindowsInitialPassword: "dummy-password",
				TPM:                    true,
			},
			expectedAutounattendStrings: []string{
				`<Path>E:\viostor\w11\amd64</Path>`,
				`<Username>windows-user</Username>`,
				`<Value>dummy-password</Value>`,
				`<Type>EFI</Type>`,
				`<Value>6</Value>`,
			},
			expectedFirstLogonStrings: []string{
				`$logfile = "C:\Users\windows-user\lima-setup.log"`,
			},
		},
		{
			name: "legacyBIOS",
			args: &TemplateArgs{
				Name:                   "windows",
				UID:                    501,
				Home:                   "/home/foo.guest",
				Shell:                  "powershell.exe",
				SSHPubKeys:             []string{"ssh-rsa dummy foo@example.com"},
				Arch:                   limatype.X8664,
				User:                   "windows-user",
				WindowsInitialPassword: "dummy-password",
				LegacyBIOS:             true,
				TPM:                    true,
				IsWindowsServer:        true,
			},
			expectedAutounattendStrings: []string{
				`<Path>E:\viostor\2k25\amd64</Path>`,
				`<Username>windows-user</Username>`,
				`<Value>dummy-password</Value>`,
				`<Label>BIOS</Label>`,
				`<Value>1</Value>`,
			},
			expectedFirstLogonStrings: []string{
				`$logfile = "C:\Users\windows-user\lima-setup.log"`,
			},
		},
		{
			name: "disable TPM on Windows 11",
			args: &TemplateArgs{
				Name:                   "windows",
				UID:                    501,
				Home:                   "/home/foo.guest",
				Shell:                  "powershell.exe",
				SSHPubKeys:             []string{"ssh-rsa dummy foo@example.com"},
				Arch:                   limatype.X8664,
				User:                   "windows-user",
				WindowsInitialPassword: "dummy-password",
				TPM:                    false,
			},
			expectedAutounattendStrings: []string{
				`<Path>E:\viostor\w11\amd64</Path>`,
				`<Username>windows-user</Username>`,
				`<Value>dummy-password</Value>`,
				`<Type>EFI</Type>`,
				`BypassTPMCheck`,
				`<Value>6</Value>`,
			},
			expectedFirstLogonStrings: []string{
				`$logfile = "C:\Users\windows-user\lima-setup.log"`,
			},
		},
		{
			name: "Windows 11 arm64",
			args: &TemplateArgs{
				Name:                   "windows",
				UID:                    501,
				Home:                   "/home/foo.guest",
				Shell:                  "powershell.exe",
				SSHPubKeys:             []string{"ssh-rsa dummy foo@example.com"},
				Arch:                   limatype.AARCH64,
				User:                   "windows-user",
				WindowsInitialPassword: "dummy-password",
				TPM:                    false,
			},
			expectedAutounattendStrings: []string{
				`<Path>E:\viostor\w11\arm64</Path>`,
				`<Username>windows-user</Username>`,
				`<Value>dummy-password</Value>`,
				`<Type>EFI</Type>`,
				`BypassTPMCheck`,
				`<Value>3</Value>`,
			},
			expectedFirstLogonStrings: []string{
				`$logfile = "C:\Users\windows-user\lima-setup.log"`,
			},
		},
	}

	for _, tt := range testCases {
		t.Run(tt.name, func(t *testing.T) {
			layout, err := ExecuteTemplateWindowsISO(tt.args)
			assert.NilError(t, err)
			for _, f := range layout {
				b, err := io.ReadAll(f.Reader)
				s := string(b)
				assert.NilError(t, err)
				switch f.Path {
				case "autounattend.xml":
					for _, expected := range tt.expectedAutounattendStrings {
						assert.Assert(t, strings.Contains(s, expected), fmt.Sprintf("expected: %s", expected))
					}
				case "first_logon.ps1":
					for _, expected := range tt.expectedFirstLogonStrings {
						assert.Assert(t, strings.Contains(s, expected), fmt.Sprintf("expected: %s", expected))
					}
				}
			}
		})
	}
}
