// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package hostagent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lima-vm/sshocker/pkg/ssh"
	"github.com/sethvargo/go-password/password"
	"github.com/sirupsen/logrus"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lima-vm/lima/v2/pkg/autostart"
	"github.com/lima-vm/lima/v2/pkg/cidata"
	"github.com/lima-vm/lima/v2/pkg/driver"
	"github.com/lima-vm/lima/v2/pkg/driver/external/server"
	"github.com/lima-vm/lima/v2/pkg/driverutil"
	"github.com/lima-vm/lima/v2/pkg/freeport"
	"github.com/lima-vm/lima/v2/pkg/fsutil"
	guestagentapi "github.com/lima-vm/lima/v2/pkg/guestagent/api"
	guestagentclient "github.com/lima-vm/lima/v2/pkg/guestagent/api/client"
	hostagentapi "github.com/lima-vm/lima/v2/pkg/hostagent/api"
	"github.com/lima-vm/lima/v2/pkg/hostagent/dns"
	"github.com/lima-vm/lima/v2/pkg/hostagent/events"
	"github.com/lima-vm/lima/v2/pkg/instance/hostname"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
	"github.com/lima-vm/lima/v2/pkg/networks"
	"github.com/lima-vm/lima/v2/pkg/osutil"
	"github.com/lima-vm/lima/v2/pkg/portfwd"
	"github.com/lima-vm/lima/v2/pkg/sshutil"
	"github.com/lima-vm/lima/v2/pkg/store"
	"github.com/lima-vm/lima/v2/pkg/strutil"
	"github.com/lima-vm/lima/v2/pkg/version/versionutil"
)

type HostAgent struct {
	instConfig        *limatype.LimaYAML
	sshLocalPort      int
	udpDNSLocalPort   int
	tcpDNSLocalPort   int
	instDir           string
	instName          string
	instSSHAddress    string
	sshExe            sshutil.SSHExe
	sshOpts           []string
	sshConfig         *ssh.SSHConfig
	portForwarder     *portForwarder // legacy SSH port forwarder
	grpcPortForwarder *portfwd.Forwarder

	onClose   []func() error // LIFO
	onCloseMu sync.Mutex

	driver   driver.Driver
	signalCh chan os.Signal

	eventEnc   *json.Encoder
	eventEncMu sync.Mutex

	iid string // instance ID, changes on every boot

	sshHostKeyPinned         bool // set by pinSSHHostKey
	sshHostKeyMismatchWarned bool // set by pinSSHHostKey
	sshHostKeyNotGuestLogged bool // set by pinSSHHostKey

	clientMu sync.RWMutex
	client   *guestagentclient.GuestAgentClient

	// gaSockForwardMu serializes (re-)establishment of the SSH forward for
	// the guest-agent unix socket. The reconnect loop in watchGuestAgentEvents
	// and the inotify goroutine both touch the same local socket path; without
	// this lock they can race on os.RemoveAll/bind and leave ga.sock missing.
	gaSockForwardMu sync.Mutex

	guestAgentAliveCh     chan struct{} // closed on establishing the connection
	guestAgentAliveChOnce sync.Once

	showProgress bool // whether to show cloud-init progress

	statusMu      sync.RWMutex
	currentStatus events.Status
}

type options struct {
	guestAgentBinary string
	nerdctlArchive   string // local path, not URL
	showProgress     bool
}

type Opt func(*options) error

func WithGuestAgentBinary(s string) Opt {
	return func(o *options) error {
		o.guestAgentBinary = s
		return nil
	}
}

func WithNerdctlArchive(s string) Opt {
	return func(o *options) error {
		o.nerdctlArchive = s
		return nil
	}
}

func WithCloudInitProgress(enabled bool) Opt {
	return func(o *options) error {
		o.showProgress = enabled
		return nil
	}
}

// New creates the HostAgent.
//
// stdout is for emitting JSON lines of Events.
func New(ctx context.Context, instName string, stdout io.Writer, signalCh chan os.Signal, opts ...Opt) (*HostAgent, error) {
	var o options
	for _, f := range opts {
		if err := f(&o); err != nil {
			return nil, err
		}
	}
	inst, err := store.Inspect(ctx, instName)
	if err != nil {
		return nil, err
	}

	var limaVersion string
	limaVersionFile := filepath.Join(inst.Dir, filenames.LimaVersion)
	if b, err := os.ReadFile(limaVersionFile); err == nil {
		limaVersion = strings.TrimSpace(string(b))
	} else if !errors.Is(err, os.ErrNotExist) {
		logrus.WithError(err).Warnf("Failed to read %#q", limaVersionFile)
	}

	// inst.Config is loaded with FillDefault() already, so no need to care about nil pointers.
	sshLocalPort, err := determineSSHLocalPort(*inst.Config.SSH.LocalPort, instName, limaVersion)
	if err != nil {
		return nil, err
	}

	var udpDNSLocalPort, tcpDNSLocalPort int
	if limayaml.NetworkEnabled(inst.Config) && limayaml.HostResolverEnabled(inst.Config) {
		udpDNSLocalPort, err = freeport.UDP()
		if err != nil {
			return nil, err
		}
		tcpDNSLocalPort, err = freeport.TCP()
		if err != nil {
			return nil, err
		}
	}

	limaDriver, err := driverutil.CreateConfiguredDriver(ctx, inst, sshLocalPort)
	if err != nil {
		return nil, fmt.Errorf("failed to create driver instance: %w", err)
	}
	if err := limayaml.Validate(inst.Config, true); err != nil {
		return nil, fmt.Errorf("failed to validate the instance YAML after filling defaults: %w", err)
	}
	sshLocalPort = inst.SSHLocalPort

	info := limaDriver.Info(ctx)
	vSockPort := info.VsockPort
	virtioPort := info.VirtioPort
	noCloudInit := info.Features.NoCloudInit
	rosettaEnabled := info.Features.RosettaEnabled
	rosettaBinFmt := info.Features.RosettaBinFmt

	// Disable Rosetta in Plain mode
	if *inst.Config.Plain {
		rosettaEnabled = false
		rosettaBinFmt = false
	}

	var iid string
	switch *inst.Config.OS {
	case limatype.WINDOWS:
		iid, err = cidata.GenerateWindowsISO(ctx, inst.Dir, instName, inst.Config, udpDNSLocalPort, tcpDNSLocalPort, vSockPort, virtioPort, noCloudInit, rosettaEnabled, rosettaBinFmt)
		if err != nil {
			return nil, err
		}
	default:
		if err := cidata.GenerateCloudConfig(ctx, inst.Dir, instName, inst.Config); err != nil {
			return nil, err
		}
		iid, err = cidata.GenerateISO9660(ctx, limaDriver, inst.Dir, instName, inst.Config, udpDNSLocalPort, tcpDNSLocalPort, o.guestAgentBinary, o.nerdctlArchive, vSockPort, virtioPort, noCloudInit, rosettaEnabled, rosettaBinFmt)
		if err != nil {
			return nil, err
		}
	}

	// Must be written before calling sshutil.SSHOpts, which disables the host key verification when this file does not exist.
	if err := sshutil.WriteKnownHostsFile(inst.Dir, inst.Name, inst.SSHAddress, sshLocalPort); err != nil {
		return nil, err
	}

	sshExe, err := sshutil.NewSSHExe()
	if err != nil {
		return nil, err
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
		return nil, err
	}
	if err = writeSSHConfigFile("ssh", inst.Name, inst.Dir, inst.SSHAddress, sshLocalPort, sshOpts); err != nil {
		return nil, err
	}
	sshConfig := &ssh.SSHConfig{
		AdditionalArgs: sshutil.SSHArgsFromOpts(sshOpts),
	}

	ignoreTCP := false
	ignoreUDP := false
	for _, rule := range inst.Config.PortForwards {
		if rule.Ignore && rule.GuestPortRange[0] == 1 && rule.GuestPortRange[1] == 65535 {
			switch rule.Proto {
			case limatype.ProtoTCP:
				ignoreTCP = true
				logrus.Info("TCP port forwarding is disabled (except for SSH)")
			case limatype.ProtoUDP:
				ignoreUDP = true
				logrus.Info("UDP port forwarding is disabled")
			case limatype.ProtoAny:
				ignoreTCP = true
				ignoreUDP = true
				logrus.Info("TCP (except for SSH) and UDP port forwarding is disabled")
			}
		} else {
			break
		}
	}
	rules := portForwardRules(inst.Dir, inst.Config.User, inst.Param, sshLocalPort, inst.Config.PortForwards)

	a := &HostAgent{
		instConfig:        inst.Config,
		sshLocalPort:      sshLocalPort,
		udpDNSLocalPort:   udpDNSLocalPort,
		tcpDNSLocalPort:   tcpDNSLocalPort,
		instDir:           inst.Dir,
		instName:          instName,
		instSSHAddress:    inst.SSHAddress,
		sshExe:            sshExe,
		sshOpts:           sshOpts,
		sshConfig:         sshConfig,
		driver:            limaDriver,
		signalCh:          signalCh,
		eventEnc:          json.NewEncoder(stdout),
		iid:               iid,
		guestAgentAliveCh: make(chan struct{}),
		showProgress:      o.showProgress,
	}
	a.grpcPortForwarder = portfwd.NewPortForwarder(rules, ignoreTCP, ignoreUDP, func(ev *events.PortForwardEvent) {
		a.emitPortForwardEvent(context.Background(), ev)
	})
	a.portForwarder = newPortForwarder(sshConfig, a.sshAddressPort, rules, ignoreTCP, func(ev *events.PortForwardEvent) {
		a.emitPortForwardEvent(context.Background(), ev)
	})

	// Set up vsock event callback if the driver supports it
	if vsockEmitter, ok := limaDriver.Driver.(driver.VsockEventEmitter); ok {
		vsockEmitter.SetVsockEventCallback(func(ev *events.VsockEvent) {
			a.emitVsockEvent(context.Background(), ev)
		})
	}

	return a, nil
}

