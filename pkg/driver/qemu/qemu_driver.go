// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package qemu

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/template"
	"time"

	"github.com/coreos/go-semver/semver"
	"github.com/digitalocean/go-qemu/qmp"
	"github.com/digitalocean/go-qemu/qmp/raw"
	"github.com/lima-vm/go-qcow2reader/image/qcow2"
	rawImage "github.com/lima-vm/go-qcow2reader/image/raw"
	"github.com/lima-vm/go-qcow2reader/image/vhdx"
	"github.com/lima-vm/go-qcow2reader/image/vmdk"
	"github.com/sirupsen/logrus"
	"github.com/spakin/netpbm"
	"golang.org/x/image/bmp"

	"github.com/lima-vm/lima/v2/pkg/driver"
	"github.com/lima-vm/lima/v2/pkg/driver/qemu/entitlementutil"
	"github.com/lima-vm/lima/v2/pkg/executil"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
	"github.com/lima-vm/lima/v2/pkg/networks/usernet"
	"github.com/lima-vm/lima/v2/pkg/osutil"
	"github.com/lima-vm/lima/v2/pkg/reflectutil"
	"github.com/lima-vm/lima/v2/pkg/version/versionutil"
)

type LimaQemuDriver struct {
	Instance     *limatype.Instance
	SSHLocalPort int
	vSockPort    int
	virtioPort   string

	qCmd    *exec.Cmd
	qWaitCh chan error

	vhostCmds []*exec.Cmd

	swtpmCmd    *exec.Cmd
	swtpmWaitCh chan error
}

var _ driver.Driver = (*LimaQemuDriver)(nil)

func New() *LimaQemuDriver {
	// virtserialport doesn't seem to work reliably: https://github.com/lima-vm/lima/issues/2064
	// but on Windows default Unix socket forwarding is not available
	var virtioPort string
	virtioPort = filenames.VirtioPort
	if runtime.GOOS != "windows" {
		virtioPort = ""
	}
	return &LimaQemuDriver{
		vSockPort:  0,
		virtioPort: virtioPort,
	}
}

func (l *LimaQemuDriver) Configure(_ context.Context, inst *limatype.Instance) (*driver.ConfiguredDriver, error) {
	if err := fillConfig(inst.Config, inst.Dir); err != nil {
		return nil, err
	}

	l.Instance = inst
	l.SSHLocalPort = inst.SSHLocalPort

	return &driver.ConfiguredDriver{
		Driver: l,
	}, nil
}

func (l *LimaQemuDriver) Validate(ctx context.Context) error {
	// Configure, which deletion also uses, runs validateConfig, so this start-time check is here.
	if !limayaml.HostLoopbackEnabled(l.Instance.Config) {
		return fmt.Errorf("field `networkOpts.hostLoopback: false` is not supported for vmType: %s", limatype.QEMU)
	}
	if err := validateArch(ctx, l.Instance.Config); err != nil {
		return err
	}
	return validateConfig(l.Instance.Config)
}

func validateConfig(cfg *limatype.LimaYAML) error {
	if cfg == nil {
		return errors.New("configuration is nil")
	}
	if err := validateMountType(cfg); err != nil {
		return err
	}
	if len(cfg.BlockDevices) > 0 {
		return fmt.Errorf("field `blockDevices` is not supported for vmType: %s", limatype.QEMU)
	}

	if err := validate9pMountOptions(cfg); err != nil {
		return err
	}

	for i, nw := range cfg.Networks {
		if unknown := reflectutil.UnknownNonEmptyFields(nw,
			"Lima",
			"Socket",
			"MACAddress",
			"Metric",
			"Interface",
		); len(unknown) > 0 {
			logrus.Warnf("vmType %s: ignoring networks[%d]: %+v", *cfg.VMType, i, unknown)
		}
	}

	audio := cfg.Audio
	if audio.Microphone != nil && !*audio.Microphone {
		audio.Microphone = nil
	}
	if unknown := reflectutil.UnknownNonEmptyFields(audio,
		"Device",
		"Interface",
	); len(unknown) > 0 {
		logrus.Warnf("vmType %s: ignoring audio: %+v", *cfg.VMType, unknown)
	}

	// `audio.device` is the audiodev driver name, and Cmdline() interpolates it into
	// `-audiodev <device>,id=snd0`. A comma in the value therefore appends audiodev
	// properties of its own choosing, e.g. `wav,path=<host file>` makes QEMU create or
	// truncate that host path on start. A driver name never needs a comma.
	if cfg.Audio.Device != nil {
		if device := *cfg.Audio.Device; strings.Contains(device, ",") {
			return fmt.Errorf("field `audio.device` %#q must not contain a comma: it is passed to QEMU as the `-audiodev` driver name", device)
		}
	}

	// The VNC password is only enforced when `video.display` is exactly "vnc":
	// Cmdline() appends ",password=on" and the host agent generates and sets the
	// password solely under that equality check. Any other VNC form (e.g.
	// "vnc=0.0.0.0:0") is passed verbatim to `-display`, so QEMU starts an
	// unauthenticated VNC server. Reject those so the supported `video.display:
	// vnc` + `video.vnc.display` form (which keeps the password) must be used.
	if cfg.Video.Display != nil {
		if display := *cfg.Video.Display; strings.HasPrefix(display, "vnc") && display != "vnc" {
			return fmt.Errorf("field `video.display` %#q is not supported; set `video.display` to %#q and configure the address with `video.vnc.display` so the VNC password stays enabled", display, "vnc")
		}
	}

	var qemuOpts limatype.QEMUOpts
	if err := limayaml.Convert(cfg.VMOpts[limatype.QEMU], &qemuOpts, "vmOpts.qemu"); err != nil {
		return err
	}
	if qemuOpts.MinimumVersion != nil {
		if _, err := semver.NewVersion(*qemuOpts.MinimumVersion); err != nil {
			return fmt.Errorf("field `vmOpts.qemu.minimumVersion` must be a semvar value, got %#q: %w", *qemuOpts.MinimumVersion, err)
		}
	}

	if cfg.NestedVirtualization != nil && *cfg.NestedVirtualization {
		if runtime.GOOS == "darwin" {
			macOSProductVersion, err := osutil.ProductVersion()
			if err != nil {
				return err
			}
			if macOSProductVersion.LessThan(*semver.New("15.0.0")) {
				return errors.New("nested virtualization requires macOS 15 or newer")
			}
		}
	}

	return nil
}

