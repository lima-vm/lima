// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package pid1

import (
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/containerd/continuity/fs"
)

// initrdMarker is the first entry of the initrd written by WriteInitrd, so that IsGeneratedInitrd
// can tell it from the initrd of images[].initrd, which is written to the same file name.
const initrdMarker = ".lima-generated-initrd"

// EnsureInitrd writes the initrd with WriteInitrd, unless dst is an initrd written by WriteInitrd
// that is newer than guestAgentBinary.
func EnsureInitrd(dst, guestAgentBinary string) error {
	if isUpToDate(dst, guestAgentBinary) {
		return nil
	}
	return WriteInitrd(dst, guestAgentBinary)
}

// EnsureInitrdFromCache is like EnsureInitrd, but writes the initrd once to cacheDir and clones it to dst,
// so that a new instance does not spend time on decompressing and writing the guest agent binary.
// On APFS, the clone takes no time and no space.
func EnsureInitrdFromCache(dst, guestAgentBinary, cacheDir string) error {
	if isUpToDate(dst, guestAgentBinary) {
		return nil
	}
	st, err := os.Stat(guestAgentBinary)
	if err != nil {
		return err
	}
	key := sha256.Sum256(fmt.Appendf(nil, "%s\x00%d\x00%d", guestAgentBinary, st.Size(), st.ModTime().UnixNano()))
	cached := filepath.Join(cacheDir, hex.EncodeToString(key[:]))
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return err
	}
	if err := EnsureInitrd(cached, guestAgentBinary); err != nil {
		return err
	}
	tmp := dst + ".tmp"
	_ = os.Remove(tmp)
	// continuity attempts clonefile.
	if err := fs.CopyFile(tmp, cached); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

func isUpToDate(dst, guestAgentBinary string) bool {
	dstStat, err := os.Stat(dst)
	if err != nil || !IsGeneratedInitrd(dst) {
		return false
	}
	srcStat, err := os.Stat(guestAgentBinary)
	return err == nil && dstStat.ModTime().After(srcStat.ModTime())
}

// IsGeneratedInitrd reports whether path is an initrd written by WriteInitrd.
func IsGeneratedInitrd(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	want := cpioHeader(1, cpioEntry{name: initrdMarker, mode: cpioRegular | 0o444}) + initrdMarker + "\x00"
	got := make([]byte, len(want))
	if _, err := io.ReadFull(f, got); err != nil {
		return false
	}
	return string(got) == want
}

// WriteInitrd writes an initrd to dst that runs guestAgentBinary (optionally gzipped) as /init.
//
// The initrd is an uncompressed cpio archive in the "newc" format, which the kernel unpacks
// without spending time on decompression.
func WriteInitrd(dst, guestAgentBinary string) error {
	initBinary, err := readMaybeGzipped(guestAgentBinary)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), filepath.Base(dst)+".tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	w := bufio.NewWriter(tmp)
	entries := []cpioEntry{
		{name: initrdMarker, mode: cpioRegular | 0o444},
		{name: "dev", mode: cpioDir | 0o755},
		// The kernel opens /dev/console in the initrd for the stdio of the init.
		{name: "dev/console", mode: cpioCharDev | 0o600, rdevMajor: 5, rdevMinor: 1},
		// The guest agent looks up the current user when it starts (pkg/osutil).
		{name: "etc", mode: cpioDir | 0o755},
		{name: "etc/passwd", mode: cpioRegular | 0o644, data: []byte("root:x:0:0:root:/root:/bin/sh\n")},
		{name: "init", mode: cpioRegular | 0o755, data: initBinary},
	}
	for i, e := range entries {
		if err := writeCPIOEntry(w, uint32(i+1), e); err != nil {
			tmp.Close()
			return err
		}
	}
	if err := writeCPIOEntry(w, 0, cpioEntry{name: "TRAILER!!!"}); err != nil {
		tmp.Close()
		return err
	}
	if err := w.Flush(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}

func readMaybeGzipped(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var r io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		r = gz
	}
	return io.ReadAll(r)
}

const (
	cpioRegular = 0o100000
	cpioDir     = 0o040000
	cpioCharDev = 0o020000
)

type cpioEntry struct {
	name                 string
	mode                 uint32
	rdevMajor, rdevMinor uint32
	data                 []byte
}

// writeCPIOEntry writes an entry in the "newc" format: a 110-byte ASCII header,
// the NUL-terminated name, and the data, each padded to a multiple of 4 bytes.
func writeCPIOEntry(w io.Writer, ino uint32, e cpioEntry) error {
	nameSize := len(e.name) + 1
	header := cpioHeader(ino, e)
	if _, err := io.WriteString(w, header+e.name+"\x00"); err != nil {
		return err
	}
	if err := writePadding(w, len(header)+nameSize); err != nil {
		return err
	}
	if _, err := w.Write(e.data); err != nil {
		return err
	}
	return writePadding(w, len(e.data))
}

func cpioHeader(ino uint32, e cpioEntry) string {
	nlink := uint32(1)
	if e.mode&cpioDir != 0 {
		nlink = 2
	}
	return fmt.Sprintf("070701%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X%08X",
		ino, e.mode, 0, 0, nlink, 0, len(e.data), 0, 0, e.rdevMajor, e.rdevMinor, len(e.name)+1, 0)
}

func writePadding(w io.Writer, n int) error {
	_, err := w.Write(make([]byte, (4-n%4)%4))
	return err
}
