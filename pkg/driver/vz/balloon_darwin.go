//go:build darwin && !no_vz

// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package vz

import (
	"encoding/binary"
	"runtime"
	"slices"
	"time"
	"unsafe"

	"github.com/Code-Hex/vz/v4"
	"github.com/coreos/go-semver/semver"
	"github.com/docker/go-units"
	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"

	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
	"github.com/lima-vm/lima/v2/pkg/osutil"
)

const (
	virtioDeviceIDBalloon = 5
	// VIRTIO_BALLOON_F_MUST_TELL_HOST, VIRTIO_BALLOON_F_STATS_VQ, and VIRTIO_BALLOON_F_DEFLATE_ON_OOM.
	virtioBalloonFeatures = 1<<0 | 1<<1 | 1<<2

	balloonInflateQueue = 0
	balloonDeflateQueue = 1
	balloonStatsQueue   = 2

	// VIRTIO_BALLOON_S_MEMFREE, VIRTIO_BALLOON_S_MEMTOT, and VIRTIO_BALLOON_S_AVAIL.
	balloonStatFree      = 4
	balloonStatTotal     = 5
	balloonStatAvailable = 6

	// balloonStatsInterval is short, as the guest may need the memory in the balloon at any time, and as
	// the memory that is used only for a few seconds has to be noticed too.
	balloonStatsInterval = time.Second
	// balloonStatsTimeout is the time after which the guest is assumed to be too busy to respond.
	balloonStatsTimeout = 3 * time.Second

	// balloonPageSize is the page size of the balloon protocol. It does not depend on the guest kernel.
	balloonPageSize = 4096

	// balloonReadSize is the size of the buffer for reading the requests. It is a multiple of the size of a page number.
	// A request of Linux has up to 256 page numbers (1 KiB), but the guest may send a request of any size.
	balloonReadSize = 4096

	// balloonSizeUnknown is the size of the balloon after a failure to set it.
	balloonSizeUnknown = -1
)

// hostPageRange is a range of host pages, in units of the host page size.
type hostPageRange struct {
	start, count uint64
}

// balloonPages tracks the pages in the balloon. A host page can be released only when all of the
// balloon pages in it are in the balloon.
type balloonPages struct {
	perHostPage uint64
	pages       map[uint64]uint64 // host page -> bitmap of the balloon pages
	// count is the number of the balloon pages. It is limited, as the guest may send arbitrary page numbers.
	count, limit int64
}

// newBalloonPages returns balloonPages for a guest with the size of memory in bytes.
func newBalloonPages(hostPageSize int, memory int64) *balloonPages {
	return &balloonPages{
		perHostPage: uint64(hostPageSize / balloonPageSize),
		pages:       make(map[uint64]uint64),
		limit:       memory / balloonPageSize,
	}
}

// size returns the size of the memory in the balloon, in bytes.
func (b *balloonPages) size() int64 {
	return b.count * balloonPageSize
}

func (b *balloonPages) reset() {
	clear(b.pages)
	b.count = 0
}

func (b *balloonPages) full() uint64 {
	return 1<<b.perHostPage - 1
}

// inflate adds the pages, and returns the host pages that became completely unused.
func (b *balloonPages) inflate(pfns []uint32) []hostPageRange {
	var res []uint64
	for _, pfn := range pfns {
		host, bit := uint64(pfn)/b.perHostPage, uint64(1)<<(uint64(pfn)%b.perHostPage)
		old := b.pages[host]
		if old&bit != 0 || b.count >= b.limit {
			continue
		}
		b.pages[host] = old | bit
		b.count++
		if old|bit == b.full() {
			res = append(res, host)
		}
	}
	return hostPageRanges(res)
}

// deflate removes the pages, and returns the host pages that are not completely unused anymore.
func (b *balloonPages) deflate(pfns []uint32) []hostPageRange {
	var res []uint64
	for _, pfn := range pfns {
		host, bit := uint64(pfn)/b.perHostPage, uint64(1)<<(uint64(pfn)%b.perHostPage)
		old := b.pages[host]
		if old&bit == 0 {
			continue
		}
		b.count--
		if old == b.full() {
			res = append(res, host)
		}
		if old&^bit == 0 {
			delete(b.pages, host)
		} else {
			b.pages[host] = old &^ bit
		}
	}
	return hostPageRanges(res)
}

func hostPageRanges(pages []uint64) []hostPageRange {
	slices.Sort(pages)
	var res []hostPageRange
	for _, p := range pages {
		if n := len(res); n > 0 && res[n-1].start+res[n-1].count == p {
			res[n-1].count++
		} else {
			res = append(res, hostPageRange{start: p, count: 1})
		}
	}
	return res
}

