// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package cidata

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/docker/go-units"
	"github.com/sirupsen/logrus"

	"github.com/lima-vm/lima/v2/pkg/debugutil"
	"github.com/lima-vm/lima/v2/pkg/driver"
	"github.com/lima-vm/lima/v2/pkg/instance/hostname"
	"github.com/lima-vm/lima/v2/pkg/iso9660util"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
	"github.com/lima-vm/lima/v2/pkg/localpathutil"
	"github.com/lima-vm/lima/v2/pkg/networks"
	"github.com/lima-vm/lima/v2/pkg/networks/usernet"
	"github.com/lima-vm/lima/v2/pkg/osutil"
	"github.com/lima-vm/lima/v2/pkg/sshutil"
	"github.com/lima-vm/lima/v2/pkg/store"
	"github.com/lima-vm/lima/v2/pkg/strutil"
)

var netLookupIP = func(host string) []net.IP {
	ips, err := net.LookupIP(host)
	if err != nil {
		logrus.Debugf("net.LookupIP %s: %s", host, err)
		return nil
	}

	return ips
}

// redactLogin replaces the login in a proxy setting, so that a password doesn't
// end up in the logs. It doesn't use url.URL.Redacted, because an invalid setting
// doesn't parse into a url.URL, and because Redacted keeps the password in a
// setting without a scheme.
func redactLogin(proxy string) string {
	prefix, rest := "", proxy
	if scheme, after, ok := strings.Cut(proxy, "://"); ok && !strings.Contains(scheme, ":") {
		prefix, rest = scheme+"://", after
	}
	if at := strings.LastIndex(rest, "@"); at >= 0 {
		return prefix + "xxxxx" + rest[at:]
	}
	// Without a host, as in http://user:password, the login looks like a host with
	// an invalid port.
	if _, err := url.Parse(proxy); err != nil && prefix != "" {
		return prefix + "xxxxx"
	}
	return proxy
}

func setupEnv(instConfigEnv map[string]string, propagateProxyEnv, hostLoopback bool, slirpGateway string) (map[string]string, error) {
	// Start with the proxy variables from the system settings.
	env, err := osutil.ProxySettings()
	if err != nil {
		return env, err
	}
	// env.* settings from lima.yaml override system settings without giving a warning
	maps.Copy(env, instConfigEnv)
	// Current process environment setting override both system settings and env.*
	lowerVars := []string{"ftp_proxy", "http_proxy", "https_proxy", "no_proxy"}
	upperVars := make([]string, len(lowerVars))
	for i, name := range lowerVars {
		upperVars[i] = strings.ToUpper(name)
	}
	if propagateProxyEnv {
		for _, name := range append(lowerVars, upperVars...) {
			if value, ok := os.LookupEnv(name); ok {
				if _, ok := env[name]; ok && value != env[name] {
					logrus.Infof("Overriding %#q value %#q with %#q from limactl process environment",
						name, redactLogin(env[name]), redactLogin(value))
				}
				env[name] = value
			}
		}
	}
	// Replace IP that IsLoopback in proxy settings with the gateway address
	// Delete settings with empty values, so the user can choose to ignore system settings.
	for _, name := range append(lowerVars, upperVars...) {
		value, ok := env[name]
		if ok && value == "" {
			delete(env, name)
		} else if ok && !strings.EqualFold(name, "no_proxy") {
			u, err := url.Parse(value)
			if err != nil {
				// Leave out err, because it quotes the URL, password included.
				logrus.Warnf("Ignoring invalid proxy %#q=%v", name, redactLogin(value))
				continue
			}

			for _, ip := range netLookupIP(u.Hostname()) {
				if !ip.IsLoopback() {
					continue
				}
				if !hostLoopback {
					logrus.Warnf("%#q value %#q points at the host's loopback, which the guest cannot reach with `networkOpts.hostLoopback: false`", name, redactLogin(value))
				}
				newHost := slirpGateway
				if u.Port() != "" {
					newHost = net.JoinHostPort(newHost, u.Port())
				}
				u.Host = newHost
				value = u.String()
				// Every loopback address gives the same rewrite.
				break
			}
			if value != env[name] {
				logrus.Infof("Replacing %#q value %#q with %#q", name, redactLogin(env[name]), redactLogin(value))
				env[name] = value
			}
		}
	}
	// Make sure uppercase variants have the same value as lowercase ones.
	// If both are set, the lowercase variant value takes precedence.
	for _, lowerName := range lowerVars {
		upperName := strings.ToUpper(lowerName)
		if _, ok := env[lowerName]; ok {
			if _, ok := env[upperName]; ok && env[lowerName] != env[upperName] {
				logrus.Warnf("Changing %#q value from %#q to %#q to match %#q",
					upperName, redactLogin(env[upperName]), redactLogin(env[lowerName]), lowerName)
			}
			env[upperName] = env[lowerName]
		} else if _, ok := env[upperName]; ok {
			env[lowerName] = env[upperName]
		}
	}
	return env, nil
}

