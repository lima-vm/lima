// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package limayaml

import (
	"fmt"
	"maps"
	"net"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/sirupsen/logrus"
	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/fsutil"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/dirnames"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/osutil"
	"github.com/lima-vm/lima/v2/pkg/version"
)

func TestExistingLimaVersion(t *testing.T) {
	t.Run("instance does not exist yet", func(t *testing.T) {
		assert.Equal(t, ExistingLimaVersion(t.TempDir()), version.Version)
	})

	t.Run("version has been recorded", func(t *testing.T) {
		instDir := createInstanceDir(t, map[string]string{filenames.LimaVersion: "1.2.3\n"})
		assert.Equal(t, ExistingLimaVersion(instDir), "1.2.3")
	})

	// Instances created before Lima v0.20 have no lima-version file. Reporting the current
	// version for them would move the guest home directory to a path that doesn't exist.
	t.Run("instance predates the version file", func(t *testing.T) {
		instDir := createInstanceDir(t, nil)
		assert.Equal(t, ExistingLimaVersion(instDir), "")

		user := osutil.LimaUser(t.Context(), ExistingLimaVersion(instDir), false, nil)
		assert.Equal(t, user.HomeDir, "/home/{{.User}}.linux")
	})
}

// createInstanceDir returns a directory that IsExistingInstanceDir recognizes as an
// existing instance, populated with files.
func createInstanceDir(t *testing.T, files map[string]string) string {
	t.Helper()
	instDir := t.TempDir()
	// The host agent log is one of the files that identify an existing instance.
	assert.NilError(t, os.WriteFile(filepath.Join(instDir, filenames.HostAgentStdoutLog), nil, 0o644))
	for name, content := range files {
		assert.NilError(t, os.WriteFile(filepath.Join(instDir, name), []byte(content), 0o644))
	}
	return instDir
}

