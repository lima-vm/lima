// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"al.essio.dev/pkg/shellescape"
	"github.com/coreos/go-semver/semver"
	"github.com/lima-vm/sshocker/pkg/ssh"
	"github.com/mattn/go-isatty"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/lima-vm/lima/v2/pkg/autostart"
	"github.com/lima-vm/lima/v2/pkg/copytool"
	"github.com/lima-vm/lima/v2/pkg/envutil"
	"github.com/lima-vm/lima/v2/pkg/fsutil"
	"github.com/lima-vm/lima/v2/pkg/instance"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
	"github.com/lima-vm/lima/v2/pkg/localpathutil"
	"github.com/lima-vm/lima/v2/pkg/networks/reconcile"
	"github.com/lima-vm/lima/v2/pkg/sshutil"
	"github.com/lima-vm/lima/v2/pkg/store"
	"github.com/lima-vm/lima/v2/pkg/uiutil"
)

const shellHelp = `Execute shell in Lima

lima command is provided as an alias for limactl shell $LIMA_INSTANCE. $LIMA_INSTANCE defaults to "` + DefaultInstanceName + `".

By default, the first 'ssh' executable found in the host's PATH is used to connect to the Lima instance.
A custom ssh alias can be used instead by setting the $` + sshutil.EnvShellSSH + ` environment variable.

Environment Variables:
  --preserve-env: Propagates host environment variables to the guest instance.
                  Use LIMA_SHELLENV_BLOCK to specify variables to block (prefix with + to extend the default blocklist).
                  Use LIMA_SHELLENV_ALLOW to exempt specific variables from the blocklist.
  --allow-env, --block-env: Append patterns to LIMA_SHELLENV_ALLOW and LIMA_SHELLENV_BLOCK
                  (or to the default blocklist) for this command only. Both imply --preserve-env.

Hint: try --debug to show the detailed logs, if it seems hanging (mostly due to some SSH issue).
`

func newShellCommand() *cobra.Command {
	shellCmd := &cobra.Command{
		Use:               "shell [flags] INSTANCE [COMMAND...]",
		SuggestFor:        []string{"ssh"},
		Short:             "Execute shell in Lima",
		Long:              shellHelp,
		Args:              WrapArgsError(cobra.ArbitraryArgs),
		RunE:              shellAction,
		ValidArgsFunction: shellBashComplete,
		SilenceErrors:     true,
		GroupID:           basicCommand,
	}

	shellCmd.Flags().SetInterspersed(false)

	shellCmd.Flags().String("instance", "", "Instance name (used by the lima wrapper script)")
	_ = shellCmd.Flags().MarkHidden("instance")
	shellCmd.Flags().String("shell", "", "Shell interpreter, e.g. /bin/bash")
	shellCmd.Flags().String("workdir", "", "Working directory")
	shellCmd.Flags().Bool("reconnect", false, "Reconnect to the SSH session")
	shellCmd.Flags().Bool("preserve-env", false, "Propagate environment variables to the shell")
	shellCmd.Flags().StringSlice("allow-env", []string{}, "Comma-separated list of additional environment variable patterns to allow (implies --preserve-env)")
	shellCmd.Flags().StringSlice("block-env", []string{}, "Comma-separated list of additional environment variable patterns to block (implies --preserve-env)")
	shellCmd.Flags().Bool("start", false, "Start the instance if it is not already running")
	shellCmd.Flags().String("sync", "", "Copy a host directory to the guest and vice-versa upon exit")
	shellCmd.Flags().StringArray("sync-exclude", nil, "Exclude pattern for --sync (can be specified multiple times)")

	return shellCmd
}

const (
	rsyncMinimumSrcDirDepth = 4 // Depth of "/Users/USER" is 3.
	colorGray               = "\033[0;90m"
	colorNone               = "\033[0m"
)