func templateArgs(ctx context.Context, bootScripts bool, instDir, name string, instConfig *limatype.LimaYAML, udpDNSLocalPort, tcpDNSLocalPort, vsockPort int, virtioPort string, noCloudInit, rosettaEnabled, rosettaBinFmt bool) (*TemplateArgs, error) {
	if err := limayaml.Validate(instConfig, false); err != nil {
		return nil, err
	}
	archive := "nerdctl-full.tgz"
	var darwinOpts limatype.DarwinOpts
	var guestOSVersion, guestOSBuildVersion string
	if *instConfig.OS == limatype.DARWIN {
		if err := limayaml.Convert(instConfig.OsOpts[limatype.DARWIN], &darwinOpts, "osOpts.Darwin"); err != nil {
			return nil, err
		}
		guestOSVersion, guestOSBuildVersion = store.ReadGuestOSVersion(instDir)
	}
	var suppressFirstLoginSetupPlist string
	if darwinOpts.SuppressFirstLoginSetupPlist != nil {
		suppressFirstLoginSetupPlist = *darwinOpts.SuppressFirstLoginSetupPlist
	}
	args := TemplateArgs{
		Debug:              debugutil.Debug,
		OS:                 *instConfig.OS,
		Arch:               *instConfig.Arch,
		BootScripts:        bootScripts,
		Name:               name,
		Hostname:           hostname.FromInstName(name), // TODO: support customization
		User:               *instConfig.User.Name,
		Comment:            strutil.RemoveControlChars(*instConfig.User.Comment),
		Home:               *instConfig.User.Home,
		Shell:              *instConfig.User.Shell,
		UID:                *instConfig.User.UID,
		PasswordlessSudo:   *instConfig.User.PasswordlessSudo,
		GuestInstallPrefix: *instConfig.GuestInstallPrefix,
		UpgradePackages:    *instConfig.UpgradePackages,
		Containerd:         Containerd{System: *instConfig.Containerd.System, User: *instConfig.Containerd.User, Archive: archive},
		SlirpNICName:       networks.SlirpNICName,

		VMType:         *instConfig.VMType,
		SSHOverVsock:   instConfig.SSH.OverVsock != nil && *instConfig.SSH.OverVsock,
		VSockPort:      vsockPort,
		VirtioPort:     virtioPort,
		RosettaEnabled: rosettaEnabled,
		RosettaBinFmt:  rosettaBinFmt,
		Plain:          *instConfig.Plain,
		TimeZone:       *instConfig.TimeZone,
		NoCloudInit:    noCloudInit,
		Param:          instConfig.Param,
		LegacyBIOS:     *instConfig.Firmware.LegacyBIOS,
		TPM:            *instConfig.TPM,

		SuppressFirstLoginSetup:      darwinOpts.SuppressFirstLoginSetup != nil && *darwinOpts.SuppressFirstLoginSetup,
		SuppressFirstLoginSetupPlist: suppressFirstLoginSetupPlist,
		GuestOSVersion:               guestOSVersion,
		GuestOSBuildVersion:          guestOSBuildVersion,
	}

	firstUsernetIndex := limayaml.FirstUsernetIndex(instConfig)
	var subnet net.IP
	var err error

	if firstUsernetIndex != -1 {
		usernetName := instConfig.Networks[firstUsernetIndex].Lima
		subnet, err = usernet.Subnet(usernetName)
		if err != nil {
			return nil, err
		}
		args.SlirpGateway = usernet.GatewayIP(subnet)
		args.SlirpDNS = usernet.GatewayIP(subnet)
	} else {
		subnet, _, err = net.ParseCIDR(networks.SlirpNetwork)
		if err != nil {
			return nil, err
		}
		args.SlirpGateway = usernet.GatewayIP(subnet)
		if *instConfig.VMType == limatype.VZ {
			args.SlirpDNS = usernet.GatewayIP(subnet)
		} else {
			args.SlirpDNS = usernet.DNSIP(subnet)
		}
		args.SlirpIPAddress = networks.SlirpIPAddress
	}

	// change instance id on every boot so network config will be processed again
	args.IID = fmt.Sprintf("iid-%d", time.Now().Unix())

	pubKeys, err := sshutil.DefaultPubKeys(ctx, *instConfig.SSH.LoadDotSSHPubKeys)
	if err != nil {
		return nil, err
	}
	if len(pubKeys) == 0 {
		return nil, errors.New("no SSH key was found, run `ssh-keygen`")
	}
	for _, f := range pubKeys {
		args.SSHPubKeys = append(args.SSHPubKeys, f.Content)
	}

	var fstype string
	switch *instConfig.MountType {
	case limatype.REVSSHFS:
		fstype = "sshfs"
	case limatype.NINEP:
		fstype = "9p"
		if *instConfig.OS == limatype.FREEBSD {
			fstype = "p9fs"
		}
	case limatype.VIRTIOFS:
		fstype = "virtiofs"
	}
	hostHome, err := localpathutil.Expand("~")
	if err != nil {
		return nil, err
	}
	for _, f := range instConfig.Mounts {
		tag := limayaml.MountTag(f.Location, *f.MountPoint)
		options := "rw"
		if *instConfig.OS == limatype.LINUX {
			options = "defaults"
		}
		switch fstype {
		case "9p", "p9fs", "virtiofs":
			options = "ro"
			if *f.Writable {
				options = "rw"
			}
			if fstype == "9p" {
				options += ",trans=virtio"
				options += fmt.Sprintf(",version=%s", *f.NineP.ProtocolVersion)
				msize, err := units.RAMInBytes(*f.NineP.Msize)
				if err != nil {
					return nil, fmt.Errorf("failed to parse msize for %#q: %w", f.Location, err)
				}
				options += fmt.Sprintf(",msize=%d", msize)
				options += fmt.Sprintf(",cache=%s", *f.NineP.Cache)
			}
			// don't fail the boot, if virtfs is not available
			switch *instConfig.OS {
			case limatype.LINUX:
				options += ",nofail"
			case limatype.FREEBSD:
				options += ",failok"
			}
		}
		args.Mounts = append(args.Mounts, Mount{
			Tag:        tag,
			MountPoint: *f.MountPoint,
			Type:       fstype,
			Options:    options,
			Location:   f.Location,
			Writable:   *f.Writable,
		})
		if f.Location == hostHome {
			args.HostHomeMountPoint = *f.MountPoint
		}
	}

	switch *instConfig.MountType {
	case limatype.REVSSHFS:
		args.MountType = "reverse-sshfs"
	case limatype.NINEP:
		args.MountType = "9p"
	case limatype.VIRTIOFS:
		args.MountType = "virtiofs"
	}

	for i, d := range instConfig.AdditionalDisks {
		format := true
		if d.Format != nil {
			format = *d.Format
		}
		fstype := ""
		if d.FSType != nil {
			fstype = *d.FSType
		}
		mount := true
		if d.Mount != nil {
			mount = *d.Mount
		}
		mountPoint := ""
		if d.MountPoint != nil {
			mountPoint = *d.MountPoint
		}
		args.Disks = append(args.Disks, Disk{
			Name:       d.Name,
			Device:     diskDeviceNameFromOrder(i),
			Format:     format,
			FSType:     fstype,
			FSArgs:     d.FSArgs,
			Mount:      mount,
			MountPoint: mountPoint,
		})
	}

	args.Networks = append(args.Networks, Network{MACAddress: limayaml.MACAddress(instDir), Interface: networks.SlirpNICName, Metric: 200})
	for i, nw := range instConfig.Networks {
		if i == firstUsernetIndex {
			continue
		}
		args.Networks = append(args.Networks, Network{MACAddress: nw.MACAddress, Interface: nw.Interface, Metric: *nw.Metric})
	}

	args.Env, err = setupEnv(instConfig.Env, *instConfig.PropagateProxyEnv, limayaml.HostLoopbackEnabled(instConfig), args.SlirpGateway)
	if err != nil {
		return nil, err
	}

	switch {
	case len(instConfig.DNS) > 0:
		for _, addr := range instConfig.DNS {
			args.DNSAddresses = append(args.DNSAddresses, addr.String())
		}
	case firstUsernetIndex != -1 || *instConfig.VMType == limatype.VZ:
		args.DNSAddresses = append(args.DNSAddresses, args.SlirpDNS)
	case limayaml.HostResolverEnabled(instConfig):
		args.UDPDNSLocalPort = udpDNSLocalPort
		args.TCPDNSLocalPort = tcpDNSLocalPort
		args.DNSAddresses = append(args.DNSAddresses, args.SlirpDNS)
	default:
		args.DNSAddresses, err = osutil.DNSAddresses()
		if err != nil {
			return nil, err
		}
	}

	args.CACerts.RemoveDefaults = instConfig.CACertificates.RemoveDefaults

	for _, path := range instConfig.CACertificates.Files {
		expanded, err := localpathutil.Expand(path)
		if err != nil {
			return nil, err
		}

		content, err := os.ReadFile(expanded)
		if err != nil {
			return nil, err
		}

		cert := getCert(string(content))
		args.CACerts.Trusted = append(args.CACerts.Trusted, cert)
	}

	for _, content := range instConfig.CACertificates.Certs {
		cert := getCert(content)
		args.CACerts.Trusted = append(args.CACerts.Trusted, cert)
	}

	// Remove empty caCerts (default values) from configuration yaml
	if !*args.CACerts.RemoveDefaults && len(args.CACerts.Trusted) == 0 {
		args.CACerts.RemoveDefaults = nil
		args.CACerts.Trusted = nil
	}

	args.BootCmds = getBootCmds(instConfig.Provision)

	for i, f := range instConfig.Provision {
		if f.Mode == limatype.ProvisionModeDependency && *f.SkipDefaultDependencyResolution {
			args.SkipDefaultDependencyResolution = true
		}
		if f.Mode == limatype.ProvisionModeData {
			args.DataFiles = append(args.DataFiles, DataFile{
				FileName:    fmt.Sprintf("%08d", i),
				Overwrite:   strconv.FormatBool(*f.Overwrite),
				Owner:       *f.Owner,
				Path:        *f.Path,
				Permissions: *f.Permissions,
			})
		}
		if f.Mode == limatype.ProvisionModeYQ {
			args.YQProvisions = append(args.YQProvisions, YQProvision{
				FileName:    fmt.Sprintf("%08d", i),
				Format:      *f.Format,
				Owner:       *f.Owner,
				Path:        *f.Path,
				Permissions: *f.Permissions,
			})
		}
	}

	return &args, nil
}

