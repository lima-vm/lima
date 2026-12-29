// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package hostagent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/lima-vm/sshocker/pkg/ssh"
	"github.com/sirupsen/logrus"

	"github.com/lima-vm/lima/v2/pkg/driver"
	"github.com/lima-vm/lima/v2/pkg/hostagent/events"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/sshutil"
)

// capitalizeFirst returns s with its first letter upper-cased, using rune
// semantics so non-ASCII inputs are handled correctly.
func capitalizeFirst(s string) string {
	if s == "" {
		return s
	}
	r, size := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[size:]
}

// waitForRequirements iterates through requirements, advancing *step (a unified
// counter shared across the essential / optional / final groups, plus the
// guest-agent step) and emits a RequirementProgress event for each state
// transition. The limactl-side event watcher renders these as either an
// in-place 🕐 -> ✅ flip (when stderr is a TTY) or two log lines (otherwise).
func (a *HostAgent) waitForRequirements(ctx context.Context, label string, requirements []requirement, step *int, total int) error {
	const (
		// 4 more than 200 keep the total wait at about 10 minutes, with the shorter first sleeps.
		retries       = 204
		firstSleep    = 100 * time.Millisecond
		sleepDuration = 3 * time.Second
	)
	var errs []error

	fn := a.waitForRequirement
	if *a.instConfig.OS == limatype.WINDOWS {
		fn = a.waitForWinRequirement
	}

	for _, req := range requirements {
		*step++
		stepNum := *step
		suffix := ""
		if label == "essential" {
			suffix = " (essential)"
		}
		// capitalizeFirst is applied so user-supplied probe descriptions render
		// uniformly with the built-in ones; built-in descriptions are already in
		// sentence case so it is a no-op for them.
		desc := capitalizeFirst(req.description)
		a.emitRequirementProgress(ctx, &events.RequirementProgress{
			Step:        stepNum,
			Total:       total,
			Description: desc,
			Suffix:      suffix,
		})
	retryLoop:
		for j := range retries {
			err := a.pinSSHHostKey(ctx)
			if err == nil {
				err = fn(req)
			}
			if err == nil {
				a.emitRequirementProgress(ctx, &events.RequirementProgress{
					Step:        stepNum,
					Total:       total,
					Description: desc,
					Done:        true,
				})
				break retryLoop
			}
			if req.fatal || j == retries-1 {
				a.emitRequirementProgress(ctx, &events.RequirementProgress{
					Step:        stepNum,
					Total:       total,
					Description: desc,
					Failed:      true,
				})
			}
			if req.fatal {
				logrus.Infof("No further %s requirements will be checked", label)
				errs = append(errs, fmt.Errorf("failed to satisfy the %s requirement (%d/%d) %#q: %s; skipping further checks: %w", label, stepNum, total, req.description, req.debugHint, err))
				return errors.Join(errs...)
			}
			if j == retries-1 {
				errs = append(errs, fmt.Errorf("failed to satisfy the %s requirement (%d/%d) %#q: %s: %w", label, stepNum, total, req.description, req.debugHint, err))
				break retryLoop
			}
			// Sleep 0.1s, 0.2s, 0.4s, 0.8s, 1.6s, then 3s from then on.
			time.Sleep(min(firstSleep<<min(j, 5), sleepDuration))
		}
	}
	return errors.Join(errs...)
}

