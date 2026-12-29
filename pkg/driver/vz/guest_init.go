//go:build darwin && !no_vz

// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package vz

import (
	"os"

	"github.com/Code-Hex/vz/v4"
	"github.com/sirupsen/logrus"

	"github.com/lima-vm/lima/v2/pkg/guestagent/pid1"
	"github.com/lima-vm/lima/v2/pkg/limatype"
)

// guestInitLima reports whether the guest boots with Lima's init (`guestInit: lima`).
func guestInitLima(cfg *limatype.LimaYAML) bool {
	return cfg.GuestInit != nil && *cfg.GuestInit == limatype.GuestInitLima
}

// ciDataDirectorySharingDevice shares the cidata directory, which Lima's init mounts, as cidata.iso
// cannot be mounted without the iso9660 filesystem in the kernel.
func ciDataDirectorySharingDevice(ciDataDir string) (*vz.VirtioFileSystemDeviceConfiguration, error) {
	directory, err := vz.NewSharedDirectory(ciDataDir, true)
	if err != nil {
		return nil, err
	}
	share, err := vz.NewSingleDirectoryShare(directory)
	if err != nil {
		return nil, err
	}
	config, err := vz.NewVirtioFileSystemDeviceConfiguration(pid1.CIDataTag)
	if err != nil {
		return nil, err
	}
	config.SetDirectoryShare(share)
	return config, nil
}

// separateClonedDisk makes APFS separate the disk of a new instance from the image in the cache
// that it was cloned from, while the VM starts.
//
// The first write to a clone takes tens of milliseconds, as APFS copies the extent map of the file
// (about 70ms for an Ubuntu cloud image). The guest of `guestInit: lima` would wait for it when it
// mounts the root filesystem. Growing the file and shrinking it back has the same effect without
// writing any data, and the guest cannot access the bytes beyond the size of the disk, so this is
// safe while the guest is running. On a disk that is not a clone, it takes no time.
func separateClonedDisk(disk string) {
	if err := growAndShrink(disk); err != nil {
		logrus.WithError(err).Debugf("Failed to separate the disk %#q from its clone source", disk)
	}
}

func growAndShrink(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if err := f.Truncate(st.Size() + 4096); err != nil {
		return err
	}
	return f.Truncate(st.Size())
}
