// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package instance

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"text/template"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/docker/go-units"
	"github.com/lima-vm/go-qcow2reader"
	"github.com/lima-vm/go-qcow2reader/image/vhdx"
	"github.com/mattn/go-isatty"
	"github.com/nxadm/tail"
	"github.com/sirupsen/logrus"

	"github.com/lima-vm/lima/v2/pkg/autostart"
	"github.com/lima-vm/lima/v2/pkg/cacheutil"
	"github.com/lima-vm/lima/v2/pkg/driver"
	"github.com/lima-vm/lima/v2/pkg/driverutil"
	"github.com/lima-vm/lima/v2/pkg/executil"
	"github.com/lima-vm/lima/v2/pkg/fileutils"
	hostagentevents "github.com/lima-vm/lima/v2/pkg/hostagent/events"
	"github.com/lima-vm/lima/v2/pkg/imgutil/proxyimgutil"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
	"github.com/lima-vm/lima/v2/pkg/osutil"
	"github.com/lima-vm/lima/v2/pkg/registry"
	"github.com/lima-vm/lima/v2/pkg/store"
	"github.com/lima-vm/lima/v2/pkg/strutil"
	"github.com/lima-vm/lima/v2/pkg/usrlocal"
)

// DefaultWatchHostAgentEventsTimeout is the duration to wait for the instance
// to be running before timing out.
const DefaultWatchHostAgentEventsTimeout = 10 * time.Minute

// Since the initial boot of Windows usually takes longer than DefaultWatchHostAgentEventsTimeout,
// use a windows-specific default timeout duration.
const WinDefaultWatchHostAgentEventsTimeout = 30 * time.Minute

type Prepared struct {
	Driver              driver.Driver
	GuestAgent          string
	NerdctlArchiveCache string
}

