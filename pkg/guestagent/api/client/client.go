// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"net"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/resolver"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/lima-vm/lima/v2/pkg/guestagent/api"
)

const (
	// maxMsgSize bounds guest<->host gRPC messages other than the port-list
	// RPCs below. It matches the external-driver client
	// (pkg/driver/external/client), which already caps both directions at
	// 16 MiB for a less-trusted peer. Tunnel payloads are io.Copy-sized
	// chunks, so this leaves orders of magnitude of headroom.
	maxMsgSize = 16 << 20
	// maxPortListMsgSize bounds GetInfo/GetEvents responses. A guest with
	// every TCP+UDP port listening on one IP produces an ~8 MiB Info and an
	// ~16 MiB add+remove Event; multi-IP guests can exceed 16 MiB, hence
	// the larger, still finite, cap for these two RPCs only.
	maxPortListMsgSize = 64 << 20
)

type GuestAgentClient struct {
	cli  api.GuestServiceClient
	conn *grpc.ClientConn
}

func NewGuestAgentClient(dialFn func(ctx context.Context) (net.Conn, error)) (*GuestAgentClient, error) {
	opts := []grpc.DialOption{
		grpc.WithTransportCredentials(NewCredentials()),
		grpc.WithInitialWindowSize(512 << 20),
		grpc.WithInitialConnWindowSize(512 << 20),
		grpc.WithReadBufferSize(8 << 20),
		grpc.WithWriteBufferSize(8 << 20),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(maxMsgSize),
			grpc.MaxCallSendMsgSize(maxMsgSize),
		),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return dialFn(ctx)
		}),
	}

	resolver.SetDefaultScheme("passthrough")
	clientConn, err := grpc.NewClient("", opts...)
	if err != nil {
		return nil, err
	}
	client := api.NewGuestServiceClient(clientConn)
	return &GuestAgentClient{
		cli:  client,
		conn: clientConn,
	}, nil
}

// Close releases the underlying gRPC connection. It is safe to call on a nil
// receiver or a client whose connection has already been closed.
func (c *GuestAgentClient) Close() error {
	if c == nil || c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

func (c *GuestAgentClient) Info(ctx context.Context) (*api.Info, error) {
	return c.cli.GetInfo(ctx, &emptypb.Empty{}, grpc.MaxCallRecvMsgSize(maxPortListMsgSize))
}

func (c *GuestAgentClient) Events(ctx context.Context, eventCb func(response *api.Event) error) error {
	events, err := c.cli.GetEvents(ctx, &emptypb.Empty{}, grpc.MaxCallRecvMsgSize(maxPortListMsgSize))
	if err != nil {
		return err
	}

	for {
		recv, err := events.Recv()
		if err != nil {
			return err
		}
		if err := eventCb(recv); err != nil {
			return err
		}
	}
}

func (c *GuestAgentClient) Inotify(ctx context.Context) (api.GuestService_PostInotifyClient, error) {
	inotify, err := c.cli.PostInotify(ctx)
	if err != nil {
		return nil, err
	}
	return inotify, nil
}

func (c *GuestAgentClient) Tunnel(ctx context.Context) (api.GuestService_TunnelClient, error) {
	stream, err := c.cli.Tunnel(ctx)
	if err != nil {
		return nil, err
	}
	return stream, nil
}

func (c *GuestAgentClient) SyncTime(ctx context.Context, hostTime time.Time) (*api.TimeSyncResponse, error) {
	req := &api.TimeSyncRequest{
		HostTime: timestamppb.New(hostTime),
	}
	return c.cli.SyncTime(ctx, req)
}