func writeSSHConfigFile(sshPath, instName, instDir, instSSHAddress string, sshLocalPort int, sshOpts []string) error {
	if instDir == "" {
		return fmt.Errorf("directory is unknown for the instance %#q", instName)
	}
	b := bytes.NewBufferString(`# This SSH config file can be passed to 'ssh -F'.
# This file is created by Lima, but not used by Lima itself currently.
# Modifications to this file will be lost on restarting the Lima instance.
`)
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
		// The sshConfig the hostagent builds from the same options keeps them.
		sshOpts = sshutil.SSHOptsRemovingControlPath(sshOpts)
	}
	if err := sshutil.Format(b, sshPath, instName, sshutil.FormatConfig,
		append(sshOpts,
			fmt.Sprintf("Hostname=%s", instSSHAddress),
			fmt.Sprintf("Port=%d", sshLocalPort),
		)); err != nil {
		return err
	}
	fileName := filepath.Join(instDir, filenames.SSHConfig)
	return fsutil.WriteFileAtomic(fileName, b.Bytes())
}

// updateSSHAddress sets the SSH address that a driver with DynamicSSHAddress only knows after
// the VM has started, and rewrites the ssh.known_hosts and ssh.config files that New wrote
// with the address known before.
func (a *HostAgent) updateSSHAddress(sshAddress string) error {
	a.instSSHAddress = sshAddress
	if err := sshutil.WriteKnownHostsFile(a.instDir, a.instName, a.instSSHAddress, a.sshLocalPort); err != nil {
		return err
	}
	return writeSSHConfigFile("ssh", a.instName, a.instDir, a.instSSHAddress, a.sshLocalPort, a.sshOpts)
}

func determineSSHLocalPort(confLocalPort int, instName, limaVersion string) (int, error) {
	if confLocalPort > 0 {
		return confLocalPort, nil
	}
	if confLocalPort < 0 {
		return 0, fmt.Errorf("invalid ssh local port %d", confLocalPort)
	}
	if versionutil.LessThan(limaVersion, "2.0.0") && instName == "default" {
		// use hard-coded value for "default" instance, for backward compatibility
		return 60022, nil
	}
	sshLocalPort, err := freeport.TCP()
	if err != nil {
		return 0, fmt.Errorf("failed to find a free port, try setting `ssh.localPort` manually: %w", err)
	}
	return sshLocalPort, nil
}

func (a *HostAgent) emitEvent(_ context.Context, ev events.Event) {
	a.eventEncMu.Lock()
	defer a.eventEncMu.Unlock()

	a.statusMu.Lock()
	a.currentStatus = ev.Status
	// RequirementProgress is a one-shot transition signal: it must not be
	// replayed on subsequent unrelated events (port forwards, vsock, etc.),
	// otherwise the limactl-side renderer would re-emit the pending "🕐 …"
	// line every time some other event fires while a check is in progress.
	a.currentStatus.RequirementProgress = nil
	a.statusMu.Unlock()

	if ev.Time.IsZero() {
		ev.Time = time.Now()
	}
	if err := a.eventEnc.Encode(ev); err != nil {
		logrus.WithField("event", ev).WithError(err).Error("failed to emit an event")
	}
}

func (a *HostAgent) emitCloudInitProgressEvent(ctx context.Context, progress *events.CloudInitProgress) {
	// LogLine is read verbatim from the guest's cloud-init output over SSH, so an
	// untrusted guest controls its bytes. limactl start/watch print it to the
	// operator's terminal, so strip control characters here to keep the guest
	// from injecting ANSI/OSC escape sequences.
	progress.LogLine = strutil.RemoveControlChars(progress.LogLine)

	a.statusMu.RLock()
	currentStatus := a.currentStatus
	a.statusMu.RUnlock()

	currentStatus.CloudInitProgress = progress

	ev := events.Event{Status: currentStatus}
	a.emitEvent(ctx, ev)
}