// Helper method for checking the binary signature on macOS.
func validateArch(ctx context.Context, cfg *limatype.LimaYAML) error {
	if runtime.GOOS == "darwin" {
		var vmArch string
		if cfg.Arch != nil {
			vmArch = *cfg.Arch
		}
		if err := checkBinarySignature(ctx, vmArch); err != nil {
			return err
		}
	}
	return nil
}

// The 9p option values below are interpolated verbatim into the QEMU `-virtfs`
// argument (securityModel) and the guest mount options (protocolVersion, cache),
// so a value outside these sets, e.g. one containing a comma, would inject extra
// options. Keep them in sync with the documented values in docs/config/mount.md.
var (
	supported9pSecurityModels   = []string{"passthrough", "mapped-xattr", "mapped-file", "none"}
	supported9pProtocolVersions = []string{"9p2000", "9p2000.u", "9p2000.L"}
	supported9pCaches           = []string{"none", "loose", "fscache", "mmap"}
)

// validate9pMountOptions rejects 9p mount options that are not among the
// documented values, since they are interpolated verbatim into the QEMU
// `-virtfs` argument and the guest mount options string.
func validate9pMountOptions(cfg *limatype.LimaYAML) error {
	for i := range cfg.Mounts {
		nineP := cfg.Mounts[i].NineP
		if sm := nineP.SecurityModel; sm != nil && !slices.Contains(supported9pSecurityModels, *sm) {
			return fmt.Errorf("field `mounts[%d].9p.securityModel` must be one of %v, got %#q", i, supported9pSecurityModels, *sm)
		}
		if pv := nineP.ProtocolVersion; pv != nil && !slices.Contains(supported9pProtocolVersions, *pv) {
			return fmt.Errorf("field `mounts[%d].9p.protocolVersion` must be one of %v, got %#q", i, supported9pProtocolVersions, *pv)
		}
		if c := nineP.Cache; c != nil && !slices.Contains(supported9pCaches, *c) {
			return fmt.Errorf("field `mounts[%d].9p.cache` must be one of %v, got %#q", i, supported9pCaches, *c)
		}
	}
	return nil
}

// Helper method for mount type validation.
func validateMountType(cfg *limatype.LimaYAML) error {
	// 1. First, check if the user explicitly blocked this mount type in their config.
	if cfg.MountTypesUnsupported != nil && cfg.MountType != nil && slices.Contains(cfg.MountTypesUnsupported, *cfg.MountType) {
		return fmt.Errorf("mount type %#q is explicitly unsupported", *cfg.MountType)
	}

	// 2. Then, check if the mount type is valid for the current Operating System.
	if cfg.MountType != nil {
		switch runtime.GOOS {
		case "linux":
			switch *cfg.MountType {
			case limatype.REVSSHFS, limatype.NINEP, limatype.VIRTIOFS:
				return nil
			default:
				return fmt.Errorf("field `mountType` must be one of %v for QEMU driver on Linux, got %#q", []string{limatype.REVSSHFS, limatype.NINEP, limatype.VIRTIOFS}, *cfg.MountType)
			}
		case "darwin":
			switch *cfg.MountType {
			case limatype.REVSSHFS, limatype.NINEP:
				return nil
			default:
				return fmt.Errorf("field `mountType` must be %#q or %#q for QEMU driver on macOS, got %#q", limatype.REVSSHFS, limatype.NINEP, *cfg.MountType)
			}
		case "windows":
			// Windows version of QEMU does not support 9p yet, so we should not suggest it.
			// https://gitlab.com/qemu-project/qemu/-/work_items/974
			switch *cfg.MountType {
			case limatype.REVSSHFS:
				return nil
			default:
				return fmt.Errorf("field `mountType` must be %#q for QEMU driver on Windows, got %#q", limatype.REVSSHFS, *cfg.MountType)
			}
		default:
			switch *cfg.MountType {
			case limatype.REVSSHFS, limatype.NINEP:
				return nil
			default:
				return fmt.Errorf("field `mountType` must be %#q or %#q for QEMU driver on %s, got %#q", limatype.REVSSHFS, limatype.NINEP, runtime.GOOS, *cfg.MountType)
			}
		}
	}

	return nil
}

