// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

//go:build darwin || linux

// Package fakecloudinit is a fake cloud-init implementation for guests that do not run cloud-init:
// macOS guests, and Linux guests booted with Lima's init (`guestInit: lima`).
//
// It reads the meta-data and user-data files that Lima generates for cloud-init (see pkg/cidata),
// applies the subset of cloud-config that Lima uses, and runs the per-boot scripts, which run boot.sh.
//
// The OS-specific steps are implemented in fakecloudinit_<GOOS>.go.
package fakecloudinit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/goccy/go-yaml"
	"github.com/sirupsen/logrus"

	"github.com/lima-vm/lima/v2/pkg/cidata/cloudinittypes"
)

// Run applies the cloud-config in the cidata directory mnt, and runs the per-boot scripts.
// The output of the scripts is written to out.
func Run(ctx context.Context, mnt string, out io.Writer) error {
	var errs []error
	if err := prepareSystem(ctx); err != nil {
		errs = append(errs, fmt.Errorf("failed to prepare the system: %w", err))
	}
	if err := processMetaData(ctx, mnt); err != nil {
		errs = append(errs, fmt.Errorf("failed to process meta data: %w", err))
	}
	if err := processUserData(ctx, mnt, out); err != nil {
		errs = append(errs, fmt.Errorf("failed to process user data: %w", err))
	}
	if err := runBootScripts(ctx, out); err != nil {
		errs = append(errs, fmt.Errorf("failed to run boot scripts: %w", err))
	}
	return errors.Join(errs...)
}

func processMetaData(ctx context.Context, mnt string) error {
	metaDataPath := filepath.Join(mnt, "meta-data")
	metaDataB, err := os.ReadFile(metaDataPath)
	if err != nil {
		return fmt.Errorf("failed to read meta data file %#q: %w", metaDataPath, err)
	}
	var metaData cloudinittypes.MetaData
	if err = yaml.Unmarshal(metaDataB, &metaData); err != nil {
		return fmt.Errorf("failed to unmarshal meta data YAML: %w", err)
	}

	var errs []error
	logrus.Infof("Instance ID: %#q", metaData.InstanceID)
	if metaData.LocalHostname != "" {
		if err = setLocalHostname(ctx, metaData.LocalHostname); err != nil {
			errs = append(errs, fmt.Errorf("failed to set local hostname: %w", err))
		}
	}
	return errors.Join(errs...)
}

func processUserData(ctx context.Context, mnt string, out io.Writer) error {
	userDataPath := filepath.Join(mnt, "user-data")
	userDataB, err := os.ReadFile(userDataPath)
	if err != nil {
		return fmt.Errorf("failed to read user data file %#q: %w", userDataPath, err)
	}
	var userData cloudinittypes.UserData
	if err = yaml.Unmarshal(userDataB, &userData); err != nil {
		return fmt.Errorf("failed to unmarshal user data YAML: %w", err)
	}

	var errs []error
	// cloud-init runs bootcmd early, before the other modules.
	if len(userData.BootCmd) > 0 {
		if err = runBootCmd(ctx, userData.BootCmd, out); err != nil {
			errs = append(errs, fmt.Errorf("failed to run bootcmd: %w", err))
		}
	}
	if userData.Growpart != nil {
		if err = growpart(ctx, userData.Growpart); err != nil {
			errs = append(errs, fmt.Errorf("failed to grow the partition: %w", err))
		}
	}
	if userData.PackageUpdate {
		logrus.Warn("package_update is not implemented")
	}
	if userData.PackageUpgrade {
		logrus.Warn("package_upgrade is not implemented")
	}
	if userData.PackageRebootIfRequired {
		logrus.Warn("package_reboot_if_required is not implemented")
	}
	for _, m := range userData.Mounts {
		if err = mountFSTabEntry(ctx, m); err != nil {
			errs = append(errs, fmt.Errorf("failed to mount fstab entry %v: %w", m, err))
		}
	}
	if userData.Timezone != "" {
		if err = setTimezone(ctx, userData.Timezone); err != nil {
			errs = append(errs, fmt.Errorf("failed to set timezone: %w", err))
		}
	}
	for _, u := range userData.Users {
		if err := createUser(ctx, &u, mnt); err != nil {
			errs = append(errs, fmt.Errorf("failed to create user %#q: %w", u.Name, err))
		}
	}
	for _, entry := range userData.WriteFiles {
		if err := writeFiles(ctx, entry); err != nil {
			errs = append(errs, fmt.Errorf("failed to write file for path %#q: %w", entry.Path, err))
		}
	}
	if userData.ManageResolvConf && userData.ResolvConf != nil {
		if err = setResolvConf(ctx, userData.ResolvConf); err != nil {
			errs = append(errs, fmt.Errorf("failed to apply DNS configuration: %w", err))
		}
	}
	if userData.CACerts != nil {
		if err = setCACerts(ctx, userData.CACerts); err != nil {
			errs = append(errs, fmt.Errorf("failed to set CA certificates: %w", err))
		}
	}
	return errors.Join(errs...)
}

