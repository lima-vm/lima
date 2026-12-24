// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package fakecloudinit

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"

	"github.com/lima-vm/lima/v2/pkg/cidata/cloudinittypes"
)

// systemdRunning reports whether systemd is the init (sd_booted(3)).
// Without systemd (`guestInit: lima`), this package also does what systemd and systemd-logind do otherwise.
func systemdRunning() bool {
	_, err := os.Stat("/run/systemd/system")
	return err == nil
}

// prepareSystem sets up the machine ID and the SSH host keys, which systemd and cloud-init set up otherwise.
func prepareSystem(ctx context.Context) error {
	var errs []error
	if !systemdRunning() {
		if err := setupMachineID(); err != nil {
			errs = append(errs, fmt.Errorf("failed to set up the machine ID: %w", err))
		}
	}
	if err := generateSSHHostKeys(ctx); err != nil {
		errs = append(errs, fmt.Errorf("failed to generate the SSH host keys: %w", err))
	}
	return errors.Join(errs...)
}

var machineIDRegexp = regexp.MustCompile(`^[0-9a-f]{32}\n?$`)

// setupMachineID writes a random machine ID, as cloud images ship an empty /etc/machine-id,
// which systemd fills on the first boot.
func setupMachineID() error {
	const path = "/etc/machine-id"
	if b, err := os.ReadFile(path); err == nil && machineIDRegexp.Match(b) {
		return nil
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(hex.EncodeToString(id)+"\n"), 0o444)
}

// generateSSHHostKeys generates the missing SSH host keys. RSA is not generated, as it takes
// more than half a second, and the SSH client of the host prefers ed25519 anyway.
func generateSSHHostKeys(ctx context.Context) error {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		return nil
	}
	for _, keyType := range []string{"ed25519", "ecdsa"} {
		key := "/etc/ssh/ssh_host_" + keyType + "_key"
		if _, err := os.Stat(key); err == nil {
			continue
		}
		if err := run(ctx, "ssh-keygen", "-q", "-t", keyType, "-N", "", "-f", key); err != nil {
			return err
		}
	}
	return nil
}

func setLocalHostname(_ context.Context, hostname string) error {
	if err := unix.Sethostname([]byte(hostname)); err != nil {
		return err
	}
	return addHostsEntry(hostname)
}