func fillConfig(cfg *limatype.LimaYAML, instDir string) error {
	if cfg.VMType == nil {
		cfg.VMType = new(limatype.QEMU)
	}

	if cfg.Video.VNC.Display == nil || *cfg.Video.VNC.Display == "" {
		cfg.Video.VNC.Display = new("127.0.0.1:0,to=9")
	}

	var qemuOpts limatype.QEMUOpts
	if err := limayaml.Convert(cfg.VMOpts[limatype.QEMU], &qemuOpts, "vmOpts.qemu"); err != nil {
		logrus.WithError(err).Warnf("Couldn't convert %#q", cfg.VMOpts[limatype.QEMU])
	}
	if qemuOpts.CPUType == nil {
		qemuOpts.CPUType = limatype.CPUType{}
	}

	//nolint:staticcheck // Migration of top-level CPUTYPE if specified
	if len(cfg.CPUType) > 0 {
		logrus.Warn("The top-level `cpuType` field is deprecated and will be removed in a future release. Please migrate to `vmOpts.qemu.cpuType`.")
		for arch, v := range cfg.CPUType {
			if v == "" {
				continue
			}
			if existing, ok := qemuOpts.CPUType[arch]; ok && existing != "" && existing != v {
				logrus.Warnf("Conflicting cpuType for arch %#q: top-level=%#q, vmOpts.qemu=%#q; using vmOpts.qemu value", arch, v, existing)
				continue
			}
			qemuOpts.CPUType[arch] = v
		}
		cfg.CPUType = nil

		var opts any
		if err := limayaml.Convert(qemuOpts, &opts, ""); err != nil {
			logrus.WithError(err).Warnf("Couldn't convert %+v", qemuOpts)
		}
		if cfg.VMOpts == nil {
			cfg.VMOpts = limatype.VMOpts{}
		}
		cfg.VMOpts[limatype.QEMU] = opts
	}

	mountTypesUnsupported := make(map[string]struct{})
	for _, f := range cfg.MountTypesUnsupported {
		mountTypesUnsupported[f] = struct{}{}
	}

	if runtime.GOOS == "windows" {
		// QEMU for Windows does not support 9p
		mountTypesUnsupported[limatype.NINEP] = struct{}{}
	}

	if cfg.MountType == nil || *cfg.MountType == "" || *cfg.MountType == "default" {
		cfg.MountType = new(limatype.NINEP)
		if _, ok := mountTypesUnsupported[limatype.NINEP]; ok {
			// Use REVSSHFS if the instance does not support 9p
			cfg.MountType = new(limatype.REVSSHFS)
		} else if limayaml.IsExistingInstanceDir(instDir) && !versionutil.GreaterEqual(limayaml.ExistingLimaVersion(instDir), "1.0.0") {
			// Use REVSSHFS if the instance was created with Lima prior to v1.0
			cfg.MountType = new(limatype.REVSSHFS)
		}
	}

	for i := range cfg.Mounts {
		mount := &cfg.Mounts[i]
		if mount.Virtiofs.QueueSize == nil && *cfg.MountType == limatype.VIRTIOFS {
			cfg.Mounts[i].Virtiofs.QueueSize = new(limayaml.DefaultVirtiofsQueueSize)
		}
	}

	if _, ok := mountTypesUnsupported[*cfg.MountType]; ok {
		return fmt.Errorf("mount type %#q is explicitly unsupported", *cfg.MountType)
	}

	return validateConfig(cfg)
}

func (l *LimaQemuDriver) BootScripts(_ context.Context) (map[string][]byte, error) {
	return nil, nil
}

func (l *LimaQemuDriver) CreateDisk(ctx context.Context) error {
	qCfg := Config{
		Name:        l.Instance.Name,
		InstanceDir: l.Instance.Dir,
		LimaYAML:    l.Instance.Config,
	}
	return EnsureDisk(ctx, qCfg)
}