// prefixExportParam will modify a script to be executed by waitForRequirement so that it exports
// all the variables from /mnt/lima-cidata/param.env before invoking the actual interpreter.
//
//   - The script is executed in user mode, so needs to read the file using `sudo`.
//
//   - `sudo cat param.env | while …; do export …; done` does not work because the piping
//     creates a subshell, and the exported variables are not visible to the parent process.
//
//   - The `<<<"$string"` redirection is not available on alpine-lima, where /bin/bash is
//     just a wrapper around busybox ash.
//
// A script that will start with `#!/usr/bin/env ruby` will be modified to look like this:
//
//	while read -r line; do
//	    [ -n "$line" ] && export "$line"
//	done<<EOF
//	$(sudo cat /mnt/lima-cidata/param.env)
//	EOF
//	/usr/bin/env ruby
//
// executeUnixScript will strip the `#!` prefix from the first line and invoke the
// rest of the line as the command. The full script is then passed via STDIN. We use
// "$(printf '…')" to be able to use \n as newline escapes, to fit everything on a
// single line:
//
//	#!/bin/bash -c "$(printf 'while … done<<EOF\n$(sudo …)\nEOF\n/usr/bin/env ruby')"
//	#!/usr/bin/env ruby
//	…
//
// An earlier implementation used $'…' for quoting, but that isn't supported if the
// user switched the default shell to fish.
func prefixExportParam(script string, guestOS *limatype.OS) (string, error) {
	interpreter, err := ssh.ParseScriptInterpreter(script)
	if err != nil {
		return "", err
	}

	// TODO we should have a symbolic constant for `/mnt/lima-cidata`
	cidata := "/mnt/lima-cidata"
	sudo := "sudo"
	if guestOS != nil && *guestOS == limatype.DARWIN {
		cidata = "/Volumes/cidata"
		// On macOS, /Volumes/cidata is not mounted as "root access only".
		// FIXME: The cidata does not need to be root-only on Linux, either?
		sudo = ""
	}
	exportParam := `param_env="$(` + sudo + ` cat ` + cidata + `/param.env)"; while read -r line; do [ -n "$line" ] && export "$line"; done<<EOF\n${param_env}\nEOF\n`

	// double up all '%' characters so we can pass them through unchanged in the format string of printf
	interpreter = strings.ReplaceAll(interpreter, "%", "%%")
	exportParam = strings.ReplaceAll(exportParam, "%", "%%")
	// strings will be interpolated into single-quoted strings, so protect any existing single quotes
	interpreter = strings.ReplaceAll(interpreter, "'", `'"'"'`)
	exportParam = strings.ReplaceAll(exportParam, "'", `'"'"'`)
	return fmt.Sprintf("#!/bin/bash -c \"$(printf '%s%s')\"\n%s", exportParam, interpreter, script), nil
}

// pinSSHHostKey pins the SSH host key that the guest presents on the first boot after creating the instance,
// and verifies the key on the later boots, before executing ssh with StrictHostKeyChecking=yes.
func (a *HostAgent) pinSSHHostKey(ctx context.Context) error {
	if a.sshHostKeyPinned {
		return nil
	}
	sshAddress, sshPort := a.sshAddressPort()
	var readGuestHostKeys func(context.Context) ([]byte, error)
	if r, ok := a.concreteDriver().(driver.GuestSSHHostKeysReader); ok {
		readGuestHostKeys = r.GuestSSHHostKeys
	}
	if err := sshutil.PinHostKey(ctx, a.instDir, a.instName, sshAddress, sshPort, readGuestHostKeys); err != nil {
		// The error is retried like other errors, as the guest might be still setting up the host keys,
		// but it has to be visible to the user before the retries time out.
		switch {
		case errors.Is(err, sshutil.ErrHostKeyMismatch) && !a.sshHostKeyMismatchWarned:
			logrus.Warn(err)
			a.sshHostKeyMismatchWarned = true
		case errors.Is(err, sshutil.ErrHostKeyNotGuest):
			// Another SSH server on the host, e.g., the Windows OpenSSH Server, can answer on the port
			// until the guest's SSH server starts listening.
			if a.sshHostKeyNotGuestLogged {
				logrus.Debug(err)
			} else {
				logrus.Infof("Waiting for the guest's SSH server; another SSH server on the host may be answering first (%v)", err)
				a.sshHostKeyNotGuestLogged = true
			}
		}
		return err
	}
	a.sshHostKeyPinned = true
	return nil
}