func GenerateCloudConfig(ctx context.Context, instDir, name string, instConfig *limatype.LimaYAML) error {
	// If VM type is Windows, delete existing cloud config file because cloud-config is not supported.
	if instConfig.OS != nil && *instConfig.OS == limatype.WINDOWS {
		if err := os.Remove(filepath.Join(instDir, filenames.CloudConfig)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}

	args, err := templateArgs(ctx, false, instDir, name, instConfig, 0, 0, 0, "", false, false, false)
	if err != nil {
		return err
	}
	// mounts are not included here
	args.Mounts = nil
	// resolv_conf is not included here
	args.DNSAddresses = nil

	if err := ValidateTemplateArgs(args); err != nil {
		return err
	}

	config, err := ExecuteTemplateCloudConfig(args)
	if err != nil {
		return err
	}

	os.RemoveAll(filepath.Join(instDir, filenames.CloudConfig)) // delete existing
	return os.WriteFile(filepath.Join(instDir, filenames.CloudConfig), config, 0o444)
}

// GenerateISO9660 generates the cidata ISO9660 image (or directory, for noCloudInit)
// in instDir. It returns the instance ID, which changes on every boot.
func GenerateISO9660(ctx context.Context, drv driver.Driver, instDir, name string, instConfig *limatype.LimaYAML, udpDNSLocalPort, tcpDNSLocalPort int, guestAgentBinary, nerdctlArchive string, vsockPort int, virtioPort string, noCloudInit, rosettaEnabled, rosettaBinFmt bool) (string, error) {
	args, err := templateArgs(ctx, true, instDir, name, instConfig, udpDNSLocalPort, tcpDNSLocalPort, vsockPort, virtioPort, noCloudInit, rosettaEnabled, rosettaBinFmt)
	if err != nil {
		return "", err
	}

	if err := ValidateTemplateArgs(args); err != nil {
		return "", err
	}

	layout, err := ExecuteTemplateCIDataISO(args)
	if err != nil {
		return "", err
	}

	if args.SuppressFirstLoginSetup {
		// Presence of this file (not any cloud-config key) is what tells the guest-side
		// fakecloudinit to suppress first-login setup; an empty file means "use the
		// guest's built-in plist template" rather than the content of this file.
		layout = append(layout, iso9660util.Entry{
			Path:   "setup-assistant.plist",
			Reader: strings.NewReader(args.SuppressFirstLoginSetupPlist),
		})
	}

	driverScripts, err := drv.BootScripts(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to get boot scripts: %w", err)
	}
	layout, err = appendDriverBootScripts(layout, driverScripts)
	if err != nil {
		return "", err
	}

	layout, err = appendProvisionEntries(layout, instConfig.Provision)
	if err != nil {
		return "", err
	}

	if guestAgentBinary != "" {
		var guestAgent io.ReadCloser
		if strings.HasSuffix(guestAgentBinary, ".gz") {
			logrus.Debugf("Decompressing %s", guestAgentBinary)
			guestAgentGz, err := os.Open(guestAgentBinary)
			if err != nil {
				return "", err
			}
			defer guestAgentGz.Close()
			guestAgent, err = gzip.NewReader(guestAgentGz)
			if err != nil {
				return "", err
			}
		} else {
			guestAgent, err = os.Open(guestAgentBinary)
			if err != nil {
				return "", err
			}
		}

		defer guestAgent.Close()
		layout = append(layout, iso9660util.Entry{
			Path:   "lima-guestagent",
			Reader: guestAgent,
		})
	}

	if nerdctlArchive != "" {
		nftgz := args.Containerd.Archive
		nftgzR, err := os.Open(nerdctlArchive)
		if err != nil {
			return "", err
		}
		defer nftgzR.Close()
		layout = append(layout, iso9660util.Entry{
			// ISO9660 requires len(Path) <= 30
			Path:   nftgz,
			Reader: nftgzR,
		})
	}

	if noCloudInit {
		layout = append(layout, iso9660util.Entry{
			Path:   "ssh_authorized_keys",
			Reader: strings.NewReader(strings.Join(args.SSHPubKeys, "\n")),
		})
		return args.IID, writeCIDataDir(filepath.Join(instDir, filenames.CIDataISODir), layout)
	}

	var iso9660Options []iso9660util.WriteOpt
	switch *instConfig.OS {
	case limatype.DARWIN, limatype.FREEBSD:
		// Darwin: Without Joliet, all the file names will be in upper case, and the hiphen will be replaced with underscore
		// FreeBSD: Without Joliet, the files are not executable
		iso9660Options = append(iso9660Options, iso9660util.WithJoliet())
	}
	return args.IID, iso9660util.Write(filepath.Join(instDir, filenames.CIDataISO), "cidata", layout, iso9660Options...)
}

func getCert(content string) Cert {
	lines := []string{}
	for line := range strings.SplitSeq(content, "\n") {
		if line == "" {
			continue
		}
		lines = append(lines, strings.TrimSpace(line))
	}
	// return lines
	return Cert{Lines: lines}
}

func getBootCmds(p []limatype.Provision) []BootCmds {
	var bootCmds []BootCmds
	for _, f := range p {
		if f.Mode == limatype.ProvisionModeBoot {
			bootCmds = append(bootCmds, BootCmds{Lines: strings.Split(*f.Script, "\n")})
		}
	}
	return bootCmds
}

func diskDeviceNameFromOrder(order int) string {
	return fmt.Sprintf("vd%c", int('b')+order)
}

// appendDriverBootScripts adds the driver's boot scripts to layout.
// A script with the same path as one already in layout replaces it.
// A "boot.Linux/<SCRIPT>" key wins over its "<SCRIPT>" alias.
func appendDriverBootScripts(layout []iso9660util.Entry, scripts map[string][]byte) ([]iso9660util.Entry, error) {
	for _, filename := range slices.Sorted(maps.Keys(scripts)) {
		content := scripts[filename]
		layoutPath := path.Join("boot.Linux", filename)
		if strings.Contains(filename, "/") {
			// When the filename contains a slash, it must be in the format of "boot.<OS>/<SCRIPT>"
			if !strings.HasPrefix(filename, "boot.") || strings.Count(filename, "/") != 1 {
				return nil, fmt.Errorf("invalid boot script filename %#q: must be in format 'boot.<OS>/<SCRIPT>'", filename)
			}
			layoutPath = filename
		} else if _, ok := scripts[layoutPath]; ok {
			logrus.Warnf("Ignoring boot script %#q, as %#q is also given", filename, layoutPath)
			continue
		} else {
			logrus.Warnf("Boot script filename %#q does not contain '/', treating it as a script for Linux and prefixing with 'boot.Linux/'", filename)
		}
		entry := iso9660util.Entry{
			Path:   layoutPath,
			Reader: strings.NewReader(string(content)),
		}
		if i := slices.IndexFunc(layout, func(e iso9660util.Entry) bool { return e.Path == layoutPath }); i >= 0 {
			logrus.Debugf("Driver boot script %#q replaces the built-in one", layoutPath)
			layout[i] = entry
		} else {
			layout = append(layout, entry)
		}
	}
	return layout, nil
}

func writeCIDataDir(rootPath string, layout []iso9660util.Entry) error {
	slices.SortFunc(layout, func(a, b iso9660util.Entry) int {
		return strings.Compare(strings.ToLower(a.Path), strings.ToLower(b.Path))
	})

	if err := os.RemoveAll(rootPath); err != nil {
		return err
	}

	for _, e := range layout {
		if dir := path.Dir(e.Path); dir != "" && dir != "/" {
			if err := os.MkdirAll(filepath.Join(rootPath, dir), 0o700); err != nil {
				return err
			}
		}
		f, err := os.OpenFile(filepath.Join(rootPath, e.Path), os.O_CREATE|os.O_RDWR, 0o700)
		if err != nil {
			return err
		}
		if _, err := io.Copy(f, e.Reader); err != nil {
			_ = f.Close()
			return err
		}
		_ = f.Close()
	}

	return nil
}

func appendProvisionEntries(layout []iso9660util.Entry, provisions []limatype.Provision) ([]iso9660util.Entry, error) {
	for i, f := range provisions {
		switch f.Mode {
		case limatype.ProvisionModeSystem, limatype.ProvisionModeUser, limatype.ProvisionModeDependency:
			layout = append(layout, iso9660util.Entry{
				Path:   fmt.Sprintf("provision.%s/%08d", f.Mode, i),
				Reader: strings.NewReader(*f.Script),
			})
		// Boot commands are not treated as script files in cidata.iso.
		// Instead of that, they are stored in TemplateArgs.BootCmds then embedded in bootCmd field in user-data.
		// For Windows VM, there is no boot step where we can run commands.
		case limatype.ProvisionModeBoot:
			continue
		case limatype.ProvisionModeData:
			layout = append(layout, iso9660util.Entry{
				Path:   fmt.Sprintf("provision.%s/%08d", f.Mode, i),
				Reader: strings.NewReader(*f.Content),
			})
		case limatype.ProvisionModeYQ:
			layout = append(layout, iso9660util.Entry{
				Path:   fmt.Sprintf("provision.%s/%08d", f.Mode, i),
				Reader: strings.NewReader(*f.Expression),
			})
		case limatype.ProvisionModeAnsible:
			continue
		default:
			return nil, fmt.Errorf("unknown provision mode %#q", f.Mode)
		}
	}

	return layout, nil
}

func GenerateWindowsISO(ctx context.Context, instDir, name string, instConfig *limatype.LimaYAML, udpDNSLocalPort, tcpDNSLocalPort, vsockPort int, virtioPort string, noCloudInit, rosettaEnabled, rosettaBinFmt bool) (string, error) {
	args, err := templateArgs(ctx, true, instDir, name, instConfig, udpDNSLocalPort, tcpDNSLocalPort, vsockPort, virtioPort, noCloudInit, rosettaEnabled, rosettaBinFmt)
	if err != nil {
		return "", err
	}

	if err := ValidateTemplateArgs(args); err != nil {
		return "", err
	}

	// The generated password is used only for an initial setup.
	// After that, the password is overwritten.
	if err := args.generateWindowsInitialPassword(); err != nil {
		return "", err
	}

	// Check OS version (Windows 11 or server 2025). This differentiates autounattend.xml.
	if err := args.checkWindowsVersion(instDir); err != nil {
		return "", err
	}

	layout, err := ExecuteTemplateWindowsISO(args)
	if err != nil {
		return "", fmt.Errorf("failed to create Windows ISO entries: %w", err)
	}

	layout, err = appendProvisionEntries(layout, instConfig.Provision)
	if err != nil {
		return "", err
	}

	layout = append(layout, iso9660util.Entry{
		Path:   "ssh_authorized_keys",
		Reader: strings.NewReader(strings.Join(args.SSHPubKeys, "\n")),
	})

	return args.IID, iso9660util.Write(filepath.Join(instDir, filenames.CIDataISO), "autounattend", layout, iso9660util.WithJoliet())
}
