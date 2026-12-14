// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package hostagent

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/guestagent/api"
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

func TestPortForwardRetry(t *testing.T) {
	for _, remove := range []bool{false, true} {
		name := "recover after collision"
		if remove {
			name = "stop after guest listener removal"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				pf := testPortForwarder(60022)
				port := &api.IPPort{Ip: "127.0.0.1", Port: 8080, Protocol: "tcp"}
				var attempts []string
				pf.forward = func(_ context.Context, _, _, verb string) error {
					attempts = append(attempts, verb)
					if len(attempts) == 1 {
						return errors.New("host port is unavailable")
					}
					return nil
				}
				pf.OnEvent(ctx, &api.Event{AddedLocalPorts: []*api.IPPort{port}})
				synctest.Wait()
				if remove {
					pf.OnEvent(ctx, &api.Event{RemovedLocalPorts: []*api.IPPort{port}})
				}
				time.Sleep(15 * time.Second)
				synctest.Wait()
				want := []string{verbForward, verbForward}
				if remove {
					want = want[:1]
				}
				assert.DeepEqual(t, attempts, want)
			})
		})
	}
}

func TestPortForwardRetryWaitsForActiveForward(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		pf := testPortForwarder(60022)
		ipv4 := &api.IPPort{Ip: "127.0.0.1", Port: 8080, Protocol: "tcp"}
		ipv6 := &api.IPPort{Ip: "::1", Port: 8080, Protocol: "tcp"}
		var attempts []string
		pf.forward = func(_ context.Context, _, remote, verb string) error {
			attempts = append(attempts, verb+" "+remote)
			if len(attempts) == 1 {
				return errors.New("host port is unavailable")
			}
			return nil
		}
		pf.OnEvent(ctx, &api.Event{AddedLocalPorts: []*api.IPPort{ipv6, ipv4}})
		time.Sleep(15 * time.Second)
		synctest.Wait()
		assert.DeepEqual(t, attempts, []string{"forward [::1]:8080", "forward 127.0.0.1:8080"})

		pf.OnEvent(ctx, &api.Event{RemovedLocalPorts: []*api.IPPort{ipv4}})
		time.Sleep(15 * time.Second)
		synctest.Wait()
		assert.DeepEqual(t, attempts, []string{
			"forward [::1]:8080", "forward 127.0.0.1:8080",
			"cancel 127.0.0.1:8080", "forward [::1]:8080",
		})
	})
}

func TestPortForwardKeepsOwnershipWhenCancelFails(t *testing.T) {
	pf := testPortForwarder(60022)
	port := &api.IPPort{Ip: "127.0.0.1", Port: 8080, Protocol: "tcp"}
	ev := &api.Event{RemovedLocalPorts: []*api.IPPort{port}}
	const addr = "127.0.0.1:8080"
	pf.active = map[string]string{addr: addr}
	var cancels int
	pf.forward = func(_ context.Context, _, _, verb string) error {
		assert.Equal(t, verb, verbCancel)
		cancels++
		if cancels == 1 {
			return errors.New("cancel failed")
		}
		return nil
	}
	pf.OnEvent(t.Context(), ev)
	assert.Equal(t, pf.active[addr], addr)
	pf.OnEvent(t.Context(), &api.Event{AddedLocalPorts: []*api.IPPort{port}})
	pf.OnEvent(t.Context(), ev)
	assert.Equal(t, cancels, 2)
	assert.Equal(t, len(pf.active), 0)
}
