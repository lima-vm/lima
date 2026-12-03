// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package limayaml

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"text/template"

	"github.com/docker/go-units"
	"github.com/goccy/go-yaml"
	"github.com/pbnjay/memory"
	"github.com/sirupsen/logrus"

	"github.com/lima-vm/lima/v2/pkg/fsutil"
	"github.com/lima-vm/lima/v2/pkg/instance/hostname"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/dirnames"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/localpathutil"
	. "github.com/lima-vm/lima/v2/pkg/must"
	"github.com/lima-vm/lima/v2/pkg/networks"
	"github.com/lima-vm/lima/v2/pkg/osutil"
	"github.com/lima-vm/lima/v2/pkg/reflectutil"
	"github.com/lima-vm/lima/v2/pkg/version"
)

const (
	// Default9pSecurityModel is "none" for supporting symlinks
	// https://gitlab.com/qemu-project/qemu/-/issues/173
	Default9pSecurityModel   string = "none"
	Default9pProtocolVersion string = "9p2000.L"
	Default9pMsize           string = "128KiB"
	Default9pCacheForRO      string = "fscache"
	Default9pCacheForRW      string = "mmap"

	DefaultVirtiofsQueueSize int = 1024
)

var (
	IPv4loopback1 = net.IPv4(127, 0, 0, 1)

	userHomeDir = Must(os.UserHomeDir())
	currentUser = Must(user.Current())
)

//go:embed containerd.yaml
var defaultContainerdYAML []byte

type ContainerdYAML struct {
	Archives []limatype.File
}

func defaultContainerdArchives() []limatype.File {
	var containerd ContainerdYAML
	err := yaml.UnmarshalWithOptions(defaultContainerdYAML, &containerd, yaml.Strict())
	if err != nil {
		panic(fmt.Errorf("failed to unmarshal as YAML: %w", err))
	}
	return containerd.Archives
}

// FirstUsernetIndex gets the index of first usernet network under l.Network[]. Returns -1 if no usernet network found.
func FirstUsernetIndex(l *limatype.LimaYAML) int {
	return slices.IndexFunc(l.Networks, func(network limatype.Network) bool { return networks.IsUsernet(network.Lima) })
}

// HostResolverEnabled returns whether the host resolver is enabled.
// The default value depends on the driver and is filled in by the driver's Configure().
// A nil value is treated as true to keep HostResolver.Enabled true for drivers which do not fill the field.

func HostResolverEnabled(l *limatype.LimaYAML) bool {
	return l.HostResolver.Enabled == nil || *l.HostResolver.Enabled
}

// HostLoopbackEnabled returns whether the guest may reach the host's loopback services via `host.lima.internal`.
// A nil value is treated as true, which is the builtin default.
func HostLoopbackEnabled(l *limatype.LimaYAML) bool {
	return l.NetworkOpts.HostLoopback == nil || *l.NetworkOpts.HostLoopback
}

func MACAddress(uniqueID string) string {
	sha := sha256.Sum256([]byte(osutil.MachineID() + uniqueID))
	// "5" is the magic number in the Lima ecosystem.
	// (Visit https://en.wiktionary.org/wiki/lima and Command-F "five")
	//
	// But the second hex number is changed to 2 to satisfy the convention for
	// local MAC addresses (https://en.wikipedia.org/wiki/MAC_address#Ranges_of_group_and_locally_administered_addresses)
	//
	// See also https://gitlab.com/wireshark/wireshark/-/blob/release-4.0/manuf to confirm the uniqueness of this prefix.
	hw := append(net.HardwareAddr{0x52, 0x55, 0x55}, sha[0:3]...)
	return hw.String()
}

// MountTag generates a stable mount tag from location and mountPoint.
// Both paths are hashed to handle the same location mounted to multiple mount points.
func MountTag(location, mountPoint string) string {
	sha := sha256.Sum256([]byte(location + ":" + mountPoint))
	return fmt.Sprintf("lima-%x", sha[0:8])
}

func defaultCPUs() int {
	const x = 4
	if hostCPUs := runtime.NumCPU(); hostCPUs < x {
		return hostCPUs
	}
	return x
}

func defaultMemory() uint64 {
	const x uint64 = 4 * 1024 * 1024 * 1024
	if halfOfHostMemory := memory.TotalMemory() / 2; halfOfHostMemory < x {
		return halfOfHostMemory
	}
	return x
}

