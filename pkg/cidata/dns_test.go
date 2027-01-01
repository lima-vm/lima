// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package cidata

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/driver"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
	"github.com/lima-vm/lima/v2/pkg/networks"
	"github.com/lima-vm/lima/v2/pkg/osutil"
)

func TestTemplateArgsDNS(t *testing.T) {
	t.Setenv("LIMA_HOME", t.TempDir())
	for _, tc := range []struct {
		name       string
		gatewayDNS bool
		resolver   *bool
		dns        []net.IP
		usernet    bool
	}{
		{name: "gateway-default", gatewayDNS: true},
		{name: "gateway-resolver-enabled", gatewayDNS: true, resolver: new(true)},
		{name: "gateway-resolver-disabled", gatewayDNS: true, resolver: new(false)},
		{name: "gateway-explicit-dns-resolver-enabled", gatewayDNS: true, resolver: new(true), dns: []net.IP{net.ParseIP("1.1.1.1")}},
		{name: "gateway-explicit-dns", gatewayDNS: true, resolver: new(false), dns: []net.IP{net.ParseIP("1.1.1.1")}},
		{name: "forwarded-default"},
		{name: "forwarded-resolver-enabled", resolver: new(true)},
		{name: "forwarded-resolver-disabled", resolver: new(false)},
		{name: "forwarded-explicit-dns-resolver-enabled", resolver: new(true), dns: []net.IP{net.ParseIP("1.1.1.1")}},
		{name: "forwarded-explicit-dns", resolver: new(false), dns: []net.IP{net.ParseIP("1.1.1.1")}},
		{name: "gateway-usernet", gatewayDNS: true, usernet: true},
		{name: "forwarded-usernet", usernet: true},
		{name: "usernet-explicit-dns", usernet: true, resolver: new(false), dns: []net.IP{net.ParseIP("1.1.1.1")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			// The capability, rather than VMType, selects the DNS behavior.
			cfg, err := limayaml.Load(t.Context(), []byte("vmType: qemu\nimages:\n- location: https://example.com/image\nmounts: []\nssh:\n  loadDotSSHPubKeys: false\n"), filepath.Join(dir, filenames.LimaYAML))
			assert.NilError(t, err)
			cfg.MountType = new(limatype.NINEP)
			cfg.HostResolver.Enabled, cfg.DNS = tc.resolver, tc.dns
			if tc.usernet {
				cfg.Networks = []limatype.Network{{Lima: networks.ModeUserV2, Interface: "lima0", Metric: new(uint32(100))}}
			}
			args, err := templateArgs(t.Context(), true, dir, "dns-test", cfg, 1053, 2053, 0, "", false, false, false, tc.gatewayDNS)
			if len(tc.dns) > 0 && tc.resolver != nil && *tc.resolver {
				assert.ErrorContains(t, err, "field `dns` must be empty")
				return
			}
			assert.NilError(t, err)
			if tc.gatewayDNS || tc.usernet {
				assert.Equal(t, args.SlirpDNS, args.SlirpGateway)
			} else {
				assert.Equal(t, args.SlirpDNS, "192.168.5.3")
			}
			var wantDNS []string
			var udp, tcp int
			switch {
			case len(tc.dns) > 0:
				wantDNS = []string{"1.1.1.1"}
			case tc.gatewayDNS || tc.usernet:
				wantDNS = []string{args.SlirpDNS}
			case limayaml.HostResolverEnabled(cfg):
				wantDNS, udp, tcp = []string{args.SlirpDNS}, 1053, 2053
			default:
				wantDNS, err = osutil.DNSAddresses()
				assert.NilError(t, err)
			}
			assert.DeepEqual(t, args.DNSAddresses, wantDNS)
			assert.Equal(t, args.UDPDNSLocalPort, udp)
			assert.Equal(t, args.TCPDNSLocalPort, tcp)
		})
	}
}

type dnsDriver struct {
	driver.Driver
	info driver.Info
}

func (d dnsDriver) Info(context.Context) driver.Info                     { return d.info }
func (dnsDriver) BootScripts(context.Context) (map[string][]byte, error) { return nil, nil }

func TestGenerateISO9660GatewayDNS(t *testing.T) {
	t.Setenv("LIMA_HOME", t.TempDir())
	for _, gatewayDNS := range []bool{true, false} {
		dir := t.TempDir()
		cfg, err := limayaml.Load(t.Context(), []byte("vmType: qemu\nimages:\n- location: https://example.com/image\nmounts: []\nssh:\n  loadDotSSHPubKeys: false\n"), filepath.Join(dir, filenames.LimaYAML))
		assert.NilError(t, err)
		cfg.MountType = new(limatype.NINEP)
		// Info travels as JSON for external drivers; missing fields retain the
		// existing behavior of drivers that do not advertise gateway DNS.
		payload := `{ "name": "vz", "features": {} }`
		if gatewayDNS {
			payload = `{ "name": "vz", "features": { "gatewayDNS": true } }`
		}
		var info driver.Info
		assert.NilError(t, json.Unmarshal([]byte(payload), &info))
		_, err = GenerateISO9660(t.Context(), dnsDriver{info: info}, dir, "dns-test", cfg, 1053, 2053, "", "", 0, "", true, false, false)
		assert.NilError(t, err)
		env, err := os.ReadFile(filepath.Join(dir, filenames.CIDataISODir, "lima.env"))
		assert.NilError(t, err)
		dns, udp, tcp := "192.168.5.3", "1053", "2053"
		if gatewayDNS {
			dns, udp, tcp = networks.SlirpGateway, "0", "0"
		}
		for _, line := range []string{"LIMA_CIDATA_SLIRP_DNS=" + dns, "LIMA_CIDATA_UDP_DNS_LOCAL_PORT=" + udp, "LIMA_CIDATA_TCP_DNS_LOCAL_PORT=" + tcp} {
			assert.Assert(t, strings.Contains(string(env), line+"\n"), line)
		}
	}
}

func TestCloudConfigPreviewOmitsDNS(t *testing.T) {
	t.Setenv("LIMA_HOME", t.TempDir())
	for _, vmType := range []string{"vz", "qemu"} {
		for mode, resolver := range map[string]*bool{"default": nil, "enabled": new(true), "disabled": new(false)} {
			t.Run(vmType+"-resolver-"+mode, func(t *testing.T) {
				dir := t.TempDir()
				cfg, err := limayaml.Load(t.Context(), []byte("vmType: "+vmType+"\nimages:\n- location: https://example.com/image\nmounts: []\nssh:\n  loadDotSSHPubKeys: false\n"), filepath.Join(dir, filenames.LimaYAML))
				assert.NilError(t, err)
				cfg.MountType = new(limatype.NINEP)
				if vmType == "vz" {
					cfg.MountType = new(limatype.VIRTIOFS)
				}
				cfg.HostResolver.Enabled = resolver
				assert.NilError(t, GenerateCloudConfig(t.Context(), dir, "preview", cfg, false))
				withoutGatewayDNS, err := os.ReadFile(filepath.Join(dir, filenames.CloudConfig))
				assert.NilError(t, err)
				assert.NilError(t, GenerateCloudConfig(t.Context(), dir, "preview", cfg, true))
				configured, err := os.ReadFile(filepath.Join(dir, filenames.CloudConfig))
				assert.NilError(t, err)
				assert.DeepEqual(t, withoutGatewayDNS, configured)
				assert.Assert(t, !strings.Contains(string(configured), "resolv_conf:"))
			})
		}
	}
}