// pinSSHHostKeyWithRetry pins the SSH host key when the requirements that would pin it are skipped.
// The guest SSH server is already accepting connections, so only brief failures are retried.
func (a *HostAgent) pinSSHHostKeyWithRetry(ctx context.Context) error {
	var err error
	for range 100 {
		if err = a.pinSSHHostKey(ctx); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	return fmt.Errorf("failed to pin the SSH host key of the guest: %w", err)
}

func (a *HostAgent) bashAvailable() bool {
	return *a.instConfig.OS != limatype.FREEBSD && *a.instConfig.OS != limatype.WINDOWS
}

func (a *HostAgent) waitForRequirement(r requirement) error {
	logrus.Debugf("executing script %#q", r.description)
	script := r.script
	if a.bashAvailable() {
		var err error
		// FIXME: prefixExportParam depends on bash
		script, err = prefixExportParam(r.script, a.instConfig.OS)
		if err != nil {
			return err
		}
	}
	sshConfig := a.sshConfig
	if r.noMaster || runtime.GOOS == "windows" {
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
		//     > mm_send_fd: sendmsg(2): Connection reset by peer\\r\\nmux_client_request_session: send fds failed\\r\\n
		sshConfig = &ssh.SSHConfig{
			ConfigFile:     sshConfig.ConfigFile,
			Persist:        false,
			AdditionalArgs: sshutil.DisableControlMasterOptsFromSSHArgs(sshConfig.AdditionalArgs),
		}
	}
	stdout, stderr, err := a.executeUnixScript(sshConfig, script, r.description)
	logrus.Debugf("stdout=%#q, stderr=%#q, err=%v", stdout, stderr, err)
	if err != nil {
		return fmt.Errorf("stdout=%#q, stderr=%#q: %w", stdout, stderr, err)
	}
	return nil
}

func (a *HostAgent) waitForWinRequirement(r requirement) error {
	logrus.Debugf("executing script for windows %q", r.description)
	script := r.script
	sshConfig := a.sshConfig
	if r.noMaster || runtime.GOOS == "windows" {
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
		//     > mm_send_fd: sendmsg(2): Connection reset by peer\\r\\nmux_client_request_session: send fds failed\\r\\n
		sshConfig = &ssh.SSHConfig{
			ConfigFile:     sshConfig.ConfigFile,
			Persist:        false,
			AdditionalArgs: sshutil.DisableControlMasterOptsFromSSHArgs(sshConfig.AdditionalArgs),
		}
	}
	_, _, err := a.executeScript(sshConfig, script, script, r.description)
	return err
}

// executeUnixScript runs script on the guest with the interpreter named on its #! line.
func (a *HostAgent) executeUnixScript(sshConfig *ssh.SSHConfig, script, scriptName string) (stdout, stderr string, err error) {
	interpreter, err := ssh.ParseScriptInterpreter(script)
	if err != nil {
		return "", "", err
	}
	return a.executeScript(sshConfig, interpreter, script, scriptName)
}

// executeScript runs remoteCommand on the guest with script as its stdin,
// and returns stdout and stderr.
//
// scriptName is used only for readability of error strings.
func (a *HostAgent) executeScript(sshConfig *ssh.SSHConfig, remoteCommand, script, scriptName string) (stdout, stderr string, err error) {
	if sshConfig == nil {
		return "", "", errors.New("got nil SSHConfig")
	}
	sshArgs := sshConfig.Args()
	if a.sshLocalPort != 0 {
		sshArgs = append(sshArgs, "-p", strconv.Itoa(a.sshLocalPort))
	}
	sshArgs = append(sshArgs, a.instSSHAddress, "--", remoteCommand)
	sshCmd := sshCommand(context.Background(), sshConfig.Binary(), sshArgs...)
	sshCmd.Stdin = strings.NewReader(script)
	var stderrBuf bytes.Buffer
	sshCmd.Stderr = &stderrBuf
	logrus.Debugf("executing ssh for script %q: %s %v", scriptName, sshCmd.Path, sshCmd.Args)
	out, err := sshCmd.Output()
	if err != nil {
		return string(out), stderrBuf.String(), fmt.Errorf("failed to execute script %q: stdout=%q, stderr=%q: %w", scriptName, string(out), stderrBuf.String(), err)
	}
	return string(out), stderrBuf.String(), nil
}

type requirement struct {
	description string
	script      string
	debugHint   string
	fatal       bool
	noMaster    bool
}

func (a *HostAgent) essentialRequirements() []requirement {
	req := make([]requirement, 0)
	startControlMasterReq := requirement{
		description: "Persistent SSH ControlMaster",
		script: `#!/bin/sh
true
`,
		debugHint: `The persistent ssh ControlMaster should be started immediately.`,
	}
	if a.guestReadyNotified {
		// Static port forwards are set up through the ControlMaster.
		if slices.ContainsFunc(a.instConfig.PortForwards, func(rule limatype.PortForward) bool { return rule.Static }) {
			req = append(req, startControlMasterReq)
		}
		return req
	}
	req = append(req,
		requirement{
			description: "SSH connection",
			script: `#!/bin/sh
true
`,
			debugHint: `Failed to SSH into the guest.
Make sure that the YAML field "ssh.localPort" is not used by other processes on the host.
If any private key under ~/.ssh is protected with a passphrase, you need to have ssh-agent to be running.
`,
			noMaster: true,
		})
	if *a.instConfig.Plain || *a.instConfig.OS != limatype.LINUX {
		req = append(req, startControlMasterReq)
		return req
	}
	req = append(req,
		requirement{
			description: "user session to be ready for SSH",
			script: fmt.Sprintf(`#!/bin/sh
set -eux
[ "$(cat /run/lima-ssh-ready 2>/dev/null)" = "%s" ]
`, a.iid),
			debugHint: `The boot sequence will terminate any existing user session after updating
/etc/environment to make sure the session includes the new values.
Terminating the session will break the persistent SSH tunnel, so
it must not be created until the session reset is done.
`,
			noMaster: true,
		})

	if *a.instConfig.MountType == limatype.REVSSHFS && len(a.instConfig.Mounts) > 0 {
		req = append(req, requirement{
			description: "sshfs binary to be installed",
			script: `#!/bin/sh
set -eux
command -v sshfs
`,
			debugHint: `The sshfs binary was not installed in the guest.
Make sure that you are using an officially supported image.
Also see "/var/log/cloud-init-output.log" in the guest.
A possible workaround is to run "apt-get install sshfs" in the guest.
`,
		})
		req = append(req, requirement{
			description: "fuse allow_other to be enabled for the user",
			script: fmt.Sprintf(`#!/bin/sh
set -eux
[ "$(cat /run/lima-fuse-ready 2>/dev/null)" = "%s" ]
`, a.iid),
			debugHint: `Waiting for /run/lima-fuse-ready to be created by the boot scripts.`,
		})
	} else {
		req = append(req, startControlMasterReq)
	}
	return req
}

func (a *HostAgent) essentialWinRequirements() []requirement {
	req := make([]requirement, 0)
	req = append(req,
		requirement{
			description: "SSH connection",
			script:      `PowerShell.exe -NoProfile -NonInteractive -Command "if (Test-Path -Path 'C:\ProgramData\Lima\lima-boot-done.txt' -PathType Leaf) { exit 0 } else { exit 1 }"`,
			debugHint: `Failed to SSH into the guest.
Make sure that the YAML field "ssh.localPort" is not used by other processes on the host.
If any private key under ~/.ssh is protected with a passphrase, you need to have ssh-agent to be running.
`,
			noMaster: true,
		},
	)

	return req
}

func (a *HostAgent) optionalRequirements() []requirement {
	req := make([]requirement, 0)
	isLinuxGuest := a.instConfig.OS == nil || *a.instConfig.OS == limatype.LINUX
	if isLinuxGuest && (*a.instConfig.Containerd.System || *a.instConfig.Containerd.User) && !*a.instConfig.Plain {
		req = append(req,
			requirement{
				description: "systemd to be available",
				fatal:       true,
				script: `#!/bin/bash
set -eux -o pipefail
if ! command -v systemctl 2>&1 >/dev/null; then
    echo >&2 "systemd is not available on this OS"
    exit 1
fi
`,
				debugHint: `systemd is required to run containerd, but does not seem to be available.
Make sure that you use an image that supports systemd. If you do not want to run
containerd, please make sure that both 'container.system' and 'containerd.user'
are set to 'false' in the config file.
`,
			},
			requirement{
				description: "containerd binaries to be installed",
				script: `#!/bin/sh
set -eux
command -v nerdctl || test -x ` + *a.instConfig.GuestInstallPrefix + `/bin/nerdctl
`,
				debugHint: `The nerdctl binary was not installed in the guest.
Make sure that you are using an officially supported image.
Also see "/var/log/cloud-init-output.log" in the guest.
`,
			})
	}
	for _, probe := range a.instConfig.Probes {
		if probe.Mode == limatype.ProbeModeReadiness {
			req = append(req, requirement{
				description: probe.Description,
				script:      *probe.Script,
				debugHint:   probe.Hint,
			})
		}
	}
	return req
}

func (a *HostAgent) optionalWinRequirements() []requirement {
	req := make([]requirement, 0)
	return req
}

func (a *HostAgent) finalRequirements() []requirement {
	req := make([]requirement, 0)
	if a.guestReadyNotified {
		return req
	}
	logLocation := "/var/log/cloud-init-output.log in the guest"
	if *a.instConfig.OS == limatype.DARWIN {
		logLocation = "serialv.log in the host"
	}
	req = append(req,
		requirement{
			description: "boot scripts to be finished",
			script: fmt.Sprintf(`#!/bin/sh
set -eux
BOOT_DONE=/run/lima-boot-done
UNAME="$(uname)"
if [ "$UNAME" = "Darwin" ] || [ "$UNAME" = "FreeBSD" ]; then
	BOOT_DONE=/var/run/lima-boot-done
fi
[ "$(cat "$BOOT_DONE" 2>/dev/null)" = "%s" ]
`, a.iid),
			debugHint: `All boot scripts, provisioning scripts, and readiness probes must
finish before the instance is considered "ready".
Check "` + logLocation + `" to see where the process is blocked!
`,
		})
	return req
}

func (a *HostAgent) finalWinRequirements() []requirement {
	req := make([]requirement, 0)
	return req
}
