// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package wsl2

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"unsafe"

	"github.com/sirupsen/logrus"
	"golang.org/x/sys/windows"

	"github.com/lima-vm/lima/v2/pkg/executil"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/textutil"
	limawindows "github.com/lima-vm/lima/v2/pkg/windows"
)

var (
	wslAPI                      = windows.NewLazySystemDLL("api-ms-win-wsl-api-l1-1-0.dll")
	wslIsDistributionRegistered = wslAPI.NewProc("WslIsDistributionRegistered")
)

// startVM calls WSL to start a VM.
func startVM(ctx context.Context, distroName string) error {
	out, err := executil.RunUTF16leCommand([]string{
		"wsl.exe",
		"--distribution",
		distroName,
	}, executil.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("failed to run `wsl.exe --distribution %s`: %w (out=%#q)",
			distroName, err, out)
	}
	return nil
}

// initVM calls WSL to import a new VM specifically for Lima.
func initVM(ctx context.Context, instanceDir, distroName string) error {
	baseDisk := filepath.Join(instanceDir, filenames.BaseDiskLegacy)
	logrus.Infof("Importing distro from %#q to %#q", baseDisk, instanceDir)
	out, err := executil.RunUTF16leCommand([]string{
		"wsl.exe",
		"--import",
		distroName,
		instanceDir,
		baseDisk,
	}, executil.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("failed to run `wsl.exe --import %s %s %s`: %w (out=%#q)",
			distroName, instanceDir, baseDisk, err, out)
	}
	return nil
}

// stopVM calls WSL to stop a running VM.
func stopVM(ctx context.Context, distroName string) error {
	out, err := executil.RunUTF16leCommand([]string{
		"wsl.exe",
		"--terminate",
		distroName,
	}, executil.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("failed to run `wsl.exe --terminate %s`: %w (out=%#q)",
			distroName, err, out)
	}
	return nil
}

//go:embed lima-init.TEMPLATE
var limaBoot string

// provisionVM starts Lima's boot process inside an already imported VM.
func provisionVM(ctx context.Context, instanceDir, instanceName, distroName string, errCh chan<- error) error {
	ciDataPath := filepath.Join(instanceDir, filenames.CIDataISODir)
	m := map[string]string{
		"CIDataPath": ciDataPath,
	}
	limaBootB, err := textutil.ExecuteTemplate(limaBoot, m)
	if err != nil {
		return fmt.Errorf("failed to construct wsl boot.sh script: %w", err)
	}
	limaBootFile, err := os.CreateTemp("", "lima-wsl2-boot-*.sh")
	if err != nil {
		return err
	}
	if _, err = limaBootFile.Write(limaBootB); err != nil {
		limaBootFile.Close()
		return err
	}
	limaBootFileWinPath := limaBootFile.Name()
	if err = limaBootFile.Close(); err != nil {
		return err
	}
	// path should be quoted and use \\ as separator
	bootFileWSLPath := strconv.Quote(limaBootFileWinPath)
	limaBootFilePathOnLinuxB, err := exec.CommandContext(
		ctx,
		"wsl.exe",
		"-d",
		distroName,
		"bash",
		"-c",
		fmt.Sprintf("wslpath -u %s", bootFileWSLPath),
		bootFileWSLPath,
	).Output()
	if err != nil {
		os.RemoveAll(limaBootFileWinPath)
		// this can return an error with an exit code, which causes it not to be logged
		// because main.handleExitCoder() traps it, so wrap the error
		return fmt.Errorf("failed to run wslpath command: %w", err)
	}
	limaBootFileLinuxPath := strings.TrimSpace(string(limaBootFilePathOnLinuxB))
	go func() {
		cmd := exec.CommandContext(
			ctx,
			"wsl.exe",
			"-d",
			distroName,
			"bash",
			"-c",
			limaBootFileLinuxPath,
		)
		out, err := cmd.CombinedOutput()
		os.RemoveAll(limaBootFileWinPath)
		logrus.Debugf("%v: %#q", cmd.Args, string(out))
		if err != nil {
			errCh <- fmt.Errorf(
				"error running wslCommand that executes boot.sh (%v): %w, "+
					"check /var/log/lima-init.log for more details (out=%#q)", cmd.Args, err, string(out))
		}

		<-ctx.Done()
		logrus.Info("Context closed, stopping vm")
		if status, err := getWslStatus(ctx, instanceName); err == nil &&
			status == limatype.StatusRunning {
			_ = stopVM(ctx, distroName)
		}
	}()

	return err
}

