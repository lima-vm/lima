// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package ticker

import (
	"testing"
	"testing/synctest"
	"time"

	"gotest.tools/v3/assert"
)

func TestThrottleLimitsTickRate(t *testing.T) {
	const interval = 50 * time.Millisecond
	th := newThrottle(interval)
	counted := make(chan int)
	go func() {
		n := 0
		for range th.Chan() {
			n++
		}
		counted <- n
	}()

	start := time.Now()
	for time.Since(start) < 300*time.Millisecond {
		th.notify()
	}
	th.close()
	ticks := <-counted
	elapsed := time.Since(start)

	maxTicks := int(elapsed/interval) + 2
	assert.Assert(t, ticks >= 1)
	assert.Assert(t, ticks <= maxTicks, "got %d ticks in %v, want at most %d", ticks, elapsed, maxTicks)
}

func TestThrottleSendsFirstTickAtOnce(t *testing.T) {
	// Each notify follows a quiet period longer than the interval, so its
	// tick must come at once. Inside synctest.Test, the clock advances only
	// while every goroutine is blocked, so if the throttle slept before
	// sending the tick, the test would see the sleep as elapsed time.
	synctest.Test(t, func(t *testing.T) {
		th := newThrottle(time.Minute)
		for range 2 {
			start := time.Now()
			th.notify()
			<-th.Chan()
			assert.Equal(t, time.Since(start), time.Duration(0))
			time.Sleep(2 * time.Minute)
		}
		th.close()
		for range th.Chan() {
		}
	})
}

func TestThrottleSendsTickAfterLastSignal(t *testing.T) {
	th := newThrottle(50 * time.Millisecond)
	th.notify()
	<-th.Chan()
	// These notifies arrive while the throttle waits out the interval after
	// the first tick. They must still produce a tick after the last of them.
	var last time.Time
	for range 4 {
		last = time.Now()
		th.notify()
		time.Sleep(10 * time.Millisecond)
	}

	timeout := time.After(5 * time.Second)
	for {
		select {
		case tick := <-th.Chan():
			if tick.Before(last) {
				continue
			}
			th.close()
			for range th.Chan() {
			}
			return
		case <-timeout:
			assert.Assert(t, false, "no tick after the last notify")
		}
	}
}

func TestThrottleCoalescesWhileBlocked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const interval = 50 * time.Millisecond
		th := newThrottle(interval)
		th.notify()
		// Wait until the throttle is blocked sending the first tick, so that
		// all the notifies below arrive while it is busy. They must yield
		// exactly one more tick, one interval after the first.
		synctest.Wait()
		for range 1000 {
			th.notify()
		}
		th.close()

		start := time.Now()
		<-th.Chan()
		assert.Equal(t, time.Since(start), time.Duration(0))
		_, ok := <-th.Chan()
		assert.Assert(t, ok)
		assert.Equal(t, time.Since(start), interval)
		_, ok = <-th.Chan()
		assert.Assert(t, !ok)
	})
}