// Prepare ensures the disk, the nerdctl archive, etc.
func Prepare(ctx context.Context, inst *limatype.Instance, guestAgent string) (*Prepared, error) {
	var needsGuestAgent bool
	switch *inst.Config.OS {
	case limatype.DARWIN:
		// macOS guests always need the guest agent for running fake-cloud-init
		needsGuestAgent = true
	case limatype.FREEBSD, limatype.WINDOWS:
		// guest agent is not implemented for FreeBSD and Windows yet
		needsGuestAgent = false
	default:
		needsGuestAgent = !*inst.Config.Plain
	}
	if needsGuestAgent && guestAgent == "" {
		var err error
		guestAgent, err = usrlocal.GuestAgentBinary(*inst.Config.OS, *inst.Config.Arch)
		if err != nil {
			return nil, err
		}
	}
	limaDriver, err := driverutil.CreateConfiguredDriver(ctx, inst, 0)
	if err != nil {
		return nil, fmt.Errorf("failed to create driver instance: %w", err)
	}
	if err := limayaml.Validate(inst.Config, true); err != nil {
		return nil, fmt.Errorf("failed to validate the instance YAML after filling defaults: %w", err)
	}

	if err := limaDriver.Validate(ctx); err != nil {
		return nil, err
	}

	if err := limaDriver.Create(ctx); err != nil {
		return nil, err
	}

	// Migrate legacy disk layout (diffdisk → disk, ISO basedisk → iso)
	if err := driverutil.MigrateDiskLayout(inst.Dir); err != nil {
		return nil, err
	}

	supportedImageFormats := limaDriver.Info(ctx).Features.SupportedImageFormats

	created := limayaml.IsExistingInstanceDir(inst.Dir)

	imagePath := filepath.Join(inst.Dir, filenames.Image)
	disk := filepath.Join(inst.Dir, filenames.Disk)
	kernel := filepath.Join(inst.Dir, filenames.Kernel)
	kernelCmdline := filepath.Join(inst.Dir, filenames.KernelCmdline)
	initrd := filepath.Join(inst.Dir, filenames.Initrd)
	if !osutil.FileExists(imagePath) && !osutil.FileExists(disk) {
		var ensuredImage bool
		var targetVariant, targetArchVariant string
		var targetVariantSet bool
		for _, img := range inst.Config.Images {
			if img.Arch == *inst.Config.Arch {
				targetVariant = img.Variant
				targetArchVariant = img.ArchVariant
				targetVariantSet = true
				break
			}
		}

		if len(inst.Config.Images) == 0 {
			return nil, errors.New("no images are configured (did you set --image-variant or --arch-variant to a value not present in the template?)")
		}
		errs := make([]error, len(inst.Config.Images))
		for i, f := range inst.Config.Images {
			if targetVariantSet && f.Variant != targetVariant {
				errs[i] = fmt.Errorf("%w: variant mismatch (expected %q, got %q)", fileutils.ErrSkipped, targetVariant, f.Variant)
				continue
			}
			if targetVariantSet && f.ArchVariant != targetArchVariant {
				errs[i] = fmt.Errorf("%w: archVariant mismatch (expected %q, got %q)", fileutils.ErrSkipped, targetArchVariant, f.ArchVariant)
				continue
			}
			if _, err := fileutils.DownloadFile(ctx, imagePath, f.File, true, "the image", *inst.Config.Arch, supportedImageFormats); err != nil {
				errs[i] = err
				continue
			}
			if f.Kernel != nil {
				// ensure decompress kernel because vz expects it to be decompressed
				if _, err := fileutils.DownloadFile(ctx, kernel, f.Kernel.File, true, "the kernel", *inst.Config.Arch, nil); err != nil {
					errs[i] = err
					continue
				}
				if f.Kernel.Cmdline != "" {
					if err := os.WriteFile(kernelCmdline, []byte(f.Kernel.Cmdline), 0o644); err != nil {
						errs[i] = err
						continue
					}
				}
			}
			if f.Initrd != nil {
				// vz does not need initrd to be decompressed
				if _, err := fileutils.DownloadFile(ctx, initrd, *f.Initrd, false, "the initrd", *inst.Config.Arch, nil); err != nil {
					errs[i] = err
					continue
				}
			}
			ensuredImage = true
			break
		}
		if !ensuredImage {
			return nil, fileutils.Errors(errs)
		}
	}

	if *inst.Config.OS == limatype.WINDOWS {
		var winOpts limatype.WindowsOpts
		if err := limayaml.Convert(inst.Config.OsOpts[limatype.WINDOWS], &winOpts, "osOpts.Windows"); err != nil {
			return nil, err
		}

		if len(winOpts.VirtioWin) > 0 {
			ensuredImage := false
			errs := make([]error, len(winOpts.VirtioWin))
			virtioWin := filepath.Join(inst.Dir, filenames.VirtioWin)
			for i, f := range winOpts.VirtioWin {
				if _, err := fileutils.DownloadFile(ctx, virtioWin, f, true, "virtio-win", *inst.Config.Arch, nil); err != nil {
					errs[i] = err
					continue
				}
				ensuredImage = true
				break
			}
			if !ensuredImage {
				return nil, fileutils.Errors(errs)
			}
		}
	}

	if err := limaDriver.CreateDisk(ctx); err != nil {
		return nil, err
	}

	// Ensure disk size matches the configured value
	if err := prepareDisk(ctx, inst); err != nil {
		return nil, err
	}

	nerdctlArchiveCache, err := cacheutil.EnsureNerdctlArchiveCache(ctx, inst.Config, created)
	if err != nil {
		return nil, err
	}

	return &Prepared{
		Driver:              limaDriver,
		GuestAgent:          guestAgent,
		NerdctlArchiveCache: nerdctlArchiveCache,
	}, nil
}

