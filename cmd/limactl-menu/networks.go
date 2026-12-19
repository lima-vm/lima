// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/lima-vm/lima/v2/pkg/identifiers"
	"github.com/lima-vm/lima/v2/pkg/networks"
)

// network is one network of `limactl network ls --json`.
type network struct {
	Name string `json:"name"`
	networks.Network
}

// networksView is the view for managing the networks (`limactl network`).
type networksView struct {
	s        *State
	networks []*network
	// run runs `limactl network ARGS...` and then selects the row with the given key.
	// It is replaced in the tests.
	run func(key string, args ...string)
	// interfaces returns the network interfaces of the host, for bridged networks.
	// It is replaced in the tests.
	interfaces func() []string
}

func newNetworksView(s *State) view {
	v := &networksView{s: s, interfaces: hostInterfaces}
	v.run = func(key string, args ...string) { s.runCaptured(key, "network", args...) }
	return v
}

func (*networksView) title() string { return "Networks" }

func (v *networksView) load(ctx context.Context) (func(), error) {
	nws, warning, err := listNetworks(ctx, v.s.limactl)
	if err != nil {
		return nil, err
	}
	return func() {
		v.networks = nws
		if warning != "" {
			v.s.showStatus(fmtListWarning("network", warning))
		}
	}, nil
}

// networkRowFormat lays out the columns of a network row: NAME, MODE, GATEWAY and INTERFACE.
const networkRowFormat = "%-16s  %-8s  %-18s  %s"

func (*networksView) header() string {
	return fmt.Sprintf(networkRowFormat, "NAME", "MODE", "GATEWAY", "INTERFACE")
}

func (v *networksView) rows() []string {
	rows := make([]string, len(v.networks))
	for i, nw := range v.networks {
		rows[i] = fmtNetwork(nw)
	}
	return rows
}

func fmtNetwork(nw *network) string {
	name := nw.Name
	if len(name) > 16 {
		name = name[:13] + "..."
	}
	intf := nw.Interface
	if intf == "" {
		intf = "-"
	}
	return tview.Escape(fmt.Sprintf(networkRowFormat, name, nw.Mode, fmtGateway(&nw.Network), intf))
}

// fmtGateway formats the gateway in CIDR notation, like `limactl network ls` does.
// A network without a netmask has the default netmask, 255.255.255.0.
func fmtGateway(nw *networks.Network) string {
	if nw.Gateway == nil {
		return "-"
	}
	ip, mask := nw.Gateway, net.IPMask(nw.NetMask)
	if ip4 := ip.To4(); ip4 != nil {
		ip = ip4
		if mask == nil {
			mask = net.CIDRMask(24, 32)
		} else if mask4 := nw.NetMask.To4(); mask4 != nil {
			mask = net.IPMask(mask4)
		}
	}
	if _, bits := mask.Size(); bits == 0 {
		// The netmask is missing or not a valid mask.
		return ip.String()
	}
	return (&net.IPNet{IP: ip, Mask: mask}).String()
}

func (v *networksView) rowKey(i int) string { return v.networks[i].Name }

func (*networksView) emptyText() string {
	return "No Lima networks found. Press [::b]F7[::-] or [::b]c[::-] to create a network."
}

func (v *networksView) selectRow(i int) {
	nw := v.networks[i]
	v.s.showActions(fmt.Sprintf(" Actions for %s ", nw.Name), v.networkActions(nw))
}

func (v *networksView) fileActions() []action {
	return []action{{"New network...", v.showCreate}}
}

// actions returns the items of the Edit menu: the actions for the selected network.
func (v *networksView) actions(row int) []action {
	if row < 0 {
		return nil
	}
	return v.networkActions(v.networks[row])
}

// networkActions returns the actions for the network.
func (v *networksView) networkActions(nw *network) []action {
	return []action{
		{"Info", func() { v.showInfo(nw) }},
		{"Delete", func() { v.confirmDelete(nw) }},
	}
}

func (*networksView) footer() string {
	return "[::r]F7[::-] Create  [::r]F8[::-] Delete"
}

func (*networksView) help() string {
	return `  [green]F7[-] / [green]c[-]       Create a network
  [green]F8[-] / [green]d[-]       Delete network
  [green]Enter[-]        Open actions menu
  [green]i[-]            Show network info`
}

