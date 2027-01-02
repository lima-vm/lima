// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package sockets

import (
	"encoding/binary"
	"net"
	"strings"
	"testing"

	"gotest.tools/v3/assert"
)

func TestParseProcNet(t *testing.T) {
	tests := []struct {
		name  string
		kind  Kind
		input string
		want  []Socket
	}{
		{
			name: "tcp",
			kind: TCP,
			input: `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:8AEF 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 28152 1 0000000000000000 100 0 0 10 0
   1: 0B3CA8C0:0016 690AA8C0:F705 01 00000000:00000000 02:00028D8B 00000000     0        0 32989 4 0000000000000000 20 4 31 10 19
`,
			want: []Socket{
				{Kind: TCP, IP: net.IPv4(127, 0, 0, 1).To4(), Port: 35567, State: TCPListen},
				{Kind: TCP, IP: net.IPv4(192, 168, 60, 11).To4(), Port: 22, State: TCPEstablished},
			},
		},
		{
			name: "tcp6",
			kind: TCP6,
			input: `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 000080FE00000000FF57A6705DC771FE:0050 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 850222 1 0000000000000000 100 0 0 10 0
   1: 00000000000000000000000000000000:0016 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 33825 1 0000000000000000 100 0 0 10 0
`,
			want: []Socket{
				{Kind: TCP6, IP: net.ParseIP("fe80::70a6:57ff:fe71:c75d"), Port: 80, State: TCPListen},
				{Kind: TCP6, IP: net.IPv6zero, Port: 22, State: TCPListen},
			},
		},
		{
			name: "udp",
			kind: UDP,
			input: `   sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode ref pointer drops
  716: 3600007F:0035 00000000:0000 07 00000000:00000000 00:00000000 00000000   991        0 2964 2 0000000000000000 0
`,
			want: []Socket{
				{Kind: UDP, IP: net.IPv4(127, 0, 0, 54).To4(), Port: 53, State: UDPUnconnected},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseProcNet(strings.NewReader(tt.input), tt.kind, binary.LittleEndian)
			assert.NilError(t, err)
			assert.DeepEqual(t, got, tt.want)
		})
	}
}

func TestParseProcNetAddress(t *testing.T) {
	tests := []struct {
		s     string
		order binary.ByteOrder
		ip    net.IP
		port  uint16
	}{
		{"0100007F:0050", binary.LittleEndian, net.IPv4(127, 0, 0, 1).To4(), 80},
		{"7F000001:0050", binary.BigEndian, net.IPv4(127, 0, 0, 1).To4(), 80},
		{"FE8000000000000070A657FFFE71C75D:0050", binary.BigEndian, net.ParseIP("fe80::70a6:57ff:fe71:c75d"), 80},
	}
	for _, tt := range tests {
		ip, port, err := parseProcNetAddress(tt.s, tt.order)
		assert.NilError(t, err, tt.s)
		assert.DeepEqual(t, ip, tt.ip)
		assert.Equal(t, port, tt.port, tt.s)
	}
}

func TestParseProcNetErrors(t *testing.T) {
	for _, s := range []string{"", "0100007F", "0100007:0050", "0100007G:0050", "0100007F:XYZ", "0100007F:10000"} {
		_, _, err := parseProcNetAddress(s, binary.LittleEndian)
		assert.Check(t, err != nil, s)
	}
	_, err := parseProcNet(strings.NewReader("sl local_address st\n0: 0100007F:0050\n"), TCP, binary.LittleEndian)
	assert.ErrorContains(t, err, "short line")
}