func defaultMemoryAsString() string {
	return units.BytesSize(float64(defaultMemory()))
}

func defaultDiskSizeAsString() string {
	// currently just hardcoded
	return "100GiB"
}

func defaultGuestInstallPrefix() string {
	return "/usr/local"
}

// fieldsNotMergedByReflection lists the fields of [limatype.LimaYAML] that must not be merged by
// [reflectutil.MergeFields] in [FillDefault].
var fieldsNotMergedByReflection = []string{
	// The base templates of y are resolved (embedded) by pkg/limatmpl before FillDefault is called.
	// Those of d and o are never resolved, and Validate rejects a config with a non-empty base.
	"Base",

	// minimumLimaVersion is a requirement of the template itself, so it is checked against y only.
	// The pointer merge would let o replace the requirement of y with a lower version;
	// pkg/limatmpl takes the highest version when embedding base templates.
	"MinimumLimaVersion",

	// Mounts and networks are appended in d, y, o order (not o, y, d), and an entry with the same mount point
	// or interface name is combined into the previous one, field by field.
	"Mounts",
	"Networks",

	// DNS lists are not appended: the one with the highest priority is picked,
	// as mixing up the name servers of different configurations makes no sense.
	"DNS",

	// "-key" and "key" are the same kernel parameter, and the built-in defaults are merged per key.
	"Sysctls",

	// CA certificates are appended in d, y, o order (not o, y, d), and deduplicated.
	// The order is visible in the guest: cloud-init names the certificate files by their position in the list.
	"CACertificates.Files",
	"CACertificates.Certs",

	// Deprecated in favor of vmOpts.qemu.cpuType and vmOpts.vz.rosetta.
	// The drivers only migrate the values of y; the values of d and o have been ignored since Lima v2.0.0,
	// and merging them would revive stale settings in default.yaml and override.yaml.
	"CPUType",
	"Rosetta",
}

// builtinDefaults returns the built-in default values that do not depend on other fields.
// Fields whose defaults depend on other fields (or on the host) are filled in FillDefault directly.
func builtinDefaults() *limatype.LimaYAML {
	return &limatype.LimaYAML{
		Audio: limatype.Audio{
			Device:     new(""),
			Interface:  new(""),
			Microphone: new(false),
		},
		Firmware: limatype.Firmware{
			LegacyBIOS: new(false),
		},
		SSH: limatype.SSH{
			LocalPort:         new(0),     // the actual port is filled by the hostagent
			LoadDotSSHPubKeys: new(false), // was true before Lima v1.0
			ForwardAgent:      new(false),
			ForwardX11:        new(false),
			ForwardX11Trusted: new(false),
			// OverVsock default value depends on the driver; filled in by the driver's Configure()
		},
		GuestInstallPrefix: new(defaultGuestInstallPrefix()),
		UpgradePackages:    new(false),
		Containerd: limatype.Containerd{
			System: new(false),
			// User depends on OS and Arch
		},
		HostResolver: limatype.HostResolver{
			// Enabled default value depends on the driver; filled in by the driver's Configure()
			IPv6: new(false),
		},
		PropagateProxyEnv: new(true),
		MountInotify:      new(false),
		CACertificates: limatype.CACertificates{
			RemoveDefaults: new(false),
		},
		NestedVirtualization: new(false),
		NetworkOpts: limatype.NetworkOpts{
			HostLoopback: new(true),
		},
		Plain: new(false),
		TPM:   new(false),
	}
}