// addHostsEntry adds "127.0.1.1 hostname" to /etc/hosts, unless the hostname is there already.
func addHostsEntry(hostname string) error {
	const path = "/etc/hosts"
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	scanner := bufio.NewScanner(bytes.NewReader(b))
	for scanner.Scan() {
		line, _, _ := strings.Cut(scanner.Text(), "#")
		fields := strings.Fields(line)
		if len(fields) > 1 && slices.Contains(fields[1:], hostname) {
			return nil
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	if len(b) > 0 && b[len(b)-1] != '\n' {
		_, _ = f.WriteString("\n")
	}
	if _, err := fmt.Fprintf(f, "127.0.1.1 %s\n", hostname); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// growpart grows the root partition and its filesystem to the size of the disk.
func growpart(ctx context.Context, gp *cloudinittypes.Growpart) error {
	if gp.Mode == "off" || gp.Mode == "false" {
		return nil
	}
	for _, dev := range gp.Devices {
		if dev != "/" {
			logrus.Warnf("growpart: only \"/\" is supported, skipping %#q", dev)
			continue
		}
		if err := growRoot(ctx); err != nil {
			return err
		}
	}
	return nil
}

func growRoot(ctx context.Context) error {
	rootDev, rootFSType, err := rootMount()
	if err != nil {
		return err
	}
	partSys, err := filepath.EvalSymlinks(filepath.Join("/sys/class/block", filepath.Base(rootDev)))
	if err != nil {
		return err
	}
	partNum, err := readSysUint(filepath.Join(partSys, "partition"))
	if err != nil {
		// Not a partition (e.g., the whole disk is the filesystem)
		return nil //nolint:nilerr // nothing to grow
	}
	diskSys := filepath.Dir(partSys)
	diskSize, err := readSysUint(filepath.Join(diskSys, "size"))
	if err != nil {
		return err
	}
	partStart, err := readSysUint(filepath.Join(partSys, "start"))
	if err != nil {
		return err
	}
	partSize, err := readSysUint(filepath.Join(partSys, "size"))
	if err != nil {
		return err
	}
	// growpart takes more than a second even when there is nothing to do, so it only runs when the
	// space after the partition is more than 2 MiB (4096 sectors). A grown partition leaves up to
	// 1 MiB for alignment and the GPT backup header.
	if diskSize < partStart+partSize+4096 {
		return nil
	}
	if _, err := exec.LookPath("growpart"); err != nil {
		logrus.Warn("growpart is not installed; the root partition is not grown")
		return nil
	}
	disk := "/dev/" + filepath.Base(diskSys)
	if err := run(ctx, "growpart", disk, strconv.FormatUint(partNum, 10)); err != nil {
		return err
	}
	switch rootFSType {
	case "ext4":
		return run(ctx, "resize2fs", rootDev)
	case "xfs":
		return run(ctx, "xfs_growfs", "/")
	default:
		logrus.Warnf("growpart: resizing %#q filesystems is not supported", rootFSType)
		return nil
	}
}

// rootMount returns the device and the filesystem type of "/".
func rootMount() (dev, fsType string, err error) {
	b, err := os.ReadFile("/proc/self/mounts")
	if err != nil {
		return "", "", err
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[1] == "/" && strings.HasPrefix(fields[0], "/dev/") {
			dev, fsType = fields[0], fields[2]
		}
	}
	if dev == "" {
		return "", "", errors.New("the device of / is not found in /proc/self/mounts")
	}
	return dev, fsType, nil
}

func readSysUint(path string) (uint64, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
}

// mountFSTabEntry mounts a filesystem based on the given fstab entry.
// The entries are not written to /etc/fstab.
func mountFSTabEntry(ctx context.Context, m []string) error {
	if len(m) < 3 {
		return fmt.Errorf("invalid fstab entry: expected at least 3 fields, got %d: %v", len(m), m)
	}
	src, dst, fsType := m[0], m[1], m[2]
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	args := []string{"-t", fsType}
	if len(m) >= 4 && m[3] != "" && m[3] != "defaults" {
		args = append(args, "-o", m[3])
	}
	return run(ctx, "mount", append(args, src, dst)...)
}

func setTimezone(_ context.Context, timezone string) error {
	zoneinfo := filepath.Join("/usr/share/zoneinfo", timezone)
	if _, err := os.Stat(zoneinfo); err != nil {
		return fmt.Errorf("unknown timezone %#q: %w", timezone, err)
	}
	if err := os.Remove("/etc/localtime"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Symlink(zoneinfo, "/etc/localtime"); err != nil {
		return err
	}
	return os.WriteFile("/etc/timezone", []byte(timezone+"\n"), 0o644)
}

// createUser creates the user, unless it exists already, and installs its SSH authorized keys.
func createUser(ctx context.Context, u *cloudinittypes.User, _ string) error {
	if u.Name == "" {
		return errors.New("name is required")
	}
	if _, err := user.Lookup(u.Name); err != nil {
		if _, ok := errors.AsType[user.UnknownUserError](err); !ok {
			return err
		}
		args := []string{"-m"}
		if u.UID != "" {
			args = append(args, "-u", u.UID)
		}
		if u.Gecos != "" {
			args = append(args, "-c", u.Gecos)
		}
		if u.Homedir != "" {
			args = append(args, "-d", u.Homedir)
		}
		if u.Shell != "" {
			args = append(args, "-s", u.Shell)
		}
		if err := run(ctx, "useradd", append(args, u.Name)...); err != nil {
			return err
		}
		// useradd sets the password to "!", which sshd without PAM (as started by Lima's init)
		// treats as a locked account, refusing the public key authentication too.
		// "*" does not allow logging in with a password either.
		if err := run(ctx, "usermod", "-p", "*", u.Name); err != nil {
			return err
		}
		if u.Sudo != "" {
			if err := writeSudoers(u.Name, u.Sudo); err != nil {
				return err
			}
		}
	}
	sysUser, err := user.Lookup(u.Name)
	if err != nil {
		return err
	}
	uid, err := strconv.Atoi(sysUser.Uid)
	if err != nil {
		return err
	}
	gid, err := strconv.Atoi(sysUser.Gid)
	if err != nil {
		return err
	}
	dotSSH := filepath.Join(sysUser.HomeDir, ".ssh")
	authorizedKeys := filepath.Join(dotSSH, "authorized_keys")
	if err := os.MkdirAll(dotSSH, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(authorizedKeys, []byte(strings.Join(u.SSHAuthorizedKeys, "\n")+"\n"), 0o600); err != nil {
		return err
	}
	for _, f := range []string{dotSSH, authorizedKeys} {
		if err := os.Chown(f, uid, gid); err != nil {
			return err
		}
	}
	if !systemdRunning() {
		// XDG_RUNTIME_DIR, which systemd-logind creates otherwise.
		// boot.sh passes it to the provisioning scripts with `mode: user`.
		if err := os.MkdirAll("/run/user", 0o755); err != nil {
			return err
		}
		runtimeDir := filepath.Join("/run/user", sysUser.Uid)
		if err := os.Mkdir(runtimeDir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		if err := os.Chown(runtimeDir, uid, gid); err != nil {
			return err
		}
	}
	return nil
}

func setResolvConf(_ context.Context, resolvConf *cloudinittypes.ResolvConf) error {
	return WriteResolvConf(resolvConf.Nameservers)
}

// WriteResolvConf writes the nameservers to /etc/resolv.conf. When /etc/resolv.conf is a symlink
// (e.g., to /run/systemd/resolve/stub-resolv.conf), the target is written instead, so that the
// root disk is not modified.
func WriteResolvConf(nameservers []string) error {
	var sb strings.Builder
	for _, ns := range nameservers {
		fmt.Fprintf(&sb, "nameserver %s\n", ns)
	}
	path := "/etc/resolv.conf"
	if target, err := os.Readlink(path); err == nil {
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		path = target
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, unix.EINVAL) {
		return err
	}
	return os.WriteFile(path, []byte(sb.String()), 0o644)
}

// setCACerts installs the trusted CA certificates.
func setCACerts(ctx context.Context, caCerts *cloudinittypes.CACerts) error {
	if caCerts.RemoveDefaults {
		logrus.Warn("ca_certs.remove_defaults is not implemented")
	}
	if len(caCerts.Trusted) == 0 {
		return nil
	}
	// Debian, Ubuntu, and Alpine use update-ca-certificates; Fedora and openSUSE use update-ca-trust.
	dir, update := "/usr/local/share/ca-certificates", []string{"update-ca-certificates"}
	if _, err := exec.LookPath(update[0]); err != nil {
		dir, update = "/etc/pki/ca-trust/source/anchors", []string{"update-ca-trust", "extract"}
		if _, err := exec.LookPath(update[0]); err != nil {
			return errors.New("neither update-ca-certificates nor update-ca-trust is installed")
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	changed := false
	for i, cert := range caCerts.Trusted {
		path := filepath.Join(dir, fmt.Sprintf("lima-%d.crt", i))
		if old, err := os.ReadFile(path); err == nil && string(old) == cert {
			continue
		}
		if err := os.WriteFile(path, []byte(cert), 0o644); err != nil {
			return err
		}
		changed = true
	}
	// Updating the bundle takes time, and the certificates are kept on the disk across boots.
	if !changed {
		return nil
	}
	return run(ctx, update[0], update[1:]...)
}

// runBootCmd runs the bootcmd entries with sh, as cloud-init does.
func runBootCmd(ctx context.Context, cmds []string, out io.Writer) error {
	var errs []error
	for i, c := range cmds {
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", c)
		cmd.Stdout = out
		cmd.Stderr = out
		logrus.Infof("Executing bootcmd[%d]", i)
		logrus.Debugf("bootcmd[%d]: %q", i, c)
		if err := cmd.Run(); err != nil {
			errs = append(errs, fmt.Errorf("failed to execute bootcmd[%d]: %w", i, err))
		}
	}
	return errors.Join(errs...)
}

func run(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	logrus.Infof("Executing command: %v", cmd.Args)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to execute command %v: %w (output=%#q)", cmd.Args, err, output)
	}
	return nil
}
