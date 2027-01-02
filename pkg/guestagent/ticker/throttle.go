// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package ticker

import "time"

// throttle turns a stream of signals into ticks that are at least interval
// apart. The first signal after a quiet period yields a tick at once. Signals
// that arrive while the throttle is sending a tick, or waiting out the
// interval after it, share the next tick, which goes out when the interval
// ends. So the consumer always receives a tick after the last signal.
type throttle struct {
	pending chan struct{}
	ch      chan time.Time
}

// newThrottle starts the goroutine that sends the ticks.
func newThrottle(interval time.Duration) *throttle {
	t := &throttle{
		pending: make(chan struct{}, 1),
		ch:      make(chan time.Time),
	}
	go func() {
		defer close(t.ch)
		for range t.pending {
			t.ch <- time.Now()
			time.Sleep(interval)
		}
	}()
	return t
}

// notify records a signal. It never blocks, so a fast producer is never held
// up by a slow consumer.
func (t *throttle) notify() {
	select {
	case t.pending <- struct{}{}:
	default:
	}
}

// close stops the throttle; the tick channel closes once the pending tick, if
// any, has been sent. Call it from the goroutine that calls notify, after its
// last notify.
func (t *throttle) close() {
	close(t.pending)
}

// Chan returns the tick channel.
func (t *throttle) Chan() <-chan time.Time {
	return t.ch
}