func TestFillDefault(t *testing.T) {
	logrus.SetLevel(logrus.DebugLevel)
	var d, y, o limatype.LimaYAML

	opts := []cmp.Option{
		// Consider nil slices and empty slices to be identical
		cmpopts.EquateEmpty(),
	}

	var arch limatype.Arch
	switch runtime.GOARCH {
	case "amd64":
		arch = limatype.X8664
	case "arm64":
		arch = limatype.AARCH64
	case "arm":
		if runtime.GOOS != "linux" {
			t.Skipf("unsupported GOOS: %s", runtime.GOOS)
		}
		if arm := limatype.Goarm(); arm < 7 {
			t.Skipf("unsupported GOARM: %d", arm)
		}
		arch = limatype.ARMV7L
	case "ppc64le":
		arch = limatype.PPC64LE
	case "riscv64":
		arch = limatype.RISCV64
	case "s390x":
		arch = limatype.S390X
	default:
		t.Skipf("unknown GOARCH: %s", runtime.GOARCH)
	}

	hostHome, err := os.UserHomeDir()
	assert.NilError(t, err)
	limaHome, err := dirnames.LimaDir()
	assert.NilError(t, err)
	user := osutil.LimaUser(t.Context(), "0.0.0", false, nil)
	user.HomeDir = fmt.Sprintf("/home/%s.guest", user.Username)
	uid, err := strconv.ParseUint(user.Uid, 10, 32)
	assert.NilError(t, err)

	instName := "instance"
	instDir := filepath.Join(limaHome, instName)
	filePath := filepath.Join(instDir, filenames.LimaYAML)

	// Builtin default values
	builtin := limatype.LimaYAML{
		OS:                 new(limatype.LINUX),
		Arch:               new(arch),
		CPUs:               new(defaultCPUs()),
		Memory:             new(defaultMemoryAsString()),
		Disk:               new(defaultDiskSizeAsString()),
		GuestInstallPrefix: new(defaultGuestInstallPrefix()),
		UpgradePackages:    new(false),
		Sysctls: map[string]*string{
			"-kernel.unprivileged_userns_clone":   new("1"),
			"fs.inotify.max_user_watches":         new("524288"),
			"fs.inotify.max_user_instances":       new("512"),
			"net.ipv4.ip_unprivileged_port_start": new("23"),
			"net.ipv4.ping_group_range":           new("0 2147483647"),
		},
		Containerd: limatype.Containerd{
			System:   new(false),
			User:     new(true),
			Archives: defaultContainerdArchives(),
		},
		SSH: limatype.SSH{
			LocalPort:         new(0),
			LoadDotSSHPubKeys: new(false),
			ForwardAgent:      new(false),
			ForwardX11:        new(false),
			ForwardX11Trusted: new(false),
		},
		TimeZone: new(hostTimeZone()),
		Firmware: limatype.Firmware{
			LegacyBIOS: new(false),
		},
		Audio: limatype.Audio{
			Device:     new(""),
			Interface:  new(""),
			Microphone: new(false),
		},
		Video: limatype.Video{
			Display: new("none"),
		},
		HostResolver: limatype.HostResolver{
			Enabled: nil,
			IPv6:    new(false),
		},
		PropagateProxyEnv: new(true),
		CACertificates: limatype.CACertificates{
			RemoveDefaults: new(false),
		},
		NestedVirtualization: new(false),
		Plain:                new(false),
		User: limatype.User{
			Name:             new(user.Username),
			Comment:          new(user.Name),
			Home:             new(user.HomeDir),
			Shell:            new("/bin/bash"),
			UID:              new(uint32(uid)),
			PasswordlessSudo: new(true),
		},
		TPM: new(false),
	}

	defaultPortForward := limatype.PortForward{
		GuestIP:           IPv4loopback1,
		GuestIPMustBeZero: new(false),
		GuestPortRange:    [2]int{1, 65535},
		HostIP:            IPv4loopback1,
		HostPortRange:     [2]int{1, 65535},
		Proto:             limatype.ProtoAny,
		Reverse:           false,
	}

	// ------------------------------------------------------------------------------------
	// Builtin defaults are set when y is (mostly) empty

	// All these slices and maps are empty in "builtin". Add minimal entries here to see that
	// their values are retained and defaults for their fields are applied correctly.
	y = limatype.LimaYAML{
		HostResolver: limatype.HostResolver{
			Hosts: map[string]string{
				"MY.Host": "host.lima.internal",
			},
		},
		Mounts: []limatype.Mount{
			//nolint:usetesting // We need the OS temp directory name here; it is not used to create temp files for testing
			{Location: filepath.Clean(os.TempDir())},
			{Location: filepath.Clean("{{.Dir}}/{{.Param.ONE}}"), MountPoint: new("/mnt/{{.Param.ONE}}")},
		},
		MountType: new(limatype.NINEP),
		Provision: []limatype.Provision{
			{Script: new("#!/bin/true # {{.Param.ONE}}")},
		},
		Probes: []limatype.Probe{
			{Script: new("#!/bin/false # {{.Param.ONE}}")},
		},
		Networks: []limatype.Network{
			{Lima: "shared"},
		},
		DNS: []net.IP{
			net.ParseIP("1.0.1.0"),
		},
		PortForwards: []limatype.PortForward{
			{},
			{GuestPort: 80},
			{GuestPort: 8080, HostPort: 8888},
			{
				GuestSocket: "{{.Home}} | {{.UID}} | {{.User}} | {{.Param.ONE}}",
				HostSocket:  "{{.Home}} | {{.Dir}} | {{.Name}} | {{.UID}} | {{.User}} | {{.Param.ONE}}",
			},
		},
		CopyToHost: []limatype.CopyToHost{
			{
				GuestFile: "{{.Home}} | {{.UID}} | {{.User}} | {{.Param.ONE}}",
				HostFile:  "{{.Home}} | {{.Dir}} | {{.Name}} | {{.UID}} | {{.User}} | {{.Param.ONE}}",
			},
		},
		Env: map[string]string{
			"ONE": "Eins",
		},
		Param: map[string]string{
			"ONE": "Eins",
		},
		CACertificates: limatype.CACertificates{
			Files: []string{"ca.crt"},
			Certs: []string{
				"-----BEGIN CERTIFICATE-----\nYOUR-ORGS-TRUSTED-CA-CERT\n-----END CERTIFICATE-----\n",
			},
		},
		TimeZone: new("Antarctica/Troll"),
	}

	expect := builtin
	// VMType should remain nil when not explicitly set (will be resolved by ValidateVMType later)
	expect.VMType = nil
	expect.HostResolver.Hosts = map[string]string{
		"MY.Host": "host.lima.internal",
	}

	expect.Mounts = slices.Clone(y.Mounts)
	expect.Mounts[0].MountPoint = new(expect.Mounts[0].Location)
	if runtime.GOOS == "windows" {
		mountLocation, err := fsutil.WindowsSubsystemPath(t.Context(), expect.Mounts[0].Location)
		if err == nil {
			expect.Mounts[0].MountPoint = new(mountLocation)
		}
	}
	expect.Mounts[0].Writable = new(false)
	expect.Mounts[0].SSHFS.Cache = new(true)
	expect.Mounts[0].SSHFS.FollowSymlinks = new(false)
	expect.Mounts[0].SSHFS.SFTPDriver = new(limatype.SFTPDriver)
	expect.Mounts[0].NineP.SecurityModel = new(Default9pSecurityModel)
	expect.Mounts[0].NineP.ProtocolVersion = new(Default9pProtocolVersion)
	expect.Mounts[0].NineP.Msize = new(Default9pMsize)
	expect.Mounts[0].NineP.Cache = new(Default9pCacheForRO)
	expect.Mounts[0].Virtiofs.QueueSize = nil
	// Only missing Mounts field is Writable, and the default value is also the null value: false
	expect.Mounts[1].Location = filepath.Join(instDir, y.Param["ONE"])
	expect.Mounts[1].MountPoint = new(path.Join("/mnt", y.Param["ONE"]))
	expect.Mounts[1].Writable = new(false)
	expect.Mounts[1].SSHFS.Cache = new(true)
	expect.Mounts[1].SSHFS.FollowSymlinks = new(false)
	expect.Mounts[1].SSHFS.SFTPDriver = new(limatype.SFTPDriver)
	expect.Mounts[1].NineP.SecurityModel = new(Default9pSecurityModel)
	expect.Mounts[1].NineP.ProtocolVersion = new(Default9pProtocolVersion)
	expect.Mounts[1].NineP.Msize = new(Default9pMsize)
	expect.Mounts[1].NineP.Cache = new(Default9pCacheForRO)
	expect.Mounts[1].Virtiofs.QueueSize = nil

	expect.MountType = new(limatype.NINEP)

	expect.MountInotify = new(false)

	expect.Provision = slices.Clone(y.Provision)
	expect.Provision[0].Mode = limatype.ProvisionModeSystem
	expect.Provision[0].Script = new("#!/bin/true # Eins")

	expect.Probes = slices.Clone(y.Probes)
	expect.Probes[0].Mode = limatype.ProbeModeReadiness
	expect.Probes[0].Description = "user probe 1/1"
	expect.Probes[0].Script = new("#!/bin/false # Eins")

	expect.Networks = slices.Clone(y.Networks)
	expect.Networks[0].MACAddress = MACAddress(fmt.Sprintf("%s#%d", filePath, 0))
	expect.Networks[0].Interface = "lima0"
	expect.Networks[0].Metric = new(uint32(100))

	expect.DNS = slices.Clone(y.DNS)
	expect.PortForwards = []limatype.PortForward{
		defaultPortForward,
		defaultPortForward,
		defaultPortForward,
		defaultPortForward,
	}
	expect.CopyToHost = []limatype.CopyToHost{
		{},
	}

	// Setting GuestPort and HostPort for DeepEqual(), but they are not supposed to be used
	// after FillDefault() has been called and the ...PortRange fields have been set.
	expect.PortForwards[1].GuestPort = 80
	expect.PortForwards[1].GuestPortRange = [2]int{80, 80}
	expect.PortForwards[1].HostPortRange = expect.PortForwards[1].GuestPortRange

	expect.PortForwards[2].GuestPort = 8080
	expect.PortForwards[2].GuestPortRange = [2]int{8080, 8080}
	expect.PortForwards[2].HostPort = 8888
	expect.PortForwards[2].HostPortRange = [2]int{8888, 8888}

	expect.PortForwards[3].HostPortRange = [2]int{0, 0}
	expect.PortForwards[3].GuestSocket = fmt.Sprintf("%s | %s | %s | %s", user.HomeDir, user.Uid, user.Username, y.Param["ONE"])
	expect.PortForwards[3].HostSocket = fmt.Sprintf("%s | %s | %s | %s | %s | %s", hostHome, instDir, instName, currentUser.Uid, currentUser.Username, y.Param["ONE"])

	expect.CopyToHost[0].GuestFile = fmt.Sprintf("%s | %s | %s | %s", user.HomeDir, user.Uid, user.Username, y.Param["ONE"])
	expect.CopyToHost[0].HostFile = fmt.Sprintf("%s | %s | %s | %s | %s | %s", hostHome, instDir, instName, currentUser.Uid, currentUser.Username, y.Param["ONE"])

	expect.Env = y.Env

	expect.Param = y.Param

	expect.CACertificates = limatype.CACertificates{
		RemoveDefaults: new(false),
		Files:          []string{"ca.crt"},
		Certs: []string{
			"-----BEGIN CERTIFICATE-----\nYOUR-ORGS-TRUSTED-CA-CERT\n-----END CERTIFICATE-----\n",
		},
	}

	expect.TimeZone = y.TimeZone
	// Set firmware expectations to match what FillDefault actually does
	// FillDefault uses the builtin default values, which include LegacyBIOS: new(false)
	expect.Firmware = limatype.Firmware{
		LegacyBIOS: new(false), // This matches what FillDefault actually sets
		Images:     nil,
	}

	expect.NestedVirtualization = new(false)
	expect.NetworkOpts.HostLoopback = new(true)
	expect.TPM = new(false)

	FillDefault(t.Context(), &y, &limatype.LimaYAML{}, &limatype.LimaYAML{}, filePath, false)
	assert.DeepEqual(t, &y, &expect, opts...)

	filledDefaults := y

	// ------------------------------------------------------------------------------------
	// User-provided defaults should override any builtin defaults

	// Choose values that are different from the "builtin" defaults

	// Calling filepath.Abs() to add a drive letter on Windows
	varLog, _ := filepath.Abs("/var/log")
	d = limatype.LimaYAML{
		// Remove driver-specific VMType from defaults test
		OS:     new("unknown"),
		Arch:   new("unknown"),
		CPUs:   new(7),
		Memory: new("5GiB"),
		Disk:   new("105GiB"),
		AdditionalDisks: []limatype.Disk{
			{Name: "data"},
		},
		GuestInstallPrefix: new("/opt"),
		UpgradePackages:    new(true),
		Containerd: limatype.Containerd{
			System: new(true),
			User:   new(false),
			Archives: []limatype.File{
				{Location: "/tmp/nerdctl.tgz"},
			},
		},
		SSH: limatype.SSH{
			LocalPort:         new(888),
			LoadDotSSHPubKeys: new(false),
			ForwardAgent:      new(true),
			ForwardX11:        new(false),
			ForwardX11Trusted: new(false),
		},
		TimeZone: new("Zulu"),
		Firmware: limatype.Firmware{
			LegacyBIOS: new(true),
			// Remove driver-specific firmware images from defaults
		},
		Audio: limatype.Audio{
			Device:     new("coreaudio"),
			Interface:  new("virtio"),
			Microphone: new(true),
		},
		Video: limatype.Video{
			Display: new("cocoa"),
			// Remove driver-specific VNC configuration
		},
		HostResolver: limatype.HostResolver{
			Enabled: new(false),
			IPv6:    new(true),
			Hosts: map[string]string{
				"default": "localhost",
			},
		},
		PropagateProxyEnv: new(false),

		Mounts: []limatype.Mount{
			{
				Location: varLog,
				Writable: new(false),
			},
		},
		Provision: []limatype.Provision{
			{
				Script: new("#!/bin/true"),
				Mode:   limatype.ProvisionModeUser,
			},
		},
		Probes: []limatype.Probe{
			{
				Script:      new("#!/bin/false"),
				Mode:        limatype.ProbeModeReadiness,
				Description: "User Probe",
			},
		},
		Networks: []limatype.Network{
			{
				MACAddress: "11:22:33:44:55:66",
				Interface:  "def0",
				Metric:     new(uint32(50)),
			},
		},
		DNS: []net.IP{
			net.ParseIP("1.1.1.1"),
		},
		PortForwards: []limatype.PortForward{{
			GuestIP:           IPv4loopback1,
			GuestIPMustBeZero: new(false),
			GuestPort:         80,
			GuestPortRange:    [2]int{80, 80},
			HostIP:            IPv4loopback1,
			HostPort:          80,
			HostPortRange:     [2]int{80, 80},
			Proto:             limatype.ProtoTCP,
		}},
		CopyToHost: []limatype.CopyToHost{{}},
		Env: map[string]string{
			"ONE": "one",
			"TWO": "two",
		},
		Param: map[string]string{
			"ONE": "one",
			"TWO": "two",
		},
		CACertificates: limatype.CACertificates{
			RemoveDefaults: new(true),
			Certs: []string{
				"-----BEGIN CERTIFICATE-----\nYOUR-ORGS-TRUSTED-CA-CERT\n-----END CERTIFICATE-----\n",
			},
		},
		NestedVirtualization: new(true),
		NetworkOpts:          limatype.NetworkOpts{HostLoopback: new(false)},
		User: limatype.User{
			Name:             new("xxx"),
			Comment:          new("Foo Bar"),
			Home:             new("/tmp"),
			Shell:            new("/bin/tcsh"),
			UID:              new(uint32(8080)),
			PasswordlessSudo: new(false),
		},
		VMOpts: limatype.VMOpts{
			"qemu": map[string]any{
				"minimumVersion": "9.1.0",
			},
		},
		TPM: new(true),
	}

	expect = d
	// VMType should remain nil when not explicitly set
	expect.VMType = nil
	// Also verify that archive arch is filled in
	expect.Containerd.Archives = slices.Clone(d.Containerd.Archives)
	expect.Containerd.Archives[0].Arch = *d.Arch
	expect.Mounts = slices.Clone(d.Mounts)
	expect.Mounts[0].MountPoint = new(expect.Mounts[0].Location)
	if runtime.GOOS == "windows" {
		mountLocation, err := fsutil.WindowsSubsystemPath(t.Context(), expect.Mounts[0].Location)
		if err == nil {
			expect.Mounts[0].MountPoint = new(mountLocation)
		}
	}
	expect.Mounts[0].SSHFS.Cache = new(true)
	expect.Mounts[0].SSHFS.FollowSymlinks = new(false)
	expect.Mounts[0].SSHFS.SFTPDriver = new(limatype.SFTPDriver)
	expect.Mounts[0].NineP.SecurityModel = new(Default9pSecurityModel)
	expect.Mounts[0].NineP.ProtocolVersion = new(Default9pProtocolVersion)
	expect.Mounts[0].NineP.Msize = new(Default9pMsize)
	expect.Mounts[0].NineP.Cache = new(Default9pCacheForRO)
	expect.Mounts[0].Virtiofs.QueueSize = nil
	expect.HostResolver.Hosts = map[string]string{
		"default": d.HostResolver.Hosts["default"],
	}
	// Remove driver-specific mount type from defaults test
	expect.MountType = nil
	expect.MountInotify = new(false)
	expect.CACertificates.RemoveDefaults = new(true)
	expect.CACertificates.Certs = []string{
		"-----BEGIN CERTIFICATE-----\nYOUR-ORGS-TRUSTED-CA-CERT\n-----END CERTIFICATE-----\n",
	}

	expect.Plain = new(false)
	expect.TPM = new(true)

	y = limatype.LimaYAML{}
	FillDefault(t.Context(), &y, &d, &limatype.LimaYAML{}, filePath, false)
	assert.DeepEqual(t, &y, &expect, opts...)

	dExpected := expect

	// ------------------------------------------------------------------------------------
	// User-provided defaults should not override user-provided config values

	y = filledDefaults
	y.DNS = []net.IP{net.ParseIP("8.8.8.8")}
	y.AdditionalDisks = []limatype.Disk{{Name: "overridden"}}
	y.User.Home = new("/root")
	y.VMOpts = limatype.VMOpts{
		"vz": map[string]any{
			"diskImageFormat": "raw",
		},
	}

	expect = y

	expect.Provision = slices.Concat(y.Provision, dExpected.Provision)
	expect.Probes = slices.Concat(y.Probes, dExpected.Probes)
	expect.PortForwards = slices.Concat(y.PortForwards, dExpected.PortForwards)
	expect.CopyToHost = slices.Concat(y.CopyToHost, dExpected.CopyToHost)
	expect.Containerd.Archives = slices.Concat(y.Containerd.Archives, dExpected.Containerd.Archives)
	expect.Containerd.Archives[2].Arch = *expect.Arch
	expect.AdditionalDisks = slices.Concat(y.AdditionalDisks, dExpected.AdditionalDisks)
	expect.Firmware.Images = slices.Concat(y.Firmware.Images, dExpected.Firmware.Images)

	// Mounts and Networks start with lowest priority first, so higher priority entries can overwrite
	expect.Mounts = slices.Concat(dExpected.Mounts, y.Mounts)
	expect.Networks = slices.Concat(dExpected.Networks, y.Networks)

	expect.HostResolver.Hosts["default"] = dExpected.HostResolver.Hosts["default"]

	// The user-provided default is applied when the config doesn't specify it.
	expect.HostResolver.Enabled = dExpected.HostResolver.Enabled

	// "TWO" does not exist in filledDefaults.Env, so is set from dExpected.Env
	expect.Env["TWO"] = dExpected.Env["TWO"]

	expect.Param["TWO"] = dExpected.Param["TWO"]

	expect.VMOpts = limatype.VMOpts{
		"qemu": dExpected.VMOpts["qemu"],
		"vz":   y.VMOpts["vz"],
	}

	t.Logf("d.vmType=%v, y.vmType=%v, expect.vmType=%v", d.VMType, y.VMType, expect.VMType)

	FillDefault(t.Context(), &y, &d, &limatype.LimaYAML{}, filePath, false)
	assert.DeepEqual(t, &y, &expect, opts...)

	// ------------------------------------------------------------------------------------
	// User-provided overrides should override user-provided config settings

	o = limatype.LimaYAML{
		// Remove driver-specific VMType from override test
		OS:     new(limatype.LINUX),
		Arch:   new(arch),
		CPUs:   new(12),
		Memory: new("7GiB"),
		Disk:   new("117GiB"),
		AdditionalDisks: []limatype.Disk{
			{Name: "test"},
		},
		GuestInstallPrefix: new("/usr"),
		UpgradePackages:    new(true),
		Containerd: limatype.Containerd{
			System: new(true),
			User:   new(false),
			Archives: []limatype.File{
				{
					Arch:     arch,
					Location: "/tmp/nerdctl.tgz",
					Digest:   "$DIGEST",
				},
			},
		},
		SSH: limatype.SSH{
			LocalPort:         new(4433),
			LoadDotSSHPubKeys: new(true),
			ForwardAgent:      new(true),
			ForwardX11:        new(false),
			ForwardX11Trusted: new(false),
		},
		TimeZone: new("Universal"),
		Firmware: limatype.Firmware{
			LegacyBIOS: new(true),
		},
		Audio: limatype.Audio{
			Device:     new("coreaudio"),
			Interface:  new("hda"),
			Microphone: new(true),
		},
		Video: limatype.Video{
			Display: new("cocoa"),
			// Remove driver-specific VNC configuration
		},
		HostResolver: limatype.HostResolver{
			Enabled: new(false),
			IPv6:    new(false),
			Hosts: map[string]string{
				"override.": "underflow",
			},
		},
		PropagateProxyEnv: new(false),

		Mounts: []limatype.Mount{
			{
				Location: varLog,
				Writable: new(true),
				SSHFS: limatype.SSHFS{
					Cache:          new(false),
					FollowSymlinks: new(true),
				},
				NineP: limatype.NineP{
					SecurityModel:   new("mapped-file"),
					ProtocolVersion: new("9p2000"),
					Msize:           new("8KiB"),
					Cache:           new("none"),
				},
				Virtiofs: limatype.Virtiofs{
					QueueSize: new(2048),
				},
			},
		},
		MountInotify: new(true),
		Provision: []limatype.Provision{
			{
				Script: new("#!/bin/true"),
				Mode:   limatype.ProvisionModeSystem,
			},
		},
		Probes: []limatype.Probe{
			{
				Script:      new("#!/bin/false"),
				Mode:        limatype.ProbeModeReadiness,
				Description: "Another Probe",
			},
		},
		Networks: []limatype.Network{
			{
				Lima:       "shared",
				MACAddress: "10:20:30:40:50:60",
				Interface:  "def1",
				Metric:     new(uint32(25)),
			},
			{
				Lima:      "bridged",
				Interface: "def0",
			},
		},
		DNS: []net.IP{
			net.ParseIP("2.2.2.2"),
		},
		PortForwards: []limatype.PortForward{{
			GuestIP:           IPv4loopback1,
			GuestIPMustBeZero: new(false),
			GuestPort:         88,
			GuestPortRange:    [2]int{88, 88},
			HostIP:            IPv4loopback1,
			HostPort:          8080,
			HostPortRange:     [2]int{8080, 8080},
			Proto:             limatype.ProtoTCP,
		}},
		CopyToHost: []limatype.CopyToHost{{}},
		Env: map[string]string{
			"TWO":   "deux",
			"THREE": "trois",
		},
		Param: map[string]string{
			"TWO":   "deux",
			"THREE": "trois",
		},
		CACertificates: limatype.CACertificates{
			RemoveDefaults: new(true),
		},
		NestedVirtualization: new(false),
		NetworkOpts:          limatype.NetworkOpts{HostLoopback: new(true)},
		User: limatype.User{
			Name:             new("foo"),
			Comment:          new("foo bar baz"),
			Home:             new("/override"),
			Shell:            new("/bin/sh"),
			UID:              new(uint32(1122)),
			PasswordlessSudo: new(true),
		},
		VMOpts: limatype.VMOpts{
			"vz": map[string]any{
				"rosetta": map[string]any{
					"enabled": true,
					"binfmt":  true,
				},
			},
		},
	}

	y = filledDefaults

	expect = o
	expect.Sysctls = builtin.Sysctls

	expect.Provision = slices.Concat(o.Provision, y.Provision, dExpected.Provision)
	expect.Probes = slices.Concat(o.Probes, y.Probes, dExpected.Probes)
	expect.PortForwards = slices.Concat(o.PortForwards, y.PortForwards, dExpected.PortForwards)
	expect.CopyToHost = slices.Concat(o.CopyToHost, y.CopyToHost, dExpected.CopyToHost)
	expect.Containerd.Archives = slices.Concat(o.Containerd.Archives, y.Containerd.Archives, dExpected.Containerd.Archives)
	expect.Containerd.Archives[3].Arch = *expect.Arch
	expect.AdditionalDisks = slices.Concat(o.AdditionalDisks, y.AdditionalDisks, dExpected.AdditionalDisks)
	expect.Firmware.Images = slices.Concat(o.Firmware.Images, y.Firmware.Images, dExpected.Firmware.Images)

	expect.HostResolver.Hosts["default"] = dExpected.HostResolver.Hosts["default"]
	expect.HostResolver.Hosts["MY.Host"] = dExpected.HostResolver.Hosts["host.lima.internal"]

	// o.Mounts just makes dExpected.Mounts[0] writable because the Location matches
	expect.Mounts = slices.Concat(dExpected.Mounts, y.Mounts)
	expect.Mounts[0].Writable = new(true)
	expect.Mounts[0].SSHFS.Cache = new(false)
	expect.Mounts[0].SSHFS.FollowSymlinks = new(true)
	expect.Mounts[0].NineP.SecurityModel = new("mapped-file")
	expect.Mounts[0].NineP.ProtocolVersion = new("9p2000")
	expect.Mounts[0].NineP.Msize = new("8KiB")
	expect.Mounts[0].NineP.Cache = new("none")
	expect.Mounts[0].Virtiofs.QueueSize = new(2048)

	expect.MountType = new(limatype.NINEP)
	expect.MountInotify = new(true)

	// o.Networks[1] is overriding the dExpected.Networks[0].Lima entry for the "def0" interface
	expect.Networks = slices.Concat(dExpected.Networks, y.Networks, []limatype.Network{o.Networks[0]})
	expect.Networks[0].Lima = o.Networks[1].Lima

	// Only highest prio DNS are retained
	expect.DNS = slices.Clone(o.DNS)

	// ONE remains from filledDefaults.Env; the rest are set from o
	expect.Env["ONE"] = y.Env["ONE"]

	expect.Param["ONE"] = y.Param["ONE"]

	expect.CACertificates.RemoveDefaults = new(true)
	expect.CACertificates.Files = []string{"ca.crt"}
	expect.CACertificates.Certs = []string{
		"-----BEGIN CERTIFICATE-----\nYOUR-ORGS-TRUSTED-CA-CERT\n-----END CERTIFICATE-----\n",
	}

	expect.Plain = new(false)

	expect.NestedVirtualization = new(false)

	expect.VMOpts = limatype.VMOpts{
		"qemu": dExpected.VMOpts["qemu"],
		"vz": map[string]any{
			"rosetta": map[string]any{
				"enabled": true,
				"binfmt":  true,
			},
		},
	}
	expect.TPM = new(false)

	FillDefault(t.Context(), &y, &d, &o, filePath, false)
	assert.DeepEqual(t, &y, &expect, opts...)
}

