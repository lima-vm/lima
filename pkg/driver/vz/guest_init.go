//go:build darwin && !no_vz

// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package vz

import (
	"github.com/Code-Hex/vz/v4"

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