// parseBalloonStats parses an array of struct virtio_balloon_stat { __le16 tag; __le64 val; } (packed).
func parseBalloonStats(b []byte) (guestMemory, bool) {
	var info guestMemory
	fields := map[uint16]*int64{
		balloonStatFree:      &info.free,
		balloonStatTotal:     &info.total,
		balloonStatAvailable: &info.available,
	}
	for ; len(b) >= 10; b = b[10:] {
		tag := binary.LittleEndian.Uint16(b)
		if dst, ok := fields[tag]; ok {
			*dst = int64(binary.LittleEndian.Uint64(b[2:]))
			delete(fields, tag)
		}
	}
	return info, len(fields) == 0
}

// balloonRequest is implemented by *vz.VirtioQueueElement.
type balloonRequest interface {
	ReadBuffersByteCount() uint64
	ReadBytesIntoBuffer(buffer []byte) error
}

// readBalloonRequest calls f for each chunk of the request, up to the size of buf.
// The chunk is only valid until f returns.
func readBalloonRequest(r balloonRequest, buf []byte, f func([]byte)) error {
	for remaining := r.ReadBuffersByteCount(); remaining > 0; {
		chunk := buf[:min(remaining, uint64(len(buf)))]
		if err := r.ReadBytesIntoBuffer(chunk); err != nil {
			return err
		}
		f(chunk)
		remaining -= uint64(len(chunk))
	}
	return nil
}

// parseBalloonPFNs parses an array of __le32 page numbers.
func parseBalloonPFNs(b []byte) []uint32 {
	pfns := make([]uint32, len(b)/4)
	for i := range pfns {
		pfns[i] = binary.LittleEndian.Uint32(b[i*4:])
	}
	return pfns
}

// memoryBalloon is a virtio-balloon device that returns the memory that the guest has used and does not need
// anymore to the host. The balloon is controlled by balloonPolicy, using the statistics from the guest kernel.
//
// It is used instead of the balloon device of Virtualization.framework, because macOS (27.3.1) does not discard the
// pages in the latter: they are compressed or swapped out when the host is running out of memory.
//
// The guest must not reuse a page before the device has processed the request to deflate it, so the pages
// that are in use are never discarded.
//
// The fields are only accessed on the device queue, which also calls the methods of vz.CustomVirtioDeviceDelegate.
type memoryBalloon struct {
	// provider has to be kept while the VM is running.
	provider *vz.CustomVirtioDeviceDelegateProvider

	device *vz.CustomVirtioDevice
	pages  *balloonPages
	policy balloonPolicy
	// buf is used for reading the requests of the guest.
	buf [balloonReadSize]byte

	// requestSize requests the guest to change the size of the balloon. completion is called on the device queue.
	requestSize func(bytes int64, completion func(error)) error
	// requested is the last size that was requested, or balloonSizeUnknown when that has failed.
	requested int64
	// requests is the number of the requested sizes, so that the result of an older request can be ignored.
	requests int

	// mapped is whether the guest memory was mapped since the last reset.
	mapped bool

	// timer is either for requesting the next statistics, or for the timeout of the request.
	timer *time.Timer
	// generation is incremented when the timer is replaced, so that an expired timer can be ignored.
	generation int
}

var _ vz.CustomVirtioDeviceDelegate = (*memoryBalloon)(nil)

// memoryReclaimEnabled returns the value of vmOpts.vz.memoryReclaim.
func memoryReclaimEnabled(cfg *limatype.LimaYAML) bool {
	var vzOpts limatype.VZOpts
	if err := limayaml.Convert(cfg.VMOpts[limatype.VZ], &vzOpts, "vmOpts.vz"); err != nil {
		logrus.WithError(err).Warnf("Couldn't convert %#q", cfg.VMOpts[limatype.VZ])
	}
	return vzOpts.MemoryReclaim == nil || *vzOpts.MemoryReclaim
}

// memoryBalloonSupported returns whether memoryBalloon can be used on this host, for the guest.
// The balloon of Virtualization.framework is used otherwise.
func memoryBalloonSupported(cfg *limatype.LimaYAML) (bool, error) {
	if cfg.OS == nil || *cfg.OS != limatype.LINUX || !memoryReclaimEnabled(cfg) {
		return false, nil
	}
	macOSProductVersion, err := osutil.ProductVersion()
	if err != nil {
		return false, err
	}
	return !macOSProductVersion.LessThan(*semver.New("27.0.0")), nil
}

