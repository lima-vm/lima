// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"net"
	"time"

	"github.com/sirupsen/logrus"
	"google.golang.org/grpc"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/lima-vm/lima/v2/pkg/guestagent"
	"github.com/lima-vm/lima/v2/pkg/guestagent/api"
	"github.com/lima-vm/lima/v2/pkg/guestagent/timesync"
	"github.com/lima-vm/lima/v2/pkg/portfwdserver"
)

func StartServer(ctx context.Context, lis net.Listener, guest *GuestServer) error {
	server := grpc.NewServer(
		grpc.InitialWindowSize(512<<20),
		grpc.InitialConnWindowSize(512<<20),
		grpc.ReadBufferSize(8<<20),
		grpc.WriteBufferSize(8<<20),
		grpc.MaxConcurrentStreams(2048),
		grpc.KeepaliveParams(keepalive.ServerParameters{Time: 0, Timeout: 0, MaxConnectionIdle: 0}),
	)
	api.RegisterGuestServiceServer(server, guest)
	lis = &closeOnWriteErrorListener{Listener: lis}
	go func() {
		<-ctx.Done()
		logrus.Debug("Stopping the gRPC server")
		server.GracefulStop()
		logrus.Debug("Closing the listener used by the gRPC server")
		lis.Close()
	}()
	err := server.Serve(lis)
	// grpc.Server.Serve() expects to return a non-nil error caused by lis.Accept()
	if opErr, ok := err.(*net.OpError); ok && opErr.Err.Error() == "use of closed network connection" {
		return nil
	}
	return err
}

// closeOnWriteErrorListener wraps accepted connections with closeOnWriteErrorConn.
type closeOnWriteErrorListener struct {
	net.Listener
}

func (l *closeOnWriteErrorListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &closeOnWriteErrorConn{Conn: conn}, nil
}

// closeOnWriteErrorConn closes the connection when a write fails.
//
// When the gRPC server fails to write, it stops sending but keeps reading.
// If the read side still works, the connection stays half-open forever:
// requests reach the guest, but no response is sent back to the host.
// Closing the connection makes the reader fail too, so the host agent reconnects.
// https://github.com/lima-vm/lima/issues/5545
type closeOnWriteErrorConn struct {
	net.Conn
}

func (c *closeOnWriteErrorConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if err != nil {
		logrus.WithError(err).Warn("Closing the gRPC connection after a write error")
		_ = c.Conn.Close()
	}
	return n, err
}

type GuestServer struct {
	api.UnimplementedGuestServiceServer
	Agent   guestagent.Agent
	TunnelS *portfwdserver.TunnelServer
}

func (s *GuestServer) GetInfo(ctx context.Context, _ *emptypb.Empty) (*api.Info, error) {
	return s.Agent.Info(ctx)
}

func (s *GuestServer) GetEvents(_ *emptypb.Empty, stream api.GuestService_GetEventsServer) error {
	responses := make(chan *api.Event)
	// expects Events() to close the channel when stream.Context() is done or ticker stops
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	snapshot := len(metadata.ValueFromIncomingContext(ctx, api.PortSnapshotMetadata)) != 0
	if snapshot {
		if err := stream.SendHeader(metadata.Pairs(api.PortSnapshotMetadata, "1")); err != nil {
			return err
		}
	}
	go s.Agent.Events(ctx, responses, snapshot)
	for response := range responses {
		err := stream.Send(response)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *GuestServer) PostInotify(server api.GuestService_PostInotifyServer) error {
	for {
		recv, err := server.Recv()
		if err != nil {
			return err
		}
		s.Agent.HandleInotify(recv)
	}
}

func (s *GuestServer) Tunnel(stream api.GuestService_TunnelServer) error {
	return s.TunnelS.Start(stream)
}

func (s *GuestServer) SyncTime(_ context.Context, req *api.TimeSyncRequest) (*api.TimeSyncResponse, error) {
	hostTime := req.HostTime.AsTime()
	now := time.Now()
	drift := now.Sub(hostTime)

	resp := &api.TimeSyncResponse{
		Adjusted: false,
		DriftMs:  drift.Milliseconds(),
	}

	const driftThreshold = 100 * time.Millisecond
	if drift > driftThreshold || drift < -driftThreshold {
		if err := timesync.SetSystemTime(hostTime); err != nil {
			logrus.WithError(err).Warn("SyncTime: failed to set system time")
			resp.Error = err.Error()
			return resp, nil
		}
		resp.Adjusted = true
		logrus.Infof("SyncTime: system time synchronized with host (drift was %v)", drift)
	} else {
		logrus.Debugf("SyncTime: drift %v within threshold, no adjustment needed", drift)
	}

	return resp, nil
}