func (l *LimaQemuDriver) Start(ctx context.Context) (chan error, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		if l.qCmd == nil {
			cancel()
		}
	}()

	if l.Instance.Config.SSH.OverVsock != nil && *l.Instance.Config.SSH.OverVsock {
		logrus.Warn(".ssh.overVsock is not implemented yet for QEMU driver")
	}

	qCfg := Config{
		Name:         l.Instance.Name,
		InstanceDir:  l.Instance.Dir,
		LimaYAML:     l.Instance.Config,
		SSHLocalPort: l.SSHLocalPort,
		SSHAddress:   l.Instance.SSHAddress,
		VirtioGA:     l.virtioPort != "",
	}
	qExe, qArgs, err := Cmdline(ctx, qCfg)
	if err != nil {
		return nil, err
	}

	var vhostCmds []*exec.Cmd
	if *l.Instance.Config.MountType == limatype.VIRTIOFS {
		vhostExe, err := FindVirtiofsd(ctx, qExe)
		if err != nil {
			return nil, err
		}

		for i := range l.Instance.Config.Mounts {
			args, err := VirtiofsdCmdline(qCfg, i)
			if err != nil {
				return nil, err
			}

			vhostCmds = append(vhostCmds, exec.CommandContext(ctx, vhostExe, args...))
		}
	}

	var qArgsFinal []string
	applier := &qArgTemplateApplier{}
	for _, unapplied := range qArgs {
		applied, err := applier.applyTemplate(unapplied)
		if err != nil {
			return nil, err
		}
		qArgsFinal = append(qArgsFinal, applied)
	}
	qCmd := exec.CommandContext(ctx, qExe, qArgsFinal...)
	// QEMU looks up its firmware files (BIOS, option ROMs, keymaps) in the working directory first.
	// Do not inherit the directory where `limactl start` was executed, as it may be writable by a guest.
	qCmd.Dir = l.Instance.Dir
	qCmd.ExtraFiles = append(qCmd.ExtraFiles, applier.files...)
	qCmd.SysProcAttr = executil.BackgroundSysProcAttr
	qStdout, err := qCmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	go logPipeRoutine(qStdout, "qemu[stdout]")
	qStderr, err := qCmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	go logPipeRoutine(qStderr, "qemu[stderr]")

	for i, vhostCmd := range vhostCmds {
		vhostStdout, err := vhostCmd.StdoutPipe()
		if err != nil {
			return nil, err
		}
		go logPipeRoutine(vhostStdout, fmt.Sprintf("virtiofsd-%d[stdout]", i))
		vhostStderr, err := vhostCmd.StderrPipe()
		if err != nil {
			return nil, err
		}
		go logPipeRoutine(vhostStderr, fmt.Sprintf("virtiofsd-%d[stderr]", i))
	}

	for i, vhostCmd := range vhostCmds {
		logrus.Debugf("vhostCmd[%d].Args: %v", i, vhostCmd.Args)
		if err := vhostCmd.Start(); err != nil {
			return nil, err
		}

		vhostWaitCh := make(chan error)
		go func() {
			vhostWaitCh <- vhostCmd.Wait()
		}()

		vhostSock := filepath.Join(l.Instance.Dir, fmt.Sprintf(filenames.VhostSock, i))
		vhostSockExists := false
		for attempt := range 5 {
			logrus.Debugf("Try waiting for %s to appear (attempt %d)", vhostSock, attempt)

			if _, err := os.Stat(vhostSock); err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					logrus.Warnf("Failed to check for vhost socket: %v", err)
				}
			} else {
				vhostSockExists = true
				break
			}

			retry := time.NewTimer(200 * time.Millisecond)
			select {
			case err = <-vhostWaitCh:
				return nil, fmt.Errorf("virtiofsd never created vhost socket: %w", err)
			case <-retry.C:
			}
		}

		if !vhostSockExists {
			return nil, fmt.Errorf("vhost socket %s never appeared", vhostSock)
		}

		go func() {
			if err := <-vhostWaitCh; err != nil {
				logrus.Errorf("Error from virtiofsd instance #%d: %v", i, err)
			}
		}()
	}

	// Start swtpm for TPM emulation.
	if *l.Instance.Config.TPM {
		if err := l.runSwtpm(ctx, qCfg); err != nil {
			return nil, err
		}
	}

	logrus.Infof("Starting QEMU (hint: to watch the boot progress, see %#q)", filepath.Join(qCfg.InstanceDir, "serial*.log"))
	logrus.Debugf("qCmd.Args: %v", qCmd.Args)
	if err := qCmd.Start(); err != nil {
		return nil, err
	}
	l.qCmd = qCmd
	l.qWaitCh = make(chan error, 1)
	qWaitErrCh := make(chan error, 1)
	go func() {
		qWaitErrCh <- qCmd.Wait()
	}()
	l.vhostCmds = vhostCmds
	usernetErrCh := make(chan error, 1)
	go func() {
		if usernetIndex := limayaml.FirstUsernetIndex(l.Instance.Config); usernetIndex != -1 {
			client := usernet.NewClientByName(l.Instance.Config.Networks[usernetIndex].Lima)
			err := client.ConfigureDriver(ctx, l.Instance, l.SSHLocalPort)
			if err != nil {
				usernetErrCh <- fmt.Errorf("failed to configure usernet driver: %w", err)
			}
		}
	}()
	go coordinateQEMUWait(cancel, l.qWaitCh, qWaitErrCh, usernetErrCh)

	// QEMU's UEFI boot order doesn't work well for Windows guest OS.
	// We send a key periodically to proceed from "Press any key to boot from CD or DVD...".
	if *qCfg.LimaYAML.OS == limatype.WINDOWS && !*qCfg.LimaYAML.Firmware.LegacyBIOS {
		logrus.Debug("send a key to QEMU to boot Windows ISO...")
		if err := l.sendEnter(); err != nil {
			logrus.WithError(err).Error("failed to send a keypress event")
		}
	}

	return l.qWaitCh, nil
}