// newMemoryBalloon returns the balloon for a guest with the size of memory in bytes.
// It fails when Lima was built with the SDK of macOS 26 or older.
func newMemoryBalloon(memory int64) (*memoryBalloon, *vz.CustomVirtioDeviceConfiguration, error) {
	b := &memoryBalloon{pages: newBalloonPages(unix.Getpagesize(), memory)}
	provider, err := vz.NewCustomVirtioDeviceDelegateProvider(b)
	if err != nil {
		return nil, nil, err
	}
	b.provider = provider
	specific, err := memoryBalloonConfig(0)
	if err != nil {
		return nil, nil, err
	}
	const pciClassOther, pciSubclassOther = 0xff, 0x00
	config, err := vz.NewCustomVirtioDeviceConfiguration(virtioDeviceIDBalloon, pciClassOther, pciSubclassOther, 3,
		vz.WithCustomVirtioProvider(provider),
		vz.WithCustomVirtioDeviceSpecificConfiguration(specific),
		// Mandatory, as discarding pages is not safe without VIRTIO_BALLOON_F_MUST_TELL_HOST.
		vz.WithCustomVirtioMandatoryFeatures(vz.VirtioFeatureSet{Subset0: virtioBalloonFeatures}))
	if err != nil {
		return nil, nil, err
	}
	return b, config, nil
}

// memoryBalloonConfig returns struct virtio_balloon_config { __le32 num_pages; __le32 actual; } .
func memoryBalloonConfig(bytes int64) (*vz.VirtioDeviceSpecificConfiguration, error) {
	return vz.NewVirtioDeviceSpecificConfiguration(binary.LittleEndian.AppendUint64(nil, uint64(uint32(bytes/balloonPageSize))))
}

func (b *memoryBalloon) setSize(bytes int64) {
	retrying := b.requested == balloonSizeUnknown
	b.requested = bytes
	b.requests++
	request := b.requests
	completion := func(err error) {
		switch {
		case b.requests != request:
			// The size was changed again
		case err != nil:
			b.requested = balloonSizeUnknown
			level := logrus.WarnLevel
			if retrying {
				level = logrus.DebugLevel
			}
			logrus.WithError(err).Log(level, "Failed to set the size of the memory balloon, retrying")
		case bytes > 0:
			logrus.Infof("Memory balloon: reclaiming %s of unused memory from the guest", units.BytesSize(float64(bytes)))
		default:
			logrus.Info("Memory balloon: the guest can use all of its memory again")
		}
	}
	if err := b.requestSize(bytes, completion); err != nil {
		completion(err)
	}
}

// updateSize sets the size to the one of the policy, unless it was already requested successfully.
// It is called periodically, so a failure is retried.
func (b *memoryBalloon) updateSize() {
	if b.policy.size != b.requested {
		b.setSize(b.policy.size)
	}
}

// after calls f on the device queue, unless stopTimer or after is called before that.
func (b *memoryBalloon) after(ctx vz.CustomVirtioContext, d time.Duration, f func()) {
	b.stopTimer()
	generation := b.generation
	b.timer = time.AfterFunc(d, func() {
		_ = ctx.RunOnDeviceQueue(func() error {
			if b.generation == generation {
				f()
			}
			return nil
		})
	})
}

func (b *memoryBalloon) stopTimer() {
	b.generation++
	if b.timer != nil {
		b.timer.Stop()
	}
}

// handleStats handles the statistics. The guest sends the next statistics when the element is returned.
func (b *memoryBalloon) handleStats(ctx vz.CustomVirtioContext, e *vz.VirtioQueueElement, data []byte) {
	if info, ok := parseBalloonStats(data); ok {
		logrus.Tracef("The statistics of the memory balloon: %+v", info)
		b.policy.next(time.Now(), info, b.pages.size())
	} else {
		logrus.Debug("The statistics of the memory balloon lack the required fields")
	}
	b.updateSize()
	b.after(ctx, balloonStatsInterval, func() {
		if err := e.ReturnToQueue(); err != nil {
			logrus.WithError(err).Debug("Failed to request the statistics of the memory balloon")
		}
		b.waitForStats(ctx)
	})
}

// waitForStats deflates the balloon when the guest does not send the statistics in time.
func (b *memoryBalloon) waitForStats(ctx vz.CustomVirtioContext) {
	b.after(ctx, balloonStatsTimeout, func() {
		b.policy.deflate()
		b.updateSize()
		b.waitForStats(ctx)
	})
}