func TestFillDefaultSysctls(t *testing.T) {
	const watches = "fs.inotify.max_user_watches"
	builtin := map[string]*string{
		"-kernel.unprivileged_userns_clone":   new("1"),
		watches:                               new("524288"),
		"fs.inotify.max_user_instances":       new("512"),
		"net.ipv4.ip_unprivileged_port_start": new("23"),
		"net.ipv4.ping_group_range":           new("0 2147483647"),
	}
	with := func(m map[string]*string) map[string]*string {
		expected := maps.Clone(builtin)
		maps.Copy(expected, m)
		return expected
	}
	tests := []struct {
		name     string
		os       limatype.OS
		plain    bool
		d, y, o  map[string]*string
		expected map[string]*string
	}{
		{name: "builtin", os: limatype.LINUX, expected: builtin},
		{
			name: "default.yaml overrides builtin", os: limatype.LINUX,
			d:        map[string]*string{watches: new("1"), "vm.max_map_count": new("2")},
			expected: with(map[string]*string{watches: new("1"), "vm.max_map_count": new("2")}),
		},
		{
			name: "instance overrides default.yaml", os: limatype.LINUX,
			d:        map[string]*string{watches: new("1")},
			y:        map[string]*string{watches: new("3")},
			expected: with(map[string]*string{watches: new("3")}),
		},
		{
			name: "override.yaml wins", os: limatype.LINUX,
			d:        map[string]*string{watches: new("1")},
			y:        map[string]*string{watches: new("3")},
			o:        map[string]*string{watches: new("4")},
			expected: with(map[string]*string{watches: new("4")}),
		},
		{
			name: "null and empty are kept", os: limatype.LINUX,
			y: map[string]*string{
				watches:                               nil,
				"fs.inotify.max_user_instances":       nil,
				"-kernel.unprivileged_userns_clone":   nil,
				"net.ipv4.ip_unprivileged_port_start": nil,
				"kernel.core_pattern":                 new(""),
			},
			expected: map[string]*string{
				watches:                               nil,
				"fs.inotify.max_user_instances":       nil,
				"-kernel.unprivileged_userns_clone":   nil,
				"net.ipv4.ip_unprivileged_port_start": nil,
				"net.ipv4.ping_group_range":           new("0 2147483647"),
				"kernel.core_pattern":                 new(""),
			},
		},
		{
			name: "the - prefix is not part of the key", os: limatype.LINUX,
			d: map[string]*string{"vm.max_map_count": new("1"), watches: new("1")},
			y: map[string]*string{
				"-" + watches:                      new("3"),
				"kernel.unprivileged_userns_clone": nil,
				"fs.inotify.max_user_instances":    new("4"),
				"-fs.inotify.max_user_instances":   new("5"),
			},
			o: map[string]*string{"-vm.max_map_count": new("2")},
			expected: map[string]*string{
				"-" + watches:                         new("3"),
				"kernel.unprivileged_userns_clone":    nil,
				"fs.inotify.max_user_instances":       new("4"),
				"net.ipv4.ip_unprivileged_port_start": new("23"),
				"net.ipv4.ping_group_range":           new("0 2147483647"),
				"-vm.max_map_count":                   new("2"),
			},
		},
		{name: "no builtin for macOS guests", os: limatype.DARWIN, expected: map[string]*string{}},
		{name: "ignored in plain mode", os: limatype.LINUX, plain: true, y: map[string]*string{watches: new("3")}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			y := limatype.LimaYAML{OS: new(tc.os), Arch: new(limatype.AARCH64), Plain: new(tc.plain), Sysctls: tc.y}
			FillDefault(t.Context(), &y, &limatype.LimaYAML{Sysctls: tc.d}, &limatype.LimaYAML{Sysctls: tc.o}, "", false)
			assert.DeepEqual(t, y.Sysctls, tc.expected)
		})
	}
}

