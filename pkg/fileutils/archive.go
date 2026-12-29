// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package fileutils

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// maxSymlinkHops limits how many symlinks in the archive are followed to find the file.
const maxSymlinkHops = 8

// ExtractFileFromArchive extracts the file at member in the tar archive (optionally compressed with
// gzip, zstd, or bzip2) to dst. Symlinks in the archive are followed, so member can be a stable
// name such as "opt/kata/share/kata-containers/vmlinux.container".
func ExtractFileFromArchive(dst, archive, member string) error {
	want, err := cleanArchivePath(member)
	if err != nil {
		return err
	}
	// A symlink may point at an entry earlier in the archive, so the archive is read again
	// after following a symlink.
	for range maxSymlinkHops + 1 {
		target, found, err := extractOnce(dst, archive, want)
		if err != nil {
			return err
		}
		if found {
			return nil
		}
		if target == "" {
			return fmt.Errorf("%#q is not found in %#q", member, archive)
		}
		want = target
	}
	return fmt.Errorf("too many symlinks while looking for %#q in %#q", member, archive)
}

// extractOnce reads the archive once, following the symlinks found on the way.
// It returns found=true when the file has been written to dst, or the symlink target to look
// for in the next read.
func extractOnce(dst, archive, want string) (target string, found bool, err error) {
	f, err := os.Open(archive)
	if err != nil {
		return "", false, err
	}
	defer f.Close()
	r, err := decompressedReader(f)
	if err != nil {
		return "", false, fmt.Errorf("failed to read %#q: %w", archive, err)
	}
	defer r.Close()
	tr := tar.NewReader(r)
	for hops := 0; ; {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return target, false, nil
		}
		if err != nil {
			return "", false, fmt.Errorf("failed to read %#q: %w", archive, err)
		}
		name, err := cleanArchivePath(hdr.Name)
		if err != nil || name != want {
			continue
		}
		switch hdr.Typeflag {
		case tar.TypeReg:
			return "", true, writeAtomically(dst, tr)
		case tar.TypeSymlink, tar.TypeLink:
			link := hdr.Linkname
			if hdr.Typeflag == tar.TypeSymlink && !path.IsAbs(link) {
				link = path.Join(path.Dir(name), link)
			}
			if want, err = cleanArchivePath(link); err != nil {
				return "", false, fmt.Errorf("%#q in %#q: %w", hdr.Name, archive, err)
			}
			hops++
			if hops > maxSymlinkHops {
				return "", false, fmt.Errorf("too many symlinks while looking for %#q in %#q", hdr.Name, archive)
			}
			target = want
		default:
			return "", false, fmt.Errorf("%#q in %#q is not a regular file", hdr.Name, archive)
		}
	}
}

// cleanArchivePath normalizes a path in an archive, e.g. "./a/b" to "a/b".
// It rejects paths that leave the root of the archive.
func cleanArchivePath(p string) (string, error) {
	cleaned := path.Clean("/" + strings.TrimPrefix(p, "./"))[1:]
	if cleaned == "" || strings.HasPrefix(path.Clean(p), "../") || path.Clean(p) == ".." {
		return "", fmt.Errorf("invalid path in archive: %#q", p)
	}
	return cleaned, nil
}

func decompressedReader(r io.Reader) (io.ReadCloser, error) {
	br := bufio.NewReader(r)
	magic, err := br.Peek(6)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	switch {
	case bytes.HasPrefix(magic, []byte{0x1f, 0x8b}):
		return gzip.NewReader(br)
	case bytes.HasPrefix(magic, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		d, err := zstd.NewReader(br)
		if err != nil {
			return nil, err
		}
		return d.IOReadCloser(), nil
	case bytes.HasPrefix(magic, []byte("BZh")):
		return io.NopCloser(bzip2.NewReader(br)), nil
	case bytes.HasPrefix(magic, []byte{0xfd, '7', 'z', 'X', 'Z', 0x00}):
		return nil, errors.New("xz-compressed archives are not supported")
	default:
		return io.NopCloser(br), nil
	}
}

// writeAtomically writes r to dst through a temporary file, so that an interrupted
// extraction does not leave a partial file at dst.
func writeAtomically(dst string, r io.Reader) error {
	tmp, err := os.CreateTemp(filepath.Dir(dst), filepath.Base(dst)+".tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, r); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), dst)
}