// StartWithPaths starts the hostagent in the background, which in turn will start the instance.
// StartWithPaths will listen to hostagent events and log them to STDOUT until either the instance
// is running, or has failed to start.
//
// The launchHostAgentForeground argument makes the hostagent run in the foreground.
// The function will continue to listen and log hostagent events until the instance is
// shut down again.
//
// The showProgress argument tells the hostagent to show provision script progress by tailing cloud-init logs.
//
// The limactl argument allows the caller to specify the full path of the limactl executable.
// The guestAgent argument allows the caller to specify the full path of the guest agent executable.
// Inside limactl this function is only called by Start, which passes empty strings for both
// limactl and guestAgent, in which case the location of the current executable is used for
// limactl and the guest agent is located from the corresponding <prefix>/share/lima directory.
//
// StartWithPaths calls Prepare by itself, so you do not need to call Prepare manually before calling Start.
func StartWithPaths(ctx context.Context, inst *limatype.Instance, launchHostAgentForeground, showProgress bool, limactl, guestAgent string) error {
	haPIDPath := filepath.Join(inst.Dir, filenames.HostAgentPID)
	// ReadPIDFile removes the PID file when it was left behind by a process that is not
	// running anymore, or by a previous boot of the host.
	if haPID, err := store.ReadPIDFile(haPIDPath); err != nil {
		return err
	} else if haPID != 0 {
		return fmt.Errorf("instance %#q seems running (hint: remove %#q if the instance is not actually running)", inst.Name, haPIDPath)
	}
	logrus.Infof("Starting the instance %#q with %s VM driver %#q", inst.Name, registry.CheckInternalOrExternal(inst.VMType), inst.VMType)

	haSockPath := filepath.Join(inst.Dir, filenames.HostAgentSock)

	prepared, err := Prepare(ctx, inst, guestAgent)
	if err != nil {
		return err
	}

	if limactl == "" {
		limactl, err = os.Executable()
		if err != nil {
			return err
		}
	}
	haStdoutPath := filepath.Join(inst.Dir, filenames.HostAgentStdoutLog)
	haStderrPath := filepath.Join(inst.Dir, filenames.HostAgentStderrLog)

	begin := time.Now() // used for logrus propagation
	var haCmd *exec.Cmd
	if isRegisteredToAutoStart, err := autostart.IsRegistered(ctx, inst); err != nil && !errors.Is(err, autostart.ErrNotSupported) {
		return fmt.Errorf("failed to check autostart registration: %w", err)
	} else if !isRegisteredToAutoStart || launchHostAgentForeground {
		if err := os.RemoveAll(haStdoutPath); err != nil {
			return err
		}
		if err := os.RemoveAll(haStderrPath); err != nil {
			return err
		}
		haStdoutW, err := os.Create(haStdoutPath)
		if err != nil {
			return err
		}
		// no defer haStdoutW.Close()
		haStderrW, err := os.Create(haStderrPath)
		if err != nil {
			return err
		}
		// no defer haStderrW.Close()

		var args []string
		if logrus.GetLevel() >= logrus.DebugLevel {
			args = append(args, "--debug")
		}
		args = append(args,
			"hostagent",
			"--pidfile", haPIDPath,
			"--socket", haSockPath)
		if prepared.Driver.Info(ctx).Features.CanRunGUI {
			args = append(args, "--run-gui")
		}
		if prepared.GuestAgent != "" {
			args = append(args, "--guestagent", prepared.GuestAgent)
		}
		if prepared.NerdctlArchiveCache != "" {
			args = append(args, "--nerdctl-archive", prepared.NerdctlArchiveCache)
		}
		if showProgress {
			args = append(args, "--progress")
		}
		args = append(args, inst.Name)
		haCmd = exec.CommandContext(ctx, limactl, args...)

		haCmd.SysProcAttr = executil.BackgroundSysProcAttr

		haCmd.Stdout = haStdoutW
		haCmd.Stderr = haStderrW

		if launchHostAgentForeground {
			if isRegisteredToAutoStart {
				logrus.Warn("The instance is registered to start at login, but the --foreground option was given, so starting the instance directly")
			}
			haCmd.SysProcAttr = executil.ForegroundSysProcAttr
			if err := execHostAgentForeground(limactl, haCmd); err != nil {
				return err
			}
		} else if err := haCmd.Start(); err != nil {
			return err
		}
	} else if err = autostart.RequestStart(ctx, inst); err != nil {
		return fmt.Errorf("failed to request start via autostart manager: %w", err)
	}

	if err := waitHostAgentStart(ctx, haPIDPath, haStderrPath); err != nil {
		return err
	}

	watchErrCh := make(chan error)
	go func() {
		watchErrCh <- watchHostAgentEvents(ctx, inst, haStdoutPath, haStderrPath, begin, showProgress)
		close(watchErrCh)
	}()
	waitErrCh := make(chan error)
	if haCmd != nil {
		go func() {
			waitErrCh <- haCmd.Wait()
			close(waitErrCh)
		}()
	} else {
		defer close(waitErrCh)
	}

	select {
	case watchErr := <-watchErrCh:
		// watchErr can be nil
		return watchErr
		// leave the hostagent process running
	case waitErr := <-waitErrCh:
		// waitErr should not be nil
		return fmt.Errorf("host agent process has exited: %w", waitErr)
	}
}

func Start(ctx context.Context, inst *limatype.Instance, launchHostAgentForeground, showProgress bool) error {
	return StartWithPaths(ctx, inst, launchHostAgentForeground, showProgress, "", "")
}

func waitHostAgentStart(_ context.Context, haPIDPath, haStderrPath string) error {
	begin := time.Now()
	deadlineDuration := 5 * time.Second
	deadline := begin.Add(deadlineDuration)
	for {
		if _, err := os.Stat(haPIDPath); !errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("hostagent (%#q) did not start up in %v (hint: see %#q)", haPIDPath, deadlineDuration, haStderrPath)
		}
	}
}

