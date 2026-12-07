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
)

func testPortForwarder(sshLocalPort int) *portForwarder {
	return &portForwarder{
		rules: portForwardRules("", limatype.User{}, nil, sshLocalPort, nil),
	}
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

type recordedPortForwardEvent struct {
	ev    *events.PortForwardEvent
	calls int // forwardSSH calls made before the event was emitted
}

func TestPortForwarderEventsFollowSSHResult(t *testing.T) {
	const guestPort = 8080
	added := &api.Event{AddedLocalPorts: []*api.IPPort{{Ip: "127.0.0.1", Port: guestPort, Protocol: "tcp"}}}
	removed := &api.Event{RemovedLocalPorts: added.AddedLocalPorts}
	sshErr := errors.New("ssh failed")
	tests := []struct {
		name    string
		ev      *api.Event
		err     error
		want    events.PortForwardEventType
		wantErr bool
	}{
		{"forward succeeds", added, nil, events.PortForwardEventForwarding, false},
		{"forward fails", added, sshErr, events.PortForwardEventFailed, true},
		{"cancel succeeds", removed, nil, events.PortForwardEventStopping, false},
		{"cancel fails", removed, sshErr, "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			calls, restore := stubForwardSSH(t, func(string) error { return tc.err })
			defer restore()
			var got []recordedPortForwardEvent
			pf := testPortForwarder(60022)
			pf.sshAddressPort = func() (string, int) { return "127.0.0.1", 60022 }
			pf.onEvent = func(ev *events.PortForwardEvent) {
				got = append(got, recordedPortForwardEvent{ev: ev, calls: len(calls())})
			}
			pf.OnEvent(t.Context(), tc.ev)
			assert.Equal(t, len(calls()), 1)
			if tc.want == "" {
				assert.Equal(t, len(got), 0)
				return
			}
			assert.Equal(t, len(got), 1)
			assert.Equal(t, got[0].ev.Type, tc.want)
			assert.Equal(t, got[0].calls, 1, "event emitted before the forwardSSH call")
			assert.Equal(t, got[0].ev.Error != "", tc.wantErr)
		})
	}
}