func (a *HostAgent) emitPortForwardEvent(ctx context.Context, pfEvent *events.PortForwardEvent) {
	a.statusMu.RLock()
	currentStatus := a.currentStatus
	a.statusMu.RUnlock()

	currentStatus.PortForward = pfEvent

	ev := events.Event{Status: currentStatus}
	a.emitEvent(ctx, ev)
}

func (a *HostAgent) emitRequirementProgress(ctx context.Context, prog *events.RequirementProgress) {
	a.statusMu.RLock()
	currentStatus := a.currentStatus
	a.statusMu.RUnlock()

	currentStatus.RequirementProgress = prog

	ev := events.Event{Status: currentStatus}
	a.emitEvent(ctx, ev)
}

func (a *HostAgent) emitVsockEvent(ctx context.Context, vsockEvent *events.VsockEvent) {
	a.statusMu.RLock()
	currentStatus := a.currentStatus
	a.statusMu.RUnlock()

	currentStatus.Vsock = vsockEvent

	ev := events.Event{Status: currentStatus}
	a.emitEvent(ctx, ev)
}

func generatePassword(length int) (string, error) {
	// avoid any special symbols, to make it easier to copy/paste
	return password.Generate(length, length/4, 0, false, false)
}

func (a *HostAgent) Run(ctx context.Context) error {
	defer func() {
		if err := sshutil.RemoveKnownHostsFileUnlessPinned(a.instDir); err != nil {
			logrus.WithError(err).Warn("failed to remove the SSH known_hosts file")
		}
		exitingEv := events.Event{
			Status: events.Status{
				Exiting: true,
			},
		}
		a.emitEvent(ctx, exitingEv)
	}()
	adjustNofileRlimit()

	if limayaml.NetworkEnabled(a.instConfig) && limayaml.FirstUsernetIndex(a.instConfig) == -1 && limayaml.HostResolverEnabled(a.instConfig) {
		hosts := a.instConfig.HostResolver.Hosts
		if hosts == nil {
			hosts = make(map[string]string)
		}
		hosts["host.lima.internal"] = networks.SlirpGateway
		name := hostname.FromInstName(a.instName) // TODO: support customization
		hosts[name] = networks.SlirpIPAddress
		srvOpts := dns.ServerOptions{
			UDPPort: a.udpDNSLocalPort,
			TCPPort: a.tcpDNSLocalPort,
			Address: "127.0.0.1",
			HandlerOptions: dns.HandlerOptions{
				IPv6:        *a.instConfig.HostResolver.IPv6,
				StaticHosts: hosts,
			},
		}
		dnsServer, err := dns.Start(srvOpts)
		if err != nil {
			return fmt.Errorf("cannot start DNS server: %w", err)
		}
		defer dnsServer.Shutdown()
	}

	errCh, err := a.driver.Start(ctx)
	if err != nil {
		return err
	}

	if err := a.driver.AdditionalSetupForSSH(ctx); err != nil {
		return err
	}

	// WSL instance SSH address isn't known until after VM start
	if a.driver.Info(ctx).Features.DynamicSSHAddress {
		sshAddr, err := a.driver.SSHAddress(ctx)
		if err != nil {
			return err
		}
		if err := a.updateSSHAddress(sshAddr); err != nil {
			return err
		}
	}

	if a.instConfig.Video.Display != nil && *a.instConfig.Video.Display == "vnc" {
		vncdisplay, vncoptions, _ := strings.Cut(*a.instConfig.Video.VNC.Display, ",")
		vnchost, vncnum, err := net.SplitHostPort(vncdisplay)
		if err != nil {
			return err
		}
		n, err := strconv.Atoi(vncnum)
		if err != nil {
			return err
		}
		vncport := strconv.Itoa(5900 + n)
		vncpwdfile := filepath.Join(a.instDir, filenames.VNCPasswordFile)
		vncpasswd, err := generatePassword(8)
		if err != nil {
			return err
		}
		if err := a.driver.ChangeDisplayPassword(ctx, vncpasswd); err != nil {
			return err
		}
		if err := os.WriteFile(vncpwdfile, []byte(vncpasswd), 0o600); err != nil {
			return err
		}
		if strings.Contains(vncoptions, "to=") {
			vncport, err = a.driver.DisplayConnection(ctx)
			if err != nil {
				return err
			}
			p, err := strconv.Atoi(vncport)
			if err != nil {
				return err
			}
			vncnum = strconv.Itoa(p - 5900)
			vncdisplay = net.JoinHostPort(vnchost, vncnum)
		}
		vncfile := filepath.Join(a.instDir, filenames.VNCDisplayFile)
		if err := os.WriteFile(vncfile, []byte(vncdisplay), 0o600); err != nil {
			return err
		}
		vncurl := "vnc://" + net.JoinHostPort(vnchost, vncport)
		logrus.Infof("VNC server running at %s <%s>", vncdisplay, vncurl)
		logrus.Infof("VNC Display: `%s`", vncfile)
		logrus.Infof("VNC Password: `%s`", vncpwdfile)
	}

	if a.driver.Info(ctx).Features.CanRunGUI {
		go func() {
			err = a.startRoutinesAndWait(ctx, errCh)
			if err != nil {
				logrus.Error(err)
			}
		}()
		return a.driver.RunGUI(ctx)
	}
	return a.startRoutinesAndWait(ctx, errCh)
}

func (a *HostAgent) startRoutinesAndWait(ctx context.Context, errCh <-chan error) error {
	stBase := events.Status{
		SSHLocalPort: a.sshLocalPort,
	}
	stBooting := stBase
	a.emitEvent(ctx, events.Event{Status: stBooting})
	ctxHA, cancelHA := context.WithCancel(ctx)
	go func() {
		stRunning := stBase
		if haErr := a.startHostAgentRoutines(ctxHA); haErr != nil {
			stRunning.Degraded = true
			stRunning.Errors = append(stRunning.Errors, haErr.Error())
		}
		stRunning.Running = true
		a.emitEvent(ctx, events.Event{Status: stRunning})
	}()
	// wait for either the driver to stop or a signal to shut down
	select {
	case driverErr := <-errCh:
		logrus.Infof("Driver stopped due to error: %#q", driverErr)
	case sig := <-a.signalCh:
		logrus.Infof("Received %s, shutting down the host agent", osutil.SignalName(sig))
	}
	// close the host agent routines before cancelling the context
	if closeErr := a.close(); closeErr != nil {
		logrus.WithError(closeErr).Warn("an error during shutting down the host agent")
	}
	cancelHA()
	stopErr := a.driver.Stop(ctx)
	// Stop the external driver gRPC server now that the instance is shutting down.
	server.Stop(a.instDir, false)
	return stopErr
}

// concreteDriver returns the driver that driver.ConfiguredDriver wraps, so that type assertions reach
// the optional driver interfaces.
func (a *HostAgent) concreteDriver() driver.Driver {
	if cd, ok := a.driver.(*driver.ConfiguredDriver); ok {
		return cd.Driver
	}
	return a.driver
}