// FillDefault updates undefined fields in y with defaults from d (or built-in default), and overwrites with values from o.
// Both d and o may be empty.
//
// Pointers are picked from the highest priority where the pointer is not nil (o, y, d).
// Maps (e.g. `Env`) are being merged: first populated from d, overwritten by y, and again overwritten by o.
// Slices (e.g. `Provision`) are appended, starting with o, followed by y, and finally d. This
// makes sure o takes priority over y over d, in cases it matters (e.g. `PortForwards`, where the first
// matching rule terminates the search).
//
// Exceptions (see fieldsNotMergedByReflection):
//   - Base, MinimumLimaVersion, and the deprecated CPUType and Rosetta are taken from y only.
//   - Message is taken from y only, because MergeFields does not merge scalars.
//     A new scalar field has to be a pointer to be merged.
//   - Mounts are appended in d, y, o order, but "merged" when the MountPoint matches a previous
//     entry; the highest priority setting wins for every field, including Location.
//   - Networks are appended in d, y, o order, but "merged" when the interface name matches a previous entry.
//   - DNS are picked from the highest priority where DNS is not empty.
//   - Sysctls are merged like the other maps, but on top of the built-in defaults, and "-key" replaces "key".
//   - CACertificates Files and Certs are uniquely appended in d, y, o order.
func FillDefault(ctx context.Context, y, d, o *limatype.LimaYAML, filePath string, warn bool) {
	instDir := filepath.Dir(filePath)

	existingLimaVersion := ExistingLimaVersion(instDir)

	reflectutil.MergeFields(y, d, o, fieldsNotMergedByReflection...)
	reflectutil.FillNilPointers(y, builtinDefaults())

	// OS has to be resolved before User
	y.OS = new(ResolveOS(y.OS))

	if y.User.Name == nil {
		y.User.Name = new(osutil.LimaUser(ctx, existingLimaVersion, warn, y.OS).Username)
		warn = false
	}
	if y.User.Comment == nil {
		y.User.Comment = new(osutil.LimaUser(ctx, existingLimaVersion, warn, y.OS).Name)
		warn = false
	}
	if y.User.Home == nil {
		y.User.Home = new(osutil.LimaUser(ctx, existingLimaVersion, warn, y.OS).HomeDir)
		warn = false
	}
	if y.User.Shell == nil {
		switch *y.OS {
		case limatype.FREEBSD:
			y.User.Shell = new("/bin/sh")
		case limatype.DARWIN:
			y.User.Shell = new("/bin/zsh")
		case limatype.WINDOWS:
			y.User.Shell = new("cmd.exe")
		default:
			y.User.Shell = new("/bin/bash")
		}
	}
	if y.User.UID == nil {
		uidString := osutil.LimaUser(ctx, existingLimaVersion, warn, y.OS).Uid
		if uid, err := strconv.ParseUint(uidString, 10, 32); err == nil {
			y.User.UID = new(uint32(uid))
		} else {
			// This should never happen; LimaUser() makes sure that .Uid is numeric
			logrus.WithError(err).Warnf("Can't parse `user.uid` %#q", uidString)
			y.User.UID = new(uint32(1000))
		}
		// warn = false
	}

	// fallback to nopasswd
	if y.User.PasswordlessSudo == nil {
		if *y.OS == limatype.DARWIN {
			y.User.PasswordlessSudo = new(false)
		} else {
			y.User.PasswordlessSudo = new(true)
		}
	}
	if out, err := executeGuestTemplate(*y.User.Home, instDir, y.User, y.Param); err == nil {
		y.User.Home = new(out.String())
	} else {
		logrus.WithError(err).Warnf("Couldn't process `user.home` value %#q as a template", *y.User.Home)
	}

	y.Arch = new(ResolveArch(y.Arch))

	for i := range y.Images {
		img := &y.Images[i]
		if img.Arch == "" {
			img.Arch = *y.Arch
		}
		if img.Kernel != nil && img.Kernel.Arch == "" {
			img.Kernel.Arch = img.Arch
		}
		if img.Initrd != nil && img.Initrd.Arch == "" {
			img.Initrd.Arch = img.Arch
		}
	}

	if y.CPUs == nil || *y.CPUs == 0 {
		y.CPUs = new(defaultCPUs())
	}
	if y.Memory == nil || *y.Memory == "" {
		y.Memory = new(defaultMemoryAsString())
	}
	if y.Disk == nil || *y.Disk == "" {
		y.Disk = new(defaultDiskSizeAsString())
	}
	if y.Video.Display == nil || *y.Video.Display == "" {
		y.Video.Display = new("none")
	}

	for i := range y.Firmware.Images {
		f := &y.Firmware.Images[i]
		if f.Arch == "" {
			f.Arch = *y.Arch
		}
	}

	if y.TimeZone == nil {
		y.TimeZone = new(hostTimeZone())
	}

	// The deprecated environment variable LIMA_SSH_OVER_VSOCK takes precedence over .ssh.overVsock
	if envVar := os.Getenv("LIMA_SSH_OVER_VSOCK"); envVar != "" {
		logrus.Warn("The environment variable LIMA_SSH_OVER_VSOCK is deprecated in favor of the YAML field .ssh.overVsock")
		b, err := strconv.ParseBool(envVar)
		if err != nil {
			logrus.WithError(err).Warnf("invalid LIMA_SSH_OVER_VSOCK value %#q", envVar)
		} else {
			logrus.Debugf("Overriding ssh.overVsock from %v to %v via LIMA_SSH_OVER_VSOCK", y.SSH.OverVsock, &b)
			y.SSH.OverVsock = new(b)
		}
	}

	for i := range y.Provision {
		provision := &y.Provision[i]
		if provision.Mode == "" {
			provision.Mode = limatype.ProvisionModeSystem
		}
		if provision.Mode == limatype.ProvisionModeDependency && provision.SkipDefaultDependencyResolution == nil {
			provision.SkipDefaultDependencyResolution = new(false)
		}
		if provision.Mode == limatype.ProvisionModeData {
			if provision.Content == nil {
				provision.Content = new("")
			} else {
				if out, err := executeGuestTemplate(*provision.Content, instDir, y.User, y.Param); err == nil {
					provision.Content = new(out.String())
				} else {
					logrus.WithError(err).Warnf("Couldn't process data content %#q as a template", *provision.Content)
				}
			}
			if provision.Overwrite == nil {
				provision.Overwrite = new(true)
			}
		}
		if provision.Mode == limatype.ProvisionModeYQ {
			if provision.Expression != nil {
				if out, err := executeGuestTemplate(*provision.Expression, instDir, y.User, y.Param); err == nil {
					provision.Expression = new(out.String())
				} else {
					logrus.WithError(err).Warnf("Couldn't process expression %#q as a template", *provision.Expression)
				}
			}
			if provision.Format == nil {
				provision.Format = new("auto")
			}
		}
		if provision.Mode == limatype.ProvisionModeData || provision.Mode == limatype.ProvisionModeYQ {
			if provision.Owner == nil {
				switch *y.OS {
				case limatype.DARWIN, limatype.FREEBSD:
					provision.Owner = new("root:wheel")
				default:
					provision.Owner = new("root:root")
				}
			} else {
				if out, err := executeGuestTemplate(*provision.Owner, instDir, y.User, y.Param); err == nil {
					provision.Owner = new(out.String())
				} else {
					logrus.WithError(err).Warnf("Couldn't process owner %#q as a template", *provision.Owner)
				}
			}
			// Path is required; validation will throw an error when it is nil
			if provision.Path != nil {
				if out, err := executeGuestTemplate(*provision.Path, instDir, y.User, y.Param); err == nil {
					provision.Path = new(out.String())
				} else {
					logrus.WithError(err).Warnf("Couldn't process path %#q as a template", *provision.Path)
				}
			}
			if provision.Permissions == nil {
				provision.Permissions = new("644")
			}
		}
		if provision.Script == nil {
			provision.Script = new("")
		}
		if *provision.Script != "" {
			if out, err := executeGuestTemplate(*provision.Script, instDir, y.User, y.Param); err == nil {
				*provision.Script = out.String()
			} else {
				logrus.WithError(err).Warnf("Couldn't process provisioning script %#q as a template", *provision.Script)
			}
		}
	}

	if y.Containerd.User == nil {
		// nerdctl is a Linux-only container runtime; only default
		// containerd.user=true when the guest OS is Linux. Otherwise
		// downloading the nerdctl archive (~250 MiB) is wasted I/O.
		if *y.OS == limatype.LINUX {
			switch *y.Arch {
			case limatype.X8664, limatype.AARCH64:
				y.Containerd.User = new(true)
			default:
				y.Containerd.User = new(false)
			}
		} else {
			y.Containerd.User = new(false)
		}
	}

	if len(y.Containerd.Archives) == 0 {
		y.Containerd.Archives = defaultContainerdArchives()
	}
	for i := range y.Containerd.Archives {
		f := &y.Containerd.Archives[i]
		if f.Arch == "" {
			f.Arch = *y.Arch
		}
	}

	for i := range y.Probes {
		probe := &y.Probes[i]
		if probe.Mode == "" {
			probe.Mode = limatype.ProbeModeReadiness
		}
		if probe.Description == "" {
			probe.Description = fmt.Sprintf("user probe %d/%d", i+1, len(y.Probes))
		}
		if probe.Script == nil {
			probe.Script = new("")
		}
		if out, err := executeGuestTemplate(*probe.Script, instDir, y.User, y.Param); err == nil {
			probe.Script = new(out.String())
		} else {
			logrus.WithError(err).Warnf("Couldn't process probing script %#q as a template", *probe.Script)
		}
	}

	for i := range y.PortForwards {
		FillPortForwardDefaults(&y.PortForwards[i], instDir, y.User, y.Param)
		// After defaults processing the singular HostPort and GuestPort values should not be used again.
	}

	for i := range y.CopyToHost {
		FillCopyToHostDefaults(&y.CopyToHost[i], instDir, y.User, y.Param)
	}

	networks := make([]limatype.Network, 0, len(d.Networks)+len(y.Networks)+len(o.Networks))
	iface := make(map[string]int)
	for _, nw := range slices.Concat(d.Networks, y.Networks, o.Networks) {
		if i, ok := iface[nw.Interface]; ok {
			if nw.Socket != "" {
				networks[i].Socket = nw.Socket
				networks[i].Lima = ""
			}
			if nw.Lima != "" {
				if nw.Socket != "" {
					// We can't return an error, so just log it, and prefer `lima` over `socket`
					logrus.Errorf("Network %#q has both socket=%#q and lima=%#q fields; ignoring socket",
						nw.Interface, nw.Socket, nw.Lima)
				}
				networks[i].Lima = nw.Lima
				networks[i].Socket = ""
			}
			if nw.MACAddress != "" {
				networks[i].MACAddress = nw.MACAddress
			}
			if nw.Metric != nil {
				networks[i].Metric = nw.Metric
			}
		} else {
			// unnamed network definitions are not combined/overwritten
			if nw.Interface != "" {
				iface[nw.Interface] = len(networks)
			}
			networks = append(networks, nw)
		}
	}
	y.Networks = networks
	for i := range y.Networks {
		nw := &y.Networks[i]
		if nw.MACAddress == "" {
			// every interface in every limayaml file must get its own unique MAC address
			nw.MACAddress = MACAddress(fmt.Sprintf("%s#%d", filePath, i))
		}
		if nw.Interface == "" {
			nw.Interface = "lima" + strconv.Itoa(i)
		}
		if nw.Metric == nil {
			nw.Metric = new(uint32(100))
		}
	}

	// Combine all mounts; entries sharing a MountPoint are merged, and each setting that
	// the higher priority entry defines replaces the one from the lower priority entry.
	// Only works for exact matches; does not normalize case or resolve symlinks.
	mounts := make([]limatype.Mount, 0, len(d.Mounts)+len(y.Mounts)+len(o.Mounts))
	mountPoint := make(map[string]int)
	for _, mount := range slices.Concat(d.Mounts, y.Mounts, o.Mounts) {
		if out, err := executeHostTemplate(mount.Location, instDir, y.Param); err == nil {
			mount.Location = filepath.Clean(out.String())
		} else {
			logrus.WithError(err).Warnf("Couldn't process mount location %#q as a template", mount.Location)
		}
		// Expand a path that begins with `~`. Relative paths are not modified, and rejected by Validate() later.
		if localpathutil.IsTildePath(mount.Location) {
			if location, err := localpathutil.Expand(mount.Location); err == nil {
				mount.Location = location
			} else {
				logrus.WithError(err).Warnf("Couldn't expand location %#q", mount.Location)
			}
		}
		if mount.MountPoint == nil {
			mountLocation := mount.Location
			var err error
			if runtime.GOOS == "windows" {
				if y.VMType != nil && *y.VMType == limatype.WSL2 {
					mountLocation, err = fsutil.TranslateWindowsToWSLPath(mountLocation)
					if err != nil {
						logrus.WithError(err).Warnf("Couldn't convert location %#q into WSL mount target", mount.Location)
						mountLocation = ""
					}
				} else {
					mountLocation, err = fsutil.WindowsSubsystemPath(ctx, mountLocation)
					if err != nil {
						logrus.WithError(err).Warnf("Couldn't convert location %#q into mount target", mount.Location)
					}
				}
			}
			if mountLocation != "" {
				mount.MountPoint = new(mountLocation)
			}
		} else {
			if out, err := executeGuestTemplate(*mount.MountPoint, instDir, y.User, y.Param); err == nil {
				mount.MountPoint = new(out.String())
			} else {
				logrus.WithError(err).Warnf("Couldn't process mount point %#q as a template", *mount.MountPoint)
			}
		}
		if mount.MountPoint == nil {
			// Validate rejects a mount whose mount point could not be defaulted.
			mounts = append(mounts, mount)
			continue
		}
		if i, ok := mountPoint[*mount.MountPoint]; ok {
			if mount.SSHFS.Cache != nil {
				mounts[i].SSHFS.Cache = mount.SSHFS.Cache
			}
			if mount.SSHFS.FollowSymlinks != nil {
				mounts[i].SSHFS.FollowSymlinks = mount.SSHFS.FollowSymlinks
			}
			if mount.SSHFS.SFTPDriver != nil {
				mounts[i].SSHFS.SFTPDriver = mount.SSHFS.SFTPDriver
			}
			if mount.NineP.SecurityModel != nil {
				mounts[i].NineP.SecurityModel = mount.NineP.SecurityModel
			}
			if mount.NineP.ProtocolVersion != nil {
				mounts[i].NineP.ProtocolVersion = mount.NineP.ProtocolVersion
			}
			if mount.NineP.Msize != nil {
				mounts[i].NineP.Msize = mount.NineP.Msize
			}
			if mount.NineP.Cache != nil {
				mounts[i].NineP.Cache = mount.NineP.Cache
			}
			if mount.Virtiofs.QueueSize != nil {
				mounts[i].Virtiofs.QueueSize = mount.Virtiofs.QueueSize
			}
			if mount.Writable != nil {
				mounts[i].Writable = mount.Writable
			}
			if mount.MountPoint != nil {
				mounts[i].MountPoint = mount.MountPoint
			}
			if mount.Location != "" {
				mounts[i].Location = mount.Location
			}
		} else {
			mountPoint[*mount.MountPoint] = len(mounts)
			mounts = append(mounts, mount)
		}
	}
	y.Mounts = mounts

	for i := range y.Mounts {
		mount := &y.Mounts[i]
		if mount.SSHFS.Cache == nil {
			mount.SSHFS.Cache = new(true)
		}
		if mount.SSHFS.FollowSymlinks == nil {
			mount.SSHFS.FollowSymlinks = new(false)
		}
		if mount.SSHFS.SFTPDriver == nil {
			mount.SSHFS.SFTPDriver = new(limatype.SFTPDriver)
		}
		if mount.NineP.SecurityModel == nil {
			mounts[i].NineP.SecurityModel = new(Default9pSecurityModel)
		}
		if mount.NineP.ProtocolVersion == nil {
			mounts[i].NineP.ProtocolVersion = new(Default9pProtocolVersion)
		}
		if mount.NineP.Msize == nil {
			mounts[i].NineP.Msize = new(Default9pMsize)
		}
		if mount.Writable == nil {
			mount.Writable = new(false)
		}
		if mount.NineP.Cache == nil {
			if *mount.Writable {
				mounts[i].NineP.Cache = new(Default9pCacheForRW)
			} else {
				mounts[i].NineP.Cache = new(Default9pCacheForRO)
			}
		}
	}

	// Note: DNS lists are not combined; highest priority setting is picked
	if len(y.DNS) == 0 {
		y.DNS = d.DNS
	}
	if len(o.DNS) > 0 {
		y.DNS = o.DNS
	}

	sysctls := make(map[string]*string)
	if *y.OS == limatype.LINUX {
		// The values recommended by kind:
		// https://kind.sigs.k8s.io/docs/user/known-issues/#pod-errors-due-to-too-many-open-files
		sysctls["fs.inotify.max_user_watches"] = new("524288")
		sysctls["fs.inotify.max_user_instances"] = new("512")
		// For rootless containers ("-": ignored by kernels that do not have the key)
		sysctls["-kernel.unprivileged_userns_clone"] = new("1")
		// Keep port 22 privileged so that non-root users cannot bind a fake sshd.
		sysctls["net.ipv4.ip_unprivileged_port_start"] = new("23")
		sysctls["net.ipv4.ping_group_range"] = new("0 2147483647")
	}
	// The builtin defaults are set even when the user specifies sysctls, so that setting
	// one key does not drop the others, e.g. those needed by rootless containers.
	mergeSysctls(sysctls, d.Sysctls)
	mergeSysctls(sysctls, y.Sysctls)
	mergeSysctls(sysctls, o.Sysctls)
	y.Sysctls = sysctls

	y.CACertificates.Files = unique(slices.Concat(d.CACertificates.Files, y.CACertificates.Files, o.CACertificates.Files))
	y.CACertificates.Certs = unique(slices.Concat(d.CACertificates.Certs, y.CACertificates.Certs, o.CACertificates.Certs))

	fixUpForPlainMode(y)
}

