// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package hostagent

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"gotest.tools/v3/assert"

	guestagentapi "github.com/lima-vm/lima/v2/pkg/guestagent/api"
)

func guestPort(protocol, ip string, port int32) *guestagentapi.IPPort {
	return &guestagentapi.IPPort{Protocol: protocol, Ip: ip, Port: port}
}

func TestSanitizeGuestEventLegitUnchanged(t *testing.T) {
	ev := &guestagentapi.Event{
		AddedLocalPorts:   []*guestagentapi.IPPort{guestPort("tcp", "127.0.0.1", 8080)},
		RemovedLocalPorts: []*guestagentapi.IPPort{guestPort("udp", "127.0.0.1", 53)},
		Errors:            []string{"boom"},
	}
	dropped, err := sanitizeGuestEvent(ev)
	assert.NilError(t, err)
	assert.Equal(t, dropped, 0)
	assert.Equal(t, len(ev.AddedLocalPorts), 1)
	assert.Equal(t, len(ev.RemovedLocalPorts), 1)
	assert.DeepEqual(t, ev.Errors, []string{"boom"})
}

func TestSanitizeGuestEventCapsErrors(t *testing.T) {
	ev := &guestagentapi.Event{}
	for i := range maxGuestEventErrors + 5 {
		ev.Errors = append(ev.Errors, fmt.Sprintf("error %d", i))
	}
	ev.Errors[0] = strings.Repeat("x", maxGuestEventErrorLen+100)
	dropped, err := sanitizeGuestEvent(ev)
	assert.NilError(t, err)
	assert.Equal(t, dropped, 5)
	assert.Equal(t, len(ev.Errors), maxGuestEventErrors)
	assert.Check(t, strings.HasPrefix(ev.Errors[0], strings.Repeat("x", maxGuestEventErrorLen)))
	assert.Check(t, len(ev.Errors[0]) < maxGuestEventErrorLen+100)
}

func TestSanitizeGuestEventDedupesAndCoalesces(t *testing.T) {
	ev := &guestagentapi.Event{
		AddedLocalPorts: []*guestagentapi.IPPort{
			guestPort("tcp", "127.0.0.1", 8080),
			guestPort("tcp", "127.0.0.1", 8080), // duplicate
			guestPort("tcp", "127.0.0.1", 9090), // also removed: coalesced away
		},
		RemovedLocalPorts: []*guestagentapi.IPPort{
			guestPort("tcp", "127.0.0.1", 9090),
			guestPort("udp", "127.0.0.1", 53),
			guestPort("udp", "127.0.0.1", 53), // duplicate
		},
	}
	_, err := sanitizeGuestEvent(ev)
	assert.NilError(t, err)
	assert.Equal(t, len(ev.AddedLocalPorts), 1)
	assert.Equal(t, ev.AddedLocalPorts[0].Port, int32(8080))
	assert.Equal(t, len(ev.RemovedLocalPorts), 1)
	assert.Equal(t, ev.RemovedLocalPorts[0].Port, int32(53))
}

func TestSanitizeGuestEventRejectsTooManyPorts(t *testing.T) {
	ev := &guestagentapi.Event{
		AddedLocalPorts: make([]*guestagentapi.IPPort, maxGuestEventPorts+1),
	}
	_, err := sanitizeGuestEvent(ev)
	assert.Check(t, err != nil)
}

func TestGuestEventLimiterPacesBeyondLimit(t *testing.T) {
	now := time.Unix(0, 0)
	var slept []time.Duration
	limiter := &guestEventLimiter{
		now: func() time.Time { return now },
		sleep: func(_ context.Context, d time.Duration) error {
			slept = append(slept, d)
			now = now.Add(d)
			return nil
		},
	}
	ctx := context.Background()
	for range maxGuestEventsPerSecond {
		assert.NilError(t, limiter.wait(ctx))
	}
	assert.Equal(t, len(slept), 0)
	// The next event in the same window is paced, not dropped.
	assert.NilError(t, limiter.wait(ctx))
	assert.DeepEqual(t, slept, []time.Duration{time.Second})
	// After the window passes, events flow without sleeping again.
	now = now.Add(2 * time.Second)
	assert.NilError(t, limiter.wait(ctx))
	assert.Equal(t, len(slept), 1)
}