func TestFillDefaultHostLoopback(t *testing.T) {
	tests := []struct {
		name     string
		d, y, o  *bool
		expected bool
	}{
		{name: "unset defaults to true", expected: true},
		{name: "default template false", d: new(false), expected: false},
		{name: "instance false", y: new(false), expected: false},
		{name: "instance overrides default template", d: new(false), y: new(true), expected: true},
		{name: "override.yaml wins", y: new(true), o: new(false), expected: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			y := limatype.LimaYAML{NetworkOpts: limatype.NetworkOpts{HostLoopback: tc.y}}
			d := limatype.LimaYAML{NetworkOpts: limatype.NetworkOpts{HostLoopback: tc.d}}
			o := limatype.LimaYAML{NetworkOpts: limatype.NetworkOpts{HostLoopback: tc.o}}
			FillDefault(t.Context(), &y, &d, &o, "test.yaml", false)
			assert.Assert(t, y.NetworkOpts.HostLoopback != nil)
			assert.Equal(t, *y.NetworkOpts.HostLoopback, tc.expected)
			assert.Equal(t, HostLoopbackEnabled(&y), tc.expected)
		})
	}
	// A config that was never filled counts as the builtin default.
	assert.Assert(t, HostLoopbackEnabled(&limatype.LimaYAML{}))
}

