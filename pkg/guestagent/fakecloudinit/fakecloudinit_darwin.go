// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package fakecloudinit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"text/template"

	"github.com/sethvargo/go-password/password"
	"github.com/sirupsen/logrus"

	"github.com/lima-vm/lima/v2/pkg/cidata/cloudinittypes"
	"github.com/lima-vm/lima/v2/pkg/osutil"
)

// prepareSystem enables the SSH server.
func prepareSystem(ctx context.Context) error {
	if err := enableSSHD(ctx); err != nil {
		return fmt.Errorf("failed to enable SSHD: %w", err)
	}
	return nil
}

func enableSSHD(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, "/bin/launchctl", "load", "-w", "/System/Library/LaunchDaemons/ssh.plist")
	logrus.Infof("Executing command: %v", cmd.Args)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to execute command %v: %w (output=%#q)", cmd.Args, err, output)
	}
	return nil
}

func setLocalHostname(ctx context.Context, hostname string) error {
	cmd := exec.CommandContext(ctx, "scutil", "--set", "LocalHostName", hostname)
	logrus.Infof("Executing command: %v", cmd.Args)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to execute command %v: %w (output=%#q)", cmd.Args, err, output)
	}
	return nil
}

// mountFSTabEntry mounts a filesystem based on the given fstab entry.
// The format mimics Linux's convention.
// The entries are not written to /etc/fstab.
func mountFSTabEntry(_ context.Context, m []string) error {
	if len(m) != 6 {
		return fmt.Errorf("invalid fstab entry: expected 6 fields, got %d: %v", len(m), m)
	}
	src, dst, fsType := m[0], m[1], m[2]
	switch fsType {
	case "virtiofs":
		return mountVirtiofs(src, dst)
	default:
		return fmt.Errorf("unsupported filesystem type %#q for fstab entry: %v", fsType, m)
	}
}

// mountVirtiofs symlinks `/Volumes/My Shared Files/<pseudoTag>` (automatically mounted by macOS) to dir.
// dir must not exist, or, must be a symlink to the expected source.
func mountVirtiofs(pseudoTag, dir string) error {
	if strings.Contains(pseudoTag, string(filepath.Separator)) {
		return fmt.Errorf("invalid pseudo tag for virtiofs: %#q", pseudoTag)
	}
	lnSrc := filepath.Join("/Volumes/My Shared Files", pseudoTag)

	// FIXME: verify that the filesystem of lnSrc is indeed read-only when user-data contains the "ro" option.
	// unix.Statfs() could be used, but unix.Statfs_t.Flags & unix.MNT_RDONLY seems always 0 for virtiofs.
	// `mount -v` does not show "ro" flag either.

	lnExisting, err := os.Readlink(dir)
	if err == nil {
		if lnExisting == lnSrc {
			return nil // already symlinked
		}
		return fmt.Errorf("unexpected symlink target for virtiofs mount source %#q: expected %#q, got %#q", lnSrc, lnSrc, lnExisting)
	}
	if !errors.Is(err, os.ErrNotExist) {
		logrus.WithError(err).Warnf("Failed to read existing symlink for virtiofs mount source %#q", lnSrc)
	}
	if err := os.Symlink(lnSrc, dir); err != nil {
		return fmt.Errorf("failed to create symlink from %#q to %#q: %w", lnSrc, dir, err)
	}
	return nil
}

func setTimezone(ctx context.Context, timezone string) error {
	cmd := exec.CommandContext(ctx, "systemsetup", "-settimezone", timezone)
	logrus.Infof("Executing command: %v", cmd.Args)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to execute command %v: %w (output=%#q)", cmd.Args, err, output)
	}
	return nil
}

func generatePassword() (string, error) {
	const pwLen = 16
	// Avoid special characters to minimize potential keyboard layout issue in GUI
	pw, err := password.Generate(pwLen, pwLen/4, 0, false, false)
	if err != nil {
		return "", fmt.Errorf("failed to generate password: %w", err)
	}
	return pw, nil
}

