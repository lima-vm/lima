// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"encoding/json"
	"github.com/lima-vm/lima/v2/pkg/driver"
	vzinfo "github.com/lima-vm/lima/v2/pkg/driver/vz/driverinfo"
)

// CompleteInfo adapts older external-driver protocols. Defaults belong to the
// driver; explicit capability values always take precedence over legacy defaults.
func CompleteInfo(info driver.Info, payload []byte, instanceName string) driver.Info {
	var wire struct {
		Features struct {
			GatewayDNS *bool `json:"gatewayDNS"`
		} `json:"features"`
	}
	if err := json.Unmarshal(payload, &wire); err != nil {
		return info
	}
	if info.Name == "vz" && wire.Features.GatewayDNS == nil {
		info.Features.GatewayDNS = vzinfo.LegacyGatewayDNS
	}
	return info
}