// advise calls madvise for the ranges.
//
// The advice has to be given for each page separately. macOS (27.3.1) accepts the advice for a larger range of the guest
// memory too, but then compresses the pages instead of discarding them.
func (b *memoryBalloon) advise(ranges []hostPageRange, advice int) {
	pageSize := uint64(unix.Getpagesize())
	for _, r := range ranges {
		// The mapping is invalidated on reboot, so it is not kept.
		b.mapped = true
		m := b.device.GuestMemoryMapping(r.start*pageSize, r.count*pageSize)
		if m == nil {
			logrus.Debugf("The memory balloon has invalid pages: %+v", r)
			continue
		}
		for page := range slices.Chunk(unsafe.Slice((*byte)(m.MutableBytes()), m.Length()), int(pageSize)) {
			if err := unix.Madvise(page, advice); err != nil {
				logrus.WithError(err).Debugf("Failed to advise the pages in the memory balloon: %+v", r)
				break
			}
		}
		runtime.KeepAlive(m)
	}
}

// DidCreateDevice implements vz.CustomVirtioDeviceDelegate.
func (b *memoryBalloon) DidCreateDevice(_ vz.CustomVirtioContext, device *vz.CustomVirtioDevice) {
	b.device = device
	b.requestSize = func(bytes int64, completion func(error)) error {
		config, err := memoryBalloonConfig(bytes)
		if err != nil {
			return err
		}
		return device.UpdateDeviceSpecificConfiguration(config, completion)
	}
}

// DidReceiveNotificationForQueue implements vz.CustomVirtioDeviceDelegate.
func (b *memoryBalloon) DidReceiveNotificationForQueue(ctx vz.CustomVirtioContext, _ *vz.CustomVirtioDevice, queue *vz.VirtioQueue) {
	for e := range queue.Elements() {
		if queue.QueueIndex() == balloonStatsQueue {
			// The statistics are much smaller than the buffer (about 16 fields of 10 bytes on Linux). The rest is ignored.
			stats := b.buf[:min(e.ReadBuffersByteCount(), balloonReadSize)]
			if err := e.ReadBytesIntoBuffer(stats); err != nil {
				logrus.WithError(err).Debug("Failed to read the statistics of the memory balloon")
				stats = nil
			}
			b.handleStats(ctx, e, stats)
			continue
		}
		if err := readBalloonRequest(e, b.buf[:], func(chunk []byte) {
			switch pfns := parseBalloonPFNs(chunk); queue.QueueIndex() {
			case balloonInflateQueue:
				b.advise(b.pages.inflate(pfns), unix.MADV_FREE_REUSABLE)
			case balloonDeflateQueue:
				b.advise(b.pages.deflate(pfns), unix.MADV_FREE_REUSE)
			}
		}); err != nil {
			logrus.WithError(err).Debug("Failed to read the request of the memory balloon")
		}
		// The guest can reuse the deflated pages after this.
		if err := e.ReturnToQueue(); err != nil {
			logrus.WithError(err).Debug("Failed to respond to the memory balloon")
		}
	}
}

// WillReset implements vz.CustomVirtioDeviceDelegate.
func (b *memoryBalloon) WillReset(vz.CustomVirtioContext, *vz.CustomVirtioDevice) {
	b.stopTimer()
	if b.requested != 0 {
		// Do not inflate the balloon while the guest is booting again.
		b.setSize(0)
	}
	b.policy = balloonPolicy{}
	b.pages.reset()
	if !b.mapped {
		return
	}
	b.mapped = false
	// Each vz.GuestMemoryMapping keeps the whole memory of the guest before the reboot, and is only released by the
	// garbage collector.
	go runtime.GC()
}

// DidAcceptDriverOK implements vz.CustomVirtioDeviceDelegate.
func (b *memoryBalloon) DidAcceptDriverOK(ctx vz.CustomVirtioContext, device *vz.CustomVirtioDevice) {
	// Linux sends the first statistics before it sets DRIVER_OK, and the device is not notified of them.
	if queue := device.QueueAtIndex(balloonStatsQueue); queue != nil {
		b.DidReceiveNotificationForQueue(ctx, device, queue)
	}
}

// WillStop implements vz.CustomVirtioDeviceDelegate.
func (b *memoryBalloon) WillStop(vz.CustomVirtioContext, *vz.CustomVirtioDevice) {
	b.stopTimer()
}

// WillPause implements vz.CustomVirtioDeviceDelegate.
func (b *memoryBalloon) WillPause(vz.CustomVirtioContext, *vz.CustomVirtioDevice) {}

// WillResume implements vz.CustomVirtioDeviceDelegate.
func (b *memoryBalloon) WillResume(vz.CustomVirtioContext, *vz.CustomVirtioDevice) {}