func TestContainerdDefault(t *testing.T) {
	archives := defaultContainerdArchives()
	assert.Assert(t, len(archives) > 0)
}

func TestFillDefaultMergesBlockDevices(t *testing.T) {
	y := limatype.LimaYAML{BlockDevices: []string{"/dev/disk2"}}
	d := limatype.LimaYAML{BlockDevices: []string{"/dev/disk3"}}
	o := limatype.LimaYAML{BlockDevices: []string{"/dev/disk1"}}

	FillDefault(t.Context(), &y, &d, &o, "test.yaml", false)

	assert.DeepEqual(t, y.BlockDevices, []string{"/dev/disk1", "/dev/disk2", "/dev/disk3"})
}

func TestStaticPortForwarding(t *testing.T) {
	tests := []struct {
		name     string
		config   limatype.LimaYAML
		expected []limatype.PortForward
	}{
		{
			name: "plain mode with static port forwards",
			config: limatype.LimaYAML{
				Plain: new(true),
				PortForwards: []limatype.PortForward{
					{
						GuestPort: 8080,
						HostPort:  8080,
						Static:    true,
					},
					{
						GuestPort: 9000,
						HostPort:  9000,
						Static:    false,
					},
					{
						GuestPort: 8081,
						HostPort:  8081,
					},
				},
			},
			expected: []limatype.PortForward{
				{
					GuestPort: 8080,
					HostPort:  8080,
					Static:    true,
				},
			},
		},
		{
			name: "non-plain mode with static port forwards",
			config: limatype.LimaYAML{
				Plain: new(false),
				PortForwards: []limatype.PortForward{
					{
						GuestPort: 8080,
						HostPort:  8080,
						Static:    true,
					},
					{
						GuestPort: 9000,
						HostPort:  9000,
						Static:    false,
					},
				},
			},
			expected: []limatype.PortForward{
				{
					GuestPort: 8080,
					HostPort:  8080,
					Static:    true,
				},
				{
					GuestPort: 9000,
					HostPort:  9000,
					Static:    false,
				},
			},
		},
		{
			name: "plain mode with no static port forwards",
			config: limatype.LimaYAML{
				Plain: new(true),
				PortForwards: []limatype.PortForward{
					{
						GuestPort: 8080,
						HostPort:  8080,
						Static:    false,
					},
					{
						GuestPort: 9000,
						HostPort:  9000,
					},
				},
			},
			expected: []limatype.PortForward{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixUpForPlainMode(&tt.config)

			if *tt.config.Plain {
				for _, pf := range tt.config.PortForwards {
					if !pf.Static {
						t.Errorf("Non-static port forward found in plain mode: %+v", pf)
					}
				}
			}

			assert.Equal(t, len(tt.config.PortForwards), len(tt.expected),
				"Expected %d port forwards, got %d", len(tt.expected), len(tt.config.PortForwards))

			for i, expected := range tt.expected {
				if i >= len(tt.config.PortForwards) {
					t.Errorf("Missing port forward at index %d", i)
					continue
				}
				actual := tt.config.PortForwards[i]
				assert.Equal(t, expected.Static, actual.Static,
					"Port forward %d: expected Static=%v, got %v", i, expected.Static, actual.Static)
				assert.Equal(t, expected.GuestPort, actual.GuestPort,
					"Port forward %d: expected GuestPort=%d, got %d", i, expected.GuestPort, actual.GuestPort)
				assert.Equal(t, expected.HostPort, actual.HostPort,
					"Port forward %d: expected HostPort=%d, got %d", i, expected.HostPort, actual.HostPort)
			}
		})
	}
}

