// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package hostagent

import (
	"testing"

	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/guestagent/api"
	"github.com/lima-vm/lima/v2/pkg/hostagent/events"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
	"github.com/lima-vm/lima/v2/pkg/portfwd"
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

// TestPortForwardRulesDHCPClientPort checks that a built-in rule blocks UDP port 68 by
// default, and that this rule comes after the instance rules, so that a user can still
// forward the port.
func TestPortForwardRulesDHCPClientPort(t *testing.T) {
	instRule := limatype.PortForward{GuestPort: dhcpClientPort, HostPort: 10068}
	limayaml.FillPortForwardDefaults(&instRule, "", limatype.User{}, nil)
	for _, tc := range []struct {
		name      string
		instRules []limatype.PortForward
		hostAddr  string // empty when the port is not forwarded
	}{
		{"blocked by default", nil, ""},
		{"instance rule overrides the default", []limatype.PortForward{instRule}, "127.0.0.1:10068"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hostAddrs []string
			// Only the gRPC forwarder handles UDP.
			fw := portfwd.NewPortForwarder(portForwardRules("", limatype.User{}, nil, 60022, tc.instRules), false, false,
				func(ev *events.PortForwardEvent) { hostAddrs = append(hostAddrs, ev.HostAddr) })
			defer fw.Close()
			fw.OnEvent(t.Context(), nil, &api.Event{
				AddedLocalPorts: []*api.IPPort{{Ip: "0.0.0.0", Port: dhcpClientPort, Protocol: "udp"}},
			})
			assert.DeepEqual(t, hostAddrs, []string{tc.hostAddr})
		})
	}
}