func watchHostAgentEvents(ctx context.Context, inst *limatype.Instance, haStdoutPath, haStderrPath string, begin time.Time, showProgress bool) error {
	ctx, cancel := context.WithTimeout(ctx, watchHostAgentTimeout(ctx))
	defer cancel()

	var (
		printedSSHLocalPort  bool
		receivedRunningEvent bool
		cloudInitCompleted   bool
		err                  error
	)

	// progressLine is non-nil when stderr is a real terminal, so we can render
	// requirement progress with an in-place 🕐 -> ✅ flip; otherwise we
	// fall back to two log lines per step.
	var progressLine *requirementProgressLine
	if isatty.IsTerminal(os.Stderr.Fd()) || isatty.IsCygwinTerminal(os.Stderr.Fd()) {
		progressLine = &requirementProgressLine{w: os.Stderr}
		// Log entries (including the propagated hostagent logs) are written to
		// the same stderr, so they must not be appended to a pending 🕐 line.
		logger := logrus.StandardLogger()
		formatter := logger.Formatter
		logger.SetFormatter(&progressLogFormatter{Formatter: formatter, line: progressLine})
		defer func() {
			logger.SetFormatter(formatter)
			progressLine.end()
		}()
	}
	// lastProgressKey is the "step/total:done:failed" of the most recently
	// rendered RequirementProgress, used to suppress duplicate renders
	// when the same event is observed more than once.
	var lastProgressKey string

	if showSerial(ctx) {
		stopSerial, serialErr := startSerialTailers(ctx, serialLogPaths(inst.Dir), func(line string) {
			logrus.Infof("[serial] %s", line)
		})
		if serialErr != nil {
			return serialErr
		}
		defer stopSerial()
	}

	onEvent := func(ev hostagentevents.Event) bool {
		if p := ev.Status.RequirementProgress; p != nil {
			renderRequirementProgress(p, progressLine, &lastProgressKey)
			return false
		}
		if !printedSSHLocalPort && ev.Status.SSHLocalPort != 0 {
			logrus.Infof("SSH Local Port: %d", ev.Status.SSHLocalPort)
			printedSSHLocalPort = true

			// Update the instance's SSH port
			inst.SSHLocalPort = ev.Status.SSHLocalPort
		}

		if showProgress && ev.Status.CloudInitProgress != nil {
			progress := ev.Status.CloudInitProgress
			if progress.Active && progress.LogLine == "" {
				logrus.Infof("Cloud-init provisioning started...")
			}

			if progress.LogLine != "" {
				logrus.Infof("[cloud-init] %s", progress.LogLine)
			}

			if progress.Completed {
				cloudInitCompleted = true
				logrus.Infof("Cloud-init progress monitoring done.")
			}
		}
		if len(ev.Status.Errors) > 0 {
			logrus.Errorf("%+v", ev.Status.Errors)
		}
		if ev.Status.Exiting {
			err = fmt.Errorf("exiting, status=%+v (hint: see %#q)", ev.Status, haStderrPath)
			return true
		} else if ev.Status.Running {
			receivedRunningEvent = true
			if ev.Status.Degraded {
				logrus.Warnf("DEGRADED. The VM seems running, but file sharing and port forwarding may not work. (hint: see %#q)", haStderrPath)
				err = fmt.Errorf("degraded, status=%+v", ev.Status)
				return true
			}

			if xerr := runAnsibleProvision(ctx, inst); xerr != nil {
				err = xerr
				return true
			}

			if showProgress && !cloudInitCompleted {
				return false
			}

			if !isLaunchingShell(ctx) {
				if *inst.Config.Plain {
					logrus.Infof("READY. Run `ssh -F %s %s` to open the shell.", shellescape.Quote(inst.SSHConfigFile), inst.Hostname)
				} else {
					logrus.Infof("READY. Run `%s` to open the shell.", LimactlShellCmd(inst.Name))
				}
			}
			_ = ShowMessage(inst)
			err = nil
			return true
		}
		return false
	}

	if xerr := hostagentevents.Watch(ctx, haStdoutPath, haStderrPath, begin, true, onEvent); xerr != nil {
		return xerr
	}

	if err != nil {
		return err
	}

	if !receivedRunningEvent {
		return errors.New("did not receive an event with the `running` status")
	}

	return nil
}