func TestMountTag(t *testing.T) {
	tests := []struct {
		name       string
		location   string
		mountPoint string
	}{
		{"home directory", "/Users/testuser", "/Users/testuser"},
		{"nested path", "/Users/testuser/Development/project", "/mnt/project"},
		{"root path", "/", "/mnt/root"},
		{"tmp directory", "/tmp/lima", "/tmp/lima"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tag := MountTag(tt.location, tt.mountPoint)
			assert.Assert(t, len(tag) > 5 && tag[:5] == "lima-")
			assert.Assert(t, len(tag) <= 36)
			assert.Equal(t, tag, MountTag(tt.location, tt.mountPoint))
		})
	}
}

func TestMountTagUniqueness(t *testing.T) {
	mounts := []struct{ location, mountPoint string }{
		{"/Users/user1", "/Users/user1"},
		{"/Users/user2", "/Users/user2"},
		{"/home/user1", "/home/user1"},
		{"/mnt/data", "/mnt/data"},
		{"/tmp/lima", "/tmp/lima"},
	}
	tags := make(map[string]bool)
	for _, m := range mounts {
		tag := MountTag(m.location, m.mountPoint)
		assert.Assert(t, !tags[tag], "tag collision: %s", tag)
		tags[tag] = true
	}
}

func TestMountTagDuplicateLocation(t *testing.T) {
	location := "/Users/testuser"
	tag1 := MountTag(location, "/home/user")
	tag2 := MountTag(location, "/mnt/home-writable")
	assert.Assert(t, tag1 != tag2)
}