// ExistingLimaVersion returns the version that created the instance, the empty string
// for instances created before Lima v0.20 (which have no recorded version), or the
// current version when the instance doesn't exist yet.
func ExistingLimaVersion(instDir string) string {
	if !IsExistingInstanceDir(instDir) {
		return version.Version
	}

	limaVersionFile := filepath.Join(instDir, filenames.LimaVersion)
	b, err := os.ReadFile(limaVersionFile)
	switch {
	case err == nil:
		return strings.TrimSpace(string(b))
	case errors.Is(err, os.ErrNotExist):
		// Instances created before Lima v0.20 have no version file. versionutil treats
		// the empty string as older than any release.
		return ""
	default:
		logrus.WithError(err).Warnf("Failed to read %#q", limaVersionFile)
		return version.Version
	}
}

// mergeSysctls copies src into dst. The "-" prefix only tells sysctl to ignore a failure,
// so "-key" and "key" name the same kernel parameter, and one replaces the other.
// A null value is kept, so that the key stays removed when the filled YAML is loaded again.
func mergeSysctls(dst, src map[string]*string) {
	// Sorted, so that "key" always wins when src has both.
	for _, key := range slices.Sorted(maps.Keys(src)) {
		name := strings.TrimPrefix(key, "-")
		delete(dst, name)
		delete(dst, "-"+name)
		dst[key] = src[key]
	}
}

