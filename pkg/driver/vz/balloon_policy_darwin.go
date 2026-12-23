//go:build darwin && !no_vz

// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package vz

import "time"

const (
	// balloonQuietPeriod is how long the memory has to be unused before it is reclaimed.
	balloonQuietPeriod = 30 * time.Second

	balloonMinHeadroom = 256 << 20
	// balloonMinStep avoids frequent changes for small gains.
	balloonMinStep = 128 << 20
)

// guestMemory is the memory status of the guest, in bytes.
type guestMemory struct {
	// total includes the memory in the balloon, while free and available do not.
	total, free, available int64
}

// balloonPolicy decides the size of the memory balloon.
//
// The balloon is only inflated when the memory is free for a while, and is deflated completely as soon as the guest
// is running out of the rest. The page cache is not taken for unused memory, as reading the files again is slow, and the
// guest does not report whether it is in use.
type balloonPolicy struct {
	size int64
	// touched is the estimated size of the memory that the guest has used since the boot.
	// The rest does not consume the memory of the host, so there is no point in reclaiming it.
	// It is not decreased when the memory is reclaimed, as it is unknown when the host discards the pages.
	touched int64

	// candidate is the smallest size that was possible since quietSince.
	candidate  int64
	quietSince time.Time
}

// next returns the new size of the balloon. actual is the size of the memory that is in the balloon now. It differs
// from the size that was requested before while the guest is still inflating or deflating the balloon.
func (p *balloonPolicy) next(now time.Time, info guestMemory, actual int64) int64 {
	headroom := max(info.total/4, balloonMinHeadroom)
	used := info.total - info.free - actual
	p.touched = max(p.touched, used)
	// The available memory may be less than the free memory, as it does not include the reserve of the kernel.
	if min(info.free, info.available) < headroom/2 {
		p.deflate()
		return p.size
	}
	possible := min(info.free+actual-headroom, p.touched-used)
	if possible < p.size+balloonMinStep {
		p.quietSince = time.Time{}
		return p.size
	}
	if p.quietSince.IsZero() {
		p.quietSince, p.candidate = now, possible
	}
	p.candidate = min(p.candidate, possible)
	if now.Sub(p.quietSince) >= balloonQuietPeriod {
		p.size, p.quietSince = p.candidate&^(1<<20-1), time.Time{}
	}
	return p.size
}

// deflate resets the size to 0.
func (p *balloonPolicy) deflate() {
	p.size, p.quietSince = 0, time.Time{}
}