// TestContainerdUserDefaultPerOS verifies that FillDefault only enables
// containerd.user=true on Linux guests for x86_64 and aarch64. nerdctl is a Linux-only runtime,
// so non-Linux guests (Darwin, FreeBSD) must default to false regardless
// of the host architecture. Regression test for issue #5037.
func TestContainerdUserDefaultPerOS(t *testing.T) {
	cases := []struct {
		os   limatype.OS
		arch limatype.Arch
		want bool
	}{
		{limatype.LINUX, limatype.X8664, true},
		{limatype.LINUX, limatype.AARCH64, true},
		{limatype.LINUX, limatype.RISCV64, false},
		{limatype.LINUX, limatype.ARMV7L, false},
		{limatype.DARWIN, limatype.AARCH64, false},
		{limatype.DARWIN, limatype.X8664, false},
		{limatype.FREEBSD, limatype.X8664, false},
		{limatype.FREEBSD, limatype.AARCH64, false},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%s/%s", tc.os, tc.arch), func(t *testing.T) {
			y := limatype.LimaYAML{
				OS:   new(tc.os),
				Arch: new(tc.arch),
			}
			var d, o limatype.LimaYAML
			FillDefault(t.Context(), &y, &d, &o, "", false)
			assert.Assert(t, y.Containerd.User != nil, "Containerd.User must be set after FillDefault")
			assert.Equal(t, *y.Containerd.User, tc.want,
				"Containerd.User default for OS=%s Arch=%s", tc.os, tc.arch)
		})
	}
}

// TestContainerdUserExplicitOverride verifies FillDefault respects an
// explicit containerd.user=true value even on non-Linux guests.
func TestContainerdUserExplicitOverride(t *testing.T) {
	y := limatype.LimaYAML{
		OS:   new(limatype.DARWIN),
		Arch: new(limatype.AARCH64),
		Containerd: limatype.Containerd{
			User: new(true),
		},
	}
	var d, o limatype.LimaYAML
	FillDefault(t.Context(), &y, &d, &o, "", false)
	assert.Assert(t, y.Containerd.User != nil)
	assert.Equal(t, *y.Containerd.User, true,
		"explicit Containerd.User=true must be preserved on non-Linux guests")
}

func TestUnmarshalImageVariant(t *testing.T) {
	yamlBytes := []byte(`
images:
- location: "server-img.img"
  variant: "server"
- location: "minimal-img.img"
  variant: "minimal"
`)
	var y limatype.LimaYAML
	err := Unmarshal(yamlBytes, &y, "test")
	assert.NilError(t, err)
	assert.Equal(t, len(y.Images), 2)
	assert.Equal(t, y.Images[0].Variant, "server")
	assert.Equal(t, y.Images[1].Variant, "minimal")
}

func TestUnmarshalImageArchVariant(t *testing.T) {
	yamlBytes := []byte(`
images:
- location: "amd64-img.img"
  arch: "x86_64"
  variant: "server"
- location: "amd64v3-img.img"
  arch: "x86_64"
  variant: "server"
  archVariant: "v3"
`)
	var y limatype.LimaYAML
	err := Unmarshal(yamlBytes, &y, "test")
	assert.NilError(t, err)
	assert.Equal(t, len(y.Images), 2)
	assert.Equal(t, y.Images[0].ArchVariant, "")
	assert.Equal(t, y.Images[1].ArchVariant, "v3")
}

func TestDefaultSelectedImageIsStandard(t *testing.T) {
	// Verify that the default order of the images in the standard template
	// places standard/server before minimal so standard users don't regress.
	data, err := os.ReadFile("../../templates/_images/ubuntu-24.04.yaml")
	assert.NilError(t, err)
	var y limatype.LimaYAML
	err = Unmarshal(data, &y, "ubuntu-24.04.yaml")
	assert.NilError(t, err)
	var foundServer, foundMinimal bool
	for _, img := range y.Images {
		switch img.Variant {
		case "server":
			foundServer = true
			assert.Assert(t, !foundMinimal, "standard/server images must be listed before minimal images to prevent fallback regressions")
		case "minimal":
			foundMinimal = true
		}
	}
	assert.Assert(t, foundServer, "should have found standard/server images")
	assert.Assert(t, foundMinimal, "should have found minimal images")
}

func TestFillDefaultUserPasswordlessSudo(t *testing.T) {
	baseY := func() *limatype.LimaYAML {
		return &limatype.LimaYAML{
			OS:   new(limatype.LINUX),
			Arch: new(limatype.X8664),
		}
	}
	t.Run("fallback to true", func(t *testing.T) {
		y, d, o := baseY(), &limatype.LimaYAML{}, &limatype.LimaYAML{}
		FillDefault(t.Context(), y, d, o, "test.yaml", false)
		assert.Assert(t, y.User.PasswordlessSudo != nil)
		assert.Equal(t, *y.User.PasswordlessSudo, true)
	})
	t.Run("default propagates", func(t *testing.T) {
		y, d, o := baseY(), &limatype.LimaYAML{User: limatype.User{PasswordlessSudo: new(false)}}, &limatype.LimaYAML{}
		FillDefault(t.Context(), y, d, o, "test.yaml", false)
		assert.Equal(t, *y.User.PasswordlessSudo, false)
	})
	t.Run("yaml wins over default", func(t *testing.T) {
		y, d, o := baseY(), &limatype.LimaYAML{User: limatype.User{PasswordlessSudo: new(true)}}, &limatype.LimaYAML{}
		y.User.PasswordlessSudo = new(false)
		FillDefault(t.Context(), y, d, o, "test.yaml", false)
		assert.Equal(t, *y.User.PasswordlessSudo, false)
	})
	t.Run("override wins", func(t *testing.T) {
		y, d, o := baseY(), &limatype.LimaYAML{}, &limatype.LimaYAML{User: limatype.User{PasswordlessSudo: new(false)}}
		y.User.PasswordlessSudo = new(true)
		FillDefault(t.Context(), y, d, o, "test.yaml", false)
		assert.Equal(t, *y.User.PasswordlessSudo, false)
	})
}

