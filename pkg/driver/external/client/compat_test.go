// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"errors"
	"testing"

	"github.com/sirupsen/logrus"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/emptypb"
	"gotest.tools/v3/assert"

	pb "github.com/lima-vm/lima/v2/pkg/driver/external"
)

type infoPeer struct {
	pb.DriverClient
	payload string
	err     error
}

func (p infoPeer) Info(context.Context, *emptypb.Empty, ...grpc.CallOption) (*pb.InfoResponse, error) {
	return &pb.InfoResponse{InfoJson: []byte(p.payload)}, p.err
}

func TestLegacyVZInfo(t *testing.T) {
	for _, tc := range []struct {
		name, payload string
		want          bool
	}{
		{"legacy", `{"name":"vz","features":{}}`, true},
		{"current", `{"name":"vz","features":{"gatewayDNS":true}}`, true},
		{"explicit-false", `{"name":"vz","features":{"gatewayDNS":false}}`, false},
		{"qemu", `{"name":"qemu","features":{}}`, false},
		{"other", `{"name":"other","features":{}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &DriverClient{DriverSvc: infoPeer{payload: tc.payload}, logger: logrus.New()}
			assert.Equal(t, d.Info(t.Context()).Features.GatewayDNS, tc.want)
		})
	}
}

func TestInfoErrors(t *testing.T) {
	for _, p := range []infoPeer{{payload: `not-json`}, {err: errors.New("peer unavailable")}} {
		d := &DriverClient{DriverSvc: p, logger: logrus.New()}
		_, err := d.InfoForInstance(t.Context(), "vm")
		assert.Assert(t, err != nil)
	}
}