func fixUpForPlainMode(y *limatype.LimaYAML) {
	if !*y.Plain {
		return
	}
	deleteNonStaticPortForwards(&y.PortForwards)
	y.Mounts = nil
	y.Containerd.System = new(false)
	y.Containerd.User = new(false)
	y.TimeZone = new("")
	y.Sysctls = nil
}

// deleteNonStaticPortForwards removes all non-static port forwarding rules in case of Plain mode.
func deleteNonStaticPortForwards(portForwards *[]limatype.PortForward) {
	staticPortForwards := make([]limatype.PortForward, 0, len(*portForwards))
	for _, rule := range *portForwards {
		if rule.Static {
			staticPortForwards = append(staticPortForwards, rule)
		}
	}
	*portForwards = staticPortForwards
}

func executeGuestTemplate(format, instDir string, user limatype.User, param map[string]string) (bytes.Buffer, error) {
	tmpl, err := template.New("").Parse(format)
	if err == nil {
		name := filepath.Base(instDir)
		data := map[string]any{
			"Name":     name,
			"Hostname": hostname.FromInstName(name), // TODO: support customization
			"UID":      *user.UID,
			"User":     *user.Name,
			"Home":     *user.Home,
			"Param":    param,
		}
		var out bytes.Buffer
		err = tmpl.Execute(&out, data)
		if err == nil {
			return out, nil
		}
	}
	return bytes.Buffer{}, err
}