func populateHomeDir(ctx context.Context, uid int, homedir string) error {
	cmds := [][]string{
		{"ditto", "--noqtn", "/System/Library/User Template/English.lproj", homedir},
		{"chown", "-R", fmt.Sprintf("%d:staff", uid), homedir},
		{"chmod", "700", homedir},
	}
	for _, args := range cmds {
		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		logrus.Infof("Executing command: %v", cmd.Args)
		if output, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("failed to execute command %v: %w (output=%#q)", cmd.Args, err, output)
		}
	}
	return nil
}

// setupAssistantPlistTemplate is the built-in com.apple.SetupAssistant.plist.
// The Build/Version stamps are what macOS checks to decide whether setup is
// already complete; without them macOS resets MiniBuddyLaunchReason to 13 on
// first GUI login.
const setupAssistantPlistTemplate = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>DidSeeAccessibility</key><true/>
	<key>DidSeeActivationLock</key><true/>
	<key>DidSeeAppStore</key><true/>
	<key>DidSeeAppearanceSetup</key><true/>
	<key>DidSeeApplePaySetup</key><true/>
	<key>DidSeeCloudSetup</key><true/>
	<key>DidSeeLockdownMode</key><true/>
	<key>DidSeePrivacy</key><true/>
	<key>DidSeeScreenTime</key><true/>
	<key>DidSeeSetupSequence</key><true/>
	<key>DidSeeSiriSetup</key><true/>
	<key>DidSeeSyncSetup</key><true/>
	<key>DidSeeSyncSetup2</key><true/>
	<key>DidSeeTermsOfAddress</key><true/>
	<key>DidSeeTouchIDSetup</key><true/>
	<key>DidSeeiCloudLoginForStorageServices</key><true/>
	<key>LastPreLoginTasksPerformedBuild</key><string>{{.Build}}</string>
	<key>LastPreLoginTasksPerformedVersion</key><string>{{.Version}}</string>
	<key>LastSeenAgeRangeSelectionProductVersion</key><string>{{.Version}}</string>
	<key>LastSeenBuddyBuildVersion</key><string>{{.Build}}</string>
	<key>LastSeenCloudProductVersion</key><string>{{.Version}}</string>
	<key>LastSeenDiagnosticsProductVersion</key><string>{{.Version}}</string>
	<key>MiniBuddyLaunchReason</key><integer>0</integer>
	<key>MiniBuddyShouldLaunchToResumeSetup</key><false/>
	<key>SkipExpressSettingsUpdating</key><true/>
	<key>SkipFirstLoginOptimization</key><true/>