func coordinateQEMUWait(cancel context.CancelFunc, qWaitCh chan<- error, qWaitErrCh, usernetErrCh <-chan error) {
	defer close(qWaitCh)
	defer cancel()
	select {
	case err := <-usernetErrCh:
		cancel()
		qWaitErr := <-qWaitErrCh
		qWaitCh <- errors.Join(err, qWaitErr)
	case qWaitErr := <-qWaitErrCh:
		select {
		case err := <-usernetErrCh:
			qWaitCh <- errors.Join(qWaitErr, err)
		default:
			qWaitCh <- qWaitErr
		}
	}
}

func (l *LimaQemuDriver) Stop(ctx context.Context) error {
	return l.shutdownQEMU(ctx, 3*time.Minute, l.qCmd, l.qWaitCh)
}

func (l *LimaQemuDriver) ChangeDisplayPassword(_ context.Context, password string) error {
	return l.changeVNCPassword(password)
}

func (l *LimaQemuDriver) DisplayConnection(_ context.Context) (string, error) {
	return l.getVNCDisplayPort()
}

func (l *LimaQemuDriver) runSwtpm(ctx context.Context, qCfg Config) error {
	var swtpmCmd *exec.Cmd
	swtpmExe, swtpmArgs, err := SwtpmCmdline(qCfg)
	if err != nil {
		return err
	}

	swtpmCmd = exec.CommandContext(ctx, swtpmExe, swtpmArgs...)
	swtpmCmd.SysProcAttr = executil.BackgroundSysProcAttr

	swtpmStdout, err := swtpmCmd.StdoutPipe()
	if err != nil {
		return err
	}
	go logPipeRoutine(swtpmStdout, "swtpm[stdout]")

	swtpmStderr, err := swtpmCmd.StderrPipe()
	if err != nil {
		return err
	}
	go logPipeRoutine(swtpmStderr, "swtpm[stderr]")

	logrus.Info("Starting swtpm for TPM emulation")
	logrus.Debugf("swtpmCmd.Args: %v", swtpmCmd.Args)
	if err := swtpmCmd.Start(); err != nil {
		return fmt.Errorf("failed to start swtpm: %w", err)
	}

	swtpmSock := filepath.Join(l.Instance.Dir, filenames.SwtpmSock)
	l.swtpmWaitCh = make(chan error, 1)
	go func() {
		l.swtpmWaitCh <- swtpmCmd.Wait()
		close(l.swtpmWaitCh)
	}()

	var swtpmSockExists bool
	for attempt := range 5 {
		logrus.Debugf("Waiting for swtpm socket %s (attempt %d)", swtpmSock, attempt)
		if _, err := os.Stat(swtpmSock); err == nil {
			swtpmSockExists = true
			break
		}
		retry := time.NewTimer(200 * time.Millisecond)
		select {
		case err = <-l.swtpmWaitCh:
			retry.Stop()
			return fmt.Errorf("swtpm exited before creating socket: %w", err)
		case <-retry.C:
		}
	}

	if !swtpmSockExists {
		_ = swtpmCmd.Process.Kill()
		return fmt.Errorf("swtpm socket %s never appeared", swtpmSock)
	}

	l.swtpmCmd = swtpmCmd

	return nil
}

func waitFileExists(path string, timeout time.Duration) error {
	startWaiting := time.Now()
	for {
		_, err := os.Stat(path)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if time.Since(startWaiting) > timeout {
			return fmt.Errorf("timeout waiting for %s", path)
		}
		time.Sleep(500 * time.Millisecond)
	}
	return nil
}

// Ask the user to sign the qemu binary with the "com.apple.security.hypervisor" if needed.
// Workaround for https://github.com/lima-vm/lima/issues/1742
func checkBinarySignature(ctx context.Context, vmArch string) error {
	macOSProductVersion, err := osutil.ProductVersion()
	if err != nil {
		return err
	}
	// The codesign --xml option is only available on macOS Monterey and later
	if !macOSProductVersion.LessThan(*semver.New("12.0.0")) && vmArch != "" {
		qExe, _, err := Exe(vmArch)
		if err != nil {
			return fmt.Errorf("failed to find the QEMU binary for the architecture %#q: %w", vmArch, err)
		}
		if accel := Accel(vmArch); accel == "hvf" {
			entitlementutil.AskToSignIfNotSignedProperly(ctx, qExe)
		}
	}

	return nil
}