func shellAction(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	flags := cmd.Flags()
	tty, err := flags.GetBool("tty")
	if err != nil {
		return err
	}

	// When --instance is specified, all positional args are treated as COMMAND.
	// Otherwise, the first positional arg is the instance name (backward compatible).
	instName, err := flags.GetString("instance")
	if err != nil {
		return err
	}
	if instName != "" {
		// All args are COMMAND; prepend a placeholder instance name so the rest of the code works unchanged.
		args = append([]string{instName}, args...)
	} else if len(args) == 0 {
		instName = DefaultInstanceName
		args = append([]string{instName}, args...)
	} else {
		// simulate the behavior of double dash
		newArg := []string{}
		if len(args) >= 2 && args[1] == "--" {
			newArg = append(newArg, args[:1]...)
			newArg = append(newArg, args[2:]...)
			args = newArg
		}
		instName = args[0]
	}

	if len(args) >= 2 {
		switch args[1] {
		case "create", "start", "delete", "shell":
			// `lima start` (alias of `limactl $LIMA_INSTANCE start`) is probably a typo of `limactl start`
			logrus.Warnf("Perhaps you meant `limactl %s`?", strings.Join(args[1:], " "))
		}
	}

	inst, err := store.Inspect(ctx, instName)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if syncDirVal, _ := flags.GetString("sync"); syncDirVal != "" {
				return fmt.Errorf("instance %#q does not exist; note that `--sync` takes a directory and consumed %#q (usage: `--sync DIR INSTANCE`)", instName, syncDirVal)
			}
			return fmt.Errorf("instance %#q does not exist, run `limactl create %s` to create a new instance", instName, instName)
		}
		return err
	}
	if len(inst.Errors) > 0 {
		logrus.WithError(errors.Join(inst.Errors...)).Errorf("Instance %#q has configuration errors", instName)
	}
	if inst.Config == nil {
		return fmt.Errorf("instance %#q has no configuration", instName)
	}
	if inst.Status == limatype.StatusStopped {
		startNow, err := flags.GetBool("start")
		if err != nil {
			return err
		}

		if tty && !flags.Changed("start") {
			startNow, err = askWhetherToStart(cmd)
			if err != nil {
				return err
			}
		}

		if !startNow {
			return fmt.Errorf("instance %#q is stopped, run `limactl start %s` to start the instance", instName, instName)
		}

		// Network reconciliation will be performed by the process launched by the autostart manager
		if registered, err := autostart.IsRegistered(ctx, inst); err != nil && !errors.Is(err, autostart.ErrNotSupported) {
			return fmt.Errorf("failed to check if the autostart entry for instance %#q is registered: %w", inst.Name, err)
		} else if !registered {
			err = reconcile.Reconcile(ctx, inst.Name)
			if err != nil {
				return err
			}
		}

		err = instance.Start(instance.WithLaunchingShell(ctx), inst, false, false)
		if err != nil {
			return err
		}

		inst, err = store.Inspect(ctx, instName)
		if err != nil {
			return err
		}
	}

	restart, err := cmd.Flags().GetBool("reconnect")
	if err != nil {
		return err
	}
	if restart && sshutil.IsControlMasterExisting(inst.Dir) {
		logrus.Infof("Exiting ssh session for the instance %#q", instName)
		if err := exitSSHMaster(ctx, inst); err != nil {
			return err
		}
	}

	syncDirVal, err := flags.GetString("sync")
	if err != nil {
		return fmt.Errorf("failed to get sync flag: %w", err)
	}
	syncHostWorkdir := syncDirVal != ""
	if err := validateSyncFlagValue(flags, syncDirVal); err != nil {
		return err
	}
	if syncHostWorkdir && len(inst.Config.Mounts) > 0 {
		return errors.New("cannot use `--sync` when the instance has host mounts configured, start the instance with `--mount-none` to disable mounts")
	}
	// A wsl2 guest already reaches the host directory through the /mnt automount,
	// so `--sync` cannot isolate it from host files the way it does elsewhere.
	if syncHostWorkdir && inst.VMType == limatype.WSL2 {
		return errors.New("cannot use `--sync` with a wsl2 instance, the host directory is already visible in the guest")
	}

	syncExcludes, err := flags.GetStringArray("sync-exclude")
	if err != nil {
		return fmt.Errorf("failed to get sync-exclude flag: %w", err)
	}
	if len(syncExcludes) > 0 && !syncHostWorkdir {
		return errors.New("cannot use `--sync-exclude` without `--sync`")
	}

	// When workDir is explicitly set, the shell MUST have workDir as the cwd, or exit with an error.
	//
	// changeDirCmd := "cd workDir || exit 1"                  if workDir != ""
	//              := "cd guestCurrentDir || cd guestHomeDir" if workDir == ""
	var changeDirCmd string
	// hostCurrentDirNative is the path as the host sees it. hostCurrentDir is the
	// form the guest and the copy tool receive, which on Windows differs.
	var hostCurrentDir, hostCurrentDirNative string
	if syncDirVal != "" {
		hostCurrentDirNative, err = filepath.Abs(syncDirVal)
	} else {
		hostCurrentDirNative, err = os.Getwd()
	}
	if err == nil {
		hostCurrentDir = hostCurrentDirNative
		if runtime.GOOS == "windows" {
			hostCurrentDir, err = mountDirFromWindowsDir(ctx, inst, hostCurrentDirNative)
		}
	}

	if err != nil {
		// An empty hostCurrentDir would reach rsync as the toolchain root.
		if syncHostWorkdir {
			return fmt.Errorf("failed to determine the host directory to sync: %w", err)
		}
		changeDirCmd = "false"
		logrus.WithError(err).Warn("failed to get the current directory")
	}
	if syncHostWorkdir {
		if _, err := exec.LookPath(string(copytool.BackendRsync)); err != nil {
			return fmt.Errorf("rsync is required for `--sync` but not found: %w", err)
		}

		// Measure the host's own path. The form hostCurrentDir carries on Windows
		// adds one component (/c/...) or two (/cygdrive/c/...).
		srcWdDepth := pathDepth(hostCurrentDirNative, runtime.GOOS == "windows")
		if srcWdDepth < rsyncMinimumSrcDirDepth {
			return fmt.Errorf("expected the depth of the host working directory (%#q) to be at least %d, only got %d (Hint: %s)",
				hostCurrentDirNative, rsyncMinimumSrcDirDepth, srcWdDepth, "cd to a deeper directory")
		}
		// rsync acts on hostCurrentDir, so measure that too: cygpath can report
		// success without writing a path, and an fstab can map a deep directory
		// onto a shallow one. It is always POSIX form, even on Windows.
		if dstWdDepth := pathDepth(hostCurrentDir, false); dstWdDepth < rsyncMinimumSrcDirDepth {
			return fmt.Errorf("expected the depth of the converted host working directory (%#q) to be at least %d, only got %d",
				hostCurrentDir, rsyncMinimumSrcDirDepth, dstWdDepth)
		}
	}

	var destRsyncDir string
	workDir, err := cmd.Flags().GetString("workdir")
	if err != nil {
		return err
	}
	if workDir != "" && syncHostWorkdir {
		return errors.New("cannot use `--workdir` and `--sync` at the same time")
	}
	if syncHostWorkdir {
		destRsyncDir = *inst.Config.User.Home + hostCurrentDir
	}
	hostHomeDirNative, err := os.UserHomeDir()
	hostHomeDir := hostHomeDirNative
	if err == nil && runtime.GOOS == "windows" {
		hostHomeDir, err = mountDirFromWindowsDir(ctx, inst, hostHomeDirNative)
	}
	if err != nil {
		logrus.WithError(err).Warn("failed to get the home directory")
		hostHomeDir = ""
	}

	guestCurrentDir := mountedGuestPath(inst.Config.Mounts, hostCurrentDirNative)
	guestHomeDir := mountedGuestPath(inst.Config.Mounts, hostHomeDirNative)
	if inst.VMType == limatype.WSL2 {
		// The /mnt automount exposes every host directory to a wsl2 guest.
		guestCurrentDir, guestHomeDir = hostCurrentDir, hostHomeDir
	}

	switch {
	case workDir != "":
		changeDirCmd = fmt.Sprintf("cd %s || exit 1", shellescape.Quote(workDir))
	case guestCurrentDir != "":
		changeDirCmd = fmt.Sprintf("cd %s", shellescape.Quote(guestCurrentDir))
		if guestHomeDir != "" {
			changeDirCmd = fmt.Sprintf("%s || cd %s", changeDirCmd, shellescape.Quote(guestHomeDir))
		}
	case syncHostWorkdir:
		changeDirCmd = fmt.Sprintf("cd %s", shellescape.Quote(destRsyncDir))
	case guestHomeDir != "":
		changeDirCmd = fmt.Sprintf("cd %s", shellescape.Quote(guestHomeDir))
	default:
		logrus.Debug("the host home does not seem mounted, so the guest shell will have a different cwd")
	}

	if changeDirCmd == "" {
		changeDirCmd = "false"
	}
	logrus.Debugf("changeDirCmd=%#q", changeDirCmd)

	shell, err := cmd.Flags().GetString("shell")
	if err != nil {
		return err
	}
	if *inst.Config.OS == limatype.WINDOWS {
		if shell == "" {
			if inst.Config.User.Shell != nil {
				shell = *inst.Config.User.Shell
			} else {
				shell = "cmd.exe"
			}
		}
		if !limayaml.IsSupportedWindowsShell(shell) {
			return fmt.Errorf("unsupported shell %#q for Windows guest, must be one of %v", shell, limayaml.SupportedWindowsShells)
		}
	} else if shell == "" {
		if inst.Config.User.Shell != nil {
			shell = shellescape.Quote(*inst.Config.User.Shell)
		} else {
			shell = `"$SHELL"`
		}
	} else {
		shell = shellescape.Quote(shell)
	}
	// Handle environment variable propagation
	var envPrefix string
	preserveEnv, err := cmd.Flags().GetBool("preserve-env")
	if err != nil {
		return err
	}
	allowEnv, err := cmd.Flags().GetStringSlice("allow-env")
	if err != nil {
		return err
	}
	if err := envutil.ValidatePatterns(allowEnv); err != nil {
		return fmt.Errorf("invalid --allow-env pattern: %w", err)
	}
	blockEnv, err := cmd.Flags().GetStringSlice("block-env")
	if err != nil {
		return err
	}
	if err := envutil.ValidatePatterns(blockEnv); err != nil {
		return fmt.Errorf("invalid --block-env pattern: %w", err)
	}
	if len(allowEnv) > 0 || len(blockEnv) > 0 {
		preserveEnv = true
	}
	if err := validateWindowsShellFlags(inst, workDir, preserveEnv); err != nil {
		return err
	}
	if preserveEnv {
		filteredEnv := envutil.FilterEnvironment(allowEnv, blockEnv)
		if len(filteredEnv) > 0 {
			envPrefix = "env "
			for _, envVar := range filteredEnv {
				envPrefix += shellescape.Quote(envVar) + " "
			}
		}
	}

	// -l is known to be available in bash, zsh, and FreeBSD sh.
	// Note that --login is not available in FreeBSD sh.
	script := fmt.Sprintf("%s ; exec %s%s -l", changeDirCmd, envPrefix, shell)
	if *inst.Config.OS == limatype.WINDOWS {
		// TODO: When we implement a file mount for Windows guest, we should change directory here.
		script = windowsQuoteShell(shell)
	}
	if len(args) > 1 {
		quotedArgs := make([]string, len(args[1:]))
		parsingEnv := true
		for i, arg := range args[1:] {
			if parsingEnv && isEnv(arg) {
				quotedArgs[i] = quoteEnv(arg)
			} else {
				parsingEnv = false
				quotedArgs[i] = shellescape.Quote(arg)
			}
		}
		switch *inst.Config.OS {
		case limatype.WINDOWS:
			// cmd.exe uses "/c", while powershell.exe / pwsh.exe use "-Command".
			flag := windowsShellCommandFlag(shell)
			// On Windows, commands should be double-quoted.
			script += fmt.Sprintf(` %s "%s"`, flag, strings.Join(quotedArgs, " "))
		default:
			script += fmt.Sprintf(
				" -c %s",
				shellescape.Quote(strings.Join(quotedArgs, " ")),
			)
		}
	}

	sshExe, err := sshutil.NewSSHExe()
	if err != nil {
		return err
	}

	sshOpts, err := sshutil.SSHOpts(
		ctx,
		sshExe,
		inst.Dir,
		*inst.Config.User.Name,
		*inst.Config.SSH.LoadDotSSHPubKeys,
		*inst.Config.SSH.ForwardAgent,
		*inst.Config.SSH.ForwardX11,
		*inst.Config.SSH.ForwardX11Trusted)
	if err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		// Remove ControlMaster, ControlPath, and ControlPersist options,
		// because Cygwin-based SSH clients do not support multiplexing when executing commands.
		// References:
		//   https://inbox.sourceware.org/cygwin/c98988a5-7e65-4282-b2a1-bb8e350d5fab@acm.org/T/
		//   https://stackoverflow.com/questions/20959792/is-ssh-controlmaster-with-cygwin-on-windows-actually-possible
		// By removing these options:
		//   - Avoids execution failures when the control master is not yet available.
		//   - Prevents error messages such as:
		//     > mux_client_request_session: read from master failed: Connection reset by peer
		//     > ControlSocket ....sock already exists, disabling multiplexing
		sshOpts = sshutil.SSHOptsRemovingControlPath(sshOpts)
	}
	sshArgs := append([]string{}, sshExe.Args...)
	sshArgs = append(sshArgs, sshutil.SSHArgsFromOpts(sshOpts)...)

	var (
		sshExecForRsync *exec.Cmd
		rsync           copytool.CopyTool
		excludeArgs     []string
	)
	if syncHostWorkdir {
		logrus.Infof("Syncing host current directory(%s) to guest instance...", hostCurrentDir)
		sshExecForRsync = exec.CommandContext(ctx, sshExe.Exe, sshArgs...)

		// Create the destination directory in the guest instance,
		// we could have done this by using `--rsync-path` but it's more
		// complex to quote properly.
		if err := executeSSHForRsync(ctx, *sshExecForRsync, inst.SSHLocalPort, inst.SSHAddress, fmt.Sprintf("mkdir -p %s", shellescape.Quote(destRsyncDir))); err != nil {
			return fmt.Errorf("failed to create the synced workdir in guest instance: %w", err)
		}

		// Quote the destination path for rsync versions before 3.2.4, where --protect-args is not the default
		// and the remote shell would split paths containing spaces.
		rsyncVer, err := rsyncVersion(ctx)
		if err != nil {
			return fmt.Errorf("failed to get rsync version: %w", err)
		}
		if rsyncVer.LessThan(*semver.New("3.2.4")) {
			destRsyncDir = shellescape.Quote(destRsyncDir)
		}

		// The trailing slash makes rsync mirror the contents of the source directory into
		// the destination directory, instead of copying the source directory into it like
		// `limactl copy -r` does. Options.Recursive is deliberately left unset, so that
		// the paths reach rsync as they are; `-a` already implies `-r`.
		paths := []string{
			hostCurrentDir + "/",
			fmt.Sprintf("%s:%s/", inst.Name, destRsyncDir),
		}
		excludeArgs, err = buildSyncExcludeArgs(syncExcludes, hostCurrentDirNative, hostCurrentDir)
		if err != nil {
			return err
		}
		rsync, err = copytool.New(ctx, string(copytool.BackendRsync), paths, &copytool.Options{
			Verbose:        false,
			AdditionalArgs: syncArgs(excludeArgs),
		})
		if err != nil {
			return err
		}
		logrus.Debugf("using copy tool %#q", rsync.Name())

		if err := rsyncDirectory(ctx, cmd, rsync, paths, nil); err != nil {
			return fmt.Errorf("failed to rsync to the guest %w", err)
		}
		logrus.Infof("Successfully synced host current directory to guest(%s) instance.", destRsyncDir)
	}

	if isatty.IsTerminal(os.Stdout.Fd()) || isatty.IsCygwinTerminal(os.Stdout.Fd()) {
		// required for showing the shell prompt: https://stackoverflow.com/a/626574
		sshArgs = append(sshArgs, "-t")
	}
	if _, present := os.LookupEnv("COLORTERM"); present {
		// SendEnv config is cumulative, with already existing options in ssh_config
		sshArgs = append(sshArgs, "-o", "SendEnv=COLORTERM")
	}
	logLevel := "ERROR"
	// For versions older than OpenSSH 8.9p, LogLevel=QUIET was needed to
	// avoid the "Shared connection to 127.0.0.1 closed." message with -t.
	olderSSH := sshutil.DetectOpenSSHVersion(ctx, sshExe).LessThan(*semver.New("8.9.0"))
	if olderSSH {
		logLevel = "QUIET"
	}
	sshArgs = append(sshArgs, []string{
		"-o", fmt.Sprintf("LogLevel=%s", logLevel),
		"-p", strconv.Itoa(inst.SSHLocalPort),
		inst.SSHAddress,
		"--",
		script,
	}...)
	sshCmd := exec.CommandContext(ctx, sshExe.Exe, sshArgs...)
	sshCmd.Stdin = os.Stdin
	sshCmd.Stdout = os.Stdout
	sshCmd.Stderr = os.Stderr
	logrus.Debugf("executing ssh (may take a long)): %+v", sshCmd.Args)

	// TODO: use syscall.Exec directly (results in losing tty?)
	if err := sshCmd.Run(); err != nil {
		return err
	}

	// Once the shell command finishes, rsync back the changes from guest workdir
	// to the host and delete the guest synced workdir only if the user
	// confirms the changes.
	if syncHostWorkdir {
		tty, err := flags.GetBool("tty")
		if err != nil {
			return err
		}
		return askUserForRsyncBack(ctx, cmd, inst, sshExecForRsync, hostCurrentDir, hostCurrentDirNative, destRsyncDir, rsync, tty, excludeArgs)
	}
	return nil
}