func executeHostTemplate(format, instDir string, param map[string]string) (bytes.Buffer, error) {
	tmpl, err := template.New("").Parse(format)
	if err == nil {
		limaHome, _ := dirnames.LimaDir()
		globalTempDir := "/tmp"
		if runtime.GOOS == "windows" {
			// On Windows the global temp directory "%SystemRoot%\Temp" (normally "C:\Windows\Temp")
			// is not writable by regular users.
			globalTempDir = os.TempDir()
		}
		data := map[string]any{
			"Dir":  instDir,
			"Name": filepath.Base(instDir),
			// TODO: add hostname fields for the host and the guest
			"UID":           currentUser.Uid,
			"User":          currentUser.Username,
			"Home":          userHomeDir,
			"Param":         param,
			"GlobalTempDir": globalTempDir,
			"TempDir":       os.TempDir(),

			"Instance": filepath.Base(instDir), // DEPRECATED, use `{{.Name}}`
			"LimaHome": limaHome,               // DEPRECATED, use `{{.Dir}}` instead of `{{.LimaHome}}/{{.Instance}}`
		}
		var out bytes.Buffer
		err = tmpl.Execute(&out, data)
		if err == nil {
			return out, nil
		}
	}
	return bytes.Buffer{}, err
}

func FillPortForwardDefaults(rule *limatype.PortForward, instDir string, user limatype.User, param map[string]string) {
	if rule.Proto == "" {
		rule.Proto = limatype.ProtoAny
	}
	if rule.GuestIP == nil {
		if rule.GuestIPMustBeZero != nil && *rule.GuestIPMustBeZero {
			rule.GuestIP = net.IPv4zero
		} else {
			rule.GuestIP = IPv4loopback1
		}
	}
	if rule.GuestIPMustBeZero == nil {
		rule.GuestIPMustBeZero = new(rule.GuestIP.Equal(net.IPv4zero))
	}
	if rule.HostIP == nil {
		rule.HostIP = IPv4loopback1
	}
	if rule.GuestPortRange[0] == 0 && rule.GuestPortRange[1] == 0 {
		if rule.GuestPort == 0 {
			rule.GuestPortRange[0] = 1
			rule.GuestPortRange[1] = 65535
		} else {
			rule.GuestPortRange[0] = rule.GuestPort
			rule.GuestPortRange[1] = rule.GuestPort
		}
	}
	if rule.GuestSocket != "" {
		if out, err := executeGuestTemplate(rule.GuestSocket, instDir, user, param); err == nil {
			rule.GuestSocket = out.String()
		} else {
			logrus.WithError(err).Warnf("Couldn't process guestSocket %#q as a template", rule.GuestSocket)
		}
	}
	if rule.HostSocket != "" {
		if out, err := executeHostTemplate(rule.HostSocket, instDir, param); err == nil {
			rule.HostSocket = out.String()
		} else {
			logrus.WithError(err).Warnf("Couldn't process hostSocket %#q as a template", rule.HostSocket)
		}
		if !filepath.IsAbs(rule.HostSocket) {
			rule.HostSocket = filepath.Join(instDir, filenames.SocketDir, rule.HostSocket)
		}
	} else if rule.HostPortRange[0] == 0 && rule.HostPortRange[1] == 0 {
		if rule.HostPort == 0 {
			rule.HostPortRange = rule.GuestPortRange
		} else {
			rule.HostPortRange[0] = rule.HostPort
			rule.HostPortRange[1] = rule.HostPort
		}
	}
}

