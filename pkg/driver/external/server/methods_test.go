// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/sirupsen/logrus"
	"google.golang.org/protobuf/types/known/emptypb"
	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/driver"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
)

type noGuestAgentConnDriver struct {
	driver.Driver // only GuestAgentConn and Info are implemented
	instDir       string
}

func (d *noGuestAgentConnDriver) GuestAgentConn(_ context.Context) (net.Conn, string, error) {
	return nil, "", nil
}

func (d *noGuestAgentConnDriver) Info(_ context.Context) driver.Info {
	return driver.Info{InstanceDir: d.instDir}
}

// A driver without a guest agent connection leaves ga.sock to the host agent's SSH forward.
func TestGuestAgentConnNil(t *testing.T) {
	//nolint:usetesting // t.TempDir() may return a path too long for a Unix socket.
	instDir, err := os.MkdirTemp("", "lima")
	assert.NilError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(instDir) })
	gaSock := filepath.Join(instDir, filenames.GuestAgentSock)

	var lc net.ListenConfig
	forward, err := lc.Listen(t.Context(), "unix", gaSock)
	assert.NilError(t, err)
	defer forward.Close()

	s := &DriverServer{driver: &noGuestAgentConnDriver{instDir: instDir}, logger: logrus.New()}
	_, err = s.GuestAgentConn(t.Context(), &emptypb.Empty{})
	assert.NilError(t, err)

	var d net.Dialer
	conn, err := d.DialContext(t.Context(), "unix", gaSock)
	assert.NilError(t, err)
	assert.NilError(t, conn.Close())
	accepted, err := forward.Accept()
	assert.NilError(t, err)
	assert.NilError(t, accepted.Close())
}