// keepAlive runs a background process which in order to keep the WSL2 VM running in the background after launch.
func keepAlive(ctx context.Context, distroName string, errCh chan<- error) {
	keepAliveCmd := exec.CommandContext(
		ctx,
		"wsl.exe",
		"-d",
		distroName,
		"bash",
		"-c",
		"nohup sleep 2147483647d >/dev/null 2>&1",
	)

	go func() {
		if err := keepAliveCmd.Run(); err != nil {
			errCh <- fmt.Errorf(
				"error running wsl keepAlive command: %w", err)
		}
	}()
}

// unregisterVM calls WSL to unregister a VM.
func unregisterVM(ctx context.Context, distroName string) error {
	logrus.Info("Unregistering WSL2 VM")
	out, err := executil.RunUTF16leCommand([]string{
		"wsl.exe",
		"--unregister",
		distroName,
	}, executil.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("failed to run `wsl.exe --unregister %s`: %w (out=%#q)",
			distroName, err, out)
	}
	return nil
}

// GetWslStatus runs `wsl --list --verbose` and parses its output.
// There are several possible outputs, all listed with their whitespace preserved output below.
//
// (1) Expected output if at least one distro is installed:
// PS > wsl --list --verbose
//
//	NAME      STATE           VERSION
//
// * Ubuntu    Stopped         2
//
// (2) Expected output when no distros are installed, but WSL is configured properly:
// PS > wsl --list --verbose
// Windows Subsystem for Linux has no installed distributions.
//
// Use 'wsl.exe --list --online' to list available distributions
// and 'wsl.exe --install <Distro>' to install.
//
// Distributions can also be installed by visiting the Microsoft Store:
// https://aka.ms/wslstore
//
// (3) Expected output when no distros are installed, and WSL2 has no kernel installed:
//
// PS > wsl --list --verbose
// Windows Subsystem for Linux has no installed distributions.
// Distributions can be installed by visiting the Microsoft Store:
// https://aka.ms/wslstore
func getWslStatus(ctx context.Context, instName string) (limatype.Status, error) {
	errWSLNotInstalled := fmt.Errorf(
		"failed to read instance state for instance %#q because WSL is not installed, "+
			"try running `wsl --update` and then re-running Lima", instName)
	// Check whether WSL is installed at all.  If it is not, then the
	// distribution is considered to be in a broken state.  We do this check
	// first because wslIsDistributionRegistered will open a command prompt
	// window requesting the user to install WSL if it is not installed.
	isWSLInstalled, err := limawindows.IsWSLInstalled()
	if err != nil {
		return limatype.StatusBroken, fmt.Errorf("failed to check if WSL is installed: %w", err)
	}
	if !isWSLInstalled {
		return limatype.StatusBroken, errWSLNotInstalled
	}

	// At this point, WSL is installed; check if the distribution is registered.
	distroName := "lima-" + instName
	distroNameUTF16, err := windows.UTF16PtrFromString(distroName)
	if err != nil {
		return "", fmt.Errorf("failed to encode distro name to UTF16: %w", err)
	}
	if err := wslIsDistributionRegistered.Find(); err != nil {
		// Given that WSL is installed, this should not happen.
		return limatype.StatusBroken, fmt.Errorf("failed to load WSL API: %w", err)
	}
	isRegistered, _, _ := wslIsDistributionRegistered.Call(uintptr(unsafe.Pointer(distroNameUTF16)))
	runtime.KeepAlive(distroNameUTF16)
	if isRegistered == 0 {
		// WSL distribution is not installed.
		return limatype.StatusUninitialized, nil
	}

	// The distribution is registered; check the status, as there is no API for that.
	out, err := executil.RunUTF16leCommand([]string{
		"wsl.exe",
		"--list",
		"--verbose",
	}, executil.WithContext(ctx))
	if err != nil {
		return "", fmt.Errorf("failed to run `wsl --list --verbose`, err: %w (out=%#q)", err, out)
	}

	if out == "" {
		return limatype.StatusBroken, fmt.Errorf("failed to read instance state for instance %#q, try running `wsl --list --verbose` to debug, err: %w", instName, err)
	}

	// Check for edge cases first
	if strings.Contains(out, "https://aka.ms/wslinstall") {
		// Error message about WSL is not installed.
		return limatype.StatusBroken, errWSLNotInstalled
	}
	if strings.Contains(out, "wsl.exe --list --online") {
		// No WSL distributions are installed.  We should not get here.
		return limatype.StatusUninitialized, nil
	}

	var instState string
	wslListColsRegex := regexp.MustCompile(`\s+`)
	// wsl --list --verbose may have different headers depending on localization, just split by line
	for rows := range strings.SplitSeq(strings.ReplaceAll(out, "\r\n", "\n"), "\n") {
		cols := wslListColsRegex.Split(strings.TrimSpace(rows), -1)
		nameIdx := 0
		// '*' indicates default instance
		if cols[0] == "*" {
			nameIdx = 1
		}
		if cols[nameIdx] == distroName {
			instState = cols[nameIdx+1]
			break
		}
	}

	if instState == "" {
		return limatype.StatusUninitialized, nil
	}

	return limatype.Status(instState), nil
}

