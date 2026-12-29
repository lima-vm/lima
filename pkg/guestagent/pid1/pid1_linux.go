// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package pid1

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"

	"github.com/lima-vm/lima/v2/pkg/guestagent/fakecloudinit"
)

// Run runs the init. It does not return.
func Run() {
	os.Setenv("PATH", "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	logrus.SetOutput(os.Stderr)
	logrus.SetFormatter(uptimeFormatter{})
	i := &initProcess{ready: make(chan struct{})}
	if err := i.boot(context.Background()); err != nil {
		logf("boot failed: %v", err)
		i.poweroff()
	}
	i.serve()
}

type initProcess struct {
	env   map[string]string
	ready chan struct{}
	once  sync.Once
}

// logf writes to the console, with the uptime so that the boot timeline can be measured.
func logf(format string, args ...any) {
	logPrefixed("lima-init", fmt.Sprintf(format, args...))
}

func logPrefixed(prefix, msg string) {
	fmt.Fprint(os.Stderr, formatLine(prefix, msg))
}

func formatLine(prefix, msg string) string {
	uptime := "?"
	if b, err := os.ReadFile("/proc/uptime"); err == nil {
		uptime, _, _ = strings.Cut(string(b), " ")
	}
	return fmt.Sprintf("%s[%ss]: %s\n", prefix, uptime, msg)
}

// uptimeFormatter formats the logrus messages (e.g., of fakecloudinit) like logf.
type uptimeFormatter struct{}

func (uptimeFormatter) Format(e *logrus.Entry) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString(e.Message)
	if e.Level <= logrus.WarnLevel {
		fmt.Fprintf(&b, " (%s)", e.Level)
	}
	for k, v := range e.Data {
		fmt.Fprintf(&b, " %s=%v", k, v)
	}
	return []byte(formatLine("lima-init", b.String())), nil
}

// uptimeWriter writes each line of the output of a process to the console with the uptime.
type uptimeWriter struct {
	prefix string
	mu     sync.Mutex
	buf    []byte
}

func (w *uptimeWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		line, rest, ok := strings.Cut(string(w.buf), "\n")
		if !ok {
			break
		}
		logPrefixed(w.prefix, line)
		w.buf = []byte(rest)
	}
	return len(p), nil
}

func (i *initProcess) boot(ctx context.Context) error {
	if err := mountEarly(); err != nil {
		return err
	}
	logf("started")
	// Listen early, so that the host can wait for CmdReady without polling.
	go i.listenControl()

	cmdline, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return err
	}
	root := kernelParam(string(cmdline), "root", "/dev/vda1")
	rootFSType := kernelParam(string(cmdline), "rootfstype", "ext4")
	if err := switchRoot(root, rootFSType); err != nil {
		return err
	}
	mountLate()
	logf("mounted %s and %s", root, CIDataMountPoint)

	if i.env, err = readEnvFile(filepath.Join(CIDataMountPoint, "lima.env")); err != nil {
		return err
	}
	if err := i.setupNetwork(ctx); err != nil {
		logf("failed to set up the network: %v", err)
	}
	logf("configured the network")

	// The rest is what cloud-init does otherwise: creating the user, writing the files, and
	// running the per-boot scripts, which run boot.sh.
	os.Setenv("HOME", "/root")
	bootLog := &uptimeWriter{prefix: "boot.sh"}
	if err := fakecloudinit.Run(ctx, CIDataMountPoint, bootLog); err != nil {
		logf("fake cloud-init failed: %v", err)
	}
	logf("finished fake cloud-init")

	if err := os.MkdirAll("/run/sshd", 0o755); err != nil {
		return err
	}
	// sshd requires argv[0] to be an absolute path.
	sshdPath, err := exec.LookPath("sshd")
	if err != nil {
		return err
	}
	// PAM is not used, as the PAM session modules of distributions (e.g., pam_motd running the
	// update-motd scripts) add hundreds of milliseconds to the first SSH login.
	sshd := exec.CommandContext(ctx, sshdPath, "-D", "-e", "-o", "UsePAM=no")
	sshdLog := &uptimeWriter{prefix: "sshd"}
	sshd.Stdout, sshd.Stderr = sshdLog, sshdLog
	if err := sshd.Start(); err != nil {
		return fmt.Errorf("failed to start sshd: %w", err)
	}
	// The host dials the SSH port right after CmdReady, and a refused dial is retried only after 100ms.
	dialer := net.Dialer{Timeout: time.Second}
	for start := time.Now(); time.Since(start) < 5*time.Second; time.Sleep(time.Millisecond) {
		if conn, err := dialer.DialContext(ctx, "tcp", "127.0.0.1:22"); err == nil {
			conn.Close()
			break
		}
	}
	logf("started sshd")
	close(i.ready)
	return nil
}

