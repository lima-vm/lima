// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package portfwd

import (
	"context"
	"errors"
	"net"
	"strconv"
	"testing"
	"time"

	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/freeport"
	"github.com/lima-vm/lima/v2/pkg/guestagent/api"
	"github.com/lima-vm/lima/v2/pkg/hostagent/events"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
)

// testForwarder returns a forwarder configured to disable TCP forwarding, followed
// by the catch-all rule that the host agent always appends last.
func testForwarder() *Forwarder {
	rules := []limatype.PortForward{
		{GuestPortRange: [2]int{1, 65535}, Proto: limatype.ProtoTCP, Ignore: true},
		{},
	}
	for i := range rules {
		limayaml.FillPortForwardDefaults(&rules[i], "", limatype.User{}, nil)
	}
	return &Forwarder{rules: rules}
}

func TestForwardingAddressesRejectsUnknownProto(t *testing.T) {
	fw := testForwarder()
	for _, proto := range []string{"tcp6", "TCP", "any", ""} {
		hostAddr, _ := fw.forwardingAddresses(&api.IPPort{Ip: "127.0.0.1", Port: 8080, Protocol: proto})
		assert.Equal(t, hostAddr, "", "proto %#q", proto)
	}
}

func TestForwardingAddressesHonorsIgnoredProto(t *testing.T) {
	fw := testForwarder()
	tcpAddr, _ := fw.forwardingAddresses(&api.IPPort{Ip: "127.0.0.1", Port: 8080, Protocol: string(limatype.ProtoTCP)})
	assert.Equal(t, tcpAddr, "")
	udpAddr, _ := fw.forwardingAddresses(&api.IPPort{Ip: "127.0.0.1", Port: 8080, Protocol: string(limatype.ProtoUDP)})
	assert.Equal(t, udpAddr, "127.0.0.1:8080")
}

// ignoreAllForwarder returns a forwarder built from the catch-all rule that the documentation
// gives for disabling port forwarding, followed by the catch-all rule that the host agent always
// appends last.
func ignoreAllForwarder(guestIPMustBeZero *bool) *Forwarder {
	rules := []limatype.PortForward{
		{GuestIP: net.IPv4zero, GuestIPMustBeZero: guestIPMustBeZero, Proto: limatype.ProtoAny, Ignore: true},
		{},
	}
	for i := range rules {
		limayaml.FillPortForwardDefaults(&rules[i], "", limatype.User{}, nil)
	}
	return &Forwarder{rules: rules}
}

func TestForwardingAddressesIgnoresAllPorts(t *testing.T) {
	fw := ignoreAllForwarder(new(false))
	for _, ip := range []string{"0.0.0.0", "127.0.0.1", "::1", "192.168.5.15"} {
		for _, proto := range []limatype.Proto{limatype.ProtoTCP, limatype.ProtoUDP} {
			hostAddr, _ := fw.forwardingAddresses(&api.IPPort{Ip: ip, Port: 8080, Protocol: string(proto)})
			assert.Equal(t, hostAddr, "", "guestIP %#q, proto %#q", ip, proto)
		}
	}
	// Leaving guestIPMustBeZero unset is not equivalent: it defaults to true when guestIP is
	// 0.0.0.0, so the rule no longer matches ports bound to a specific address in the guest.
	fw = ignoreAllForwarder(nil)
	hostAddr, _ := fw.forwardingAddresses(&api.IPPort{Ip: "127.0.0.1", Port: 8080, Protocol: string(limatype.ProtoTCP)})
	assert.Equal(t, hostAddr, "127.0.0.1:8080")
}

// eventForwarder returns a forwarder that maps guest port 8080 to hostIP:hostPort and
// reports its events to onEvent.
func eventForwarder(t *testing.T, hostIP string, hostPort int, onEvent func(*events.PortForwardEvent)) *Forwarder {
	rule := limatype.PortForward{
		GuestIP:        net.ParseIP("127.0.0.1"),
		GuestPortRange: [2]int{8080, 8080},
		HostIP:         net.ParseIP(hostIP),
		HostPortRange:  [2]int{hostPort, hostPort},
		Proto:          limatype.ProtoAny,
	}
	limayaml.FillPortForwardDefaults(&rule, "", limatype.User{}, nil)
	fw := NewPortForwarder([]limatype.PortForward{rule}, false, false, onEvent)
	t.Cleanup(func() { _ = fw.Close() })
	return fw
}