// readGuestSSHHostKeys returns the SSH host public keys that the distro has in /etc/ssh/ssh_host_*_key.pub, in the authorized_keys format.
func readGuestSSHHostKeys(ctx context.Context, distroName string) ([]byte, error) {
	// Until the guest has generated its keys, the glob does not match a file, and the command succeeds with empty output.
	// grep prints each line with a newline, so that a file without a final newline does not merge with the key in the next file.
	cmd := exec.CommandContext(ctx, "wsl.exe", "-d", distroName, "sh", "-c", `grep -h '' /etc/ssh/ssh_host_*_key.pub 2>/dev/null; true`)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("failed to run `wsl.exe -d %s`: %w", distroName, err)
	}
	return out, nil
}

// GetSSHAddress runs a hostname command to get the IP from inside of a wsl2 VM.
// In WSL2 mirrored mode, this should return 127.0.0.1 per Microsoft docs
// https://learn.microsoft.com/en-us/windows/wsl/networking
//
// Expected output (whitespace preserved, [] for optional):
// PS > wsl -d <distroName> bash -c hostname -I | cut -d' ' -f1
// 168.1.1.1 [10.0.0.1]
// But busybox hostname does not implement --all-ip-addresses:
// hostname: unrecognized option: I
func getSSHAddress(ctx context.Context, instName string) (string, error) {
	distroName := "lima-" + instName

	// Mirrored mode
	cmd := exec.CommandContext(ctx, "wsl.exe", "-d", distroName, "sh", "-c", "command -v wslinfo || true")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("failed to check for existence of wslinfo for instance %s: %w", distroName, err)
	}

	// Windows 10 doesn't have wslinfo command.
	// Windows 10 also doesn't support mirrored networking, so assume we are on NAT networking then.
	if strings.TrimSpace(string(out)) != "" {
		cmd = exec.CommandContext(ctx, "wsl.exe", "-d", distroName, "wslinfo", "--networking-mode")
		out, err = cmd.Output()
		if err != nil {
			return "", fmt.Errorf("failed to check networking mode for instance %s: %w", distroName, err)
		}
	}

	if strings.TrimSpace(string(out)) == "mirrored" {
		return "127.0.0.1", nil
	}

	// Ubuntu
	cmd = exec.CommandContext(ctx, "wsl.exe", "-d", distroName, "bash", "-c", `hostname -I | cut -d ' ' -f1`)
	out, err = cmd.CombinedOutput()
	if err == nil {
		if addr := routableGuestIP(out); addr != "" {
			return addr, nil
		}
	}
	// Alpine
	cmd = exec.CommandContext(ctx, "wsl.exe", "-d", distroName, "sh", "-c", `ip route get 1 | awk '{gsub("^.*src ",""); print $1; exit}'`)
	out, err = cmd.CombinedOutput()
	if err == nil {
		if addr := routableGuestIP(out); addr != "" {
			return addr, nil
		}
	}
	// fallback
	cmd = exec.CommandContext(ctx, "wsl.exe", "-d", distroName, "hostname", "-i")
	out, err = cmd.CombinedOutput()
	if err == nil {
		if addr := routableGuestIP(out); addr != "" {
			return addr, nil
		}
	}
	return "", fmt.Errorf("failed to get a routable address for instance %#q, err: %w (out=%#q)", instName, err, string(out))
}
