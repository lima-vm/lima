// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

// Package pid1 implements Lima's init (PID 1) for Linux guests (`guestInit: lima`), and the initrd that carries it.
//
// The guest agent binary runs as the init, in place of the init of the guest OS (e.g., systemd), to boot quickly:
// it mounts the root disk and the cidata directory (virtiofs), configures the network, provisions the guest with
// pkg/guestagent/fakecloudinit as cloud-init would do otherwise, and starts sshd.
// The host talks to it over vsock (see ControlPort) to wait for the guest to be ready and to power it off.
package pid1

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

const (
	// ControlPort is the vsock port where the init accepts commands from the host.
	ControlPort = 2223

	// CmdReady makes the init reply with the instance ID once the boot scripts have finished and sshd has started.
	CmdReady = "ready"
	// CmdPoweroff makes the init stop all the processes and power off the guest.
	CmdPoweroff = "poweroff"

	// CIDataTag is the virtiofs tag of the cidata directory.
	CIDataTag = "lima-cidata"
	// CIDataMountPoint is where the init mounts the cidata directory.
	CIDataMountPoint = "/mnt/lima-cidata"
)

// DialFunc opens a connection to ControlPort of the guest.
type DialFunc func() (net.Conn, error)

// WaitReady waits until the init reports that the guest is ready, and returns the instance ID.
func WaitReady(ctx context.Context, dial DialFunc) (string, error) {
	for {
		iid, err := request(ctx, dial, CmdReady)
		if err == nil {
			return iid, nil
		}
		// The connection fails until the init has started listening.
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("failed to wait for the guest to be ready: %w (last error: %w)", ctx.Err(), err)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// Poweroff asks the init to power off the guest.
func Poweroff(ctx context.Context, dial DialFunc) error {
	_, err := request(ctx, dial, CmdPoweroff)
	return err
}

func request(ctx context.Context, dial DialFunc, cmd string) (string, error) {
	conn, err := dial()
	if err != nil {
		return "", err
	}
	defer conn.Close()
	// Unblock the read below when ctx is cancelled.
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if _, err := fmt.Fprintln(conn, cmd); err != nil {
		return "", err
	}
	reply, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return "", err
	}
	reply = strings.TrimSpace(reply)
	if msg, ok := strings.CutPrefix(reply, "error: "); ok {
		return "", errors.New(msg)
	}
	return reply, nil
}
