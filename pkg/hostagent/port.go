// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package hostagent

import (
	"context"
	"maps"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lima-vm/sshocker/pkg/ssh"
	"github.com/sirupsen/logrus"

	"github.com/lima-vm/lima/v2/pkg/guestagent/api"
	"github.com/lima-vm/lima/v2/pkg/hostagent/events"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
)

type forwardingPair struct {
	local, remote string
}

type forwardRetry struct {
	next  time.Time
	delay time.Duration
}

type portForwarder struct {
	// Serialize SSH calls separately from access to the forwarding state.
	commands  sync.Mutex
	master    os.FileInfo
	connected bool
	mu        sync.Mutex
	pending   map[forwardingPair]forwardRetry
	active    map[string]string
	static    map[string]struct{}
	forward   func(context.Context, string, string, string) error
	rules     []limatype.PortForward
	ignore    bool
	vmType    limatype.VMType
	onEvent   func(*events.PortForwardEvent)
}

const sshGuestPort = 22

var IPv4loopback1 = limayaml.IPv4loopback1

// portForwardRules returns the rules used by both forwarders: the SSH ports are
// blocked on every guest IP, then the instance rules, then the default forward
// for the remaining ports.
func portForwardRules(instDir string, user limatype.User, param map[string]string, sshLocalPort int, instRules []limatype.PortForward) []limatype.PortForward {
	rules := make([]limatype.PortForward, 0, 3+len(instRules))
	for _, port := range []int{sshGuestPort, sshLocalPort} {
		// GuestIPMustBeZero must be set explicitly. FillPortForwardDefaults would otherwise
		// derive it from GuestIP and turn the rule into an exact 0.0.0.0 match, which leaves
		// a guest listening on 127.0.0.1 or ::1 unblocked.
		rule := limatype.PortForward{GuestIP: net.IPv4zero, GuestIPMustBeZero: new(false), GuestPort: port, Ignore: true}
		limayaml.FillPortForwardDefaults(&rule, instDir, user, param)
		rules = append(rules, rule)
	}
	rules = append(rules, instRules...)
	// Default forwards for all non-privileged ports from "127.0.0.1" and "::1"
	rule := limatype.PortForward{}
	limayaml.FillPortForwardDefaults(&rule, instDir, user, param)
	return append(rules, rule)
}

func newPortForwarder(sshConfig *ssh.SSHConfig, sshAddressPort func() (string, int), rules []limatype.PortForward, ignore bool, vmType limatype.VMType, onEvent func(*events.PortForwardEvent)) *portForwarder {
	return &portForwarder{
		forward: func(ctx context.Context, local, remote, verb string) error {
			address, port := sshAddressPort()
			return forwardTCP(ctx, sshConfig, address, port, local, remote, verb)
		},
		rules:   rules,
		ignore:  ignore,
		vmType:  vmType,
		onEvent: onEvent,
	}
}

func (pf *portForwarder) emitEvent(ev *events.PortForwardEvent) {
	if pf.onEvent != nil {
		pf.onEvent(ev)
	}
}

func hostAddress(rule limatype.PortForward, guest *api.IPPort) string {
	if rule.HostSocket != "" {
		return rule.HostSocket
	}
	host := &api.IPPort{Ip: rule.HostIP.String()}
	if guest.Port == 0 {
		// guest is a socket
		host.Port = int32(rule.HostPort)
	} else {
		host.Port = guest.Port + int32(rule.HostPortRange[0]-rule.GuestPortRange[0])
	}
	return host.HostString()
}