func mountEarly() error {
	for _, m := range []struct {
		source, target, fstype string
		flags                  uintptr
		data                   string
	}{
		{"devtmpfs", "/dev", "devtmpfs", unix.MS_NOSUID, "mode=0755"},
		{"proc", "/proc", "proc", unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC, ""},
		{"sysfs", "/sys", "sysfs", unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC, ""},
	} {
		if err := os.MkdirAll(m.target, 0o755); err != nil {
			return err
		}
		if err := unix.Mount(m.source, m.target, m.fstype, m.flags, m.data); err != nil {
			return fmt.Errorf("failed to mount %s: %w", m.target, err)
		}
	}
	return nil
}

// switchRoot mounts the root disk and cidata, and makes the root disk the root directory.
func switchRoot(root, fstype string) error {
	const newRoot = "/newroot"
	// The device node may appear slightly after the init has started.
	for start := time.Now(); ; time.Sleep(time.Millisecond) {
		if _, err := os.Stat(root); err == nil {
			break
		} else if time.Since(start) > 10*time.Second {
			return fmt.Errorf("root device %s did not appear: %w", root, err)
		}
	}
	if err := os.MkdirAll(newRoot, 0o755); err != nil {
		return err
	}
	if err := unix.Mount(root, newRoot, fstype, 0, ""); err != nil {
		return fmt.Errorf("failed to mount %s on %s: %w", root, newRoot, err)
	}
	ciData := newRoot + CIDataMountPoint
	if err := os.MkdirAll(ciData, 0o700); err != nil {
		return err
	}
	if err := unix.Mount(CIDataTag, ciData, "virtiofs", unix.MS_RDONLY, ""); err != nil {
		return fmt.Errorf("failed to mount cidata: %w", err)
	}
	for _, dir := range []string{"/dev", "/proc", "/sys"} {
		if err := os.MkdirAll(newRoot+dir, 0o755); err != nil {
			return err
		}
		if err := unix.Mount(dir, newRoot+dir, "", unix.MS_MOVE, ""); err != nil {
			return fmt.Errorf("failed to move %s: %w", dir, err)
		}
	}
	if err := unix.Chdir(newRoot); err != nil {
		return err
	}
	if err := unix.Mount(".", "/", "", unix.MS_MOVE, ""); err != nil {
		return fmt.Errorf("failed to move %s to /: %w", newRoot, err)
	}
	if err := unix.Chroot("."); err != nil {
		return err
	}
	return unix.Chdir("/")
}

// mountLate mounts what systemd would mount otherwise. Failures are not fatal.
func mountLate() {
	for _, m := range []struct {
		source, target, fstype string
		flags                  uintptr
		data                   string
		mode                   os.FileMode
	}{
		{"tmpfs", "/run", "tmpfs", unix.MS_NOSUID | unix.MS_NODEV, "mode=0755", 0o755},
		{"devpts", "/dev/pts", "devpts", unix.MS_NOSUID | unix.MS_NOEXEC, "gid=5,mode=0620,ptmxmode=0666", 0o755},
		{"tmpfs", "/dev/shm", "tmpfs", unix.MS_NOSUID | unix.MS_NODEV, "mode=1777", 0o1777},
		{"cgroup2", "/sys/fs/cgroup", "cgroup2", unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC, "", 0o755},
	} {
		if err := os.MkdirAll(m.target, m.mode); err != nil {
			logf("failed to create %s: %v", m.target, err)
			continue
		}
		if err := unix.Mount(m.source, m.target, m.fstype, m.flags, m.data); err != nil {
			logf("failed to mount %s: %v", m.target, err)
		}
	}
	_ = os.MkdirAll("/run/lock", 0o1777)
	// devtmpfs does not create these symlinks.
	for name, target := range map[string]string{
		"/dev/fd":     "/proc/self/fd",
		"/dev/stdin":  "/proc/self/fd/0",
		"/dev/stdout": "/proc/self/fd/1",
		"/dev/stderr": "/proc/self/fd/2",
	} {
		_ = os.Symlink(target, name)
	}
}

func kernelParam(cmdline, key, defaultValue string) string {
	for f := range strings.FieldsSeq(cmdline) {
		if v, ok := strings.CutPrefix(f, key+"="); ok {
			return v
		}
	}
	return defaultValue
}