func failingDial(context.Context, string, string) (net.Conn, error) {
	return nil, errors.New("no guest")
}

func waitEvent[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case ev := <-ch:
		return ev
	case <-time.After(5 * time.Second):
		assert.Assert(t, false, "timed out waiting for a port forward event")
		var zero T
		return zero
	}
}

func TestForwarderEventsFollowListener(t *testing.T) {
	hostPort, err := freeport.TCP()
	assert.NilError(t, err)
	type result struct {
		ev        *events.PortForwardEvent
		connected bool
	}
	ch := make(chan result, 4)
	fw := eventForwarder(t, "127.0.0.1", hostPort, func(ev *events.PortForwardEvent) {
		dialer := net.Dialer{Timeout: time.Second}
		conn, err := dialer.DialContext(t.Context(), "tcp", ev.HostAddr)
		if err == nil {
			conn.Close()
		}
		ch <- result{ev: ev, connected: err == nil}
	})
	guest := []*api.IPPort{{Ip: "127.0.0.1", Port: 8080, Protocol: "tcp"}}
	fw.OnEvent(t.Context(), failingDial, &api.Event{AddedLocalPorts: guest})
	r := waitEvent(t, ch)
	assert.Equal(t, r.ev.Type, events.PortForwardEventForwarding)
	assert.Check(t, r.connected, "forwarding reported before the host port was bound")

	// If the check above failed, the port may not be bound yet. Wait until it is. Otherwise
	// the check below could pass even if the stopping event came before the port was closed.
	dialWithRetry(t, "tcp", r.ev.HostAddr).Close()
	fw.OnEvent(t.Context(), failingDial, &api.Event{RemovedLocalPorts: guest})
	r = waitEvent(t, ch)
	assert.Equal(t, r.ev.Type, events.PortForwardEventStopping)
	assert.Check(t, !r.connected, "stopping reported before the host port was closed")
}

func TestForwarderReportsUDPForward(t *testing.T) {
	hostPort, err := freeport.UDP()
	assert.NilError(t, err)
	ch := make(chan *events.PortForwardEvent, 4)
	fw := eventForwarder(t, "127.0.0.1", hostPort, func(ev *events.PortForwardEvent) { ch <- ev })
	guest := []*api.IPPort{{Ip: "127.0.0.1", Port: 8080, Protocol: "udp"}}
	want := events.PortForwardEvent{
		Type:      events.PortForwardEventForwarding,
		Protocol:  "udp",
		GuestAddr: "127.0.0.1:8080",
		HostAddr:  net.JoinHostPort("127.0.0.1", strconv.Itoa(hostPort)),
	}
	fw.OnEvent(t.Context(), failingDial, &api.Event{AddedLocalPorts: guest})
	assert.Equal(t, *waitEvent(t, ch), want)

	fw.OnEvent(t.Context(), failingDial, &api.Event{RemovedLocalPorts: guest})
	want.Type = events.PortForwardEventStopping
	assert.Equal(t, *waitEvent(t, ch), want)
}

func TestForwarderReportsListenFailure(t *testing.T) {
	for _, proto := range []string{"tcp", "udp"} {
		t.Run(proto, func(t *testing.T) {
			ch := make(chan *events.PortForwardEvent, 4)
			// 192.0.2.1 (TEST-NET-1) isn't assigned to any interface, so binding it fails.
			// Holding the port in the test would not make the bind fail on Windows, where
			// the listener's SO_REUSEADDR lets a second socket bind a port that is in use.
			fw := eventForwarder(t, "192.0.2.1", 18080, func(ev *events.PortForwardEvent) { ch <- ev })
			guest := []*api.IPPort{{Ip: "127.0.0.1", Port: 8080, Protocol: proto}}

			fw.OnEvent(t.Context(), failingDial, &api.Event{AddedLocalPorts: guest})
			ev := waitEvent(t, ch)
			assert.Equal(t, ev.Type, events.PortForwardEventFailed)
			assert.Equal(t, ev.Protocol, proto)
			assert.Assert(t, ev.Error != "")

			fw.OnEvent(t.Context(), failingDial, &api.Event{RemovedLocalPorts: guest})
			select {
			case ev := <-ch:
				assert.Assert(t, false, "unexpected %s event", ev.Type)
			default:
			}
		})
	}
}
