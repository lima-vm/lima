// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package sockets

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

// Offsets and constants from netinet/{in_pcb,tcp_var,tcp_fsm}.h of the macOS SDK.
// The structures are packed to 4 bytes, so they are the same on arm64 and x86_64.
const (
	xinpgenLen  = 24  // sizeof(struct xinpgen)
	xinpcb64Len = 260 // sizeof(struct xinpcb64)
	xtcpcb64Len = 472 // sizeof(struct xtcpcb64)

	xtcpcb64Inpcb = 4   // offsetof(struct xtcpcb64, xt_inpcb)
	xtcpcb64State = 292 // offsetof(struct xtcpcb64, t_state)

	xinpcb64Fport  = 16  // offsetof(struct xinpcb64, inp_fport)
	xinpcb64Lport  = 18  // offsetof(struct xinpcb64, inp_lport)
	xinpcb64Vflag  = 92  // offsetof(struct xinpcb64, inp_vflag)
	xinpcb64Laddr  = 112 // offsetof(struct xinpcb64, inp_dependladdr)
	xinpcb64Laddr4 = 124 // offsetof(struct xinpcb64, inp_dependladdr.inp46_local.ia46_addr4)

	inpIPv6    = 0x2 // INP_IPV6
	tcpsListen = 1   // TCPS_LISTEN
)

func NewLister() (*Lister, error) {
	return &Lister{}, nil
}

type Lister struct{}

// List returns the listening TCP sockets and the unconnected UDP sockets of all the users.
func (lister *Lister) List() ([]Socket, error) {
	tcp, err := pcblist("net.inet.tcp.pcblist64")
	if err != nil {
		return nil, err
	}
	udp, err := pcblist("net.inet.udp.pcblist64")
	if err != nil {
		return nil, err
	}
	tcpSockets, err := parsePcblist(tcp, TCP)
	if err != nil {
		return nil, err
	}
	udpSockets, err := parsePcblist(udp, UDP)
	if err != nil {
		return nil, err
	}
	return append(tcpSockets, udpSockets...), nil
}

func (lister *Lister) Close() error {
	return nil
}

func pcblist(name string) ([]byte, error) {
	var (
		b   []byte
		err error
	)
	// ENOMEM is returned when the list has grown after getting its size
	for range 5 {
		b, err = unix.SysctlRaw(name)
		if !errors.Is(err, unix.ENOMEM) {
			break
		}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get sysctl %q: %w", name, err)
	}
	return b, nil
}

// parsePcblist parses struct xinpgen, followed by struct xtcpcb64 (TCP) or struct xinpcb64 (UDP) for each socket,
// and struct xinpgen again. All of them begin with their length.
//
// Sockets with the same address (e.g., with SO_REUSEPORT) are returned once.
func parsePcblist(b []byte, kind Kind) ([]Socket, error) {
	entryLen := xinpcb64Len
	if kind == TCP {
		entryLen = xtcpcb64Len
	}
	var sockets []Socket
	seen := make(map[string]struct{})
	for first := true; len(b) >= 4; first = false {
		length := int(binary.NativeEndian.Uint32(b))
		if length < xinpgenLen || length > len(b) {
			return nil, fmt.Errorf("unexpected length %d in the list of %s sockets", length, kind)
		}
		entry := b[:length]
		b = b[length:]
		if length == xinpgenLen {
			if first {
				continue
			}
			break
		}
		if length < entryLen {
			return nil, fmt.Errorf("unexpected length %d of a %s socket, expected %d", length, kind, entryLen)
		}
		s, ok := parsePcb(entry, kind)
		if !ok {
			continue
		}
		key := fmt.Sprintf("%s %s %d", s.Kind, s.IP, s.Port)
		if _, ok := seen[key]; !ok {
			seen[key] = struct{}{}
			sockets = append(sockets, s)
		}
	}
	return sockets, nil
}

func parsePcb(entry []byte, kind Kind) (Socket, bool) {
	s := Socket{Kind: kind, State: UDPUnconnected}
	inpcb := entry
	if kind == TCP {
		if binary.NativeEndian.Uint32(entry[xtcpcb64State:]) != tcpsListen {
			return s, false
		}
		s.State = TCPListen
		inpcb = entry[xtcpcb64Inpcb:]
	}
	s.Port = binary.BigEndian.Uint16(inpcb[xinpcb64Lport:])
	if s.Port == 0 || binary.BigEndian.Uint16(inpcb[xinpcb64Fport:]) != 0 {
		// Not bound, or connected
		return s, false
	}
	// Both INP_IPV4 and INP_IPV6 are set for dual-stack sockets
	if inpcb[xinpcb64Vflag]&inpIPv6 == 0 {
		a := inpcb[xinpcb64Laddr4:]
		s.IP = net.IPv4(a[0], a[1], a[2], a[3])
		return s, true
	}
	if kind == TCP {
		s.Kind = TCP6
	} else {
		s.Kind = UDP6
	}
	s.IP = append(net.IP{}, inpcb[xinpcb64Laddr:xinpcb64Laddr+net.IPv6len]...)
	if s.IP.To4() == nil && s.IP.IsLinkLocalUnicast() {
		// The kernel embeds the interface index in the address (e.g., "fe80:4::1")
		s.IP[2], s.IP[3] = 0, 0
	}
	return s, true
}