// sendEnter sends a Return (Enter) key to QEMU through QMP.
// This method is for proceeding UEFI boot forcefully.
func (l *LimaQemuDriver) sendEnter() error {
	qmpSockPath := filepath.Join(l.Instance.Dir, filenames.QMPSock)
	err := waitFileExists(qmpSockPath, 30*time.Second)
	if err != nil {
		return err
	}
	qmpClient, err := qmp.NewSocketMonitor("unix", qmpSockPath, 5*time.Second)
	if err != nil {
		return err
	}
	if err := qmpClient.Connect(); err != nil {
		return err
	}
	defer func() { _ = qmpClient.Disconnect() }()
	rawClient := raw.NewMonitor(qmpClient)

	inputs := []raw.InputEvent{
		raw.InputEventKey{Key: raw.KeyValueQcode(raw.QKeyCodeRet), Down: true},
		raw.InputEventKey{Key: raw.KeyValueQcode(raw.QKeyCodeRet), Down: false},
	}

	// TODO: Ideally, we should check the boot status and break earlier.
	for range 5 {
		err = rawClient.InputSendEvent(nil, nil, inputs)
		if err != nil {
			return err
		}
		time.Sleep(time.Second)
	}

	return nil
}

func (l *LimaQemuDriver) changeVNCPassword(password string) error {
	qmpSockPath := filepath.Join(l.Instance.Dir, filenames.QMPSock)
	err := waitFileExists(qmpSockPath, 30*time.Second)
	if err != nil {
		return err
	}
	qmpClient, err := qmp.NewSocketMonitor("unix", qmpSockPath, 5*time.Second)
	if err != nil {
		return err
	}
	if err := qmpClient.Connect(); err != nil {
		return err
	}
	defer func() { _ = qmpClient.Disconnect() }()
	rawClient := raw.NewMonitor(qmpClient)
	err = rawClient.ChangeVNCPassword(password)
	if err != nil {
		return err
	}
	return nil
}

func (l *LimaQemuDriver) getVNCDisplayPort() (string, error) {
	qmpSockPath := filepath.Join(l.Instance.Dir, filenames.QMPSock)
	qmpClient, err := qmp.NewSocketMonitor("unix", qmpSockPath, 5*time.Second)
	if err != nil {
		return "", err
	}
	if err := qmpClient.Connect(); err != nil {
		return "", err
	}
	defer func() { _ = qmpClient.Disconnect() }()
	rawClient := raw.NewMonitor(qmpClient)
	info, err := rawClient.QueryVNC()
	if err != nil {
		return "", err
	}
	return *info.Service, nil
}

func (l *LimaQemuDriver) removeVNCFiles() error {
	vncfile := filepath.Join(l.Instance.Dir, filenames.VNCDisplayFile)
	err := os.RemoveAll(vncfile)
	if err != nil {
		return err
	}
	vncpwdfile := filepath.Join(l.Instance.Dir, filenames.VNCPasswordFile)
	err = os.RemoveAll(vncpwdfile)
	if err != nil {
		return err
	}
	return nil
}

func (l *LimaQemuDriver) killVhosts() error {
	var errs []error
	for i, vhost := range l.vhostCmds {
		if err := vhost.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			errs = append(errs, fmt.Errorf("failed to kill virtiofsd instance #%d: %w", i, err))
		}
	}

	return errors.Join(errs...)
}

func (l *LimaQemuDriver) killSwtpm() error {
	if l.swtpmCmd == nil || l.swtpmCmd.Process == nil {
		return nil
	}

	logrus.Debug("shutting down swtpm process")
	if err := l.swtpmCmd.Process.Signal(syscall.SIGTERM); err != nil {
		if errors.Is(err, os.ErrProcessDone) {
			logrus.Debug("swtpm process was already done")
			return nil
		}
	}

	select {
	case err, ok := <-l.swtpmWaitCh:
		if !ok {
			logrus.Debug("swtpm wait channel was closed")
		}
		if err != nil {
			logrus.Errorf("swtpm exited with error: %v", err)
			return err
		}
		return nil
	case <-time.After(5 * time.Second):
	}

	if err := l.swtpmCmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return fmt.Errorf("failed to kill swtpm: %w", err)
	}

	return nil
}