// windowsShellCommandFlag returns the flag used to pass a command string to the
// given Windows shell. cmd.exe uses "/c", while powershell.exe and pwsh.exe use "-Command".
// The shell may be an absolute path (e.g. `C:\Windows\System32\cmd.exe`);
// only its basename is inspected.
func windowsShellCommandFlag(shell string) string {
	if i := strings.LastIndexAny(shell, `/\`); i >= 0 {
		shell = shell[i+1:]
	}
	if strings.EqualFold(shell, "cmd.exe") {
		return "/c"
	}
	return "-Command"
}

// windowsQuoteShell wraps an absolute Windows shell path in double quotes
// when it contains whitespace, so the remote command line parses correctly.
// Already-quoted values are returned unchanged.
func windowsQuoteShell(shell string) string {
	if strings.HasPrefix(shell, `"`) && strings.HasSuffix(shell, `"`) && len(shell) >= 2 {
		return shell
	}
	if !strings.ContainsAny(shell, " \t") {
		return shell
	}
	return `"` + shell + `"`
}

// validateWindowsShellFlags verifies that flags unsupported by Windows guests are not provided.
func validateWindowsShellFlags(inst *limatype.Instance, workDir string, preserveEnv bool) error {
	if inst == nil || inst.Config == nil || inst.Config.OS == nil || *inst.Config.OS != limatype.WINDOWS {
		return nil
	}
	if workDir != "" {
		return errors.New("cannot use `--workdir` with a Windows guest")
	}
	if preserveEnv {
		return errors.New("cannot use `--preserve-env` with a Windows guest")
	}
	return nil
}

// selectPrompt is uiutil.Select, replaced in tests.
var selectPrompt = uiutil.Select

func askUserForRsyncBack(ctx context.Context, cmd *cobra.Command, inst *limatype.Instance, sshCmd *exec.Cmd, hostCurrentDir, hostCurrentDirNative, destRsyncDir string, rsync copytool.CopyTool, tty bool, excludeArgs []string) error {
	remoteSource := fmt.Sprintf("%s:%s", inst.Name, destRsyncDir)
	// See the comment on the trailing slash where the rsync tool is created.
	remoteContents := remoteSource + "/"
	clean := filepath.Clean(hostCurrentDir)
	dirForCleanup := shellescape.Quote(filepath.Join(*inst.Config.User.Home, clean))
	cleanupGuestWorkdir := false

	rsyncBack := func(source string) error {
		if err := rsyncDirectory(ctx, cmd, rsync, []string{source, hostCurrentDir}, nil); err != nil {
			return fmt.Errorf("failed to sync back the changes from guest instance to host: %w", err)
		}
		logrus.Info("Successfully synced back the changes to host.")
		cleanupGuestWorkdir = true
		return nil
	}

	defer func() {
		if !cleanupGuestWorkdir {
			return
		}
		// Clean up the guest synced workdir
		if err := executeSSHForRsync(ctx, *sshCmd, inst.SSHLocalPort, inst.SSHAddress, fmt.Sprintf("rm -rf %s", dirForCleanup)); err != nil {
			logrus.WithError(err).Warn("Failed to clean up guest synced workdir")
		}
	}()

	if !tty {
		return rsyncBack(remoteContents)
	}

	// Beside the project rather than in TMPDIR, which may lie inside it (in reach of
	// --delete) or on a volume of another case sensitivity.
	baseDir, err := os.MkdirTemp(filepath.Dir(hostCurrentDirNative), ".lima-guest-synced-*")
	if err != nil {
		baseDir, err = os.MkdirTemp("", "lima-guest-synced-*")
	}
	if err != nil {
		return fmt.Errorf("failed to create temporary directory: %w; preserving guest synced workdir at %s", err, destRsyncDir)
	}
	defer func() {
		if err := removeAllWritable(baseDir); err != nil {
			logrus.WithError(err).Warnf("Failed to clean up temporary directory %s", baseDir)
		}
	}()
	hostTmpDest := filepath.Join(baseDir, "guest", filepath.Base(hostCurrentDir))
	if err := os.MkdirAll(hostTmpDest, 0o755); err != nil {
		return fmt.Errorf("failed to create temporary directory: %w; preserving guest synced workdir at %s", err, destRsyncDir)
	}
	// The guest is read only once: a guest process could change the directory
	// between the review and "Yes", so both use this snapshot.
	// Unchanged files are copied from the host, so only the changes cross SSH.
	snapshotOpts := &copytool.Options{AdditionalArgs: slices.Concat(syncArgs(excludeArgs), []string{"--copy-dest=" + hostCurrentDir})}
	if err := rsyncDirectory(ctx, cmd, rsync, []string{remoteContents, hostTmpDest}, snapshotOpts); err != nil {
		return fmt.Errorf("failed to sync back the changes from guest instance to host temporary directory: %w; preserving guest synced workdir at %s", err, destRsyncDir)
	}
	snapshotContents := hostTmpDest + "/"

	rawOutput, stats, err := getRsyncStats(ctx, []string{snapshotContents, hostCurrentDir}, excludeArgs)
	if err != nil {
		logrus.WithError(err).Warn("failed to get rsync stats")
	}
	if stats != nil && stats.String() == "" {
		logrus.Info("No changes detected")
		cleanupGuestWorkdir = true
		return nil
	}
	statsMsg := ""
	if stats != nil {
		if s := stats.String(); s != "" {
			statsMsg = fmt.Sprintf(" (%s)", s)
		}
	}

	message := fmt.Sprintf("⚠️ Accept the changes?%s", statsMsg)
	options := []string{
		"Yes",
		"No",
		"View the changed contents",
	}

	var diffSource string

	for {
		ans, err := selectPrompt(message, options)
		if err != nil {
			return fmt.Errorf("failed to open TUI: %w; preserving guest synced workdir at %s", err, destRsyncDir)
		}

		switch ans {
		case 0: // Yes
			return rsyncBack(snapshotContents)
		case 1: // No
			cleanupGuestWorkdir = true
			logrus.Info("Skipping syncing back the changes to host.")
			return nil
		case 2: // View the changed contents
			var diffCmd *exec.Cmd
			if _, err := exec.LookPath("diff"); err != nil {
				logrus.WithError(err).Warn("`diff` not found; showing rsync dry-run output only")
			} else {
				if diffSource == "" {
					if diffSource, err = hostTreeForDiff(ctx, cmd, rsync, hostCurrentDir, baseDir, excludeArgs); err != nil {
						return fmt.Errorf("%w; preserving guest synced workdir at %s", err, destRsyncDir)
					}
				}
				diffCmd = exec.CommandContext(ctx, "diff", "-ruN", "--color=always", diffSource, hostTmpDest)
			}

			pagerArgs := pagerCommand()
			lessCmd := exec.CommandContext(ctx, pagerArgs[0], pagerArgs[1:]...)

			pipeIn, err := lessCmd.StdinPipe()
			if err != nil {
				return fmt.Errorf("failed to create pipe for less: %w", err)
			}
			if diffCmd != nil {
				diffCmd.Stdout = pipeIn
			}
			lessCmd.Stdout = cmd.OutOrStdout()
			lessCmd.Stderr = cmd.OutOrStderr()

			if err := lessCmd.Start(); err != nil {
				return fmt.Errorf("failed to start less: %w", err)
			}

			// Write rsync dry-run output first
			if stats != nil {
				rsyncHead := fmt.Sprintf("%s--- rsync dry-run statistics ---%s", colorGray, colorNone)
				diffHead := fmt.Sprintf("%s--- detailed diff --- %s", colorGray, colorNone)
				if diffCmd == nil {
					diffHead = fmt.Sprintf("%s--- detailed diff unavailable (`diff` not found) --- %s", colorGray, colorNone)
				}
				combinedOutput := fmt.Sprintf(
					"%s\n%s\n\n%s\n\n\n%s\n",
					rsyncHead,
					stats.String(),
					rawOutput,
					diffHead,
				)

				if _, err := fmt.Fprint(pipeIn, combinedOutput); err != nil {
					_ = pipeIn.Close()
					return fmt.Errorf("failed to write rsync stats to pager: %w", err)
				}
			}

			if diffCmd != nil {
				if err := diffCmd.Run(); err != nil {
					// Command `diff` returns exit code 1 when files differ.
					var exitErr *exec.ExitError
					if errors.As(err, &exitErr) && exitErr.ExitCode() >= 2 {
						_ = pipeIn.Close()
						return fmt.Errorf("failed to run diff command: %w", err)
					}
				}
			}

			_ = pipeIn.Close()

			if err := lessCmd.Wait(); err != nil {
				return fmt.Errorf("failed to wait for less command: %w", err)
			}
		}
	}
}

// hostTreeForDiff returns the host tree that the "View" diff compares with the
// guest copy. The guest copy lacks the excluded files, so with excludes this is a
// copy of hostCurrentDir taken by the same rsync tool; otherwise excluded host
// files would show as deletions.
func hostTreeForDiff(ctx context.Context, cmd *cobra.Command, rsync copytool.CopyTool, hostCurrentDir, baseDir string, excludeArgs []string) (string, error) {
	if len(excludeArgs) == 0 {
		return hostCurrentDir, nil
	}
	dir := filepath.Join(baseDir, "host", filepath.Base(hostCurrentDir))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("failed to create temporary directory: %w", err)
	}
	if err := rsyncDirectory(ctx, cmd, rsync, []string{hostCurrentDir + "/", dir}, nil); err != nil {
		return "", fmt.Errorf("failed to copy the host directory to a temporary directory: %w", err)
	}
	return dir, nil
}

// syncArgs returns the rsync options shared by every transfer of the synced directory.
func syncArgs(excludeArgs []string) []string {
	return slices.Concat([]string{"--delete"}, syncIgnoreFileGuard, excludeArgs)
}

// removeAllWritable removes dir, whose subdirectories may carry read-only modes copied from the guest.
func removeAllWritable(dir string) error {
	if os.RemoveAll(dir) == nil {
		return nil
	}
	// WalkDir visits a directory before reading it, so the chmod lets it descend.
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	return os.RemoveAll(dir)
}

// pagerCommand returns the pager command and arguments to use for viewing colored diff output.
func pagerCommand() []string {
	pager := strings.TrimSpace(os.Getenv("PAGER"))
	if pager == "" {
		return []string{"less", "-R"}
	}
	args := strings.Fields(pager)
	if filepath.Base(args[0]) != "less" {
		return args
	}
	if lessHasRawColorFlag(args[1:]) {
		return args
	}
	if lessHasRawColorFlag(strings.Fields(os.Getenv("LESS"))) {
		return args
	}
	return append(args, "-R")
}

func lessHasRawColorFlag(flags []string) bool {
	for _, f := range flags {
		switch f {
		case "-R", "-r", "--RAW-CONTROL-CHARS", "--raw-control-chars":
			return true
		}
		if strings.HasPrefix(f, "-") && !strings.HasPrefix(f, "--") {
			if strings.ContainsAny(f, "Rr") {
				return true
			}
		}
	}
	return false
}

// mountedGuestPath returns the guest path of hostPath under the first mount
// that contains it, or "" when no mount contains it.
func mountedGuestPath(mounts []limatype.Mount, hostPath string) string {
	resolvedPath, err := filepath.EvalSymlinks(hostPath)
	if err != nil {
		resolvedPath = hostPath
	}
	for _, m := range mounts {
		loc, err := localpathutil.Expand(m.Location)
		if err != nil {
			continue
		}
		resolvedLoc, err := filepath.EvalSymlinks(loc)
		if err != nil {
			resolvedLoc = loc
		}
		rel, err := filepath.Rel(resolvedLoc, resolvedPath)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		return path.Join(*m.MountPoint, filepath.ToSlash(rel))
	}
	return ""
}

func executeSSHForRsync(ctx context.Context, sshCmd exec.Cmd, sshLocalPort int, sshAddress, command string) error {
	args := make([]string, len(sshCmd.Args), len(sshCmd.Args)+3)
	copy(args, sshCmd.Args)
	args = append(args, "-p", strconv.Itoa(sshLocalPort), sshAddress)

	// Skip Args[0] (program name) to avoid duplication
	sshRmCmd := exec.CommandContext(ctx, sshCmd.Path, append(args[1:], command)...)
	if err := sshRmCmd.Run(); err != nil {
		return err
	}
	return nil
}

// pathDepth counts the separator-delimited fields of an absolute path,
// collapsing repeated separators. A trailing separator adds no field unless the
// path is a bare root. Pass windows for a path in Windows form: elsewhere a
// backslash is an ordinary filename character, and counting it as a separator
// would score a directory just below the root deep enough to pass the guard.
func pathDepth(path string, windows bool) int {
	slashed := path
	if windows {
		slashed = strings.ReplaceAll(path, `\`, "/")
		// An extended-length or device prefix spells a path the plain form also
		// spells, so drop it before counting. The `UNC` token this leaves behind
		// occupies the field the plain form's leading separator would.
		if strings.HasPrefix(slashed, "//?/") || strings.HasPrefix(slashed, "//./") {
			slashed = slashed[len("//?/"):]
		}
	}
	// A separator run delimits one field. The two leading separators of a UNC
	// path enclose one root, so counting both would clear the minimum depth for
	// a share root.
	for strings.Contains(slashed, "//") {
		slashed = strings.ReplaceAll(slashed, "//", "/")
	}
	// filepath.Clean keeps the trailing separator of a root, so `\\server\share`
	// and `\\server\share\` both reach here. Trim one that leaves a separator
	// behind, which spares the bare roots "/" and `C:\`.
	if trimmed := strings.TrimSuffix(slashed, "/"); strings.Contains(trimmed, "/") {
		slashed = trimmed
	}
	return strings.Count(slashed, "/") + 1
}

func rsyncVersion(ctx context.Context) (*semver.Version, error) {
	out, err := exec.CommandContext(ctx, string(copytool.BackendRsync), "--version").Output()
	if err != nil {
		return nil, err
	}

	// `rsync  version 3.2.7  protocol version 31`
	re := regexp.MustCompile(`version (\d+\.\d+\.\d+)`)
	matches := re.FindSubmatch(out)
	if len(matches) < 2 {
		return nil, errors.New("failed to parse rsync version")
	}
	return semver.NewVersion(string(matches[1]))
}

// Syncs a directory from host to guest and vice-versa. It creates a directory in the guest's home directory and copies the contents of the host's
// current working directory into it. The guest directory paths should be prefixed with `<InstanceName>:` followed by the path.
func rsyncDirectory(ctx context.Context, cmd *cobra.Command, rsync copytool.CopyTool, paths []string, opts *copytool.Options) error {
	rsyncCmd, err := rsync.Command(ctx, paths, opts)
	if err != nil {
		return err
	}
	rsyncCmd.Stdout = cmd.OutOrStdout()
	rsyncCmd.Stderr = cmd.OutOrStderr()
	logrus.Debugf("executing rsync: %+v", rsyncCmd.Args)
	return rsyncCmd.Run()
}

func mountDirFromWindowsDir(ctx context.Context, inst *limatype.Instance, dir string) (string, error) {
	if inst.VMType == limatype.WSL2 {
		distroName := "lima-" + inst.Name
		return fsutil.WindowsSubsystemPathForLinux(ctx, dir, distroName)
	}
	return fsutil.WindowsSubsystemPath(ctx, dir)
}

func shellBashComplete(cmd *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	return bashCompleteInstanceNames(cmd)
}

func isEnv(arg string) bool {
	return len(strings.Split(arg, "=")) > 1
}

func quoteEnv(arg string) string {
	env := strings.SplitN(arg, "=", 2)
	env[1] = shellescape.Quote(env[1])
	return strings.Join(env, "=")
}

type rsyncStats struct {
	Added    int
	Deleted  int
	Modified int
	Metadata int
}

func (s *rsyncStats) String() string {
	if s.Added == 0 && s.Deleted == 0 && s.Modified == 0 && s.Metadata == 0 {
		return ""
	}
	return fmt.Sprintf("added: %d, deleted: %d, modified: %d, metadata: %d", s.Added, s.Deleted, s.Modified, s.Metadata)
}

// getRsyncStats dry-runs the rsync transfer of paths and counts the changes it reports.
func getRsyncStats(ctx context.Context, paths, excludeArgs []string) (string, *rsyncStats, error) {
	rsync, err := copytool.New(ctx, string(copytool.BackendRsync), paths, &copytool.Options{
		Verbose: true,
		AdditionalArgs: slices.Concat([]string{
			"--dry-run",
			"--itemize-changes",
			"-ah",
			"--delete",
		}, syncIgnoreFileGuard, excludeArgs),
	})
	if err != nil {
		return "", nil, err
	}

	rsyncCmd, err := rsync.Command(ctx, paths, nil)
	if err != nil {
		return "", nil, err
	}
	logrus.Debugf("executing rsync for stats: %+v", rsyncCmd.Args)

	out, err := rsyncCmd.Output()
	if err != nil {
		return "", nil, err
	}
	output := string(out)
	return output, parseRsyncStats(output), nil
}

// parseRsyncStats parses the output of `rsync --itemize-changes` to extract file operation statistics.
//
// Rsync itemized format: YXcstpoguax  path/to/file
// Where Y=update type, X=file type, c=checksum status, and positions 3-10 are other attributes.
//
// Examples:
//
//	>f+++++++++ file.txt    → Added (new file received)
//	>f.st...... file.txt    → Modified (existing file updated)
//	*deleting   file.txt    → Deleted
//
// Logic:
//
// - `*deleting`: Count as Deleted.
// - Update type `<` (sent), `>` (received), or `c` (local change):
//   - If checksum is `+` (created): Count as Added.
//   - Otherwise: Count as Modified.
//
// - Update type `.` with non-`.` metadata attributes (positions 3-10):
//   - Count as Metadata.
func parseRsyncStats(output string) *rsyncStats {
	var s rsyncStats
	for line := range strings.SplitSeq(output, "\n") {
		// GNU rsync prints 11 attribute characters and openrsync prints 9;
		// the file name follows the first space.
		attrs, _, ok := strings.Cut(line, " ")
		if !ok || len(attrs) < 9 {
			continue
		}

		if attrs == "*deleting" {
			s.Deleted++
			continue
		}

		updateType := attrs[0]
		checksum := attrs[2]

		if updateType == '<' || updateType == '>' || updateType == 'c' {
			if checksum == '+' {
				s.Added++
			} else {
				s.Modified++
			}
			continue
		}

		if updateType == '.' && hasMetadataDelta(attrs[2:]) {
			s.Metadata++
		}
	}
	return &s
}

// syncIgnoreFileGuard keeps the guest from creating or rewriting the filter file
// through the sync-back, under every name that a case-insensitive host folds onto
// it. The * covers the "s", which APFS also matches with U+017F (long s). It goes
// before the user's filters, because rsync applies the first rule that matches.
var syncIgnoreFileGuard = []string{"--exclude", "/.[Ll][Ii][Mm][Aa]*[Yy][Nn][Cc][Ii][Gg][Nn][Oo][Rr][Ee]"}

// buildSyncExcludeArgs converts --sync-exclude flag values and an optional
// .limasyncignore file into rsync --exclude / --exclude-from arguments.
// nativeDir is probed on the host; rsyncDir is the same directory in the form
// rsync receives, which differs on Windows.
func buildSyncExcludeArgs(excludes []string, nativeDir, rsyncDir string) ([]string, error) {
	var args []string
	for _, pattern := range excludes {
		args = append(args, "--exclude", pattern)
	}
	ignoreFile := filepath.Join(nativeDir, ".limasyncignore")
	fi, err := os.Lstat(ignoreFile)
	if errors.Is(err, os.ErrNotExist) {
		return args, nil
	}
	if err != nil {
		return nil, err
	}
	// A symlink can lead to a synced file, such as .gitignore, that the guest
	// rewrites through the sync-back.
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a regular file, not a symlink", ignoreFile)
	}
	return append(args, "--exclude-from", rsyncDir+"/.limasyncignore"), nil
}

// validateSyncFlagValue rejects a --sync value that is one of the command's
// own flags, which happens when the directory argument is omitted.
func validateSyncFlagValue(flags *pflag.FlagSet, syncDirVal string) error {
	name, ok := strings.CutPrefix(syncDirVal, "-")
	if !ok || name == "" {
		return nil
	}
	var f *pflag.Flag
	if long, ok := strings.CutPrefix(name, "-"); ok {
		long, _, _ = strings.Cut(long, "=")
		f = flags.Lookup(long)
	} else {
		f = flags.ShorthandLookup(name[:1])
	}
	if f == nil {
		return nil
	}
	return fmt.Errorf("`--sync` requires a directory argument, got the flag %#q (use `./%s` for a directory with that name)", syncDirVal, syncDirVal)
}

func hasMetadataDelta(attrs string) bool {
	for _, ch := range attrs {
		if ch != '.' {
			return true
		}
	}
	return false
}

// exitSSHMaster exits the persistent SSH ControlMaster of the instance, so that
// the next ssh command starts a new one.
func exitSSHMaster(ctx context.Context, inst *limatype.Instance) error {
	if !sshutil.IsControlMasterExisting(inst.Dir) {
		return nil
	}
	sshConfig := &ssh.SSHConfig{
		ConfigFile:     inst.SSHConfigFile,
		Persist:        false,
		AdditionalArgs: []string{},
	}
	err := ssh.ExitMaster(inst.Hostname, inst.SSHLocalPort, sshConfig)
	if err == nil {
		return nil
	}
	// `ssh -O exit` fails when the control socket file exists but the
	// master process is already dead (unclean hostagent exit: kill -9,
	// OOM, host crash). Only surface the error when a master is still
	// alive; otherwise drop the stale socket so a fresh master can be
	// established.
	removed, rmErr := sshutil.RemoveStaleControlMaster(ctx, inst.Dir)
	if rmErr != nil {
		return rmErr
	}
	if !removed {
		return err
	}
	logrus.WithError(err).Warnf("Removed stale ssh control socket for the instance %#q after the master had already exited", inst.Name)
	return nil
}
