// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

//go:build linux

package usbip

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"time"

	"golang.org/x/sys/unix"

	"github.com/lima-vm/lima/v2/pkg/lockutil"
)

// This file runs in the guest as root (`lima-guestagent usb attach`)
// vhci frees the port of an import that ends before it enumerates, and the next attach may take it.
// So attach, enumeration and cleanup of one import exclude every other import in the guest.
const attachLockPath = "/run/lima-usbip.lock"

// One lost control read costs 5 s before the hub core retries.
const enumerateTimeout = 15 * time.Second

// A raw blocking socket, because vhci takes the fd number.
func dialHost() (*os.File, error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM, 0)
	if err != nil {
		return nil, fmt.Errorf("creating vsock socket: %w", err)
	}
	if err := bindReserved(func(port uint32) error {
		return unix.Bind(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_ANY, Port: port})
	}); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("binding a reserved vsock port, which needs root: %w", err)
	}
	if err := unix.Connect(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_HOST, Port: VsockPort}); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("host serves no USB/IP on vsock port %d: %w", VsockPort, err)
	}
	return os.NewFile(uintptr(fd), "vsock"), nil
}

// Probe reports whether the host serves USB/IP on VsockPort.
// Closing before any request ends the host session at once, so no connection slot stays held.
func Probe() error {
	conn, err := dialHost()
	if err != nil {
		return err
	}
	return conn.Close()
}

func AttachBusid(busid string) error {
	if err := checkVHCI(); err != nil {
		return err
	}
	lock, err := os.OpenFile(attachLockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	// Close drops the flock.
	defer lock.Close()
	if err := lockutil.Flock(lock, unix.LOCK_EX); err != nil {
		return fmt.Errorf("locking %s: %w", attachLockPath, err)
	}

	conn, err := dialHost()
	if err != nil {
		return err
	}
	// vhci keeps its own reference to the socket.
	defer conn.Close()

	if err := writeOpHeader(conn, opReqImport, 0); err != nil {
		return fmt.Errorf("sending import request: %w", err)
	}
	var b [32]byte
	copy(b[:], busid)
	if _, err := conn.Write(b[:]); err != nil {
		return fmt.Errorf("sending import busid: %w", err)
	}
	h, err := readOpHeader(conn)
	if err != nil {
		return fmt.Errorf("reading import reply: %w", err)
	}
	if h.Status != 0 {
		return fmt.Errorf("host refused import of %s; see ha.stderr.log on the host", busid)
	}
	var desc usbDeviceDesc
	if err := binary.Read(conn, binary.BigEndian, &desc); err != nil {
		return fmt.Errorf("reading device descriptor: %w", err)
	}

	port, err := attachPort(int(conn.Fd()), desc.Busnum<<16|desc.Devnum, desc.Speed)
	if err != nil {
		return fmt.Errorf("attaching %s to vhci: %w", busid, err)
	}
	return waitEnumerated(port, busid, enumerateTimeout)
}

func AttachAll() error {
	if err := checkVHCI(); err != nil {
		return err
	}
	busids, err := hostDevlist()
	if err != nil {
		return err
	}
	var errs []error
	for _, b := range busids {
		if err := AttachBusid(b); err != nil {
			errs = append(errs, fmt.Errorf("attaching %s: %w", b, err))
		}
	}
	return errors.Join(errs...)
}

func hostDevlist() ([]string, error) {
	conn, err := dialHost()
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	if err := writeOpHeader(conn, opReqDevlist, 0); err != nil {
		return nil, fmt.Errorf("sending devlist request: %w", err)
	}
	h, err := readOpHeader(conn)
	if err != nil {
		return nil, fmt.Errorf("reading devlist reply: %w", err)
	}
	if h.Status != 0 {
		return nil, fmt.Errorf("host devlist returned status %d", h.Status)
	}
	var count uint32
	if err := binary.Read(conn, binary.BigEndian, &count); err != nil {
		return nil, fmt.Errorf("reading devlist count: %w", err)
	}
	var busids []string
	for i := range count {
		var desc usbDeviceDesc
		if err := binary.Read(conn, binary.BigEndian, &desc); err != nil {
			return nil, fmt.Errorf("reading devlist entry %d: %w", i, err)
		}
		busids = append(busids, cString(desc.Busid[:]))
	}
	return busids, nil
}