func (l *LimaQemuDriver) shutdownQEMU(ctx context.Context, timeout time.Duration, qCmd *exec.Cmd, qWaitCh <-chan error) error {
	// "power button" refers to ACPI on the most archs, except RISC-V
	logrus.Info("Shutting down QEMU with the power button")
	if usernetIndex := limayaml.FirstUsernetIndex(l.Instance.Config); usernetIndex != -1 {
		client := usernet.NewClientByName(l.Instance.Config.Networks[usernetIndex].Lima)
		err := client.UnExposeSSH(l.SSHLocalPort)
		if err != nil {
			logrus.Warnf("Failed to remove SSH binding for port %d", l.SSHLocalPort)
		}
	}
	qmpSockPath := filepath.Join(l.Instance.Dir, filenames.QMPSock)
	qmpClient, err := qmp.NewSocketMonitor("unix", qmpSockPath, 5*time.Second)
	if err != nil {
		logrus.WithError(err).Warnf("failed to open the QMP socket %#q, forcibly killing QEMU", qmpSockPath)
		return l.killQEMU(ctx, timeout, qCmd, qWaitCh)
	}
	if err := qmpClient.Connect(); err != nil {
		logrus.WithError(err).Warnf("failed to connect to the QMP socket %#q, forcibly killing QEMU", qmpSockPath)
		return l.killQEMU(ctx, timeout, qCmd, qWaitCh)
	}
	defer func() { _ = qmpClient.Disconnect() }()
	rawClient := raw.NewMonitor(qmpClient)
	logrus.Info("Sending QMP system_powerdown command")
	if err := rawClient.SystemPowerdown(); err != nil {
		logrus.WithError(err).Warnf("failed to send system_powerdown command via the QMP socket %#q, forcibly killing QEMU", qmpSockPath)
		return l.killQEMU(ctx, timeout, qCmd, qWaitCh)
	}
	timeoutCtx, timeoutCancel := context.WithTimeout(ctx, timeout)
	defer timeoutCancel()

	select {
	case qWaitErr, ok := <-qWaitCh:
		if !ok {
			logrus.Info("QEMU wait channel was closed")
			_ = l.removeVNCFiles()
			return errors.Join(l.killVhosts(), l.killSwtpm())
		}
		entry := logrus.NewEntry(logrus.StandardLogger())
		if qWaitErr != nil {
			entry = entry.WithError(qWaitErr)
		}
		entry.Info("QEMU has exited")
		_ = l.removeVNCFiles()
		return errors.Join(qWaitErr, l.killVhosts(), l.killSwtpm())
	case <-timeoutCtx.Done():
		if qCmd.ProcessState != nil {
			logrus.Info("QEMU has already exited")
			_ = l.removeVNCFiles()
			return errors.Join(l.killVhosts(), l.killSwtpm())
		}
		logrus.Warnf("QEMU did not exit in %v, forcibly killing QEMU", timeout)
		return l.killQEMU(ctx, timeout, qCmd, qWaitCh)
	}
}

func (l *LimaQemuDriver) killQEMU(_ context.Context, _ time.Duration, qCmd *exec.Cmd, qWaitCh <-chan error) error {
	var qWaitErr error
	if qCmd.ProcessState == nil {
		if killErr := qCmd.Process.Kill(); killErr != nil {
			logrus.WithError(killErr).Warn("failed to kill QEMU")
		}
		qWaitErr = <-qWaitCh
		logrus.WithError(qWaitErr).Info("QEMU has exited, after killing forcibly")
	} else {
		logrus.Info("QEMU has already exited")
	}
	qemuPIDPath := filepath.Join(l.Instance.Dir, filenames.PIDFile(*l.Instance.Config.VMType))
	_ = os.RemoveAll(qemuPIDPath)
	_ = l.removeVNCFiles()
	return errors.Join(qWaitErr, l.killVhosts(), l.killSwtpm())
}

func logPipeRoutine(r io.Reader, header string) {
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := scanner.Text()
		logrus.Debugf("%s: %s", header, line)
	}
}

func (l *LimaQemuDriver) DeleteSnapshot(ctx context.Context, id string) error {
	qCfg := Config{
		Name:        l.Instance.Name,
		InstanceDir: l.Instance.Dir,
		LimaYAML:    l.Instance.Config,
	}
	return Del(ctx, qCfg, l.Instance.Status == limatype.StatusRunning, id)
}

func (l *LimaQemuDriver) CreateSnapshot(ctx context.Context, tag string) error {
	qCfg := Config{
		Name:        l.Instance.Name,
		InstanceDir: l.Instance.Dir,
		LimaYAML:    l.Instance.Config,
	}
	return Save(ctx, qCfg, l.Instance.Status == limatype.StatusRunning, tag)
}

func (l *LimaQemuDriver) ApplySnapshot(ctx context.Context, id string) error {
	qCfg := Config{
		Name:        l.Instance.Name,
		InstanceDir: l.Instance.Dir,
		LimaYAML:    l.Instance.Config,
	}
	return Load(ctx, qCfg, l.Instance.Status == limatype.StatusRunning, id)
}

func (l *LimaQemuDriver) ListSnapshots(ctx context.Context) ([]driver.Snapshot, error) {
	qCfg := Config{
		Name:        l.Instance.Name,
		InstanceDir: l.Instance.Dir,
		LimaYAML:    l.Instance.Config,
	}
	return List(ctx, qCfg, l.Instance.Status == limatype.StatusRunning)
}

func (l *LimaQemuDriver) GuestAgentConn(ctx context.Context) (net.Conn, string, error) {
	var d net.Dialer
	dialContext, err := d.DialContext(ctx, "unix", filepath.Join(l.Instance.Dir, filenames.GuestAgentSock))
	return dialContext, "unix", err
}

type qArgTemplateApplier struct {
	files []*os.File
}