func (pf *portForwarder) forwardingAddresses(guest *api.IPPort) (hostAddr, guestAddr string) {
	guestIP := net.ParseIP(guest.Ip)
	for _, rule := range pf.rules {
		if rule.GuestSocket != "" {
			continue
		}
		switch rule.Proto {
		case limatype.ProtoTCP, limatype.ProtoAny:
		default:
			continue
		}
		if guest.Port < int32(rule.GuestPortRange[0]) || guest.Port > int32(rule.GuestPortRange[1]) {
			continue
		}
		switch {
		case guestIP.IsUnspecified():
		case guestIP.Equal(rule.GuestIP):
		case guestIP.Equal(net.IPv6loopback) && rule.GuestIP.Equal(IPv4loopback1):
		case rule.GuestIP.IsUnspecified() && !*rule.GuestIPMustBeZero:
			// When GuestIPMustBeZero is true, then 0.0.0.0 must be an exact match, which is already
			// handled above by the guest.IP.IsUnspecified() condition.
		default:
			continue
		}
		if rule.Ignore {
			if guestIP.IsUnspecified() && !rule.GuestIP.IsUnspecified() {
				continue
			}
			break
		}
		return hostAddress(rule, guest), guest.HostString()
	}
	return "", guest.HostString()
}

func (pf *portForwarder) OnEvent(ctx context.Context, ev *api.Event) {
	pf.commands.Lock()
	defer pf.commands.Unlock()
	pf.mu.Lock()
	defer pf.mu.Unlock()
	if len(ev.AddedLocalPorts)+len(ev.RemovedLocalPorts) != 0 {
		pf.connected = true
	}
	pf.onEventLocked(ctx, ev)
}

func (pf *portForwarder) onEventLocked(ctx context.Context, ev *api.Event) {
	for _, f := range ev.RemovedLocalPorts {
		if f.Protocol != "tcp" {
			continue
		}
		local, remote := pf.forwardingAddresses(f)
		if local == "" {
			continue
		}
		if _, ok := pf.static[local]; ok {
			continue
		}
		pair := forwardingPair{local, remote}
		if _, ok := pf.pending[pair]; ok {
			delete(pf.pending, pair)
			pf.emitForwardEvent(events.PortForwardEventStopping, pair)
			continue
		}
		if pf.active[local] != remote {
			continue
		}
		delete(pf.active, local)
		pf.emitForwardEvent(events.PortForwardEventStopping, pair)
		logrus.Infof("Stopping forwarding TCP from %s to %s", remote, local)
		if err := pf.attemptLocked(ctx, pair, verbCancel); err != nil {
			logrus.WithError(err).Warnf("failed to stop forwarding tcp port %d", f.Port)
		}
	}
	for _, f := range ev.AddedLocalPorts {
		if f.Protocol != "tcp" {
			continue
		}
		local, remote := pf.forwardingAddresses(f)
		if local == "" {
			if !pf.ignore {
				logrus.Infof("Not forwarding TCP %s", remote)
				pf.emitEvent(&events.PortForwardEvent{
					Type:      events.PortForwardEventNotForwarding,
					Protocol:  "tcp",
					GuestAddr: remote,
				})
			}
			continue
		}
		pair := forwardingPair{local, remote}
		if _, ok := pf.static[local]; ok {
			continue
		}
		if _, pending := pf.pending[pair]; pending {
			continue
		}
		if active, ok := pf.active[local]; ok {
			if active != remote {
				pf.queueRetry(ctx, pair)
			}
			continue
		}
		logrus.Infof("Forwarding TCP from %s to %s", remote, local)
		pf.emitForwardEvent(events.PortForwardEventForwarding, pair)
		if err := pf.attemptLocked(ctx, pair, verbForward); err != nil {
			logrus.WithError(err).Warnf("failed to set up forwarding tcp port %d", f.Port)
			pf.queueRetry(ctx, pair)
		} else {
			pf.markForwarded(pair)
		}
	}
}

func (pf *portForwarder) emitForwardEvent(kind events.PortForwardEventType, pair forwardingPair) {
	pf.emitEvent(&events.PortForwardEvent{
		Type: kind, Protocol: "tcp", GuestAddr: pair.remote, HostAddr: pair.local,
	})
}

func (pf *portForwarder) attempt(ctx context.Context, pair forwardingPair, verb string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return pf.forward(ctx, pair.local, pair.remote, verb)
}

