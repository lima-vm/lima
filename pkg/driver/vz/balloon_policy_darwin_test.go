//go:build darwin && !no_vz

// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package vz

import (
	"testing"
	"time"

	"gotest.tools/v3/assert"
)

func TestBalloonPolicy(t *testing.T) {
	const mib = int64(1 << 20)
	var (
		p   balloonPolicy
		now = time.Now()
	)
	// step advances the clock, and returns the size of the balloon in MiB.
	step := func(d time.Duration, free, available int64) int64 {
		now = now.Add(d)
		return p.next(now, guestMemory{total: 4096 * mib, free: free * mib, available: available * mib}, p.size) / mib
	}

	// The memory that was never used is not reclaimed
	for range 10 {
		assert.Equal(t, step(10*time.Second, 3596, 3696), int64(0))
	}
	// 3000 MiB is used, and is freed later
	assert.Equal(t, step(5*time.Second, 1096, 1096), int64(0))
	assert.Equal(t, step(5*time.Second, 3596, 3596), int64(0))
	assert.Equal(t, step(20*time.Second, 3496, 3496), int64(0))
	assert.Equal(t, step(10*time.Second, 3596, 3596), int64(2400), "the smallest size in the period")
	// Inflated, and there is nothing more to reclaim
	assert.Equal(t, step(time.Second, 1196, 1196), int64(2400))
	assert.Equal(t, step(time.Minute, 1196, 1196), int64(2400))
	// The guest needs some of the headroom, and then more
	assert.Equal(t, step(time.Second, 600, 600), int64(2400))
	assert.Equal(t, step(time.Second, 500, 500), int64(0))
	// Not reclaimed again while the memory is in use
	assert.Equal(t, step(time.Second, 1000, 1000), int64(0))
	assert.Equal(t, step(time.Minute, 1000, 1000), int64(0))
}

func TestBalloonPolicyIdle(t *testing.T) {
	// An idle guest with 300 MiB of page cache, that has never used the rest. The balloon itself must not be taken for
	// used memory, otherwise the balloon grows repeatedly.
	const mib = int64(1 << 20)
	var p balloonPolicy
	now := time.Now()
	for range 100 {
		now = now.Add(10 * time.Second)
		size := p.next(now, guestMemory{total: 4096 * mib, free: 3400*mib - p.size, available: 3700*mib - p.size}, p.size)
		assert.Equal(t, size, int64(0))
	}
}

func TestBalloonPolicySmallGuest(t *testing.T) {
	// A guest with 1 GiB of memory, that has used most of it since the boot.
	const mib = int64(1 << 20)
	var p balloonPolicy
	now := time.Now()
	step := func(d time.Duration, free, available int64) int64 {
		now = now.Add(d)
		return p.next(now, guestMemory{total: 950 * mib, free: free * mib, available: available * mib}, p.size) / mib
	}
	assert.Equal(t, step(time.Second, 28, 381), int64(0))
	assert.Equal(t, step(time.Second, 580, 624), int64(0))
	assert.Equal(t, step(30*time.Second, 580, 624), int64(324))
	assert.Equal(t, step(time.Second, 256, 300), int64(324))
	assert.Equal(t, step(time.Second, 100, 120), int64(0))
}

func TestBalloonPolicyPageCache(t *testing.T) {
	// A guest that repeatedly reads files of 1.5 GiB. The page cache must not be reclaimed, although it is available.
	const mib = int64(1 << 20)
	var p balloonPolicy
	now := time.Now()
	step := func(d time.Duration, free, available int64) int64 {
		now = now.Add(d)
		return p.next(now, guestMemory{total: 2900 * mib, free: free * mib, available: available * mib}, p.size) / mib
	}
	for range 100 {
		assert.Equal(t, step(time.Second, 900, 2400), int64(0))
	}

	// 1400 MiB was used and freed, and is reclaimed
	p = balloonPolicy{}
	step(time.Second, 1000, 1000)
	step(time.Second, 2400, 2400)
	assert.Equal(t, step(30*time.Second, 2400, 2400), int64(1400))
	// The page cache grows into the rest. It needs the memory in the balloon too.
	assert.Equal(t, step(time.Second, 600, 1000), int64(1400))
	assert.Equal(t, step(time.Second, 300, 1000), int64(0))
	for range 100 {
		assert.Equal(t, step(time.Second, 800, 2400), int64(0))
	}
}

func TestBalloonPolicySlowGuest(t *testing.T) {
	// The guest used all of its memory, needs only 1 GiB now, and takes minutes to inflate the balloon or never
	// completes it. The headroom has to be kept, and the balloon must not be deflated.
	const mib = int64(1 << 20)
	for _, total := range []int64{4096 * mib, 16384 * mib, 65536 * mib} {
		for _, maxActual := range []int64{total, total / 2} {
			var p balloonPolicy
			var actual int64
			now := time.Now()
			p.next(now, guestMemory{total: total}, 0)
			want := total - 1024*mib - total/4
			for range 600 {
				now = now.Add(time.Second)
				available := total - 1024*mib - actual
				size := p.next(now, guestMemory{total: total, free: available, available: available}, actual)
				assert.Assert(t, size == 0 || size == want, "total: %d, size: %d, want: %d", total, size, want)
				actual = min(actual+total/256, size, maxActual)
			}
			assert.Equal(t, p.size, want)
		}
	}
}

func TestBalloonPolicySlowDeflation(t *testing.T) {
	// The guest is out of memory, and takes long to deflate the balloon.
	const mib = int64(1 << 20)
	const total = 65536 * mib
	now := time.Now()
	p := balloonPolicy{size: 40000 * mib, touched: total}
	for actual := p.size; actual > 0; actual -= 256 * mib {
		now = now.Add(time.Second)
		assert.Equal(t, p.next(now, guestMemory{total: total}, actual), int64(0))
	}
}
