// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package usbip

import (
	"context"
	"errors"
)

var ErrDeviceGone = errors.New("usb device disconnected")

type DeviceInfo struct {
	BusNum      uint32
	DevNum      uint32
	BusID       string
	RegistryID  uint64
	Speed       uint32
	Vendor      uint16
	Product     uint16
	VendorName  string
	ProductName string
}

// Device is a host USB device. Its methods may run concurrently; Gone and Info may overlap Close.
// Control and Transfer must return once ctx is cancelled; byte counts are clamped to 0..len(buffer).
type Device interface {
	Info() DeviceInfo
	// Control must bound the data stage by len(data), not setup's wLength. Over 65535 bytes, it may fail.
	Control(ctx context.Context, setup [8]byte, data []byte) (int, error)
	Transfer(ctx context.Context, ep uint8, in bool, buf []byte) (int, error)
	// OutMaxPacket is wMaxPacketSize, not scaled by burst, or 0 if unknown.
	OutMaxPacket(ep uint8) int
	// Gone is true even if the device came straight back.
	Gone() bool
	Close() error
}

type Provider interface {
	Devices() ([]DeviceInfo, error)
	Open(busid string) (Device, error)
	// Reuse reports whether a new session may take over dev, still open, from the one it replaces.
	// If not, the server closes dev and calls Open.
	Reuse(dev Device) bool
	// Unplugged is called when a session ends because its device is gone.
	Unplugged(gone DeviceInfo)
}
