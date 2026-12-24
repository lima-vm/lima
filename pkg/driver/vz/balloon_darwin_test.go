//go:build darwin && !no_vz

// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package vz

import (
	"encoding/binary"
	"errors"
	"path/filepath"
	"testing"

	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
)

func TestBalloonPages(t *testing.T) {
	b := newBalloonPages(16384, 1<<20)
	ranges := func(got []hostPageRange, want ...hostPageRange) {
		t.Helper()
		assert.Equal(t, len(got), len(want))
		for i := range want {
			assert.Equal(t, got[i], want[i])
		}
	}
	// A host page is not released until all of its 4 pages are in the balloon
	ranges(b.inflate([]uint32{4, 5, 6}))
	ranges(b.inflate([]uint32{7}), hostPageRange{1, 1})
	ranges(b.inflate([]uint32{7, 4}))
	// Unordered pages are merged into a range
	ranges(b.inflate([]uint32{15, 14, 13, 12, 11, 10, 9, 8, 40, 41, 42, 43}), hostPageRange{2, 2}, hostPageRange{10, 1})
	// A host page is in use when any of its pages is in use. It is reported once.
	ranges(b.deflate([]uint32{9, 8}), hostPageRange{2, 1})
	ranges(b.deflate([]uint32{10, 11}))
	ranges(b.inflate([]uint32{8, 9, 10, 11}), hostPageRange{2, 1})
	// Pages that are not in the balloon
	ranges(b.deflate([]uint32{100}))
	ranges(b.deflate([]uint32{4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 40, 41, 42, 43}), hostPageRange{1, 3}, hostPageRange{10, 1})
	assert.Equal(t, len(b.pages), 0)
	assert.Equal(t, b.size(), int64(0))

	// The host page size is same as the page size of the balloon
	b = newBalloonPages(4096, 2*4096)
	ranges(b.inflate([]uint32{3}), hostPageRange{3, 1})
	ranges(b.deflate([]uint32{3}), hostPageRange{3, 1})

	// The number of the pages is limited to the size of the memory
	ranges(b.inflate([]uint32{5, 1 << 31, 7}), hostPageRange{5, 1}, hostPageRange{1 << 31, 1})
	assert.Equal(t, b.size(), int64(2*4096))
	ranges(b.deflate([]uint32{7}))
	b.reset()
	assert.Equal(t, b.size(), int64(0))
	ranges(b.inflate([]uint32{7}), hostPageRange{7, 1})
}

func TestParseBalloonStats(t *testing.T) {
	stat := func(b []byte, tag uint16, val uint64) []byte {
		return binary.LittleEndian.AppendUint64(binary.LittleEndian.AppendUint16(b, tag), val)
	}
	b := stat(stat(stat(stat(nil, 0, 99), 4, 100), 5, 1000), 6, 600)
	info, ok := parseBalloonStats(b)
	assert.Assert(t, ok)
	assert.Equal(t, info, guestMemory{total: 1000, free: 100, available: 600})

	for _, b := range [][]byte{nil, b[:30], b[:39]} {
		_, ok := parseBalloonStats(b)
		assert.Assert(t, !ok)
	}
}

// fakeBalloonRequest is a request with sequential page numbers.
type fakeBalloonRequest struct {
	size, read, maxRead uint64
	failAt              uint64
}

func (r *fakeBalloonRequest) ReadBuffersByteCount() uint64 { return r.size }

func (r *fakeBalloonRequest) ReadBytesIntoBuffer(buf []byte) error {
	if r.failAt > 0 && r.read >= r.failAt {
		return errors.New("failed")
	}
	for i := 0; i+4 <= len(buf); i += 4 {
		binary.LittleEndian.PutUint32(buf[i:], uint32(r.read/4)+uint32(i/4))
	}
	r.read += uint64(len(buf))
	r.maxRead = max(r.maxRead, uint64(len(buf)))
	return nil
}

