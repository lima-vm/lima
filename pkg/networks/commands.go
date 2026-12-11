// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package networks

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/lima-vm/lima/v2/pkg/limatype/dirnames"
	"github.com/lima-vm/lima/v2/pkg/osutil"
	"github.com/lima-vm/lima/v2/pkg/usrlocal"
)

const (
	SocketVMNet       = "socket_vmnet"
	LimaPrivilegedNet = "lima-privileged-net"

	// maxIfNameLen is the longest name the kernel accepts for a network
	// interface (IFNAMSIZ-1). Both the bridge and the tap names below have to fit
	// into it; Validate() rejects network names that would overflow the bridge.
	maxIfNameLen = 15
	// bridgePrefix is prepended to the network name to name the bridge that
	// lima-privileged-net creates for "shared" and "host" networks.
	bridgePrefix = "lima-"
	// tapPrefix starts every name TapName generates, followed by the owner's uid
	// and a hash, packed into a fixed-width base-36 field; see TapName.
	tapPrefix = "lt"
	// tapDigits is the number of base-36 digits that follow tapPrefix. 13 digits
	// hold any uint64, so the uid and the hash both fit at their full width.
	tapDigits = maxIfNameLen - len(tapPrefix)

	// privilegedSubdir is the libexec/lima subdirectory reserved for the helpers
	// that run with elevated privileges.
	privilegedSubdir = "privileged"

	// UsernetDaemonPrefix is the file name prefix of the usernet daemon plugins
	// in libexec/lima, which can serve a "user-v2" network in place of `limactl usernet`.
	UsernetDaemonPrefix = "lima-usernet-"
)

var (
	usernetDaemonNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

	// libexecLima is a variable so that tests can replace it.
	libexecLima = usrlocal.LibexecLima
)

// RequiredDaemons returns the privileged helpers needed by the non-usernet
// networks on this host: socket_vmnet on macOS, lima-privileged-net on Linux.
// Everything else in this package is generic over the daemon name.
func RequiredDaemons() []string {
	switch runtime.GOOS {
	case "darwin":
		return []string{SocketVMNet}
	case "linux":
		return []string{LimaPrivilegedNet}
	default:
		return nil
	}
}

// Commands in `sudoers` cannot use quotes, so all arguments are printed via "%s"
// and not "%q". cfg.Paths.* entries must not include any whitespace!

func (c *Config) Check(name string) error {
	if _, ok := c.Networks[name]; ok {
		return nil
	}
	return fmt.Errorf("network %#q is not defined", name)
}

// Usernet returns true if the mode of given network is ModeUserV2.
func (c *Config) Usernet(name string) (bool, error) {
	if nw, ok := c.Networks[name]; ok {
		return nw.Mode == ModeUserV2, nil
	}
	return false, fmt.Errorf("network %#q is not defined", name)
}

// DaemonPath returns the daemon path.
func (c *Config) DaemonPath(daemon string) (string, error) {
	switch daemon {
	case SocketVMNet:
		return c.Paths.SocketVMNet, nil
	case LimaPrivilegedNet:
		return limaPrivilegedNetPath()
	default:
		return "", fmt.Errorf("unknown daemon type %#q", daemon)
	}
}

// UsernetDaemon returns the validated path of the external daemon serving the
// given "user-v2" network, or "" when the network is served by `limactl usernet`.
func (c *Config) UsernetDaemon(name string) (string, error) {
	nw, ok := c.Networks[name]
	if !ok {
		return "", fmt.Errorf("network %q is not defined", name)
	}
	if nw.Daemon == "" {
		return "", nil
	}
	if nw.Mode != ModeUserV2 {
		return "", fmt.Errorf("network %q: field `daemon` is only supported for mode %q", name, ModeUserV2)
	}
	path, err := usernetDaemonPath(nw.Daemon)
	if err != nil {
		return "", fmt.Errorf("network %q: field `daemon`: %w", name, err)
	}
	if err := validateExecutablePath(path); err != nil {
		return "", fmt.Errorf("network %q: field `daemon`: %w", name, err)
	}
	return path, nil
}

