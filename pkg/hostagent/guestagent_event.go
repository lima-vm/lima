// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package hostagent

import (
	"context"
	"fmt"
	"time"

	guestagentapi "github.com/lima-vm/lima/v2/pkg/guestagent/api"
)

// Bounds for guest-controlled guest agent events. The guest (including guest
// root) is not trusted by the host agent; see .oss-scanner/threat_model.md.
// A legitimate guest agent appends at most one error per event and reports
// port changes on a multi-second tick, so these limits are generous.
const (
	maxGuestEventErrors   = 16
	maxGuestEventErrorLen = 4096
	// maxGuestEventPorts caps added+removed entries in a single event.
	// Every TCP+UDP port on one IP is 131070 entries; this allows several
	// such IPs while keeping per-event work and log volume finite.
	maxGuestEventPorts = 1 << 20
	// maxGuestEventsPerSecond paces (does not drop) event processing, so a
	// flooding guest applies backpressure to itself instead of exhausting
	// host agent CPU, file descriptors, or log space.
	maxGuestEventsPerSecond = 100
)

type guestPortKey struct {
	protocol string
	ip       string
	port     int32
}

// sanitizeGuestEvent bounds an event received from the guest in place:
// error strings are capped in count and length, duplicate port entries are
// removed, and a port reported as both added and removed in the same event
// is coalesced away. It returns the number of dropped error strings. An
// event whose port lists exceed maxGuestEventPorts is rejected outright so
// the caller reconnects and resynchronizes from GetInfo instead of acting
// on a truncated, inconsistent delta.
func sanitizeGuestEvent(ev *guestagentapi.Event) (droppedErrors int, err error) {
	if len(ev.AddedLocalPorts)+len(ev.RemovedLocalPorts) > maxGuestEventPorts {
		return 0, fmt.Errorf("guest agent event has too many ports: %d added, %d removed (limit %d)",
			len(ev.AddedLocalPorts), len(ev.RemovedLocalPorts), maxGuestEventPorts)
	}
	if len(ev.Errors) > maxGuestEventErrors {
		droppedErrors = len(ev.Errors) - maxGuestEventErrors
		ev.Errors = ev.Errors[:maxGuestEventErrors]
	}
	for i, e := range ev.Errors {
		if len(e) > maxGuestEventErrorLen {
			ev.Errors[i] = e[:maxGuestEventErrorLen] + "... (truncated)"
		}
	}
	ev.AddedLocalPorts, ev.RemovedLocalPorts = coalesceGuestPorts(ev.AddedLocalPorts, ev.RemovedLocalPorts)
	return droppedErrors, nil
}

func coalesceGuestPorts(added, removed []*guestagentapi.IPPort) ([]*guestagentapi.IPPort, []*guestagentapi.IPPort) {
	addedKeys := make(map[guestPortKey]struct{}, len(added))
	for _, p := range added {
		addedKeys[guestPortKey{p.Protocol, p.Ip, p.Port}] = struct{}{}
	}
	removedKeys := make(map[guestPortKey]struct{}, len(removed))
	for _, p := range removed {
		removedKeys[guestPortKey{p.Protocol, p.Ip, p.Port}] = struct{}{}
	}
	seen := make(map[guestPortKey]struct{}, len(added))
	coalescedAdded := added[:0]
	for _, p := range added {
		key := guestPortKey{p.Protocol, p.Ip, p.Port}
		if _, both := removedKeys[key]; both {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		coalescedAdded = append(coalescedAdded, p)
	}
	seen = make(map[guestPortKey]struct{}, len(removed))
	coalescedRemoved := removed[:0]
	for _, p := range removed {
		key := guestPortKey{p.Protocol, p.Ip, p.Port}
		if _, both := addedKeys[key]; both {
			continue
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		coalescedRemoved = append(coalescedRemoved, p)
	}
	return coalescedAdded, coalescedRemoved
}

// guestEventLimiter is a fixed-window pacing limiter. wait blocks until the
// next window when more than maxGuestEventsPerSecond events arrive within
// one second; it never drops an event.
type guestEventLimiter struct {
	now         func() time.Time
	sleep       func(ctx context.Context, d time.Duration) error
	windowStart time.Time
	count       int
}

func newGuestEventLimiter() *guestEventLimiter {
	return &guestEventLimiter{
		now: time.Now,
		sleep: func(ctx context.Context, d time.Duration) error {
			timer := time.NewTimer(d)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
				return nil
			}
		},
	}
}

func (l *guestEventLimiter) wait(ctx context.Context) error {
	now := l.now()
	if l.windowStart.IsZero() || !now.Before(l.windowStart.Add(time.Second)) {
		l.windowStart = now
		l.count = 0
	}
	if l.count >= maxGuestEventsPerSecond {
		if err := l.sleep(ctx, l.windowStart.Add(time.Second).Sub(now)); err != nil {
			return err
		}
		l.windowStart = l.now()
		l.count = 0
	}
	l.count++
	return nil
}