func FillCopyToHostDefaults(rule *limatype.CopyToHost, instDir string, user limatype.User, param map[string]string) {
	if rule.GuestFile != "" {
		if out, err := executeGuestTemplate(rule.GuestFile, instDir, user, param); err == nil {
			rule.GuestFile = out.String()
		} else {
			logrus.WithError(err).Warnf("Couldn't process guest %#q as a template", rule.GuestFile)
		}
	}
	if rule.HostFile != "" {
		if out, err := executeHostTemplate(rule.HostFile, instDir, param); err == nil {
			rule.HostFile = out.String()
		} else {
			logrus.WithError(err).Warnf("Couldn't process host %#q as a template", rule.HostFile)
		}
	}
}

func IsExistingInstanceDir(dir string) bool {
	// existence of "lima.yaml" does not signify existence of the instance,
	// because the file is created during the initialization of the instance.
	for _, f := range []string{
		filenames.HostAgentStdoutLog, filenames.HostAgentStderrLog,
		filenames.VzIdentifier, filenames.Image, filenames.Disk, filenames.BaseDiskLegacy, filenames.DiffDiskLegacy, filenames.CIDataISO,
	} {
		file := filepath.Join(dir, f)
		if _, err := os.Lstat(file); !errors.Is(err, os.ErrNotExist) {
			return true
		}
	}
	return false
}

func ResolveOS(s *string) limatype.OS {
	if s == nil || *s == "" || *s == "default" {
		return limatype.NewOS("linux")
	}
	return *s
}

func ResolveArch(s *string) limatype.Arch {
	if s == nil || *s == "" || *s == "default" {
		return limatype.NewArch(runtime.GOARCH)
	}
	return *s
}

func unique(s []string) []string {
	keys := make(map[string]bool)
	list := []string{}
	for _, entry := range s {
		if _, found := keys[entry]; !found {
			keys[entry] = true
			list = append(list, entry)
		}
	}
	return list
}
