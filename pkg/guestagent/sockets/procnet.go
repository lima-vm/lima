// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package sockets

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
)

// parseProcNet parses /proc/net/{tcp,tcp6,udp,udp6}.
// order is the host byte order.
func parseProcNet(r io.Reader, kind Kind, order binary.ByteOrder) ([]Socket, error) {
	sc := bufio.NewScanner(r)
	sc.Scan() // header
	var sockets []Socket
	for sc.Scan() {
		// sl local_address rem_address st ...
		fields := strings.Fields(sc.Text())
		if len(fields) < 4 {
			return nil, fmt.Errorf("short line %q", sc.Text())
		}
		ip, port, err := parseProcNetAddress(fields[1], order)
		if err != nil {
			return nil, fmt.Errorf("unparsable address %q: %w", fields[1], err)
		}
		state, err := strconv.ParseUint(fields[3], 16, 8)
		if err != nil {
			return nil, err
		}
		sockets = append(sockets, Socket{Kind: kind, IP: ip, Port: port, State: State(state)})
	}
	return sockets, sc.Err()
}

// parseProcNetAddress parses an address of /proc/net/{tcp,tcp6,udp,udp6}.
//
// Little endian hosts:
// "0100007F:0050"                         (127.0.0.1:80)
// "000080FE00000000FF57A6705DC771FE:0050" ([fe80::70a6:57ff:fe71:c75d]:80)
//
// Big endian hosts:
// "7F000001:0050"                         (127.0.0.1:80)
// "FE8000000000000070A657FFFE71C75D:0050" ([fe80::70a6:57ff:fe71:c75d]:80).
func parseProcNetAddress(s string, order binary.ByteOrder) (net.IP, uint16, error) {
	hexIP, hexPort, ok := strings.Cut(s, ":")
	if !ok || (len(hexIP) != 8 && len(hexIP) != 32) {
		return nil, 0, errors.New("want <hex IP>:<hex port>")
	}
	ip, err := hex.DecodeString(hexIP)
	if err != nil {
		return nil, 0, err
	}
	// The kernel prints each 32-bit word in host byte order.
	for i := 0; i < len(ip); i += 4 {
		binary.BigEndian.PutUint32(ip[i:], order.Uint32(ip[i:]))
	}
	port, err := strconv.ParseUint(hexPort, 16, 16)
	if err != nil {
		return nil, 0, err
	}
	return net.IP(ip), uint16(port), nil
}