func (v *networksView) handleKey(e *tcell.EventKey, row int) *tcell.EventKey {
	if e.Key() == tcell.KeyF7 || e.Rune() == 'c' || e.Rune() == 'C' {
		v.showCreate()
		return nil
	}
	if row < 0 {
		return e
	}
	nw := v.networks[row]
	switch {
	case e.Key() == tcell.KeyF8, e.Rune() == 'd', e.Rune() == 'D':
		v.confirmDelete(nw)
	case e.Rune() == 'i', e.Rune() == 'I':
		v.showInfo(nw)
	default:
		return e
	}
	return nil
}

func (v *networksView) showCreate() {
	const gatewayField, interfaceField = 2, 3
	var selectedInterface int
	v.s.showInputForm(" Create a network ", "Create", []inputField{
		{label: "Name"},
		{
			label: "Mode", text: networks.ModeUserV2, options: networks.Modes,
			// A bridged network has an interface, and the other networks have a gateway.
			changed: func(f *inputForm, mode string) {
				bridged := mode == networks.ModeBridged
				f.setDisabled(gatewayField, bridged)
				f.setDisabled(interfaceField, !bridged)
				intf := f.GetFormItem(interfaceField).(*tview.DropDown)
				i, _ := intf.GetCurrentOption()
				if bridged && i < 0 {
					intf.SetCurrentOption(selectedInterface)
				} else if !bridged && i >= 0 {
					selectedInterface = i
					intf.SetCurrentOption(-1)
				}
			},
		},
		{label: "Gateway (e.g., 192.168.42.1/24)"},
		{label: "Interface", options: v.interfaces()},
	}, func(values []string) error {
		args, err := v.createArgs(values[0], values[1], values[2], values[3])
		if err != nil {
			return err
		}
		v.run(values[0], args...)
		return nil
	})
}

// linuxBridges lists existing host bridges, including those without an IPv4 address.
func linuxBridges(sysClassNet string) []string {
	names := []string{}
	entries, err := os.ReadDir(sysClassNet)
	if err != nil {
		return names
	}
	for _, entry := range entries {
		name := entry.Name()
		if networks.IsManagedBridge(name) {
			continue
		}
		if st, err := os.Stat(filepath.Join(sysClassNet, name, "bridge")); err == nil && st.IsDir() {
			names = append(names, name)
		}
	}
	return names
}

// hostInterfaces returns the host interfaces that a bridged network can use.
func hostInterfaces() []string {
	if runtime.GOOS == "linux" {
		return linuxBridges("/sys/class/net")
	}
	// Skip unused interfaces on macOS (e.g., Thunderbolt ports).
	names := []string{}
	ifs, err := net.Interfaces()
	if err != nil {
		return names
	}
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 {
			continue
		}
		addrs, err := i.Addrs()
		if err != nil {
			continue
		}
		if slices.ContainsFunc(addrs, func(a net.Addr) bool {
			ipNet, ok := a.(*net.IPNet)
			return ok && ipNet.IP.To4() != nil
		}) {
			names = append(names, i.Name)
		}
	}
	slices.Sort(names)
	return names
}

// createArgs returns the arguments of `limactl network` for creating the network.
// It also rejects the name of an existing network, to keep the form open with the
// values rather than to show the error of `limactl network create` afterwards.
func (v *networksView) createArgs(name, mode, gateway, intf string) ([]string, error) {
	args, err := networkCreateArgs(name, mode, gateway, intf)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(v.networks, func(nw *network) bool { return nw.Name == name }) {
		return nil, fmt.Errorf("network %q already exists", name)
	}
	return args, nil
}