// writeSudoers appends a sudoers entry for the given user.
// writeSudoers is expected be called only once on creating the user account.
func writeSudoers(userName, sudo string) error {
	if strings.Contains(sudo, "\n") {
		return errors.New("sudo field must not contain newline characters")
	}
	if err := os.MkdirAll("/etc/sudoers.d", 0o700); err != nil {
		return fmt.Errorf("failed to create /etc/sudoers.d directory: %w", err)
	}
	sudoersPath := "/etc/sudoers.d/90-cloud-init-users"
	f, err := os.OpenFile(sudoersPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o400)
	if err != nil {
		return fmt.Errorf("failed to open sudoers file %#q: %w", sudoersPath, err)
	}
	if _, err = fmt.Fprintf(f, "%s %s\n", userName, sudo); err != nil {
		_ = f.Close()
		return fmt.Errorf("failed to write to sudoers file %#q for user %#q: %w", sudoersPath, userName, err)
	}
	return f.Close()
}

func writeFiles(ctx context.Context, entry cloudinittypes.WriteFile) error {
	if entry.Path == "" {
		return errors.New("path is required for write_files entry")
	}
	perm := os.FileMode(0o644)
	if entry.Permissions != "" {
		p, err := strconv.ParseUint(entry.Permissions, 8, 32)
		if err != nil {
			return fmt.Errorf("invalid permissions %#q for path %#q: %w", entry.Permissions, entry.Path, err)
		}
		perm = os.FileMode(p)
	}
	if err := os.MkdirAll(filepath.Dir(entry.Path), 0o755); err != nil {
		return fmt.Errorf("failed to create parent directory for path %#q: %w", entry.Path, err)
	}
	if err := os.WriteFile(entry.Path, []byte(entry.Content), perm); err != nil {
		return fmt.Errorf("failed to write file for path %#q: %w", entry.Path, err)
	}
	if entry.Owner != "" {
		cmd := exec.CommandContext(ctx, "chown", entry.Owner, entry.Path)
		logrus.Infof("Executing command: %v", cmd.Args)
		if output, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("failed to execute command %v: %w (output=%#q)", cmd.Args, err, output)
		}
	}
	return nil
}

func runBootScripts(ctx context.Context, out io.Writer) error {
	dirs := []string{
		"/var/lib/cloud/scripts/per-boot",
	}
	var errs []error
	for _, dir := range dirs {
		dirEntries, err := os.ReadDir(dir)
		if err != nil {
			return fmt.Errorf("failed to read boot scripts directory %#q: %w", dir, err)
		}
		for _, entry := range dirEntries {
			if entry.IsDir() {
				continue
			}
			scriptPath := filepath.Join(dir, entry.Name())
			// entry.Type().Mode() does not seem to contain permission bits
			entryInfo, err := entry.Info()
			if err != nil {
				logrus.Warnf("Skipping boot script %#q due to stat error: %v", scriptPath, err)
				continue
			}
			if entryInfo.Mode().Perm()&0o111 == 0 {
				logrus.Warnf("Skipping non-executable boot script %#q (%v)", scriptPath, entryInfo.Mode().Perm())
				continue
			}
			cmd := exec.CommandContext(ctx, scriptPath)
			cmd.Stdout = out
			cmd.Stderr = out
			logrus.Infof("Executing command: %v", cmd.Args)
			if err := cmd.Run(); err != nil {
				errs = append(errs, fmt.Errorf("failed to execute command %v: %w", cmd.Args, err))
			}
		}
	}
	return errors.Join(errs...)
}
