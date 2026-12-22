// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package hostagent

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/lima-vm/sshocker/pkg/ssh"
	"google.golang.org/grpc"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/emptypb"
	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/driver"
	"github.com/lima-vm/lima/v2/pkg/guestagent/api"
	guestagentclient "github.com/lima-vm/lima/v2/pkg/guestagent/api/client"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
)

// invalidIPGuestService streams one port event whose IP is not an IP address.
// A compromised guest can report an arbitrary string there; this one carries
// ANSI escapes that would rewrite the operator's terminal if it reached
// PortForwardEvent.GuestAddr.
type invalidIPGuestService struct {
	api.UnimplementedGuestServiceServer
}

func (*invalidIPGuestService) GetInfo(context.Context, *emptypb.Empty) (*api.Info, error) {
	return &api.Info{}, nil
}

func (*invalidIPGuestService) GetEvents(_ *emptypb.Empty, stream api.GuestService_GetEventsServer) error {
	return stream.Send(&api.Event{
		AddedLocalPorts: []*api.IPPort{{Ip: "1.2.3.4\x1b[2Kspoofed\x07", Port: 8080, Protocol: "tcp"}},
	})
}

func TestProcessGuestAgentEventsRejectsInvalidIP(t *testing.T) {
	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer(grpc.Creds(guestagentclient.NewCredentials()))
	api.RegisterGuestServiceServer(server, &invalidIPGuestService{})
	go func() {
		_ = server.Serve(listener)
	}()
	t.Cleanup(func() {
		server.Stop()
		_ = listener.Close()
	})

	client, err := guestagentclient.NewGuestAgentClient(listener.DialContext)
	assert.NilError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	a := &HostAgent{guestAgentAliveCh: make(chan struct{})}
	err = a.processGuestAgentEvents(t.Context(), client)
	assert.ErrorContains(t, err, "invalid IP")
}

func TestSeparateStaticPortForwardsKeepsGuestSocket(t *testing.T) {
	a := &HostAgent{
		instConfig: &limatype.LimaYAML{
			PortForwards: []limatype.PortForward{
				{GuestSocket: "/tmp/guest.sock", HostSocket: "/tmp/host.sock", Static: true},
				{GuestPort: 8080, HostPort: 8080, Static: true},
				{GuestPort: 9090, HostPort: 9090, Static: false},
			},
		},
	}

	staticForwards := a.separateStaticPortForwards()
	assert.Equal(t, len(staticForwards), 1)
	assert.Equal(t, staticForwards[0].GuestPort, 8080)

	assert.Equal(t, len(a.instConfig.PortForwards), 2)
	assert.Equal(t, a.instConfig.PortForwards[0].GuestSocket, "/tmp/guest.sock")
	assert.Equal(t, a.instConfig.PortForwards[1].GuestPort, 9090)
}

type socketForwardingDriver struct{ driver.Driver }

func (socketForwardingDriver) Info(context.Context) driver.Info { return driver.Info{} }

func TestPlainModeForwardsStaticGuestSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the ssh stub is a shell script")
	}
	bin := t.TempDir()
	assert.NilError(t, os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\nexit 0\n"), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	calls, restore := stubForwardSSH(t, nil)
	defer restore()

	y, err := limayaml.Load(t.Context(), []byte(`
images: [{location: /}]
plain: true
mountType: reverse-sshfs
portForwards:
  - {guestPort: 9090, static: true}
  - {guestSocket: /run/guest.sock, hostSocket: /tmp/host.sock, static: true}
`), "lima.yaml")
	assert.NilError(t, err)
	assert.NilError(t, limayaml.Validate(y, false))

	sshConfig := &ssh.SSHConfig{}
	a := &HostAgent{
		instConfig:       y,
		instDir:          t.TempDir(),
		sshConfig:        sshConfig,
		eventEnc:         json.NewEncoder(io.Discard),
		sshHostKeyPinned: true,
		driver:           socketForwardingDriver{},
	}
	a.portForwarder = &portForwarder{sshConfig: sshConfig, sshAddressPort: a.sshAddressPort, rules: y.PortForwards}
	assert.NilError(t, a.startHostAgentRoutines(t.Context()))

	forwarded := map[string]bool{}
	for _, c := range calls() {
		forwarded[c.local] = c.verb == verbForward
	}
	assert.Check(t, forwarded["127.0.0.1:9090"])
	assert.Check(t, forwarded["/tmp/host.sock"])
}
