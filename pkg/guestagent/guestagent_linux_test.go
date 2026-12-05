// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package guestagent

import (
	"context"
	"testing"
	"time"

	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/guestagent/api"
	"github.com/lima-vm/lima/v2/pkg/guestagent/ticker"
)

// TestEventsReturnsWhenTheConsumerStopsReading covers the gRPC GetEvents handler
// returning on a stream.Send error while nobody reads the unbuffered channel it
// hands to Events: the send must observe the canceled context instead of blocking
// forever, which would leak the Events goroutine and skip SaveEventState.
func TestEventsReturnsWhenTheConsumerStopsReading(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)

	tt := time.NewTicker(20 * time.Millisecond)
	t.Cleanup(tt.Stop)

	a, err := New(ctx, ticker.NewSimpleTicker(tt), t.TempDir())
	assert.NilError(t, err)

	// Seed the saved state with a port the host has not been told about yet: with a
	// listener that no longer reports it, the first tick produces a "removed" event
	// that this test then loses. The saved state must still hold the port afterwards.
	ag := a.(*agent)
	seeded := eventState{Ports: []*api.IPPort{{Protocol: "tcp", Ip: "10.0.0.1", Port: 4242}}}
	assert.NilError(t, ag.SaveEventState(seeded))

	eventsCtx, eventsCancel := context.WithCancel(t.Context())
	ch := make(chan *api.Event) // unbuffered, as the gRPC handler allocates it
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.Events(eventsCtx, ch)
	}()

	// Nobody reads ch, so Events blocks in its send as soon as it collects an event.
	time.Sleep(200 * time.Millisecond)
	eventsCancel()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		assert.Assert(t, false, "Events is still blocked on the send after its context was canceled")
	}

	// The event never reached the consumer, so the state it last saw has to survive:
	// the next GetEvents reports the change again instead of skipping it.
	saved, err := ag.LoadEventState()
	assert.NilError(t, err)
	assert.Equal(t, len(saved.Ports), 1)
	assert.Equal(t, saved.Ports[0].Ip, seeded.Ports[0].Ip)
	assert.Equal(t, saved.Ports[0].Port, seeded.Ports[0].Port)
}