func (a *HostAgent) Screenshot(ctx context.Context, format string) ([]byte, error) {
	s, ok := a.concreteDriver().(driver.Screenshotter)
	if !ok {
		return nil, fmt.Errorf("driver %q: %w", a.driver.Info(ctx).Name, driver.ErrDriverNotScreenshotter)
	}
	return s.CaptureScreenshot(format)
}

func (a *HostAgent) Info(_ context.Context) (*hostagentapi.Info, error) {
	info := &hostagentapi.Info{
		AutoStartedIdentifier: autostart.AutoStartedIdentifier(),
		SSHLocalPort:          a.sshLocalPort,
	}
	return info, nil
}

func (a *HostAgent) sshAddressPort() (sshAddress string, sshPort int) {
	sshAddress = a.instSSHAddress
	sshPort = a.sshLocalPort
	return sshAddress, sshPort
}

// forwardGuestSockets forwards reverse guestSocket rules, and all of them when useSSHFwd
// is set, over SSH; the other rules go over the gRPC tunnel.
// Reverse rules are skipped when SSH is not available.
func (a *HostAgent) forwardGuestSockets(ctx context.Context, useSSHFwd bool) {
	sshAddress, sshPort := a.sshAddressPort()
	dialContext := portfwd.DialContextToGRPCTunnel(a.getClient)
	for _, rule := range a.instConfig.PortForwards {
		if rule.GuestSocket != "" {
			local := hostAddress(rule, &guestagentapi.IPPort{})
			if rule.Reverse && !limayaml.SSHAvailable(a.instConfig) {
				logrus.Warnf("Not forwarding %#q (host) to %#q (guest), as it needs SSH", local, rule.GuestSocket)
				continue
			}
			if useSSHFwd || rule.Reverse {
				_ = forwardSSH(ctx, a.sshConfig, sshAddress, sshPort, local, rule.GuestSocket, verbForward, rule.Reverse)
			} else {
				a.grpcPortForwarder.ForwardStatic(ctx, dialContext, "unix", local, rule.GuestSocket)
			}
		}
	}
}