</dict>
</plist>
`

var setupAssistantPlistTmpl = template.Must(template.New("setupAssistantPlist").Parse(setupAssistantPlistTemplate))

// suppressFirstLoginScreens writes the SetupAssistant and SoftwareUpdate
// preference plists before first login, so macOS treats them as the guest's
// initial state instead of resetting them at GUI login. A custom plist at
// mnt/setup-assistant.plist overrides the built-in template if present.
func suppressFirstLoginScreens(ctx context.Context, mnt string, uid int, homedir string) error {
	prefsDir := filepath.Join(homedir, "Library/Preferences")
	if err := os.MkdirAll(prefsDir, 0o700); err != nil {
		return fmt.Errorf("failed to create Preferences dir %#q: %w", prefsDir, err)
	}
	if err := os.Chown(prefsDir, uid, -1); err != nil {
		logrus.WithError(err).Warnf("Failed to chown Preferences dir %#q", prefsDir)
	}

	var setupAssistantPlist string
	if customPlistPath := filepath.Join(mnt, "setup-assistant.plist"); mnt != "" {
		if data, err := os.ReadFile(customPlistPath); err == nil && len(data) > 0 {
			setupAssistantPlist = string(data)
			logrus.Infof("Using custom SetupAssistant plist from %#q", customPlistPath)
		}
	}
	if setupAssistantPlist == "" {
		buildVersion := "unknown"
		if out, err := exec.CommandContext(ctx, "sw_vers", "-buildVersion").Output(); err == nil {
			buildVersion = strings.TrimSpace(string(out))
		} else {
			logrus.WithError(err).Warn("Failed to get build version from sw_vers")
		}
		productVersion := "unknown"
		if out, err := exec.CommandContext(ctx, "sw_vers", "-productVersion").Output(); err == nil {
			productVersion = strings.TrimSpace(string(out))
		} else {
			logrus.WithError(err).Warn("Failed to get product version from sw_vers")
		}

		var buf strings.Builder
		data := struct{ Build, Version string }{Build: buildVersion, Version: productVersion}
		if err := setupAssistantPlistTmpl.Execute(&buf, data); err != nil {
			return fmt.Errorf("failed to render SetupAssistant plist template: %w", err)
		}
		setupAssistantPlist = buf.String()
	}

	saPlist := filepath.Join(prefsDir, "com.apple.SetupAssistant.plist")
	if err := os.WriteFile(saPlist, []byte(setupAssistantPlist), 0o600); err != nil {
		return fmt.Errorf("failed to write SetupAssistant plist %#q: %w", saPlist, err)
	}
	if err := os.Chown(saPlist, uid, -1); err != nil {
		logrus.WithError(err).Warnf("Failed to chown SetupAssistant plist %#q", saPlist)
	}

	// defaults write (not os.WriteFile) so cfprefsd owns the domain; raw file
	// writes get overwritten when softwareupdated rewrites the plist on first boot.
	swPrefs := [][]string{
		{"AutomaticCheckEnabled", "-bool", "true"},
		{"AutomaticDownload", "-bool", "false"},
		{"AutomaticallyInstallMacOSUpdates", "-bool", "false"},
		{"ConfigDataInstall", "-bool", "true"},
		{"CriticalUpdateInstall", "-bool", "false"},
	}
	for _, pref := range swPrefs {
		args := append([]string{"write", "/Library/Preferences/com.apple.SoftwareUpdate"}, pref...)
		cmd := exec.CommandContext(ctx, "defaults", args...)
		if output, err := cmd.CombinedOutput(); err != nil {
			// Non-fatal: the dialog is annoying but does not block VM operation.
			logrus.WithError(err).Warnf("Failed to set SoftwareUpdate pref %v (output=%#q)", pref[0], output)
		}
	}

	logrus.Infof("Suppressed first-login setup screens for uid %d in %#q", uid, homedir)
	return nil
}

func createUser(ctx context.Context, u *cloudinittypes.User, mnt string) error {
	homedir := u.Homedir
	if homedir == "" {
		return fmt.Errorf("homedir is required for user %#q", u.Name)
	}
	if osutil.FileExists(homedir) {
		logrus.Debugf("homedir %#q already exists, skipping user creation for user %#q", homedir, u.Name)
		return nil
	}
	if u.UID == "" {
		return fmt.Errorf("uid is required for user %#q", u.Name)
	}
	uid, err := strconv.Atoi(u.UID)
	if err != nil {
		return fmt.Errorf("invalid uid %#q for user %#q: %w", u.UID, u.Name, err)
	}
	pw, err := generatePassword()
	if err != nil {
		return fmt.Errorf("failed to generate password for user %#q: %w", u.Name, err)
	}
	args := []string{
		"-addUser", u.Name,
		"-UID", u.UID,
		"-password", "-",
		"-home", homedir,
		"-admin",
	}
	if u.Gecos != "" {
		args = append(args, "-fullName", u.Gecos)
	}
	if u.Shell != "" {
		args = append(args, "-shell", u.Shell)
	}
	if u.LockPasswd != "" {
		logrus.Warn("lock_passwd field is not implemented")
	}
	cmd := exec.CommandContext(ctx, "/usr/sbin/sysadminctl", args...)
	cmd.Stdin = strings.NewReader(pw)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	logrus.Infof("Executing command: %v", cmd.Args)
	if err = cmd.Run(); err != nil {
		return fmt.Errorf("failed to execute command %v: %w", cmd.Args, err)
	}

	// Look up the actual UID assigned by the system, as it may differ from
	// the requested UID (e.g., when macOS Setup Assistant already created
	// the user with a different UID).
	if sysUser, err := user.Lookup(u.Name); err != nil {
		logrus.WithError(err).Warnf("Failed to look up user %#q, using requested UID %d", u.Name, uid)
	} else if actualUID, err := strconv.Atoi(sysUser.Uid); err != nil {
		logrus.WithError(err).Warnf("Failed to parse actual UID %#q for user %#q, using requested UID %d", sysUser.Uid, u.Name, uid)
	} else if actualUID != uid {
		logrus.Warnf("Requested UID %d for user %#q, but the system assigned UID %d; using the actual UID", uid, u.Name, actualUID)
		uid = actualUID
	}

	// sysadminctl does not create the custom home directory
	if err = populateHomeDir(ctx, uid, homedir); err != nil {
		return fmt.Errorf("failed to populate home directory for user %#q: %w", u.Name, err)
	}

	// Presence of setup-assistant.plist on the cidata volume (not any cloud-config
	// key) is what signals this feature is enabled -- see GenerateISO9660.
	if _, statErr := os.Stat(filepath.Join(mnt, "setup-assistant.plist")); statErr == nil {
		// Write first-login preference plists now, as root, before any GUI session starts.
		// cfprefsd reads these fresh at first login so macOS does not reset them.
		if err := suppressFirstLoginScreens(ctx, mnt, uid, homedir); err != nil {
			// Non-fatal: SSH provisioning (configure.sh) can still handle it if needed.
			logrus.WithError(err).Warnf("Failed to suppress first-login screens for user %#q", u.Name)
		}
	}

	cmd = exec.CommandContext(ctx, "chmod", "700", homedir)
	logrus.Infof("Executing command: %v", cmd.Args)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to execute command %v: %w (output=%#q)", cmd.Args, err, output)
	}

	pwPath := filepath.Join(homedir, "password")
	if err = os.WriteFile(pwPath, []byte(pw+"\n"), 0o400); err != nil {
		return fmt.Errorf("failed to write password file for user %#q: %w", u.Name, err)
	}
	logrus.Infof("Created user %#q. The password is stored in %#q", u.Name, pwPath)

	dotSSHPath := filepath.Join(homedir, ".ssh")
	if err = os.MkdirAll(dotSSHPath, 0o700); err != nil {
		return fmt.Errorf("failed to create .ssh directory for user %#q: %w", u.Name, err)
	}
	authKeysPath := filepath.Join(dotSSHPath, "authorized_keys")
	authKeysContent := strings.Join(u.SSHAuthorizedKeys, "\n")
	if err = os.WriteFile(authKeysPath, []byte(authKeysContent), 0o600); err != nil {
		return fmt.Errorf("failed to write authorized_keys file for user %#q: %w", u.Name, err)
	}
	for _, f := range []string{pwPath, dotSSHPath, authKeysPath} {
		if err = os.Chown(f, uid, -1); err != nil {
			return fmt.Errorf("failed to chown %#q for user %#q: %w", f, u.Name, err)
		}
	}
	if u.Sudo != "" {
		if err := writeSudoers(u.Name, u.Sudo); err != nil {
			return fmt.Errorf("failed to write sudoers file for user %#q: %w", u.Name, err)
		}
	}
	return nil
}

func setResolvConf(ctx context.Context, resolvConf *cloudinittypes.ResolvConf) error {
	// FIXME: avoid hardcoding the primary network name
	const primaryNetwork = "Ethernet"
	cmd := exec.CommandContext(ctx, "networksetup", append([]string{"-setdnsservers", primaryNetwork}, resolvConf.Nameservers...)...)
	logrus.Infof("Executing command: %v", cmd.Args)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to execute command %v: %w (output=%#q)", cmd.Args, err, output)
	}
	return nil
}

func growpart(_ context.Context, _ *cloudinittypes.Growpart) error {
	logrus.Warn("growpart is not implemented")
	return nil
}

func runBootCmd(_ context.Context, _ []string, _ io.Writer) error {
	logrus.Warn("bootcmd is not implemented")
	return nil
}

func setCACerts(_ context.Context, _ *cloudinittypes.CACerts) error {
	logrus.Warn("ca_certs is not implemented")
	return nil
}