func TestReadBalloonRequest(t *testing.T) {
	var buf [balloonReadSize]byte
	for _, size := range []uint64{0, 4, 1024, balloonReadSize, balloonReadSize + 4, 10*balloonReadSize + 1024, 64 << 20} {
		r := &fakeBalloonRequest{size: size}
		var next uint32
		sequential := true
		assert.NilError(t, readBalloonRequest(r, buf[:], func(b []byte) {
			for _, pfn := range parseBalloonPFNs(b) {
				sequential = sequential && pfn == next
				next++
			}
		}))
		assert.Assert(t, sequential)
		assert.Equal(t, r.read, size)
		assert.Equal(t, uint64(next), size/4)
		assert.Assert(t, r.maxRead <= balloonReadSize)
	}

	r := &fakeBalloonRequest{size: 3 * balloonReadSize, failAt: balloonReadSize}
	var chunks int
	assert.ErrorContains(t, readBalloonRequest(r, buf[:], func([]byte) { chunks++ }), "failed")
	assert.Equal(t, chunks, 1)
}

func TestMemoryBalloonRetry(t *testing.T) {
	var (
		requests    []int64
		completions []func(error)
		syncErr     error
		failure     = errors.New("failed")
	)
	b := &memoryBalloon{requestSize: func(bytes int64, completion func(error)) error {
		requests = append(requests, bytes)
		if syncErr != nil {
			return syncErr
		}
		completions = append(completions, completion)
		return nil
	}}
	// update calls updateSize for the size, and returns the number of the new requests
	update := func(size int64) int {
		n := len(requests)
		b.policy.size = size
		b.updateSize()
		return len(requests) - n
	}
	complete := func(err error) {
		completions[0](err)
		completions = completions[1:]
	}

	assert.Equal(t, update(0), 0)
	assert.Equal(t, update(100), 1)
	assert.Equal(t, update(100), 0, "in progress")
	complete(nil)
	assert.Equal(t, update(100), 0, "done")

	// A failure to deflate is retried, although the policy does not change
	assert.Equal(t, update(0), 1)
	complete(failure)
	assert.Equal(t, update(0), 1)
	complete(failure)
	syncErr = failure
	assert.Equal(t, update(0), 1)
	assert.Equal(t, update(0), 1)
	syncErr = nil
	assert.Equal(t, update(0), 1)
	complete(nil)
	assert.Equal(t, update(0), 0)

	// The result of an older request is ignored
	assert.Equal(t, update(100), 1)
	assert.Equal(t, update(200), 1)
	complete(failure)
	assert.Equal(t, update(200), 0)
	complete(nil)
	assert.Equal(t, update(200), 0)
	assert.Equal(t, requests[len(requests)-1], int64(200))
}

func TestMemoryReclaimOption(t *testing.T) {
	for value, expected := range map[string]bool{
		"{}":                               true,
		"{vz: null}":                       true,
		"{vz: {memoryReclaim: null}}":      true,
		"{vz: {memoryReclaim: true}}":      true,
		"{vz: {memoryReclaim: false}}":     false,
		"{vz: {rosetta: {enabled: true}}}": true,
	} {
		var cfg limatype.LimaYAML
		assert.NilError(t, limayaml.Unmarshal([]byte("os: Linux\nvmOpts: "+value), &cfg, "lima.yaml"))
		assert.Equal(t, memoryReclaimEnabled(&cfg), expected, value)
		limayaml.FillDefault(t.Context(), &cfg, &limatype.LimaYAML{}, &limatype.LimaYAML{}, filepath.Join(t.TempDir(), "lima.yaml"), false)
		assert.NilError(t, fillConfig(&cfg))
		assert.Equal(t, memoryReclaimEnabled(&cfg), expected, value)
		if !expected {
			supported, err := memoryBalloonSupported(&cfg)
			assert.NilError(t, err)
			assert.Assert(t, !supported)
		}
	}
}