// cancelGuestSocketForwards cancels the SSH forwards set up by forwardGuestSockets.
func (a *HostAgent) cancelGuestSocketForwards(ctx context.Context, useSSHFwd bool) error {
	if !limayaml.SSHAvailable(a.instConfig) {
		return nil
	}
	var errs []error
	sshAddress, sshPort := a.sshAddressPort()
	for _, rule := range a.instConfig.PortForwards {
		if rule.GuestSocket != "" && (useSSHFwd || rule.Reverse) {
			local := hostAddress(rule, &guestagentapi.IPPort{})
			if err := forwardSSH(ctx, a.sshConfig, sshAddress, sshPort, local, rule.GuestSocket, verbCancel, rule.Reverse); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (a *HostAgent) startHostAgentRoutines(ctx context.Context) error {
	if *a.instConfig.Plain {
		msg := "Running in plain mode. Mounts, dynamic port forwarding, containerd, etc. will be ignored. Guest agent will not be running."
		for _, port := range a.instConfig.PortForwards {
			if port.Static {
				msg += " Static port forwarding is allowed." //nolint:modernize // stringsbuilder is not needed
				break
			}
		}
		logrus.Info(msg)
	}
	a.cleanUp(func() error {
		// Skip ExitMaster when the control socket does not exist.
		if !sshutil.IsControlMasterExisting(a.instDir) {
			return nil
		}
		logrus.Debugf("shutting down the SSH master")
		if exitMasterErr := ssh.ExitMaster(a.instSSHAddress, a.sshLocalPort, a.sshConfig); exitMasterErr != nil {
			logrus.WithError(exitMasterErr).Warn("failed to exit SSH master")
		}
		return nil
	})
	var errs []error
	hasGuestAgentDaemon := !*a.instConfig.Plain && *a.instConfig.OS == limatype.LINUX
	essentialReqs := a.essentialRequirements()
	optionalReqs := a.optionalRequirements()
	finalReqs := a.finalRequirements()
	if *a.instConfig.OS == limatype.WINDOWS {
		essentialReqs = a.essentialWinRequirements()
		optionalReqs = a.optionalWinRequirements()
		finalReqs = a.finalWinRequirements()
	}
	sshAvailable := limayaml.SSHAvailable(a.instConfig)
	guestAgentTimeout := time.Minute
	if !sshAvailable {
		logrus.Warn("SSH is not available, because networking is disabled and SSH over vsock is not enabled. " +
			"Everything that depends on SSH is skipped, such as readiness probes, reverse-sshfs mounts, and static port forwards. " +
			"The boot scripts may be still running when the instance gets ready.")
		essentialReqs, optionalReqs, finalReqs = nil, nil, nil
		// The guest has not booted yet at this point, unlike when the essential requirements were satisfied.
		// This has to be shorter than instance.DefaultWatchHostAgentEventsTimeout, so that `limactl start`
		// reports the missing guest agent rather than its own timeout.
		guestAgentTimeout = 9 * time.Minute
	}
	totalSteps := len(essentialReqs) + len(optionalReqs) + len(finalReqs)
	if hasGuestAgentDaemon {
		totalSteps++ // for the explicit "guest agent is running" wait
	}
	step := 0
	if err := a.waitForRequirements(ctx, "essential", essentialReqs, &step, totalSteps); err != nil {
		errs = append(errs, err)
	}

	// Windows guest needs a marker file which shows all installation is done.
	// In the next boot, Lima will not mount OS installer ISO file to prevent unexpected re-installation.
	if *a.instConfig.OS == limatype.WINDOWS {
		if _, err := os.Create(filepath.Join(a.instDir, filenames.WinDoneInstallation)); err != nil {
			errs = append(errs, errors.New("failed to create a windows installation marker"))
		}
	}

	if sshAvailable && *a.instConfig.SSH.ForwardAgent {
		switch {
		case *a.instConfig.Plain:
			logrus.Warn("Running in plain mode. Ignoring ssh.forwardAgent")
		case *a.instConfig.OS != limatype.LINUX:
			// Only the Linux boot scripts create /run/host-services.
			// The agent itself is still forwarded by ssh.
			logrus.Warn("ssh.forwardAgent: /run/host-services/ssh-auth.sock is only set up on Linux guests")
		default:
			faScript := `#!/bin/bash
set -eux -o pipefail
ln -sf "${SSH_AUTH_SOCK}" /run/host-services/ssh-auth.sock`
			faDesc := "linking ssh auth socket to static location /run/host-services/ssh-auth.sock"
			stdout, stderr, err := a.executeUnixScript(a.sshConfig, faScript, faDesc)
			logrus.Debugf("stdout=%#q, stderr=%#q, err=%v", stdout, stderr, err)
			if err != nil {
				errs = append(errs, fmt.Errorf("stdout=%#q, stderr=%#q: %w", stdout, stderr, err))
			}
		}
	}
	if sshAvailable && *a.instConfig.MountType == limatype.REVSSHFS && !*a.instConfig.Plain {
		mounts, err := a.setupMounts(ctx)
		if err != nil {
			errs = append(errs, err)
		}
		a.cleanUp(func() error {
			var unmountErrs []error
			for _, m := range mounts {
				if unmountErr := m.close(); unmountErr != nil {
					unmountErrs = append(unmountErrs, unmountErr)
				}
			}
			return errors.Join(unmountErrs...)
		})
	}
	if len(a.instConfig.AdditionalDisks) > 0 {
		a.cleanUp(func() error {
			var unlockErrs []error
			for _, d := range a.instConfig.AdditionalDisks {
				disk, inspectErr := store.InspectDisk(d.Name, d.FSType)
				if inspectErr != nil {
					unlockErrs = append(unlockErrs, inspectErr)
					continue
				}
				logrus.Infof("Unmounting disk %#q", disk.Name)
				if unlockErr := disk.Unlock(); unlockErr != nil {
					unlockErrs = append(unlockErrs, unlockErr)
				}
			}
			return errors.Join(unlockErrs...)
		})
	}

	staticPortForwards := a.separateStaticPortForwards()
	if sshAvailable {
		a.addStaticPortForwardsFromList(ctx, staticPortForwards)
	}

	if hasGuestAgentDaemon {
		go a.watchGuestAgentEvents(ctx)
		go a.startTimeSync(ctx)
		if sshAvailable && a.showProgress {
			cloudInitDone := make(chan struct{})
			go func() {
				timeoutCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
				defer cancel()

				a.watchCloudInitProgress(timeoutCtx)
				close(cloudInitDone)
			}()

			go func() {
				<-cloudInitDone
				logrus.Debug("Cloud-init monitoring completed, VM is fully ready")
			}()
		}
	}
	if err := a.waitForRequirements(ctx, "optional", optionalReqs, &step, totalSteps); err != nil {
		errs = append(errs, err)
	}
	if hasGuestAgentDaemon {
		step++
		a.emitRequirementProgress(ctx, &events.RequirementProgress{
			Step:        step,
			Total:       totalSteps,
			Description: "Guest agent to be running",
		})
		select {
		case <-a.guestAgentAliveCh:
			a.emitRequirementProgress(ctx, &events.RequirementProgress{
				Step:        step,
				Total:       totalSteps,
				Description: "Guest agent to be running",
				Done:        true,
			})
		case <-time.After(guestAgentTimeout):
			a.emitRequirementProgress(ctx, &events.RequirementProgress{
				Step:        step,
				Total:       totalSteps,
				Description: "Guest agent to be running",
				Failed:      true,
			})
			errs = append(errs, errors.New("guest agent does not seem to be running; port forwards will not work"))
		}
	}
	if err := a.waitForRequirements(ctx, "final", finalReqs, &step, totalSteps); err != nil {
		errs = append(errs, err)
	}
	if !sshAvailable {
		// Nothing is copied to the host, so there is nothing to delete on stop either.
		return errors.Join(errs...)
	}
	// Copy all config files _after_ the requirements are done
	for _, rule := range a.instConfig.CopyToHost {
		sshAddress, sshPort := a.sshAddressPort()
		if err := copyToHost(ctx, a.sshConfig, sshAddress, sshPort, rule.HostFile, rule.GuestFile, rule.SkipIfMissing); err != nil {
			errs = append(errs, err)
		}
	}
	a.cleanUp(func() error {
		var rmErrs []error
		for _, rule := range a.instConfig.CopyToHost {
			if rule.DeleteOnStop {
				logrus.Infof("Deleting %s", rule.HostFile)
				if err := os.RemoveAll(rule.HostFile); err != nil {
					rmErrs = append(rmErrs, err)
				}
			}
		}
		return errors.Join(rmErrs...)
	})
	return errors.Join(errs...)
}

// cleanUp registers a cleanup function to be called when the host agent is stopped.
// The cleanup functions are called before the context is cancelled, in the reverse order of their registration.
func (a *HostAgent) cleanUp(fn func() error) {
	a.onCloseMu.Lock()
	defer a.onCloseMu.Unlock()
	a.onClose = append(a.onClose, fn)
}

func (a *HostAgent) close() error {
	a.onCloseMu.Lock()
	defer a.onCloseMu.Unlock()
	logrus.Infof("Shutting down the host agent")
	var errs []error
	for _, f := range slices.Backward(a.onClose) {
		if err := f(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (a *HostAgent) watchGuestAgentEvents(ctx context.Context) {
	// TODO: use vSock (when QEMU for macOS gets support for vSock)

	// Setup all socket forwards and defer their teardown

	useSSHFwd := a.useSSHPortForwarder()
	if !a.driver.Info(ctx).Features.SkipSocketForwarding {
		logrus.Debugf("Forwarding unix sockets")
		a.forwardGuestSockets(ctx, useSSHFwd)
	}

	localUnix := filepath.Join(a.instDir, filenames.GuestAgentSock)
	remoteUnix := "/run/lima-guestagent.sock"

	a.cleanUp(func() error {
		logrus.Debugf("Stop forwarding unix sockets")
		var errs []error
		if err := a.cancelGuestSocketForwards(ctx, useSSHFwd); err != nil {
			errs = append(errs, err)
		}
		if a.driver.ForwardGuestAgent(ctx) {
			if err := a.cancelGuestAgentSockForward(ctx, localUnix, remoteUnix); err != nil {
				errs = append(errs, err)
			}
		}
		return errors.Join(errs...)
	})

	go func() {
		if a.instConfig.MountInotify == nil || !*a.instConfig.MountInotify {
			return
		}
		client := a.getClient()
		if client == nil || !isGuestAgentSocketAccessible(ctx, client) {
			if a.driver.ForwardGuestAgent(ctx) {
				a.forwardGuestAgentSock(ctx, localUnix, remoteUnix)
			}
		}
		// Re-spawn startInotify when its gRPC stream dies (typically because
		// the guest agent restarted). Without this, host-side file changes
		// silently stop propagating into the guest after the first reconnect.
		for {
			if err := a.startInotify(ctx); err != nil && !errors.Is(err, context.Canceled) {
				logrus.WithError(err).Warn("inotify stream ended; will retry")
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(10 * time.Second):
			}
		}
	}()

	// ensure close before ctx is cancelled
	a.cleanUp(a.grpcPortForwarder.Close)
	a.cleanUp(func() error {
		a.clientMu.Lock()
		defer a.clientMu.Unlock()
		if a.client == nil {
			return nil
		}
		err := a.client.Close()
		a.client = nil
		return err
	})

	// Retry soon at first, since the guest agent is restarted during boot when it was updated.
	retryDelay := 100 * time.Millisecond
	for {
		client := a.getClient()
		if client == nil || !isGuestAgentSocketAccessible(ctx, client) {
			if a.driver.ForwardGuestAgent(ctx) {
				a.forwardGuestAgentSock(ctx, localUnix, remoteUnix)
			}
		}
		client, err := a.getOrCreateClient(ctx)
		if err == nil {
			if err := a.processGuestAgentEvents(ctx, client); err != nil {
				if !errors.Is(err, context.Canceled) {
					level := logrus.WarnLevel
					if !limayaml.SSHAvailable(a.instConfig) && !a.guestAgentWasAlive() {
						// Expected, as the guest agent is polled from the beginning of the boot.
						level = logrus.DebugLevel
					}
					logrus.WithError(err).Log(level, "guest agent events closed unexpectedly")
				}
			}
		} else {
			if !strings.Contains(err.Error(), context.Canceled.Error()) {
				logrus.WithError(err).Warn("connection to the guest agent was closed unexpectedly")
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(retryDelay):
		}
		retryDelay = min(retryDelay*2, 10*time.Second)
	}
}

// guestAgentWasAlive returns whether the guest agent has been reached at least once.
func (a *HostAgent) guestAgentWasAlive() bool {
	select {
	case <-a.guestAgentAliveCh:
		return true
	default:
		return false
	}
}

func (a *HostAgent) addStaticPortForwardsFromList(ctx context.Context, staticPortForwards []limatype.PortForward) {
	sshAddress, sshPort := a.sshAddressPort()
	for _, rule := range staticPortForwards {
		if rule.GuestSocket == "" {
			guest := &guestagentapi.IPPort{
				Ip:       rule.GuestIP.String(),
				Port:     int32(rule.GuestPort),
				Protocol: string(rule.Proto),
			}
			local, remote := a.portForwarder.forwardingAddresses(guest)
			if local != "" {
				logrus.Infof("Setting up static TCP forwarding from %s to %s", remote, local)
				if err := forwardTCP(ctx, a.sshConfig, sshAddress, sshPort, local, remote, verbForward); err != nil {
					logrus.WithError(err).Warnf("failed to set up static TCP forwarding %s -> %s", remote, local)
				}
			}
		}
	}
}

// separateStaticPortForwards separates static port forwards from a.instConfig.PortForwards,
// updates a.instConfig.PortForwards to contain only non-static port forwards,
// and returns the list of static port forwards.
func (a *HostAgent) separateStaticPortForwards() []limatype.PortForward {
	staticPortForwards := make([]limatype.PortForward, 0, len(a.instConfig.PortForwards))
	nonStaticPortForwards := make([]limatype.PortForward, 0, len(a.instConfig.PortForwards))

	for i := range len(a.instConfig.PortForwards) {
		rule := a.instConfig.PortForwards[i]
		if rule.Static {
			logrus.Debugf("Found static port forward: guest=%d host=%d", rule.GuestPort, rule.HostPort)
			staticPortForwards = append(staticPortForwards, rule)
		} else {
			logrus.Debugf("Found non-static port forward: guest=%d host=%d", rule.GuestPort, rule.HostPort)
			nonStaticPortForwards = append(nonStaticPortForwards, rule)
		}
	}

	logrus.Debugf("Static port forwards: %d, Non-static port forwards: %d", len(staticPortForwards), len(nonStaticPortForwards))

	a.instConfig.PortForwards = nonStaticPortForwards
	return staticPortForwards
}

func isGuestAgentSocketAccessible(ctx context.Context, client *guestagentclient.GuestAgentClient) bool {
	_, err := client.Info(ctx)
	return err == nil
}

// getClient returns the current guest agent client under the clientMu lock,
// so callers observe a consistent (non-mid-transition) snapshot.
func (a *HostAgent) getClient() *guestagentclient.GuestAgentClient {
	a.clientMu.Lock()
	defer a.clientMu.Unlock()
	return a.client
}

func (a *HostAgent) getOrCreateClient(ctx context.Context) (*guestagentclient.GuestAgentClient, error) {
	a.clientMu.Lock()
	defer a.clientMu.Unlock()
	if a.client != nil && isGuestAgentSocketAccessible(ctx, a.client) {
		return a.client, nil
	}
	// The previous client (if any) is unreachable: close its underlying gRPC
	// ClientConn before replacing it, otherwise the resolver/transport
	// goroutines and the dialed net.Conn (e.g. forwarded ga.sock) leak across
	// every guest agent restart or VM reboot.
	if a.client != nil {
		if err := a.client.Close(); err != nil {
			logrus.WithError(err).Debug("failed to close stale guest agent client")
		}
		a.client = nil
	}
	var err error
	a.client, err = guestagentclient.NewGuestAgentClient(a.createConnection)
	return a.client, err
}

func (a *HostAgent) createConnection(ctx context.Context) (net.Conn, error) {
	conn, _, err := a.driver.GuestAgentConn(ctx)
	// default to forwarded sock
	if conn == nil && err == nil {
		var d net.Dialer
		conn, err = d.DialContext(ctx, "unix", filepath.Join(a.instDir, filenames.GuestAgentSock))
	}
	return conn, err
}

func (a *HostAgent) processGuestAgentEvents(ctx context.Context, client *guestagentclient.GuestAgentClient) error {
	info, err := client.Info(ctx)
	if err != nil {
		return err
	}
	logrus.Info("Guest agent is running")
	a.guestAgentAliveChOnce.Do(func() {
		close(a.guestAgentAliveCh)
	})

	logrus.Debugf("guest agent info: %+v", info)

	onEvent := func(ev *guestagentapi.Event) error {
		logrus.Debugf("guest agent event: %+v", ev)
		for _, f := range ev.Errors {
			logrus.Warnf("received error from the guest: %#q", f)
		}
		// IPPort.Ip is under the guest's control and ends up in PortForwardEvent.GuestAddr,
		// which limactl start/watch print to the terminal, so reject anything that is not an IP.
		for _, f := range slices.Concat(ev.AddedLocalPorts, ev.RemovedLocalPorts) {
			if net.ParseIP(f.Ip) == nil {
				return fmt.Errorf("guest agent reported invalid IP %#q", f.Ip)
			}
		}
		if a.useSSHPortForwarder() {
			a.portForwarder.OnEvent(ctx, ev)
		} else {
			dialContext := portfwd.DialContextToGRPCTunnel(a.getClient)
			a.grpcPortForwarder.OnEvent(ctx, dialContext, ev)
		}
		return nil
	}

	if err := client.Events(ctx, onEvent); err != nil {
		if status.Code(err) == codes.Canceled {
			return context.Canceled
		}
		return err
	}
	return io.EOF
}

const (
	verbForward = "forward"
	verbCancel  = "cancel"
)

func (a *HostAgent) useSSHPortForwarder() bool {
	if !limayaml.SSHAvailable(a.instConfig) {
		return false
	}
	// History of the default value of useSSHFwd:
	// - v0.1.0:        true  (effectively)
	// - v1.0.0:        false
	// - v1.0.1:        true
	// - v1.1.0-beta.0: false
	useSSHFwd := false
	if envVar := os.Getenv("LIMA_SSH_PORT_FORWARDER"); envVar != "" {
		b, err := strconv.ParseBool(envVar)
		if err != nil {
			logrus.WithError(err).Warnf("invalid LIMA_SSH_PORT_FORWARDER value %#q", envVar)
		} else {
			useSSHFwd = b
		}
	}
	return useSSHFwd
}

func executeSSH(ctx context.Context, sshConfig *ssh.SSHConfig, sshAddress string, sshPort int, command ...string) error {
	args := sshConfig.Args()
	args = append(args,
		"-p", strconv.Itoa(sshPort),
		sshAddress,
		"--",
	)
	args = append(args, command...)
	cmd := sshCommand(ctx, sshConfig.Binary(), args...)
	if out, err := cmd.Output(); err != nil {
		return fmt.Errorf("failed to run %v: %#q: %w", cmd.Args, string(out), err)
	}
	return nil
}

// forwardGuestAgentSock establishes (or re-establishes) the SSH local forward
// of the guest-agent unix socket. It is used both for the initial setup and
// to bring the forward back up after the guest agent has been restarted, the
// VM has been rebooted, or the gRPC stream has otherwise become unhealthy.
//
// The previous behavior was to call forwardSSH(verbForward) directly on every
// reconnect tick. forwardSSH unlinks the local socket file as its first step
// (so a fresh listener can bind), and the SSH ControlMaster still has the
// previous forward registered for the same listen path. The duplicate
// registration causes ssh -O forward to exit non-zero and forwardSSH to unlink
// the socket a second time on its failure branch — leaving ga.sock permanently
// missing on disk and breaking host↔guest gRPC, dynamic port forwarding, and
// inotify mount invalidation until limactl stop && limactl start. See #2227.
//
// The fix is twofold:
//  1. Best-effort verbCancel before verbForward, so the ControlMaster releases
//     the prior registration and the new bind succeeds cleanly.
//  2. Serialize via gaSockForwardMu, so the reconnect loop in
//     watchGuestAgentEvents, the inotify setup goroutine, and the cleanup
//     path cannot race on os.RemoveAll/bind of the same path.
func (a *HostAgent) forwardGuestAgentSock(ctx context.Context, localUnix, remoteUnix string) {
	a.gaSockForwardMu.Lock()
	defer a.gaSockForwardMu.Unlock()
	sshAddress, sshPort := a.sshAddressPort()
	// Best-effort teardown of any prior forward registered with the
	// ControlMaster. Errors are expected (e.g. on the very first call when
	// no forward exists yet) and intentionally ignored. Use ctx so shutdown
	// can unblock this call if the ControlMaster is unresponsive.
	_ = forwardSSH(ctx, a.sshConfig, sshAddress, sshPort, localUnix, remoteUnix, verbCancel, false)
	if err := forwardSSH(ctx, a.sshConfig, sshAddress, sshPort, localUnix, remoteUnix, verbForward, false); err != nil {
		logrus.WithError(err).Warn("failed to (re-)establish forward for the guest agent socket; will retry")
	}
}

// cancelGuestAgentSockForward tears down the SSH forward for the guest-agent
// unix socket. Serialized via gaSockForwardMu so it cannot race with the
// reconnect path in forwardGuestAgentSock.
func (a *HostAgent) cancelGuestAgentSockForward(ctx context.Context, localUnix, remoteUnix string) error {
	a.gaSockForwardMu.Lock()
	defer a.gaSockForwardMu.Unlock()
	sshAddress, sshPort := a.sshAddressPort()
	return forwardSSH(ctx, a.sshConfig, sshAddress, sshPort, localUnix, remoteUnix, verbCancel, false)
}

// forwardSSH is a var (not a func) so tests can stub it without touching real ssh.
var forwardSSH = func(ctx context.Context, sshConfig *ssh.SSHConfig, sshAddress string, sshPort int, local, remote, verb string, reverse bool) error {
	args := sshConfig.Args()
	args = append(args,
		"-T",
		"-O", verb,
	)
	if reverse {
		args = append(args,
			"-R", remote+":"+local,
		)
	} else {
		args = append(args,
			"-L", local+":"+remote,
		)
	}
	args = append(args,
		"-N",
		"-f",
		"-p", strconv.Itoa(sshPort),
		sshAddress,
		"--",
	)
	if strings.HasPrefix(local, "/") {
		switch verb {
		case verbForward:
			if reverse {
				logrus.Infof("Forwarding %#q (host) to %#q (guest)", local, remote)
				if err := executeSSH(ctx, sshConfig, sshAddress, sshPort, "rm", "-f", remote); err != nil {
					logrus.WithError(err).Warnf("Failed to clean up %#q (guest) before setting up forwarding", remote)
				}
			} else {
				logrus.Infof("Forwarding %#q (guest) to %#q (host)", remote, local)
				if err := osutil.RemoveStaleSocket(local); err != nil {
					logrus.WithError(err).Warnf("Failed to clean up %#q (host) before setting up forwarding", local)
				}
			}
			if err := os.MkdirAll(filepath.Dir(local), 0o750); err != nil {
				return fmt.Errorf("can't create directory for local socket %#q: %w", local, err)
			}
		case verbCancel:
			if reverse {
				logrus.Infof("Stopping forwarding %#q (host) to %#q (guest)", local, remote)
				if err := executeSSH(ctx, sshConfig, sshAddress, sshPort, "rm", "-f", remote); err != nil {
					logrus.WithError(err).Warnf("Failed to clean up %#q (guest) after stopping forwarding", remote)
				}
			} else {
				logrus.Infof("Stopping forwarding %#q (guest) to %#q (host)", remote, local)
				defer func() {
					if err := osutil.RemoveStaleSocket(local); err != nil {
						logrus.WithError(err).Warnf("Failed to clean up %#q (host) after stopping forwarding", local)
					}
				}()
			}
		default:
			panic(fmt.Errorf("invalid verb %#q", verb))
		}
	}
	cmd := sshCommand(ctx, sshConfig.Binary(), args...)
	logrus.Debugf("Running %#q", cmd)
	if out, err := cmd.Output(); err != nil {
		if verb == verbForward && strings.HasPrefix(local, "/") {
			if reverse {
				logrus.WithError(err).Warnf("Failed to set up forward from %#q (host) to %#q (guest)", local, remote)
				if err := executeSSH(ctx, sshConfig, sshAddress, sshPort, "rm", "-f", remote); err != nil {
					logrus.WithError(err).Warnf("Failed to clean up %#q (guest) after forwarding failed", remote)
				}
			} else {
				logrus.WithError(err).Warnf("Failed to set up forward from %#q (guest) to %#q (host)", remote, local)
				if removeErr := osutil.RemoveStaleSocket(local); removeErr != nil {
					logrus.WithError(removeErr).Warnf("Failed to clean up %#q (host) after forwarding failed", local)
				}
			}
		}
		return fmt.Errorf("failed to run %v: %#q: %w", cmd.Args, string(out), err)
	}
	return nil
}

func (a *HostAgent) watchCloudInitProgress(ctx context.Context) {
	exitReason := "Cloud-init monitoring completed successfully"
	var cmd *exec.Cmd

	defer func() {
		a.emitCloudInitProgressEvent(context.Background(), &events.CloudInitProgress{
			Active:    false,
			Completed: true,
			LogLine:   exitReason,
		})
		logrus.Debug("Cloud-init progress monitoring completed")
	}()

	logrus.Debug("Starting cloud-init progress monitoring")

	a.emitCloudInitProgressEvent(ctx, &events.CloudInitProgress{
		Active: true,
	})

	sshAddress, sshPort := a.sshAddressPort()
	args := a.sshConfig.Args()
	args = append(args,
		"-p", strconv.Itoa(sshPort),
		sshAddress,
		"sh", "-c",
		`"if command -v systemctl >/dev/null 2>&1 && systemctl is-enabled -q cloud-init-main.service; then
			journalctl -u cloud-init-main.service -b -S @0 -o cat -f
		else
			sudo tail -n +$(sudo awk '
				BEGIN{b=1; e=1}
				/^Cloud-init.* finished/{e=NR}
				/.*/{if(NR>e){b=e+1}}
				END{print b}
			' /var/log/cloud-init-output.log) -f /var/log/cloud-init-output.log
		fi"`,
	)

	cmd = sshCommand(ctx, a.sshConfig.Binary(), args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		logrus.WithError(err).Warn("Failed to create stdout pipe for cloud-init monitoring")
		exitReason = "Failed to create stdout pipe for cloud-init monitoring"
		return
	}

	if err := cmd.Start(); err != nil {
		logrus.WithError(err).Warn("Failed to start cloud-init monitoring command")
		exitReason = "Failed to start cloud-init monitoring command"
		return
	}

	scanner := bufio.NewScanner(stdout)
	cloudInitMainServiceStarted := false
	cloudInitFinished := false

	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}

		if !cloudInitMainServiceStarted {
			if isStartedCloudInitMainService(line) {
				logrus.Debug("cloud-init-main.service started detected via log pattern")
				cloudInitMainServiceStarted = true
			} else if !cloudInitFinished {
				if isCloudInitFinished(line) {
					logrus.Debug("Cloud-init completion detected via log pattern")
					cloudInitFinished = true
				}
			}
		} else if !cloudInitFinished && isDeactivatedCloudInitMainService(line) {
			logrus.Debug("cloud-init-main.service deactivated detected via log pattern")
			cloudInitFinished = true
		}

		a.emitCloudInitProgressEvent(ctx, &events.CloudInitProgress{
			Active:    !cloudInitFinished,
			LogLine:   line,
			Completed: cloudInitFinished,
		})

		if cloudInitFinished {
			logrus.Debug("Breaking from cloud-init monitoring loop - completion detected")
			if cmd.Process != nil {
				logrus.Debug("Killing cloud-init monitoring process after completion")
				if err := cmd.Process.Kill(); err != nil {
					logrus.WithError(err).Debug("Failed to kill cloud-init monitoring process")
				}
			}
			break
		}
	}

	if err := cmd.Wait(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			logrus.Warn("Cloud-init monitoring timed out after 10 minutes")
			exitReason = "Cloud-init monitoring timed out after 10 minutes"
			return
		}
		logrus.WithError(err).Debug("SSH command finished (expected when cloud-init completes)")
	}

	if !cloudInitFinished {
		logrus.Debug("Connection dropped, checking for any remaining cloud-init logs")

		finalArgs := a.sshConfig.Args()
		finalArgs = append(finalArgs,
			"-p", strconv.Itoa(sshPort),
			sshAddress,
			"sudo", "tail", "-n", "20", "/var/log/cloud-init-output.log",
		)

		finalCmd := sshCommand(ctx, a.sshConfig.Binary(), finalArgs...)
		if finalOutput, err := finalCmd.Output(); err == nil {
			for line := range strings.SplitSeq(string(finalOutput), "\n") {
				if strings.TrimSpace(line) != "" {
					if !cloudInitFinished {
						cloudInitFinished = isCloudInitFinished(line)
					}

					a.emitCloudInitProgressEvent(ctx, &events.CloudInitProgress{
						Active:    !cloudInitFinished,
						LogLine:   line,
						Completed: cloudInitFinished,
					})
				}
			}
		}
	}
}

func isCloudInitFinished(line string) bool {
	line = strings.ToLower(strings.TrimSpace(line))
	return strings.Contains(line, "cloud-init") && strings.Contains(line, "finished")
}

func isStartedCloudInitMainService(line string) bool {
	line = strings.ToLower(strings.TrimSpace(line))
	return strings.HasPrefix(line, "started cloud-init-main.service")
}

func isDeactivatedCloudInitMainService(line string) bool {
	line = strings.ToLower(strings.TrimSpace(line))
	// Deactivated event lines end with a line reporting consumed CPU time, etc.
	return strings.HasPrefix(line, "cloud-init-main.service: consumed")
}

func copyToHost(ctx context.Context, sshConfig *ssh.SSHConfig, sshAddress string, sshPort int, local, remote string, skipIfMissing bool) error {
	args := sshConfig.Args()
	args = append(args,
		"-p", strconv.Itoa(sshPort),
		sshAddress,
		"--",
		"env", "LANG=C", "LC_ALL=C", "cat",
		remote,
	)
	logrus.Infof("Copying config from %s to %s", remote, local)
	if err := os.MkdirAll(filepath.Dir(local), 0o700); err != nil {
		return fmt.Errorf("can't create directory for local file %#q: %w", local, err)
	}
	cmd := sshCommand(ctx, sshConfig.Binary(), args...)
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && strings.Contains(string(exitErr.Stderr), "Permission denied") {
			logrus.Infof("Retrying %s with sudo (permission denied)", remote)
			sudoArgs := sshConfig.Args()
			sudoArgs = append(sudoArgs,
				"-p", strconv.Itoa(sshPort),
				sshAddress,
				"--",
				"sudo", "cat",
				remote,
			)
			cmd = sshCommand(ctx, sshConfig.Binary(), sudoArgs...)
			out, err = cmd.Output()
		}
		if errors.As(err, &exitErr) && strings.Contains(string(exitErr.Stderr), "No such file or directory") {
			if skipIfMissing {
				logrus.Infof("Skip missing %s (no such file or directory)", remote)
				return nil
			}
		}
		if err != nil {
			return fmt.Errorf("failed to run %v: %#q: %w", cmd.Args, string(out), err)
		}
	}
	// The destination may sit inside a writable mount, so don't follow a
	// symlink planted there by the guest.
	if err := osutil.WriteFileBeneathDir(local, out, 0o600); err != nil {
		return fmt.Errorf("can't write to local file %#q: %w", local, err)
	}
	return nil
}
