// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package fileutils

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/opencontainers/go-digest"
	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/limatype"
)

type tarEntry struct {
	name, linkname, content string
	typeflag                byte
}

func writeArchive(t *testing.T, path string, compress func(io.Writer) io.WriteCloser, entries []tarEntry) {
	t.Helper()
	f, err := os.Create(path)
	assert.NilError(t, err)
	defer f.Close()
	w := compress(f)
	tw := tar.NewWriter(w)
	for _, e := range entries {
		hdr := &tar.Header{Name: e.name, Linkname: e.linkname, Typeflag: e.typeflag, Mode: 0o644, Size: int64(len(e.content))}
		assert.NilError(t, tw.WriteHeader(hdr))
		_, err := io.WriteString(tw, e.content)
		assert.NilError(t, err)
	}
	assert.NilError(t, tw.Close())
	assert.NilError(t, w.Close())
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

func TestExtractFileFromArchive(t *testing.T) {
	entries := []tarEntry{
		{name: "./opt/kata/vmlinux-6.18", content: "kernel", typeflag: tar.TypeReg},
		// The symlink comes after its target, as in the Kata archives.
		{name: "./opt/kata/vmlinux.container", linkname: "vmlinux-6.18", typeflag: tar.TypeSymlink},
		{name: "./opt/kata/dir", typeflag: tar.TypeDir},
	}
	compressors := map[string]func(io.Writer) io.WriteCloser{
		"tar":     func(w io.Writer) io.WriteCloser { return nopWriteCloser{w} },
		"tar.gz":  func(w io.Writer) io.WriteCloser { return gzip.NewWriter(w) },
		"tar.zst": func(w io.Writer) io.WriteCloser { z, _ := zstd.NewWriter(w); return z },
	}
	for ext, compress := range compressors {
		t.Run(ext, func(t *testing.T) {
			dir := t.TempDir()
			archive := filepath.Join(dir, "archive."+ext)
			writeArchive(t, archive, compress, entries)
			for _, member := range []string{"opt/kata/vmlinux-6.18", "opt/kata/vmlinux.container", "./opt/kata/vmlinux.container"} {
				dst := filepath.Join(dir, "kernel")
				assert.NilError(t, ExtractFileFromArchive(dst, archive, member))
				b, err := os.ReadFile(dst)
				assert.NilError(t, err)
				assert.Equal(t, string(b), "kernel", member)
			}
			assert.ErrorContains(t, ExtractFileFromArchive(filepath.Join(dir, "x"), archive, "opt/kata/missing"), "is not found")
			assert.ErrorContains(t, ExtractFileFromArchive(filepath.Join(dir, "x"), archive, "opt/kata/dir"), "not a regular file")
			assert.ErrorContains(t, ExtractFileFromArchive(filepath.Join(dir, "x"), archive, "../etc/passwd"), "invalid path")
		})
	}

	t.Run("xz is not supported", func(t *testing.T) {
		archive := filepath.Join(t.TempDir(), "archive.tar.xz")
		assert.NilError(t, os.WriteFile(archive, []byte{0xfd, '7', 'z', 'X', 'Z', 0x00, 0x00}, 0o644))
		assert.ErrorContains(t, ExtractFileFromArchive(filepath.Join(t.TempDir(), "x"), archive, "a"), "xz")
	})
}

func TestDownloadFileFromArchiveCachesTheExtractedFile(t *testing.T) {
	// os.UserCacheDir() is under HOME on macOS, and XDG_CACHE_HOME on Linux.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))

	archive := filepath.Join(t.TempDir(), "kernel.tar.gz")
	writeArchive(t, archive, func(w io.Writer) io.WriteCloser { return gzip.NewWriter(w) }, []tarEntry{
		{name: "vmlinux", content: "kernel", typeflag: tar.TypeReg},
	})
	b, err := os.ReadFile(archive)
	assert.NilError(t, err)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(b) }))
	defer srv.Close()
	f := limatype.File{Location: srv.URL + "/kernel.tar.gz", Arch: limatype.AARCH64, Digest: digest.FromBytes(b)}

	read := func(path string) string {
		b, err := os.ReadFile(path)
		assert.NilError(t, err)
		return string(b)
	}
	dir := t.TempDir()
	assert.NilError(t, DownloadFileFromArchive(t.Context(), filepath.Join(dir, "kernel1"), f, "vmlinux", "the kernel", limatype.AARCH64))
	assert.Equal(t, read(filepath.Join(dir, "kernel1")), "kernel")

	cachedArchive, err := CachedFile(f)
	assert.NilError(t, err)
	extracted := filepath.Join(filepath.Dir(cachedArchive), "extracted", fmt.Sprintf("%x", sha256.Sum256([]byte("vmlinux"))))
	assert.Equal(t, read(extracted), "kernel")

	// The next instance gets the cached file without reading the archive.
	assert.NilError(t, os.WriteFile(extracted, []byte("cached"), 0o644))
	future := time.Now().Add(time.Hour)
	assert.NilError(t, os.Chtimes(extracted, future, future))
	assert.NilError(t, DownloadFileFromArchive(t.Context(), filepath.Join(dir, "kernel2"), f, "vmlinux", "the kernel", limatype.AARCH64))
	assert.Equal(t, read(filepath.Join(dir, "kernel2")), "cached")

	// The file is extracted again when the archive in the cache is newer.
	later := future.Add(time.Hour)
	assert.NilError(t, os.Chtimes(cachedArchive, later, later))
	assert.NilError(t, DownloadFileFromArchive(t.Context(), filepath.Join(dir, "kernel3"), f, "vmlinux", "the kernel", limatype.AARCH64))
	assert.Equal(t, read(filepath.Join(dir, "kernel3")), "kernel")
}
