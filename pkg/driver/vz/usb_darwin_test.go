//go:build darwin && !no_vz

// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package vz

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
	"github.com/lima-vm/lima/v2/pkg/registry"
	"github.com/lima-vm/lima/v2/pkg/usbip"
)

// fakeListener returns an Accept error for a nil conn, as vz does.
type fakeListener struct {
	net.Listener // only Accept is used
	conns        chan net.Conn
}

func (l *fakeListener) Accept() (net.Conn, error) {
	c := <-l.conns
	if c == nil {
		return nil, errors.New("accept failed")
	}
	return c, nil
}

func TestAcceptUSBIP(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &fakeListener{conns: make(chan net.Conn)}
		defer close(l.conns)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go acceptUSBIP(ctx, l, usbip.NewServer(nil))
		served := func() (guest net.Conn, ok bool) {
			guest, srv := net.Pipe()
			assert.NilError(t, guest.SetReadDeadline(time.Now().Add(time.Millisecond)))
			l.conns <- srv
			_, err := guest.Read(make([]byte, 1))
			return guest, errors.Is(err, os.ErrDeadlineExceeded)
		}

		l.conns <- nil // an accept error does not end the loop

		var guest net.Conn
		var ok bool
		for range maxUSBIPConns {
			guest, ok = served()
			assert.Assert(t, ok)
		}
		_, ok = served()
		assert.Assert(t, !ok, "served more than %d conns", maxUSBIPConns)
		assert.NilError(t, guest.Close())
		synctest.Wait()
		_, ok = served()
		assert.Assert(t, ok, "a closed conn kept its slot")
	})
}

// Without the wrapper, the VM would start with no USB/IP server.
func TestUSBDriverConfigure(t *testing.T) {
	_, d, _ := registry.Get("vz")
	dir := t.TempDir()
	cfg, err := limayaml.Load(t.Context(), []byte("{images: [{location: /}], vmType: vz, mountType: virtiofs, "+
		`usb: {enabled: false, devices: [{vendorID: "0403", productID: "6015"}]}}`), filepath.Join(dir, "lima.yaml"))
	assert.NilError(t, err)
	cd, err := d.Configure(t.Context(), &limatype.Instance{Dir: dir, Config: cfg})
	assert.NilError(t, err)
	_, ok := cd.Driver.(*usbDriver)
	assert.Assert(t, ok)

	assert.Assert(t, !usbEnabled(cfg))
	cfg.USB.Enabled = new(true)
	assert.Assert(t, usbEnabled(cfg))
}