// renderRequirementProgress prints a RequirementProgress event. On a TTY
// (line != nil) it keeps the pending "🕐" line on the current row and
// overwrites it in place with "✅" (or "❌") when the step completes, so each
// step occupies a single line. On a non-TTY (piped output, log file) each
// transition becomes a regular log line via logrus.
//
// `lastKey` holds the "step/total:done:failed" key of the previously rendered
// event so identical consecutive renders can be deduplicated.
func renderRequirementProgress(p *hostagentevents.RequirementProgress, line *requirementProgressLine, lastKey *string) {
	// Dedup identical consecutive renders. The hostagent should only emit
	// one event per state transition, but if the same RequirementProgress
	// gets replayed (e.g. carried along on an unrelated status event) we
	// must not redraw, otherwise the pending line would be reprinted on
	// every unrelated event and either spam the log (non-TTY) or fight
	// with interleaved logrus output (TTY).
	key := fmt.Sprintf("%d/%d:%t:%t", p.Step, p.Total, p.Done, p.Failed)
	if key == *lastKey {
		return
	}
	*lastKey = key

	var s string
	switch {
	case p.Failed:
		s = fmt.Sprintf("(%2d/%d) ❌ %s", p.Step, p.Total, p.Description)
	case p.Done:
		s = fmt.Sprintf("(%2d/%d) ✅ %s", p.Step, p.Total, p.Description)
	default:
		s = fmt.Sprintf("(%2d/%d) 🕐 %s%s", p.Step, p.Total, p.Description, p.Suffix)
	}
	if line == nil {
		logrus.Info(s)
		return
	}
	line.draw(s, p.Done || p.Failed)
}

const clearEOL = "\033[K"

// requirementProgressLine draws requirement progress on a TTY. A pending
// "🕐" line is drawn without a trailing newline, so that it can be
// overwritten in place when the step completes.
type requirementProgressLine struct {
	mu      sync.Mutex
	w       io.Writer
	pending string // the pending line currently drawn, if any
}

// draw overwrites the current row with s. A completed line ends with a
// newline; a pending one does not, and is remembered so that it can be
// redrawn after log entries.
func (l *requirementProgressLine) draw(s string, completed bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if completed {
		l.pending = ""
		fmt.Fprintf(l.w, "\r%s%s\n", clearEOL, s)
		return
	}
	l.pending = s
	fmt.Fprintf(l.w, "\r%s%s", clearEOL, s)
}

// end terminates the pending line, if any, so that whatever is printed next
// (e.g. an error) starts on a new row.
func (l *requirementProgressLine) end() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.pending != "" {
		fmt.Fprintln(l.w)
		l.pending = ""
	}
}

// progressLogFormatter wraps a logrus formatter so that a log entry written
// while a "🕐" line is pending clears that line first, and then redraws it
// below the entry. Wrapping the formatter rather than the logger output keeps
// the terminal detection of logrus.TextFormatter working on the real stderr.
type progressLogFormatter struct {
	logrus.Formatter
	line *requirementProgressLine
}

func (f *progressLogFormatter) Format(entry *logrus.Entry) ([]byte, error) {
	b, err := f.Formatter.Format(entry)
	if err != nil {
		return nil, err
	}
	f.line.mu.Lock()
	pending := f.line.pending
	f.line.mu.Unlock()
	if pending == "" {
		return b, nil
	}
	return slices.Concat([]byte("\r"+clearEOL), b, []byte(pending)), nil
}

type watchHostAgentEventsTimeoutKey struct{}

// WithWatchHostAgentTimeout sets the value of the timeout to use for
// watchHostAgentEvents in the given Context.
func WithWatchHostAgentTimeout(ctx context.Context, timeout time.Duration) context.Context {
	return context.WithValue(ctx, watchHostAgentEventsTimeoutKey{}, timeout)
}

type launchingShellKey struct{}

// WithLaunchingShell marks the context as launching a shell after start,
// suppressing the "READY. Run ... to open the shell" message.
func WithLaunchingShell(ctx context.Context) context.Context {
	return context.WithValue(ctx, launchingShellKey{}, true)
}

// IsLaunchingShell returns whether the launching shell flag is set in the context.
func isLaunchingShell(ctx context.Context) bool {
	v, _ := ctx.Value(launchingShellKey{}).(bool)
	return v
}

type showSerialKey struct{}

// WithShowSerial marks the context to tail the VM serial log during startup.
func WithShowSerial(ctx context.Context) context.Context {
	return context.WithValue(ctx, showSerialKey{}, true)
}