// The caller holds commands across the state decision and SSH operation.
func (pf *portForwarder) attemptLocked(ctx context.Context, pair forwardingPair, verb string) error {
	pf.mu.Unlock()
	defer pf.mu.Lock()
	return pf.attempt(ctx, pair, verb)
}

func (pf *portForwarder) disconnect() {
	pf.mu.Lock()
	defer pf.mu.Unlock()
	pf.connected = false
}

// Reconcile missed port events without interrupting forwards on the same master.
func (pf *portForwarder) reconcile(ctx context.Context, master os.FileInfo, ports []*api.IPPort) {
	pf.commands.Lock()
	defer pf.commands.Unlock()
	pf.mu.Lock()
	defer pf.mu.Unlock()
	wanted := make(map[forwardingPair]struct{})
	for _, port := range ports {
		if port.Protocol == "tcp" {
			local, remote := pf.forwardingAddresses(port)
			wanted[forwardingPair{local, remote}] = struct{}{}
		}
	}
	sameMaster := master != nil && pf.master != nil && os.SameFile(master, pf.master)
	for pair := range pf.pending {
		if _, ok := wanted[pair]; !ok {
			delete(pf.pending, pair)
			pf.emitForwardEvent(events.PortForwardEventStopping, pair)
		}
	}
	for local, remote := range pf.active {
		pair := forwardingPair{local, remote}
		if _, ok := wanted[pair]; sameMaster && ok {
			continue
		}
		delete(pf.active, local)
		pf.emitForwardEvent(events.PortForwardEventStopping, pair)
		if err := pf.attemptLocked(ctx, pair, verbCancel); err != nil {
			logrus.WithError(err).Debugf("failed to clear TCP forward %s -> %s", remote, local)
		}
	}
	pf.master = master
	pf.connected = true
	pf.onEventLocked(ctx, &api.Event{AddedLocalPorts: ports})
}

func (pf *portForwarder) queueRetry(ctx context.Context, pair forwardingPair) {
	// Socket forwarding can unlink the local path. Retry TCP binds only.
	if strings.HasPrefix(pair.local, "/") {
		return
	}
	if pf.pending == nil {
		pf.pending = make(map[forwardingPair]forwardRetry)
		go pf.retryPending(ctx)
	}
	if _, ok := pf.pending[pair]; !ok {
		pf.pending[pair] = forwardRetry{next: time.Now().Add(5 * time.Second), delay: 5 * time.Second}
	}
}

func (pf *portForwarder) markForwarded(pair forwardingPair) {
	if pf.active == nil {
		pf.active = make(map[string]string)
	}
	pf.active[pair.local] = pair.remote
	delete(pf.pending, pair)
}

// Retry on the host because releasing a host port does not produce a guest event.
func (pf *portForwarder) retryPending(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
		pf.mu.Lock()
		if ctx.Err() != nil || len(pf.pending) == 0 {
			pf.pending = nil
			pf.mu.Unlock()
			return
		}
		pairs := slices.Collect(maps.Keys(pf.pending))
		pf.mu.Unlock()
		for _, pair := range pairs {
			pf.commands.Lock()
			pf.mu.Lock()
			retry, wanted := pf.pending[pair]
			_, active := pf.active[pair.local]
			if ctx.Err() == nil && pf.connected && wanted && !active && !time.Now().Before(retry.next) {
				if err := pf.attemptLocked(ctx, pair, verbForward); err == nil {
					pf.markForwarded(pair)
					pf.emitForwardEvent(events.PortForwardEventForwarding, pair)
					logrus.Infof("Forwarding TCP from %s to %s after retry", pair.remote, pair.local)
				} else {
					retry.delay = min(2*retry.delay, time.Minute)
					retry.next = time.Now().Add(retry.delay)
					pf.pending[pair] = retry
					logrus.WithError(err).Debugf("TCP forward %s -> %s will retry in %s", pair.remote, pair.local, retry.delay)
				}
			}
			pf.mu.Unlock()
			pf.commands.Unlock()
		}
	}
}
