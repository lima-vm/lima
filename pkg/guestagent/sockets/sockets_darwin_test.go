// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package sockets

import (
	"encoding/binary"
	"net"
	"slices"
	"testing"

	"gotest.tools/v3/assert"
)

func testInpcb(lport, fport uint16, vflag byte, ip string) []byte {
	b := make([]byte, xinpcb64Len)
	binary.NativeEndian.PutUint32(b, xinpcb64Len)
	binary.BigEndian.PutUint16(b[xinpcb64Fport:], fport)
	binary.BigEndian.PutUint16(b[xinpcb64Lport:], lport)
	b[xinpcb64Vflag] = vflag
	if vflag&inpIPv6 != 0 {
		copy(b[xinpcb64Laddr:], net.ParseIP(ip).To16())
	} else {
		copy(b[xinpcb64Laddr4:], net.ParseIP(ip).To4())
	}
	return b
}

func testTcpcb(state uint32, inpcb []byte) []byte {
	b := make([]byte, xtcpcb64Len)
	copy(b[xtcpcb64Inpcb:], inpcb)
	binary.NativeEndian.PutUint32(b, xtcpcb64Len)
	binary.NativeEndian.PutUint32(b[xtcpcb64State:], state)
	return b
}

func TestParsePcblist(t *testing.T) {
	const (
		v4          = 0x1
		v6          = inpIPv6
		established = 4
	)
	gen := make([]byte, xinpgenLen)
	binary.NativeEndian.PutUint32(gen, xinpgenLen)
	list := func(entries ...[]byte) []byte {
		return slices.Concat(gen, slices.Concat(entries...), gen)
	}

	tcp, err := parsePcblist(list(
		testTcpcb(tcpsListen, testInpcb(22, 0, v4, "0.0.0.0")),
		testTcpcb(tcpsListen, testInpcb(22, 0, v4|v6, "::")),
		testTcpcb(tcpsListen, testInpcb(8080, 0, v4, "127.0.0.1")),
		testTcpcb(tcpsListen, testInpcb(8080, 0, v4, "127.0.0.1")),
		testTcpcb(tcpsListen, testInpcb(8081, 0, v6, "fe80:4::1")),
		testTcpcb(established, testInpcb(22, 51234, v4, "192.168.5.15")),
		testTcpcb(0, testInpcb(8082, 0, v4, "127.0.0.1")),
	), TCP)
	assert.NilError(t, err)
	assert.DeepEqual(t, tcp, []Socket{
		{Kind: TCP, IP: net.IPv4zero, Port: 22, State: TCPListen},
		{Kind: TCP6, IP: net.IPv6zero, Port: 22, State: TCPListen},
		{Kind: TCP, IP: net.ParseIP("127.0.0.1"), Port: 8080, State: TCPListen},
		{Kind: TCP6, IP: net.ParseIP("fe80::1"), Port: 8081, State: TCPListen},
	})

	udp, err := parsePcblist(list(
		testInpcb(5353, 0, v4, "0.0.0.0"),
		testInpcb(0, 0, v4, "0.0.0.0"),
		testInpcb(60000, 53, v4, "192.168.5.15"),
		testInpcb(5354, 0, v6, "::1"),
	), UDP)
	assert.NilError(t, err)
	assert.DeepEqual(t, udp, []Socket{
		{Kind: UDP, IP: net.IPv4zero, Port: 5353, State: UDPUnconnected},
		{Kind: UDP6, IP: net.IPv6loopback, Port: 5354, State: UDPUnconnected},
	})

	empty, err := parsePcblist(list(), TCP)
	assert.NilError(t, err)
	assert.Equal(t, len(empty), 0)
	_, err = parsePcblist(list(testInpcb(22, 0, v4, "0.0.0.0")), TCP)
	assert.ErrorContains(t, err, "unexpected length")
	_, err = parsePcblist(list(testInpcb(22, 0, v4, "0.0.0.0"))[:100], UDP)
	assert.ErrorContains(t, err, "unexpected length")
}

func TestList(t *testing.T) {
	var lc net.ListenConfig
	tcp, err := lc.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	assert.NilError(t, err)
	defer tcp.Close()
	udp, err := lc.ListenPacket(t.Context(), "udp4", "127.0.0.1:0")
	assert.NilError(t, err)
	defer udp.Close()

	lister, err := NewLister()
	assert.NilError(t, err)
	defer lister.Close()
	has := func(kind Kind, port int) bool {
		socks, err := lister.List()
		assert.NilError(t, err)
		for _, s := range socks {
			if s.Kind == kind && int(s.Port) == port && s.IP.IsLoopback() {
				return true
			}
		}
		return false
	}
	tcpPort := tcp.Addr().(*net.TCPAddr).Port
	assert.Assert(t, has(TCP, tcpPort))
	assert.Assert(t, has(UDP, udp.LocalAddr().(*net.UDPAddr).Port))
	assert.NilError(t, tcp.Close())
	assert.Assert(t, !has(TCP, tcpPort))
}
