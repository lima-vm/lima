// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"net"

	"github.com/mdlayher/socket"
	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"
)

// vsockAddr implements net.Addr.
type vsockAddr struct {
	cid, port uint32
}

func (a *vsockAddr) Network() string { return "vsock" }
func (a *vsockAddr) String() string  { return fmt.Sprintf("%d:%d", a.cid, a.port) }

type vsockConn struct {
	*socket.Conn
	local, remote *vsockAddr
}

var _ net.Conn = (*vsockConn)(nil)

func (c *vsockConn) LocalAddr() net.Addr  { return c.local }
func (c *vsockConn) RemoteAddr() net.Addr { return c.remote }

// vsockListener only accepts the connections from the host.
//
// github.com/mdlayher/vsock does not support macOS.
type vsockListener struct {
	conn *socket.Conn
	addr *vsockAddr
}

var _ net.Listener = (*vsockListener)(nil)

func listenVsock(port uint32) (*vsockListener, error) {
	conn, err := socket.Socket(unix.AF_VSOCK, unix.SOCK_STREAM, 0, "vsock", nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create a vsock socket: %w", err)
	}
	if err := conn.Bind(&unix.SockaddrVM{CID: unix.VMADDR_CID_ANY, Port: port}); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("failed to bind vsock port %d: %w", port, err)
	}
	if err := conn.Listen(unix.SOMAXCONN); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("failed to listen on vsock port %d: %w", port, err)
	}
	return &vsockListener{conn: conn, addr: &vsockAddr{cid: unix.VMADDR_CID_ANY, port: port}}, nil
}

func (l *vsockListener) Accept() (net.Conn, error) {
	for {
		conn, sa, err := l.conn.Accept(context.Background(), 0)
		if err != nil {
			return nil, err
		}
		remote, ok := sa.(*unix.SockaddrVM)
		if !ok || remote.CID != unix.VMADDR_CID_HOST {
			logrus.Warnf("rejected vsock connection from unauthorized address %+v", sa)
			_ = conn.Close()
			continue
		}
		return &vsockConn{Conn: conn, local: l.addr, remote: &vsockAddr{cid: remote.CID, port: remote.Port}}, nil
	}
}

func (l *vsockListener) Close() error   { return l.conn.Close() }
func (l *vsockListener) Addr() net.Addr { return l.addr }