func TestValidatePasswordlessSudoRequiresPlain(t *testing.T) {
	y, d, o := &limatype.LimaYAML{}, &limatype.LimaYAML{}, &limatype.LimaYAML{}
	FillDefault(t.Context(), y, d, o, "test.yaml", false)
	y.Images = []limatype.Image{
		{
			File: limatype.File{
				Location: "https://example.com/dummy.img",
				Arch:     limatype.X8664,
			},
		},
	}
	y.User.PasswordlessSudo = new(false)
	y.Plain = new(false) // plain is false, which violates the GHSA constraint
	err := Validate(y, false)
	assert.ErrorContains(t, err, "`user.passwordlessSudo: false` requires `plain: true`")
	y.Plain = new(true)
	errValid := Validate(y, false)
	assert.NilError(t, errValid)
}

func TestValidatePasswordlessSudoFalseNoPlainRequiredOnMacOS(t *testing.T) {
	y, d, o := &limatype.LimaYAML{}, &limatype.LimaYAML{}, &limatype.LimaYAML{}
	y.OS = new(limatype.DARWIN)
	FillDefault(t.Context(), y, d, o, "test.yaml", false)
	y.Images = []limatype.Image{
		{File: limatype.File{Location: "https://example.com/dummy.img", Arch: limatype.AARCH64}},
	}
	err := Validate(y, false)
	assert.NilError(t, err)
}

// TestFillDefaultMountLocationPrecedence verifies that when two mounts share a
// mountPoint, the location from the highest priority source wins.
func TestFillDefaultMountLocationPrecedence(t *testing.T) {
	limaHome := t.TempDir()
	t.Setenv("LIMA_HOME", limaHome)
	configDir := filepath.Join(limaHome, filenames.ConfigDir)
	assert.NilError(t, os.MkdirAll(configDir, 0o755))

	writeConfig := func(name, location string) {
		b := []byte("mounts:\n- location: " + location + "\n  mountPoint: /mnt/data\n")
		assert.NilError(t, os.WriteFile(filepath.Join(configDir, name), b, 0o644))
	}
	writeConfig(filenames.Default, filepath.Join(limaHome, "from-default"))
	writeConfig(filenames.Override, filepath.Join(limaHome, "from-override"))

	y, err := Load(t.Context(), []byte("{}"), filepath.Join(limaHome, "inst", "lima.yaml"))
	assert.NilError(t, err)

	var got []string
	for _, m := range y.Mounts {
		if m.MountPoint != nil && *m.MountPoint == "/mnt/data" {
			got = append(got, m.Location)
		}
	}
	assert.DeepEqual(t, got, []string{filepath.Join(limaHome, "from-override")})
}

func TestFieldsNotMergedByReflectionExist(t *testing.T) {
	for _, path := range fieldsNotMergedByReflection {
		typ := reflect.TypeFor[limatype.LimaYAML]()
		for name := range strings.SplitSeq(path, ".") {
			f, ok := typ.FieldByName(name)
			assert.Assert(t, ok, "unknown field %q in fieldsNotMergedByReflection", path)
			typ = f.Type
		}
	}
}

// TestFillDefaultFieldsNotMergedByReflection covers the entries of fieldsNotMergedByReflection
// that are not covered by the other tests.
//
//nolint:staticcheck // CPUType and Rosetta are deprecated
func TestFillDefaultFieldsNotMergedByReflection(t *testing.T) {
	mounts := func(writable bool) []limatype.Mount {
		return []limatype.Mount{{Location: "/src", MountPoint: new("/mnt"), Writable: new(writable)}}
	}
	y := limatype.LimaYAML{MinimumLimaVersion: new("2.0.0"), Mounts: mounts(true)}
	d := limatype.LimaYAML{
		Base:    limatype.BaseTemplates{{URL: "template:default"}},
		CPUType: limatype.CPUType{limatype.X8664: "max"},
		Rosetta: limatype.Rosetta{Enabled: new(true)},
		Mounts:  mounts(false),
	}
	o := limatype.LimaYAML{MinimumLimaVersion: new("1.0.0")}
	FillDefault(t.Context(), &y, &d, &o, "test.yaml", false)
	assert.Equal(t, len(y.Base), 0)
	assert.Equal(t, *y.MinimumLimaVersion, "2.0.0")
	assert.Equal(t, len(y.CPUType), 0)
	assert.Assert(t, y.Rosetta.Enabled == nil)
	assert.Equal(t, len(y.Mounts), 1)
	assert.Assert(t, *y.Mounts[0].Writable, "y must win over d")
}

func TestFillDefaultParamFromOverrideIsUsedInTemplates(t *testing.T) {
	y := limatype.LimaYAML{
		Param: map[string]string{"A": "y", "B": "y"},
		Provision: []limatype.Provision{
			{Mode: limatype.ProvisionModeSystem, Script: new("echo {{.Param.A}} {{.Param.B}} {{.Param.C}}")},
		},
	}
	d := limatype.LimaYAML{Param: map[string]string{"A": "d", "C": "d"}}
	o := limatype.LimaYAML{Param: map[string]string{"B": "o"}}
	FillDefault(t.Context(), &y, &d, &o, "test.yaml", false)
	assert.DeepEqual(t, map[string]string{"A": "y", "B": "o", "C": "d"}, y.Param)
	assert.Equal(t, "echo y o d", *y.Provision[0].Script)
}

func TestFillDefaultCACertificatesAreUniquelyAppendedInOrder(t *testing.T) {
	y := limatype.LimaYAML{CACertificates: limatype.CACertificates{Files: []string{"a", "b"}, Certs: []string{"y"}}}
	d := limatype.LimaYAML{CACertificates: limatype.CACertificates{Files: []string{"b", "c"}, Certs: []string{"d"}}}
	o := limatype.LimaYAML{CACertificates: limatype.CACertificates{Files: []string{"e", "a"}, Certs: []string{"o", "o"}}}
	FillDefault(t.Context(), &y, &d, &o, "test.yaml", false)
	// d, y, o order, as cloud-init names the certificate files by their position in the list
	assert.DeepEqual(t, []string{"b", "c", "a", "e"}, y.CACertificates.Files)
	assert.DeepEqual(t, []string{"d", "y", "o"}, y.CACertificates.Certs)
}
