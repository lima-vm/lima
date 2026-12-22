// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sirupsen/logrus"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/emptypb"
	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/driver"
	pb "github.com/lima-vm/lima/v2/pkg/driver/external"
	"github.com/lima-vm/lima/v2/pkg/limatype"
)

type fakeDriverSvc struct {
	pb.DriverClient // only the methods below are implemented
	features        driver.DriverFeatures
}

func (s *fakeDriverSvc) Info(context.Context, *emptypb.Empty, ...grpc.CallOption) (*pb.InfoResponse, error) {
	b, err := json.Marshal(driver.Info{Features: s.features})
	return &pb.InfoResponse{InfoJson: b}, err
}

func (s *fakeDriverSvc) Configure(_ context.Context, req *pb.SetConfigRequest, _ ...grpc.CallOption) (*pb.SetConfigResponse, error) {
	return &pb.SetConfigResponse{InstanceConfigJson: req.InstanceConfigJson}, nil
}

func (s *fakeDriverSvc) Validate(context.Context, *emptypb.Empty, ...grpc.CallOption) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

// A driver that predates `networkOpts.enabled` accepts any value, and connects the VM to the network.
func TestValidateRequiresNoNetworkFeature(t *testing.T) {
	for _, tc := range []struct {
		name      string
		enabled   *bool
		noNetwork bool
		wantErr   string
	}{
		{name: "enabled, old driver", enabled: nil, noNetwork: false},
		{name: "disabled, old driver", enabled: new(false), noNetwork: false, wantErr: "networkOpts.enabled"},
		{name: "disabled, new driver", enabled: new(false), noNetwork: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &DriverClient{
				DriverSvc: &fakeDriverSvc{features: driver.DriverFeatures{NoNetwork: tc.noNetwork}},
				logger:    logrus.New(),
			}
			inst := &limatype.Instance{Config: &limatype.LimaYAML{NetworkOpts: limatype.NetworkOpts{Enabled: tc.enabled}}}
			// Configure must not fail, as it is also called for deleting an instance.
			_, err := d.Configure(t.Context(), inst)
			assert.NilError(t, err)
			err = d.Validate(t.Context())
			if tc.wantErr != "" {
				assert.ErrorContains(t, err, tc.wantErr)
				return
			}
			assert.NilError(t, err)
		})
	}
}
