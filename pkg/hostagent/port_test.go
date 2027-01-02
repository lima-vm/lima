// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package hostagent

import (
	"errors"
	"testing"

	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/guestagent/api"
	"github.com/lima-vm/lima/v2/pkg/hostagent/events"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
)

func testPortForwarder(sshLocalPort int) *portForwarder {
	return newPortForwarder(nil, func() (string, int) { return "127.0.0.1", sshLocalPort },
		portForwardRules("", limatype.User{}, nil, sshLocalPort, nil), false, nil)
}

func TestPortForwardRulesBlockSSHOnEveryGuestIP(t *testing.T) {
	const sshLocalPort = 60022
	pf := testPortForwarder(sshLocalPort)
	for _, guestIP := range []string{"0.0.0.0", "127.0.0.1", "::", "::1"} {
		for _, port := range []int32{sshGuestPort, sshLocalPort} {
			hostAddr, _ := pf.forwardingAddresses(&api.IPPort{Ip: guestIP, Port: port, Protocol: "tcp"})
			assert.Equal(t, hostAddr, "", "guest %s:%d", guestIP, port)
		}
	}
}

func TestPortForwardRulesStillForwardOtherPorts(t *testing.T) {
	pf := testPortForwarder(60022)
	for _, guestIP := range []string{"0.0.0.0", "127.0.0.1", "::1"} {
		hostAddr, _ := pf.forwardingAddresses(&api.IPPort{Ip: guestIP, Port: 8080, Protocol: "tcp"})
		assert.Equal(t, hostAddr, "127.0.0.1:8080", "guest %s:8080", guestIP)
	}
}

func TestPortForwarderEventsFollowSSHResult(t *testing.T) {
	added := &api.Event{AddedLocalPorts: []*api.IPPort{{Ip: "127.0.0.1", Port: 8080, Protocol: "tcp"}}}
	removed := &api.Event{RemovedLocalPorts: added.AddedLocalPorts}
	sshErr := errors.New("ssh failed")
	const (
		forwarding = events.PortForwardEventForwarding
		failed     = events.PortForwardEventFailed
		stopping   = events.PortForwardEventStopping
	)
	tests := []struct {
		name       string
		forwardErr error
		cancelErr  error
		want       []events.PortForwardEventType
	}{
		{"forward and cancel succeed", nil, nil, []events.PortForwardEventType{forwarding, stopping}},
		{"forward fails", sshErr, nil, []events.PortForwardEventType{failed}},
		{"cancel fails", nil, sshErr, []events.PortForwardEventType{forwarding, stopping}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			calls, restore := stubForwardSSH(t, func(verb string) error {
				if verb == verbForward {
					return tc.forwardErr
				}
				return tc.cancelErr
			})
			defer restore()
			var got []events.PortForwardEventType
			pf := testPortForwarder(60022)
			pf.onEvent = func(ev *events.PortForwardEvent) {
				got = append(got, ev.Type)
				assert.Equal(t, len(calls()), len(got), "number of forwardSSH calls before the %s event", ev.Type)
				assert.Equal(t, ev.Error != "", ev.Type == failed)
			}
			pf.OnEvent(t.Context(), added)
			pf.OnEvent(t.Context(), removed)
			assert.DeepEqual(t, got, tc.want)
			assert.Equal(t, len(calls()), len(tc.want))
		})
	}
}

func TestPortForwarderSkipsStaticForwards(t *testing.T) {
	calls, restore := stubForwardSSH(t, nil)
	defer restore()
	rule := limatype.PortForward{GuestPort: 8081, HostPort: 8080, Static: true}
	limayaml.FillPortForwardDefaults(&rule, "", limatype.User{}, nil)
	static := []limatype.PortForward{rule}
	pf := testPortForwarder(60022)
	pf.rules = portForwardRules("", limatype.User{}, nil, 60022, static)
	a := &HostAgent{portForwarder: pf, sshLocalPort: 60022}
	a.addStaticPortForwardsFromList(t.Context(), static)

	pf.onEvent = func(ev *events.PortForwardEvent) { t.Errorf("unexpected %s event", ev.Type) }
	ports := []*api.IPPort{{Ip: "127.0.0.1", Port: 8081, Protocol: "tcp"}, {Ip: "0.0.0.0", Port: 8081, Protocol: "tcp"}}
	pf.OnEvent(t.Context(), &api.Event{AddedLocalPorts: ports})
	pf.OnEvent(t.Context(), &api.Event{RemovedLocalPorts: ports})
	assert.Equal(t, len(calls()), 1, "forwardSSH calls, including the static forward")

	// The static forward uses host port 8080, and the default rule maps guest port 8080 to it too.
	// The forwarder must still try to forward that port, so that the conflict gets reported.
	pf.onEvent = nil
	pf.OnEvent(t.Context(), &api.Event{AddedLocalPorts: []*api.IPPort{{Ip: "127.0.0.1", Port: 8080, Protocol: "tcp"}}})
	assert.Equal(t, len(calls()), 2, "another guest port must not be skipped")
}

func TestPortForwarderKeepsForwardOfOtherGuestAddress(t *testing.T) {
	// Both guest addresses map to host 127.0.0.1:8080, so only the first forward can bind it.
	ports := []*api.IPPort{{Ip: "127.0.0.1", Port: 8080, Protocol: "tcp"}, {Ip: "::1", Port: 8080, Protocol: "tcp"}}
	bound := false
	calls, restore := stubForwardSSH(t, func(verb string) error {
		if verb == verbForward && bound {
			return errors.New("port in use")
		}
		bound = true
		return nil
	})
	defer restore()
	pf := testPortForwarder(60022)
	pf.OnEvent(t.Context(), &api.Event{AddedLocalPorts: ports})
	pf.OnEvent(t.Context(), &api.Event{RemovedLocalPorts: ports[1:]})
	assert.Equal(t, len(calls()), 2, "the removal of the failed forward must not cancel anything")
	pf.OnEvent(t.Context(), &api.Event{RemovedLocalPorts: ports[:1]})
	assert.Equal(t, len(calls()), 3)
	assert.Equal(t, calls()[2].verb, verbCancel)
}

func TestPortForwarderRenewsRepeatedForward(t *testing.T) {
	var forwardErr error
	calls, restore := stubForwardSSH(t, func(verb string) error {
		if verb == verbForward {
			return forwardErr
		}
		return nil
	})
	defer restore()
	var got []events.PortForwardEventType
	pf := testPortForwarder(60022)
	pf.onEvent = func(ev *events.PortForwardEvent) { got = append(got, ev.Type) }
	ports := []*api.IPPort{{Ip: "127.0.0.1", Port: 8080, Protocol: "tcp"}}
	pf.OnEvent(t.Context(), &api.Event{AddedLocalPorts: ports})
	pf.OnEvent(t.Context(), &api.Event{AddedLocalPorts: ports})
	forwardErr = errors.New("ssh failed")
	pf.OnEvent(t.Context(), &api.Event{AddedLocalPorts: ports})
	pf.OnEvent(t.Context(), &api.Event{RemovedLocalPorts: ports})

	var verbs []string
	for _, call := range calls() {
		verbs = append(verbs, call.verb)
	}
	assert.DeepEqual(t, verbs, []string{verbForward, verbCancel, verbForward, verbCancel, verbForward})
	const (
		forwarding = events.PortForwardEventForwarding
		stopping   = events.PortForwardEventStopping
	)
	assert.DeepEqual(t, got, []events.PortForwardEventType{forwarding, stopping, forwarding, stopping, events.PortForwardEventFailed})
}