func (a *qArgTemplateApplier) applyTemplate(qArg string) (string, error) {
	if !strings.Contains(qArg, "{{") {
		return qArg, nil
	}
	funcMap := template.FuncMap{
		"fd_connect": func(v any) string {
			fn := func(v any) (string, error) {
				s, ok := v.(string)
				if !ok {
					return "", fmt.Errorf("non-string argument %+v", v)
				}
				addr, err := net.ResolveUnixAddr("unix", s)
				if err != nil {
					return "", err
				}
				conn, err := net.DialUnix("unix", nil, addr)
				if err != nil {
					return "", err
				}
				f, err := conn.File()
				if err != nil {
					return "", err
				}
				if err := conn.Close(); err != nil {
					return "", err
				}
				a.files = append(a.files, f)
				fd := len(a.files) + 2 // the first FD is 3
				return strconv.Itoa(fd), nil
			}
			res, err := fn(v)
			if err != nil {
				panic(fmt.Errorf("fd_connect: %w", err))
			}
			return res
		},
	}
	tmpl, err := template.New("").Funcs(funcMap).Parse(qArg)
	if err != nil {
		return "", err
	}
	var b bytes.Buffer
	if err := tmpl.Execute(&b, nil); err != nil {
		return "", err
	}
	return b.String(), nil
}

func (l *LimaQemuDriver) Info(_ context.Context) driver.Info {
	var info driver.Info
	info.Name = "qemu"
	if l.Instance != nil && l.Instance.Dir != "" {
		info.InstanceDir = l.Instance.Dir
	}
	info.VirtioPort = l.virtioPort
	info.VsockPort = l.vSockPort

	info.Features = driver.DriverFeatures{
		DynamicSSHAddress:     false,
		SkipSocketForwarding:  false,
		CanRunGUI:             false,
		SupportedImageFormats: []string{string(qcow2.Type), string(rawImage.Type), string(vmdk.Type), string(vhdx.Type)}, // Not a comprehensive list of supported formats
	}
	return info
}

func (l *LimaQemuDriver) SSHAddress(_ context.Context) (string, error) {
	return "127.0.0.1", nil
}

func (l *LimaQemuDriver) InspectStatus(_ context.Context, _ *limatype.Instance) string {
	return ""
}

func (l *LimaQemuDriver) Create(_ context.Context) error {
	return nil
}

func (l *LimaQemuDriver) Delete(_ context.Context) error {
	return nil
}

func (l *LimaQemuDriver) RunGUI(_ context.Context) error {
	return nil
}

func (l *LimaQemuDriver) Register(_ context.Context) error {
	return nil
}

func (l *LimaQemuDriver) Unregister(_ context.Context) error {
	return nil
}

func (l *LimaQemuDriver) ForwardGuestAgent(_ context.Context) bool {
	// if driver is not providing, use host agent
	return l.vSockPort == 0 && l.virtioPort == ""
}

func (l *LimaQemuDriver) AdditionalSetupForSSH(_ context.Context) error {
	return nil
}

func (l *LimaQemuDriver) CaptureScreenshot(format string) ([]byte, error) {
	if format == "" {
		format = "png"
	}
	if format != "png" && format != "bmp" {
		return nil, fmt.Errorf("unsupported format %q: must be png or bmp", format)
	}

	if l.Instance.Config.Video.Display != nil && *l.Instance.Config.Video.Display == "none" {
		return nil, fmt.Errorf("%w (set video.display to \"default\" or a VNC display to enable screenshots)", driver.ErrNoDisplay)
	}

	qmpSockPath := filepath.Join(l.Instance.Dir, filenames.QMPSock)
	err := waitFileExists(qmpSockPath, 30*time.Second)
	if err != nil {
		return nil, err
	}

	qmpClient, err := qmp.NewSocketMonitor("unix", qmpSockPath, 5*time.Second)
	if err != nil {
		return nil, err
	}
	if err := qmpClient.Connect(); err != nil {
		return nil, err
	}
	defer func() { _ = qmpClient.Disconnect() }()

	rawClient := raw.NewMonitor(qmpClient)

	tmpFile, err := os.CreateTemp("", "screendump-*.ppm")
	if err != nil {
		return nil, fmt.Errorf("failed to create temporary file: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer os.Remove(tmpPath)
	tmpFile.Close()

	if err := rawClient.Screendump(tmpPath); err != nil {
		return nil, fmt.Errorf("screendump failed: %w", err)
	}

	data, err := os.ReadFile(tmpPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read screendump: %w", err)
	}

	img, err := netpbm.Decode(bytes.NewReader(data), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to decode PPM screendump: %w", err)
	}

	var buf bytes.Buffer
	if format == "bmp" {
		if err := bmp.Encode(&buf, img); err != nil {
			return nil, fmt.Errorf("failed to encode BMP: %w", err)
		}
	} else {
		if err := png.Encode(&buf, img); err != nil {
			return nil, fmt.Errorf("failed to encode PNG: %w", err)
		}
	}

	return buf.Bytes(), nil
}
