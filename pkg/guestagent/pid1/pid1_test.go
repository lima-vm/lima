// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package pid1

import (
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"gotest.tools/v3/assert"
)

type parsedEntry struct {
	mode uint32
	data string
}

// parseCPIO parses a "newc" cpio archive, as the kernel does when it unpacks an initrd.
func parseCPIO(t *testing.T, b []byte) map[string]parsedEntry {
	t.Helper()
	entries := make(map[string]parsedEntry)
	align := func(n int) int { return (n + 3) &^ 3 }
	for off := 0; ; {
		assert.Equal(t, string(b[off:off+6]), "070701", "bad magic at offset %d", off)
		field := func(i int) int {
			v, err := strconv.ParseUint(string(b[off+6+8*i:off+14+8*i]), 16, 32)
			assert.NilError(t, err)
			return int(v)
		}
		mode, fileSize, nameSize := field(1), field(6), field(11)
		name := string(b[off+110 : off+110+nameSize-1])
		dataOff := align(off + 110 + nameSize)
		if name == "TRAILER!!!" {
			return entries
		}
		entries[name] = parsedEntry{mode: uint32(mode), data: string(b[dataOff : dataOff+fileSize])}
		off = align(dataOff + fileSize)
	}
}

func TestWriteInitrd(t *testing.T) {
	dir := t.TempDir()
	// An odd size checks the 4-byte padding.
	const agent = "fake guest agent!"
	gzPath := filepath.Join(dir, "lima-guestagent.Linux-aarch64.gz")
	f, err := os.Create(gzPath)
	assert.NilError(t, err)
	gz := gzip.NewWriter(f)
	_, err = io.WriteString(gz, agent)
	assert.NilError(t, err)
	assert.NilError(t, gz.Close())
	assert.NilError(t, f.Close())

	dst := filepath.Join(dir, "initrd")
	assert.NilError(t, WriteInitrd(dst, gzPath))
	b, err := os.ReadFile(dst)
	assert.NilError(t, err)
	entries := parseCPIO(t, b)

	assert.Equal(t, entries["init"].data, agent)
	assert.Equal(t, entries["init"].mode, uint32(cpioRegular|0o755))
	assert.Equal(t, entries["dev/console"].mode, uint32(cpioCharDev|0o600))
	assert.Equal(t, entries["etc/passwd"].data, "root:x:0:0:root:/root:/bin/sh\n")
	assert.Assert(t, IsGeneratedInitrd(dst))
}

func TestIsGeneratedInitrd(t *testing.T) {
	dir := t.TempDir()
	other := filepath.Join(dir, "other")
	// An uncompressed initrd of another origin, and a file shorter than the marker
	for _, content := range []string{"070701" + strings.Repeat("0", 200), "short"} {
		assert.NilError(t, os.WriteFile(other, []byte(content), 0o644))
		assert.Assert(t, !IsGeneratedInitrd(other))
	}
	assert.Assert(t, !IsGeneratedInitrd(filepath.Join(dir, "missing")))
}

func TestEnsureInitrd(t *testing.T) {
	dir := t.TempDir()
	agent := filepath.Join(dir, "lima-guestagent")
	dst := filepath.Join(dir, "initrd")
	assert.NilError(t, os.WriteFile(agent, []byte("v1"), 0o755))
	assert.NilError(t, EnsureInitrd(dst, agent))

	// A newer guest agent binary is written to the initrd again.
	assert.NilError(t, os.WriteFile(agent, []byte("v2"), 0o755))
	future := time.Now().Add(time.Hour)
	assert.NilError(t, os.Chtimes(agent, future, future))
	assert.NilError(t, EnsureInitrd(dst, agent))
	b, err := os.ReadFile(dst)
	assert.NilError(t, err)
	assert.Equal(t, parseCPIO(t, b)["init"].data, "v2")

	// A generated initrd newer than the guest agent binary is kept.
	assert.NilError(t, os.WriteFile(agent, []byte("v3"), 0o755))
	assert.NilError(t, os.Chtimes(agent, time.Now(), time.Now()))
	later := future.Add(time.Hour)
	assert.NilError(t, os.Chtimes(dst, later, later))
	assert.NilError(t, EnsureInitrd(dst, agent))
	b, err = os.ReadFile(dst)
	assert.NilError(t, err)
	assert.Equal(t, parseCPIO(t, b)["init"].data, "v2")

	// An initrd of another origin (e.g., images[].initrd) is replaced, even when it is newer.
	assert.NilError(t, os.WriteFile(dst, []byte("from images[].initrd"), 0o644))
	assert.NilError(t, os.Chtimes(dst, later, later))
	assert.NilError(t, EnsureInitrd(dst, agent))
	b, err = os.ReadFile(dst)
	assert.NilError(t, err)
	assert.Equal(t, parseCPIO(t, b)["init"].data, "v3")
}

