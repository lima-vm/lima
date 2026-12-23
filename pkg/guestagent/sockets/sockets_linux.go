// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package sockets

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"sync"

	"github.com/mdlayher/netlink"
	"github.com/sirupsen/logrus"
	"golang.org/x/sys/unix"
)

// buildInetDiagReqV2 builds the inet_diag_req_v2 bytes (56 bytes total).
func buildInetDiagReqV2(family, proto int) []byte {
	b := make([]byte, 56) // sizeof(inet_diag_req_v2) == 56
	// layout:
	// u8 sdiag_family;
	// u8 sdiag_protocol;
	// u8 idiag_ext;
	// u8 pad;
	// u32 idiag_states;
	// struct inet_diag_sockid { ... }  (48 bytes)
	b[0] = byte(family)
	b[1] = byte(proto)
	b[2] = 0 // ext
	b[3] = 0 // pad
	// idiag_states -> all states
	binary.NativeEndian.PutUint32(b[4:], 0xFFFFFFFF)
	// rest is zero (sockid zero => match all)
	return b
}

func query(conn *netlink.Conn, family, proto int) ([]netlink.Message, error) {
	req := buildInetDiagReqV2(family, proto)
	msg := netlink.Message{
		Header: netlink.Header{
			Type:  unix.SOCK_DIAG_BY_FAMILY,
			Flags: netlink.Request | netlink.Dump,
		},
		Data: req,
	}
	msgs, err := conn.Execute(msg)
	if err != nil {
		return nil, err
	}
	return msgs, nil
}

func parseMessages(msgs []netlink.Message, proto int) ([]Socket, error) {
	if proto != unix.IPPROTO_TCP && proto != unix.IPPROTO_UDP {
		return nil, fmt.Errorf("unsupported protocol: %d", proto)
	}
	var sockets []Socket
	for _, m := range msgs {
		data := m.Data
		// inet_diag_msg minimum size ~72 bytes (4 + 48 + 20)
		if len(data) < 72 {
			continue
		}
		family := int(data[0])
		state := data[1]
		// data[2] timer, data[3] retrans (ignored here)
		// id begins at offset 4:
		// sport (2B, big-endian), dport (2B, big-endian)
		sport := binary.BigEndian.Uint16(data[4:6])

		src := data[8:24] // 16 bytes

		var localIP net.IP
		if family == unix.AF_INET {
			// first 4 bytes are IPv4 in network order
			localIP = net.IP(src[0:4])
		} else {
			// IPv6
			localIP = net.IP(src)
		}

		newSocket := Socket{
			Kind:  socketKind(family, proto),
			IP:    localIP,
			Port:  sport,
			State: state,
		}
		sockets = append(sockets, newSocket)
	}
	return sockets, nil
}

// socketKind returns the proto name with a "6" suffix for IPv6.
func socketKind(family, proto int) Kind {
	kind := TCP
	if proto == unix.IPPROTO_UDP {
		kind = UDP
	}
	if family == unix.AF_INET6 {
		kind += "6"
	}
	return kind
}

// NewLister returns a Lister. A kernel without CONFIG_SOCK_DIAG has no NETLINK_SOCK_DIAG,
// so a dial failure is kept and List reads /proc/net instead.
func NewLister() (*Lister, error) {
	conn, err := netlink.Dial(unix.NETLINK_SOCK_DIAG, nil)
	if err != nil {
		return &Lister{dialErr: fmt.Errorf("failed to open netlink connection: %w", err)}, nil
	}
	return &Lister{conn: conn}, nil
}

type Lister struct {
	conn       *netlink.Conn
	dialErr    error
	warnProcFS sync.Once
	warnErr    sync.Once
}

// List lists the TCP and UDP sockets. When a sock_diag query fails, e.g. on a kernel without
// CONFIG_INET_DIAG, the sockets of that kind are read from /proc/net instead.
// /proc/net does not list TCP sockets that are bound but not listening.
func (lister *Lister) List() ([]Socket, error) {
	queries := []struct {
		proto, family int
		kind          Kind
	}{
		{unix.IPPROTO_TCP, unix.AF_INET, TCP},
		{unix.IPPROTO_TCP, unix.AF_INET6, TCP6},
		{unix.IPPROTO_UDP, unix.AF_INET, UDP},
		{unix.IPPROTO_UDP, unix.AF_INET6, UDP6},
	}

	var sockets []Socket
	for _, q := range queries {
		parsed, err := lister.diag(q.family, q.proto)
		if err != nil {
			lister.warnProcFS.Do(func() {
				logrus.WithError(err).WithField("kind", q.kind).Warn("sock_diag unavailable, reading sockets from /proc/net")
			})
			if parsed, err = readProcNet(q.kind); err != nil {
				// A missing file is expected, e.g. /proc/net/tcp6 without IPv6.
				if errors.Is(err, fs.ErrNotExist) {
					logrus.WithError(err).Debugf("failed to read sockets of kind %q from /proc/net", q.kind)
				} else {
					lister.warnErr.Do(func() {
						logrus.WithError(err).Warnf("failed to read sockets of kind %q from /proc/net, guest ports may not be forwarded", q.kind)
					})
				}
				continue
			}
		}
		sockets = append(sockets, parsed...)
	}
	return sockets, nil
}

func (lister *Lister) diag(family, proto int) ([]Socket, error) {
	if lister.conn == nil {
		return nil, lister.dialErr
	}
	msgs, err := query(lister.conn, family, proto)
	if err != nil {
		return nil, err
	}
	return parseMessages(msgs, proto)
}

func readProcNet(kind Kind) ([]Socket, error) {
	f, err := os.Open("/proc/net/" + string(kind))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return parseProcNet(f, kind, binary.NativeEndian)
}

func (lister *Lister) Close() error {
	if lister.conn == nil {
		return nil
	}
	return lister.conn.Close()
}