func showSerial(ctx context.Context) bool {
	v, _ := ctx.Value(showSerialKey{}).(bool)
	return v
}

func serialLogPaths(instDir string) []string {
	return []string{
		filepath.Join(instDir, filenames.SerialLog),
		filepath.Join(instDir, filenames.SerialPCILog),
		filepath.Join(instDir, filenames.SerialVirtioLog),
	}
}

func startSerialTailers(ctx context.Context, paths []string, logLine func(string)) (func(), error) {
	stops := make([]func(), 0, len(paths))
	stopAll := func() {
		for _, stop := range stops {
			stop()
		}
	}
	for _, p := range paths {
		stop, err := startSerialTailer(ctx, p, logLine)
		if err != nil {
			stopAll()
			return nil, err
		}
		stops = append(stops, stop)
	}
	return stopAll, nil
}

func startSerialTailer(ctx context.Context, path string, logLine func(string)) (func(), error) {
	t, err := tail.TailFile(path, tail.Config{
		// Avoid blocking on fsnotify watch removal during Windows shutdown.
		Poll:          runtime.GOOS == "windows",
		Follow:        true,
		CompleteLines: true,
		ReOpen:        true,
		MustExist:     false,
		Logger:        tail.DiscardingLogger,
	})
	if err != nil {
		return nil, err
	}
	tailCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-tailCtx.Done():
				return
			case line, ok := <-t.Lines:
				if !ok || line == nil {
					return
				}
				if line.Err != nil {
					logrus.WithError(line.Err).Debugf("error tailing serial log %#q", path)
					continue
				}
				clean := strutil.RemoveControlChars(line.Text)
				if clean != "" {
					logLine(clean)
				}
			}
		}
	}()
	return func() {
		cancel()
		_ = t.Stop()
		// Do NOT call t.Cleanup(), it prevents the process from ever tailing the file again.
		<-done
	}, nil
}

// watchHostAgentTimeout returns the value of the timeout to use for
// watchHostAgentEvents contained in the given Context, or its default value.
func watchHostAgentTimeout(ctx context.Context) time.Duration {
	if timeout, ok := ctx.Value(watchHostAgentEventsTimeoutKey{}).(time.Duration); ok {
		return timeout
	}
	return DefaultWatchHostAgentEventsTimeout
}

func LimactlShellCmd(instName string) string {
	shellCmd := fmt.Sprintf("limactl shell %s", instName)
	if instName == "default" {
		shellCmd = "lima"
	}
	return shellCmd
}

func ShowMessage(inst *limatype.Instance) error {
	if inst.Message == "" {
		return nil
	}
	t, err := template.New("message").Parse(inst.Message)
	if err != nil {
		return err
	}
	data, err := store.AddGlobalFields(inst)
	if err != nil {
		return err
	}
	var b bytes.Buffer
	if err := t.Execute(&b, data); err != nil {
		return err
	}
	scanner := bufio.NewScanner(&b)
	logrus.Infof("Message from the instance %#q:", inst.Name)
	for scanner.Scan() {
		// Avoid prepending logrus "INFO" header, for ease of copy pasting
		fmt.Fprintln(logrus.StandardLogger().Out, scanner.Text())
	}
	return scanner.Err()
}

// prepareDisk resizes the VM disk if its size differs from the configured size.
// Returns nil if the disk does not yet exist (instance not yet initialized).
func prepareDisk(ctx context.Context, inst *limatype.Instance) error {
	disk := filepath.Join(inst.Dir, filenames.Disk)

	_, err := os.Stat(disk)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	f, err := os.Open(disk)
	if err != nil {
		return err
	}
	defer f.Close()

	img, err := qcow2reader.Open(f)
	if err != nil {
		return err
	}

	diskSize := img.Size()

	if img.Type() == vhdx.Type {
		logrus.Warn("Skip resizing the instance because go-qcow2reader cannot read vhdx type image")
		return nil
	}

	if inst.Disk == diskSize {
		return nil
	}

	logrus.Infof("Resize instance %s's disk from %s to %s", inst.Name, units.BytesSize(float64(diskSize)), units.BytesSize(float64(inst.Disk)))

	if inst.Disk < diskSize {
		inst.Disk = diskSize
		return errors.New("disk shrinking is not supported")
	}

	diskUtil := proxyimgutil.NewDiskUtil(ctx)

	return diskUtil.ResizeDisk(ctx, disk, inst.Disk)
}