// readEnvFile reads lima.env, which has one KEY=VALUE per line.
func readEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	env := make(map[string]string)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		if k, v, ok := strings.Cut(scanner.Text(), "="); ok {
			env[k] = v
		}
	}
	return env, scanner.Err()
}

// setupNetwork statically assigns the address that the usernet DHCP server reserves for the guest,
// which avoids waiting for DHCP.
func (i *initProcess) setupNetwork(ctx context.Context) error {
	ip, gateway, dns := i.env["LIMA_CIDATA_SLIRP_IP_ADDRESS"], i.env["LIMA_CIDATA_SLIRP_GATEWAY"], i.env["LIMA_CIDATA_SLIRP_DNS"]
	if ip == "" || gateway == "" {
		return errors.New("LIMA_CIDATA_SLIRP_IP_ADDRESS or LIMA_CIDATA_SLIRP_GATEWAY is not set")
	}
	for _, args := range [][]string{
		{"link", "set", "lo", "up"},
		{"addr", "add", ip + "/24", "dev", "eth0"},
		{"link", "set", "eth0", "up"},
		{"route", "add", "default", "via", gateway},
	} {
		if out, err := exec.CommandContext(ctx, "ip", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("failed to run `ip %s`: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
	}
	if dns == "" {
		dns = gateway
	}
	return fakecloudinit.WriteResolvConf([]string{dns})
}

// listenControl accepts the commands from the host on ControlPort over vsock.
func (i *initProcess) listenControl() {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		logf("failed to create the vsock socket: %v", err)
		return
	}
	if err := unix.Bind(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_ANY, Port: ControlPort}); err != nil {
		logf("failed to bind vsock port %d: %v", ControlPort, err)
		return
	}
	if err := unix.Listen(fd, 8); err != nil {
		logf("failed to listen on vsock port %d: %v", ControlPort, err)
		return
	}
	for {
		connFd, peer, err := unix.Accept4(fd, unix.SOCK_CLOEXEC)
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			logf("failed to accept on vsock port %d: %v", ControlPort, err)
			return
		}
		// Processes in the guest can connect too (from VMADDR_CID_LOCAL or the guest's own CID),
		// and must not be able to power off the guest.
		if !isHost(peer) {
			logf("refused a vsock connection from %+v", peer)
			_ = unix.Close(connFd)
			continue
		}
		go i.handleControl(os.NewFile(uintptr(connFd), "vsock"))
	}
}

// isHost reports whether a vsock peer is the host.
func isHost(peer unix.Sockaddr) bool {
	vm, ok := peer.(*unix.SockaddrVM)
	return ok && vm.CID == unix.VMADDR_CID_HOST
}

func (i *initProcess) handleControl(conn *os.File) {
	defer conn.Close()
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return
	}
	switch cmd := strings.TrimSpace(line); cmd {
	case CmdReady:
		<-i.ready
		fmt.Fprintln(conn, i.env["LIMA_CIDATA_IID"])
	case CmdPoweroff:
		fmt.Fprintln(conn, "ok")
		i.poweroff()
	default:
		fmt.Fprintf(conn, "error: unknown command %q\n", cmd)
	}
}

// serve reaps the orphaned processes, and powers off the guest on SIGTERM, SIGINT, or SIGPWR.
func (i *initProcess) serve() {
	sigCh := make(chan os.Signal, 8)
	signal.Notify(sigCh, unix.SIGCHLD, unix.SIGTERM, unix.SIGINT, unix.SIGPWR)
	for sig := range sigCh {
		if sig != unix.SIGCHLD {
			logf("received %v", sig)
			i.poweroff()
		}
		for {
			var status unix.WaitStatus
			if pid, err := unix.Wait4(-1, &status, unix.WNOHANG, nil); pid <= 0 || err != nil {
				break
			}
		}
	}
}

func (i *initProcess) poweroff() {
	i.once.Do(func() {
		logf("powering off")
		_ = unix.Kill(-1, unix.SIGTERM)
		time.Sleep(500 * time.Millisecond)
		_ = unix.Kill(-1, unix.SIGKILL)
		unix.Sync()
		if err := unix.Mount("", "/", "", unix.MS_REMOUNT|unix.MS_RDONLY, ""); err != nil {
			logf("failed to remount / as read-only: %v", err)
		}
		if err := unix.Reboot(unix.LINUX_REBOOT_CMD_POWER_OFF); err != nil {
			logf("failed to power off: %v", err)
		}
	})
}