// usernetDaemonPath returns the path of the usernet daemon plugin
// <PREFIX>/libexec/lima/lima-usernet-<daemon>.
func usernetDaemonPath(daemon string) (string, error) {
	if !usernetDaemonNameRe.MatchString(daemon) {
		return "", fmt.Errorf("%q is not a valid plugin name; it must match %s", daemon, usernetDaemonNameRe)
	}
	dirs, err := libexecLima()
	if err != nil {
		return "", err
	}
	file := UsernetDaemonPrefix + daemon
	for _, dir := range dirs {
		p := filepath.Join(dir, file)
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("%w: %q not found in %v", fs.ErrNotExist, file, dirs)
}

// IsDaemonInstalled checks whether the daemon is installed.
func (c *Config) IsDaemonInstalled(daemon string) (bool, error) {
	p, err := c.DaemonPath(daemon)
	if err != nil {
		return false, err
	}
	if p == "" {
		return false, nil
	}
	if _, err := exec.LookPath(p); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// Sock returns a socket_vmnet socket.
func (c *Config) Sock(name string) string {
	return filepath.Join(c.Paths.VarRun, fmt.Sprintf("socket_vmnet.%s", name))
}

func (c *Config) PIDFile(name, daemon string) string {
	return filepath.Join(c.Paths.VarRun, fmt.Sprintf("%s_%s.pid", name, daemon))
}

func (c *Config) LogFile(name, daemon, stream string) string {
	networksDir, _ := dirnames.LimaNetworksDir()
	return filepath.Join(networksDir, fmt.Sprintf("%s_%s.%s.log", name, daemon, stream))
}

func (c *Config) User(daemon string) (osutil.User, error) {
	if ok, _ := c.IsDaemonInstalled(daemon); !ok {
		daemonPath, _ := c.DaemonPath(daemon)
		return osutil.User{}, fmt.Errorf("daemon %#q (path=%#q) is not available", daemon, daemonPath)
	}
	switch daemon {
	case SocketVMNet, LimaPrivilegedNet:
		return osutil.LookupUser("root")
	}
	return osutil.User{}, fmt.Errorf("daemon %#q not defined", daemon)
}

func (c *Config) MkdirCmd() string {
	return fmt.Sprintf("/bin/mkdir -m 775 -p %s", c.Paths.VarRun)
}

func (c *Config) StartCmd(name, daemon string) string {
	if ok, _ := c.IsDaemonInstalled(daemon); !ok {
		panic(fmt.Errorf("daemon %#q is not available", daemon))
	}
	return c.startCmd(name, daemon, c.daemonPath(daemon))
}

// startCmd renders the command line from an already resolved daemon path, so that
// the rendering can be tested on a host where the daemon is not installed.
func (c *Config) startCmd(name, daemon, daemonPath string) string {
	nw := c.Networks[name]
	var cmd string
	switch daemon {
	case SocketVMNet:
		// sudo lets the caller merge adjacent words into one argument, so the
		// free-form --pidfile must not precede, and thereby swallow, the pinned options.
		cmd = fmt.Sprintf("%s --socket-group=%s --vmnet-mode=%s", daemonPath, c.Group, nw.Mode)
		switch nw.Mode {
		case ModeBridged:
			cmd += fmt.Sprintf(" --vmnet-interface=%s", nw.Interface)
		case ModeHost, ModeShared:
			cmd += fmt.Sprintf(" --vmnet-gateway=%s --vmnet-dhcp-end=%s --vmnet-mask=%s",
				nw.Gateway, nw.DHCPEnd, nw.NetMask)
		}
		cmd += fmt.Sprintf(" --pidfile=%s %s", c.PIDFile(name, SocketVMNet), c.Sock(name))
	case LimaPrivilegedNet:
		cmd = fmt.Sprintf("%s start --pidfile=%s --mode=%s --bridge=%s",
			daemonPath, c.PIDFile(name, LimaPrivilegedNet), nw.Mode, c.BridgeName(name))
		if nw.Mode != ModeBridged {
			cmd += fmt.Sprintf(" --gateway=%s --dhcp-end=%s --netmask=%s",
				nw.Gateway, nw.DHCPEnd, nw.NetMask)
		}
	default:
		panic(fmt.Errorf("unexpected daemon %#q", daemon))
	}
	return cmd
}

// daemonPath panics instead of returning an error because the command renderers
// below interpolate the result into a root command line, where an empty path
// would silently turn the first argument into the program to run.
func (c *Config) daemonPath(daemon string) string {
	path, err := c.DaemonPath(daemon)
	if err != nil {
		panic(fmt.Errorf("failed to get the path of daemon %#q: %w", daemon, err))
	}
	return path
}

func (c *Config) StopCmd(name, daemon string) string {
	var daemonPath string
	if daemon == LimaPrivilegedNet {
		daemonPath = c.daemonPath(daemon)
	}
	return c.stopCmd(name, daemon, daemonPath)
}

// stopCmd renders the command line from an already resolved daemon path, like startCmd.
func (c *Config) stopCmd(name, daemon, daemonPath string) string {
	if daemon == LimaPrivilegedNet {
		// Not `pkill -F`, which signals whichever process has the PID by now when
		// the daemon died without removing its PID file.
		return fmt.Sprintf("%s stop --pidfile=%s", daemonPath, c.PIDFile(name, daemon))
	}
	// One word, so that the caller cannot pass "-F <pidfile>" as a single argument,
	// which pkill reads as the relative path " <pidfile>".
	return fmt.Sprintf("/usr/bin/pkill -F%s", c.PIDFile(name, daemon))
}

// IsManagedBridge reports whether the interface is a bridge created by
// lima-privileged-net.
func IsManagedBridge(name string) bool {
	return strings.HasPrefix(name, bridgePrefix)
}

var tapNameRegex = regexp.MustCompile(fmt.Sprintf(`^%s[0-9a-z]{%d}$`, regexp.QuoteMeta(tapPrefix), tapDigits))

// IsTapName reports whether the interface name could have been generated by
// TapName, i.e. whether the interface belongs to Lima.
func IsTapName(name string) bool {
	return tapNameRegex.MatchString(name)
}

// BridgeName returns the bridge that the instances of a network are attached to:
// the pre-existing bridge named by `interface` for "bridged" networks, and the
// Lima-managed "lima-<name>" bridge otherwise.
func (c *Config) BridgeName(name string) string {
	if nw := c.Networks[name]; nw.Mode == ModeBridged {
		return nw.Interface
	}
	return bridgePrefix + name
}

// TapCmd returns the command creating the tap device that connects an instance
// to the bridge of a network. The device is named by lima-privileged-net, not
// here, so that it can only ever belong to the calling user; see TapName.
func (c *Config) TapCmd(instName, netName string) string {
	return c.tapCmd(c.daemonPath(LimaPrivilegedNet), netName, instName)
}

// tapCmdPattern returns the sudoers entry authorizing TapCmd for every instance
// on a network. The instance ID is the only wildcard, but "*" also matches
// whitespace, so an attacker could otherwise smuggle extra words - including a
// second --bridge flag - ahead of it. The pinned "--" that tapCmd renders stops
// lima-privileged-net's flag parsing first, so every smuggled word lands as a
// positional argument and is rejected as surplus. That relies on the helper
// rejecting arguments with whitespace, which could otherwise hide the "--".
func (c *Config) tapCmdPattern(daemonPath, netName string) string {
	return c.tapCmd(daemonPath, netName, "*")
}

func (c *Config) tapCmd(daemonPath, netName, instArg string) string {
	return fmt.Sprintf("%s tap --bridge=%s --network=%s -- %s", daemonPath, c.BridgeName(netName), netName, instArg)
}

// TapName returns the name of the tap device connecting an instance to a
// network: tapPrefix followed by the owner's uid and 32 bits of a hash of the
// instance ID and network name, packed into a single uint64 and rendered as
// tapDigits base-36 digits. The uid is kept in clear rather than folded into
// the hash, so that two different uids can never produce the same name, closing
// the gap a truncated hash alone would leave; packing it into a fixed-width
// field rather than a variable-length prefix keeps the hash at its full width
// for large uids too. lima-privileged-net derives the name the same way, from
// the uid that sudo reports, so a tap device may only ever be used by its owner,
// and no member of the sudoers group can create, and thereby deny, another
// member's device.
func TapName(uid int, instName, netName string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%d/%s/%s", uid, instName, netName))
	packed := uint64(uint32(uid))<<32 | uint64(binary.BigEndian.Uint32(sum[:4]))
	digits := strconv.FormatUint(packed, 36)
	return tapPrefix + strings.Repeat("0", tapDigits-len(digits)) + digits
}

// InstanceID returns the identity passed to TapName and TapCmd for an instance,
// derived from its directory so that same-named instances in different LIMA_HOMEs don't share a tap.
func InstanceID(instDir string) string {
	sum := sha256.Sum256([]byte(instDir))
	return hex.EncodeToString(sum[:8])
}