// networkCreateArgs validates the form values like `limactl network create` does,
// and returns the arguments of `limactl network`. Checking them here keeps the form
// open with the values when they are invalid.
func networkCreateArgs(name, mode, gateway, intf string) ([]string, error) {
	if name == "" {
		return nil, errors.New("the network name must be specified")
	}
	if err := networks.ValidateName(name, mode); err != nil {
		return nil, err
	}
	if !slices.Contains(networks.Modes, mode) {
		return nil, fmt.Errorf("invalid network mode %q (must be one of %s)", mode, strings.Join(networks.Modes, ", "))
	}
	args := []string{"create", name, "--mode", mode}
	if mode == networks.ModeBridged {
		if gateway != "" {
			return nil, fmt.Errorf("network mode %q does not support specifying the gateway", mode)
		}
		if intf == "" {
			return nil, fmt.Errorf("network mode %q requires specifying the interface", mode)
		}
		// `limactl network create` accepts any interface, but the config is rejected
		// later (e.g., when starting an instance) if the interface is not an identifier.
		if err := identifiers.Validate(intf); err != nil {
			return nil, fmt.Errorf("invalid interface %q: %w", intf, err)
		}
		return append(args, "--interface", intf), nil
	}
	if gateway == "" {
		return nil, fmt.Errorf("network mode %q requires specifying the gateway", mode)
	}
	if intf != "" {
		return nil, fmt.Errorf("network mode %q does not support specifying the interface", mode)
	}
	cidr := gateway
	if !strings.Contains(cidr, "/") {
		cidr += "/24"
	}
	ip, _, err := net.ParseCIDR(cidr)
	if err != nil {
		return nil, fmt.Errorf("invalid gateway %q (e.g., 192.168.42.1/24)", gateway)
	}
	if ip.IsUnspecified() || ip.IsLoopback() {
		return nil, fmt.Errorf("invalid gateway address %v", ip)
	}
	return append(args, "--gateway", gateway), nil
}

func (v *networksView) showInfo(nw *network) {
	b, err := json.MarshalIndent(nw, "", "  ")
	if err != nil {
		v.s.showTextView(" Info ", tview.Escape(err.Error()))
		return
	}
	v.s.showTextView(fmt.Sprintf(" %s ", nw.Name), tview.Escape(string(b)))
}

func (v *networksView) confirmDelete(nw *network) {
	// `limactl network delete` requires --force because it does not check whether
	// an instance still uses the network, so the confirmation says so.
	v.s.confirm(v.deleteConfirmText(nw), func() {
		v.run(v.neighbor(nw), "delete", "--force", nw.Name)
	})
}

// neighbor returns the name of the network after the given one, or before it if it
// is the last one, to keep the selection in place when the network is deleted.
func (v *networksView) neighbor(nw *network) string {
	i := slices.Index(v.networks, nw)
	switch {
	case i < 0:
		return ""
	case i+1 < len(v.networks):
		return v.networks[i+1].Name
	case i > 0:
		return v.networks[i-1].Name
	}
	return ""
}

func (v *networksView) deleteConfirmText(nw *network) string {
	text := fmt.Sprintf("DELETE network '%s'?\nInstances that use it will fail to start.", nw.Name)
	if v.isLastUserNet(nw) {
		text += fmt.Sprintf("\n\nLima always keeps a %s network, so the network '%s' will be re-created with the default settings.",
			networks.ModeUserV2, networks.ModeUserV2)
	}
	return text
}

// isLastUserNet returns true if the network is the only user-v2 network with a gateway.
// Lima re-creates the default "user-v2" network when the config has no such network,
// so deleting the last one does not leave the list without a user-v2 network.
func (v *networksView) isLastUserNet(nw *network) bool {
	isUserNet := func(n *network) bool { return n.Mode == networks.ModeUserV2 && n.Gateway != nil }
	if !isUserNet(nw) {
		return false
	}
	for _, other := range v.networks {
		if other.Name != nw.Name && isUserNet(other) {
			return false
		}
	}
	return true
}

// listNetworks returns the networks, and the warnings and errors that
// `limactl network ls` printed, or "" if none.
func listNetworks(ctx context.Context, limactl string) (nws []*network, warning string, err error) {
	cmd := exec.CommandContext(ctx, limactl, "network", "ls", "--json")
	// Buffer stderr rather than writing it to the terminal, like listInstances.
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, "", fmt.Errorf("failed to run `limactl network ls --json`: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	nws, err = parseNetworks(out)
	if err != nil {
		return nil, "", fmt.Errorf("failed to parse `limactl network ls --json`: %w", err)
	}
	return nws, strings.TrimSpace(logTimeRegexp.ReplaceAllString(stderr.String(), "")), nil
}

// parseNetworks parses the output of `limactl network ls --json`: one JSON object per network.
func parseNetworks(out []byte) ([]*network, error) {
	var res []*network
	dec := json.NewDecoder(bytes.NewReader(out))
	for dec.More() {
		var nw network
		if err := dec.Decode(&nw); err != nil {
			return nil, err
		}
		res = append(res, &nw)
	}
	slices.SortFunc(res, func(a, b *network) int { return strings.Compare(a.Name, b.Name) })
	return res, nil
}