func TestEnsureInitrdFromCache(t *testing.T) {
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache")
	agent := filepath.Join(dir, "lima-guestagent")
	assert.NilError(t, os.WriteFile(agent, []byte("v1"), 0o755))
	initrd := func(path string) string {
		b, err := os.ReadFile(path)
		assert.NilError(t, err)
		return parseCPIO(t, b)["init"].data
	}

	// The initrd is written to the cache once, and copied to each instance.
	dst1, dst2 := filepath.Join(dir, "inst1-initrd"), filepath.Join(dir, "inst2-initrd")
	assert.NilError(t, EnsureInitrdFromCache(dst1, agent, cacheDir))
	cached, err := filepath.Glob(filepath.Join(cacheDir, "*"))
	assert.NilError(t, err)
	assert.Equal(t, len(cached), 1)
	cachedStat, err := os.Stat(cached[0])
	assert.NilError(t, err)
	assert.NilError(t, EnsureInitrdFromCache(dst2, agent, cacheDir))
	cachedStat2, err := os.Stat(cached[0])
	assert.NilError(t, err)
	assert.Equal(t, cachedStat2.ModTime(), cachedStat.ModTime(), "the cached initrd must not be written again")
	assert.Equal(t, initrd(dst1), "v1")
	assert.Equal(t, initrd(dst2), "v1")

	// A new guest agent binary gets an initrd of its own in the cache.
	assert.NilError(t, os.WriteFile(agent, []byte("v2"), 0o755))
	future := time.Now().Add(time.Hour)
	assert.NilError(t, os.Chtimes(agent, future, future))
	assert.NilError(t, EnsureInitrdFromCache(dst1, agent, cacheDir))
	assert.Equal(t, initrd(dst1), "v2")
	cached, err = filepath.Glob(filepath.Join(cacheDir, "*"))
	assert.NilError(t, err)
	assert.Equal(t, len(cached), 2)
}

// fakeInit serves one connection of the control protocol with the given reply.
func fakeInit(t *testing.T, wantCmd, reply string) DialFunc {
	return func() (net.Conn, error) {
		host, guest := net.Pipe()
		go func() {
			defer guest.Close()
			line, err := bufio.NewReader(guest).ReadString('\n')
			if err != nil || line != wantCmd+"\n" {
				t.Errorf("unexpected command %q (%v)", line, err)
				return
			}
			_, _ = io.WriteString(guest, reply+"\n")
		}()
		return host, nil
	}
}

func TestWaitReady(t *testing.T) {
	t.Run("retries until the init listens", func(t *testing.T) {
		failures := 2
		ready := fakeInit(t, CmdReady, "iid-1")
		iid, err := WaitReady(t.Context(), func() (net.Conn, error) {
			if failures > 0 {
				failures--
				return nil, errors.New("connection reset by peer")
			}
			return ready()
		})
		assert.NilError(t, err)
		assert.Equal(t, iid, "iid-1")
	})

	t.Run("stops when the context is done", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		_, err := WaitReady(ctx, func() (net.Conn, error) { return nil, errors.New("connection reset by peer") })
		assert.ErrorIs(t, err, context.DeadlineExceeded)
	})
}

func TestPoweroff(t *testing.T) {
	assert.NilError(t, Poweroff(t.Context(), fakeInit(t, CmdPoweroff, "ok")))
	assert.ErrorContains(t, Poweroff(t.Context(), fakeInit(t, CmdPoweroff, "error: busy")), "busy")
}
