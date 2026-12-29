// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package fileutils

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/containerd/continuity/fs"
	"github.com/sirupsen/logrus"

	"github.com/lima-vm/lima/v2/pkg/downloader"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/localpathutil"
)

// ErrSkipped is returned when the downloader did not attempt to download the specified file.
var ErrSkipped = errors.New("skipped to download")

// DownloadFile downloads a file to the cache, optionally copying it to the destination. Returns path in cache.
func DownloadFile(ctx context.Context, dest string, f limatype.File, decompress bool, description string, expectedArch limatype.Arch, supportedImageFormats []string) (string, error) {
	if f.Arch != expectedArch {
		return "", fmt.Errorf("%w: %#q: unsupported arch: %#q", ErrSkipped, f.Location, f.Arch)
	}
	fields := logrus.Fields{"location": f.Location, "arch": f.Arch, "digest": f.Digest}
	logrus.WithFields(fields).Infof("Attempting to download %s", description)
	opts := []downloader.Opt{
		downloader.WithCache(),
		downloader.WithDecompress(decompress),
		downloader.WithDescription(fmt.Sprintf("%s (%s)", description, path.Base(f.Location))),
		downloader.WithExpectedDigest(f.Digest),
	}
	if len(supportedImageFormats) > 0 {
		opts = append(opts, downloader.WithImageFormats(supportedImageFormats))
	}

	res, err := downloader.Download(ctx, dest, f.Location, opts...)
	if err != nil {
		return "", fmt.Errorf("failed to download %#q: %w", f.Location, err)
	}
	logrus.Debugf("res.ValidatedDigest=%v", res.ValidatedDigest)
	switch res.Status {
	case downloader.StatusDownloaded:
		logrus.Infof("Downloaded %s from %#q", description, f.Location)
	case downloader.StatusUsedCache:
		logrus.Infof("Using cache %#q", res.CachePath)
	default:
		logrus.Warnf("Unexpected result from downloader.Download(): %+v", res)
	}
	return res.CachePath, nil
}

// CachedFile checks if a file is in the cache, validating the digest if it is available. Returns path in cache.
func CachedFile(f limatype.File) (string, error) {
	res, err := downloader.Cached(f.Location,
		downloader.WithCache(),
		downloader.WithExpectedDigest(f.Digest))
	if err != nil {
		return "", fmt.Errorf("cache did not contain %#q: %w", f.Location, err)
	}
	return res.CachePath, nil
}

// Errors compose multiple into a single error.
// Errors filters out ErrSkipped.
func Errors(errs []error) error {
	var finalErr error
	for _, err := range errs {
		if errors.Is(err, ErrSkipped) {
			logrus.Debug(err)
		} else {
			finalErr = errors.Join(finalErr, err)
		}
	}
	if len(errs) > 0 && finalErr == nil {
		// errs only contains ErrSkipped
		finalErr = fmt.Errorf("%v", errs)
	}
	return finalErr
}

// DownloadFileFromArchive downloads the archive at f.Location to the cache (f.Digest is the digest of
// the archive), and extracts the file at member in the archive to dest. It does nothing when dest exists.
func DownloadFileFromArchive(ctx context.Context, dest string, f limatype.File, member, description string, expectedArch limatype.Arch) error {
	if _, err := os.Stat(dest); err == nil {
		logrus.Debugf("file %#q already exists, skipping extracting %#q from %#q", dest, member, f.Location)
		return nil
	}
	archive, err := DownloadFile(ctx, "", f, false, description+" archive", expectedArch, nil)
	if err != nil {
		return err
	}
	// Local archives are not copied to the cache.
	if archive == "" && downloader.IsLocal(f.Location) {
		if archive, err = localpathutil.Expand(strings.TrimPrefix(f.Location, "file://")); err != nil {
			return err
		}
		if err := ExtractFileFromArchive(dest, archive, member); err != nil {
			return fmt.Errorf("failed to extract %s: %w", description, err)
		}
		logrus.Infof("Extracted %s %#q from %#q", description, member, f.Location)
		return nil
	}
	// The extracted file is cached next to the archive, as extracting it takes time
	// (e.g., the whole archive is read again when member is a symlink to an earlier entry).
	extracted := filepath.Join(filepath.Dir(archive), "extracted", fmt.Sprintf("%x", sha256.Sum256([]byte(member))))
	if !isNewer(extracted, archive) {
		if err := os.MkdirAll(filepath.Dir(extracted), 0o755); err != nil {
			return err
		}
		if err := ExtractFileFromArchive(extracted, archive, member); err != nil {
			return fmt.Errorf("failed to extract %s: %w", description, err)
		}
		logrus.Infof("Extracted %s %#q from %#q", description, member, f.Location)
	}
	// continuity attempts clonefile, so that the copy takes no time on APFS.
	return fs.CopyFile(dest, extracted)
}

// isNewer reports whether path exists and is newer than ref, e.g., when the archive in the cache
// has not been downloaded again since the file was extracted from it.
func isNewer(path, ref string) bool {
	st, err := os.Stat(path)
	if err != nil {
		return false
	}
	refSt, err := os.Stat(ref)
	return err == nil && st.ModTime().After(refSt.ModTime())
}
