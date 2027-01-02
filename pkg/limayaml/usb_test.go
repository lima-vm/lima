// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package limayaml

import (
	"testing"

	"gotest.tools/v3/assert"
)

func TestUSB(t *testing.T) {
	for usb, want := range map[string]struct {
		enabled bool
		err     string
	}{
		`{devices: [{vendorID: "0BDA", productID: "1e71", busAddr: "1-0x01100000"}]}`: {enabled: true},
		`{enabled: false, devices: [{vendorID: "0403", productID: "6015"}]}`:          {enabled: false},
		`{devices: [{vendorID: 0x0403, productID: "6015"}]}`:                          {true, "vendorID` must be 4 hex digits in quotes, got 1027"},
		`{devices: [{vendorID: "0403", productID: "15"}]}`:                            {true, "productID` must be 4 hex digits"},
		`{devices: [{vendorID: "0403", productID: "6015", busAddr: "1-0x0110000A"}]}`: {true, "busAddr` must be a BUSID"},
	} {
		t.Run(usb, func(t *testing.T) {
			y, err := Load(t.Context(), []byte("images: [{location: /}]\nusb: "+usb), "usb.yaml")
			assert.NilError(t, err)
			assert.Equal(t, *y.USB.Enabled, want.enabled)
			err = Validate(y, false)
			if want.err == "" {
				assert.NilError(t, err)
			} else {
				assert.ErrorContains(t, err, want.err)
			}
		})
	}
}
