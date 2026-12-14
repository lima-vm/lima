// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/networks"
)

// newNetworksTestState returns a State showing a networks view with the given networks.
// The limactl commands run by the view are recorded in *ran instead of being run.
func newNetworksTestState(t *testing.T, nws ...*network) (s *State, ran *[][]string) {
	t.Helper()
	s = &State{ctx: t.Context(), app: tview.NewApplication()}
	v := newNetworksView(s).(*networksView)
	v.networks = nws
	v.interfaces = func() []string { return []string{"en0", "en1"} }
	ran = &[][]string{}
	v.run = func(key string, args ...string) {
		*ran = append(*ran, append([]string{key}, args...))
	}
	s.setViews(v)
	s.buildUI()
	s.populateList()
	s.app.SetFocus(s.list)
	return s, ran
}

// typeIntoFocus types the text into the focused widget.
func typeIntoFocus(s *State, text string) {
	for _, r := range text {
		s.app.GetFocus().InputHandler()(tcell.NewEventKey(tcell.KeyRune, r, tcell.ModNone), func(p tview.Primitive) { s.app.SetFocus(p) })
	}
}

var (
	netShared = &network{Name: "vmnet", Network: networks.Network{
		Mode:    networks.ModeShared,
		Gateway: net.ParseIP("192.168.105.1").To4(),
		NetMask: net.ParseIP("255.255.255.0").To4(),
	}}
	netBridged = &network{Name: "lan", Network: networks.Network{
		Mode:      networks.ModeBridged,
		Interface: "en0",
	}}
)

func TestParseNetworks(t *testing.T) {
	out := `{"name":"user-v2","mode":"user-v2","gateway":"192.168.104.1","netmask":"255.255.255.0"}
{"name":"bridged","mode":"bridged","interface":"en0"}
`
	nws, err := parseNetworks([]byte(out))
	assert.NilError(t, err)
	assert.Equal(t, len(nws), 2)
	assert.Equal(t, nws[0].Name, "bridged", "the networks are sorted by name")
	assert.Equal(t, nws[0].Interface, "en0")
	assert.Equal(t, nws[1].Mode, networks.ModeUserV2)
	assert.Equal(t, fmtGateway(&nws[1].Network), "192.168.104.1/24")

	nws, err = parseNetworks(nil)
	assert.NilError(t, err)
	assert.Equal(t, len(nws), 0)

	_, err = parseNetworks([]byte("{"))
	assert.ErrorContains(t, err, "")
}

func TestFmtNetwork(t *testing.T) {
	assert.Equal(t, fmtNetwork(netShared), "vmnet             shared    192.168.105.1/24    -")
	assert.Equal(t, fmtNetwork(netBridged), "lan               bridged   -                   en0")
	long := &network{Name: "a-very-long-network-name", Network: networks.Network{Mode: networks.ModeHost}}
	assert.Assert(t, strings.HasPrefix(fmtNetwork(long), "a-very-long-n... "), fmtNetwork(long))
	// Text that looks like a tview color tag is shown as is.
	tagged := &network{Name: "[red]", Network: networks.Network{Mode: networks.ModeBridged, Interface: "en0"}}
	assert.Assert(t, strings.HasPrefix(fmtNetwork(tagged), "[red[]"), fmtNetwork(tagged))
}

func TestFmtGateway(t *testing.T) {
	gw := net.ParseIP("192.168.42.1")
	for _, tc := range []struct {
		nw   networks.Network
		want string
	}{
		{networks.Network{}, "-"},
		{networks.Network{Gateway: gw, NetMask: net.ParseIP("255.255.255.0")}, "192.168.42.1/24"},
		{networks.Network{Gateway: gw.To4(), NetMask: net.ParseIP("255.255.0.0").To4()}, "192.168.42.1/16"},
		// A network without a netmask has the default netmask.
		{networks.Network{Gateway: gw}, "192.168.42.1/24"},
		// A netmask that is not a mask is not shown as "<nil>".
		{networks.Network{Gateway: gw, NetMask: net.ParseIP("255.0.255.0")}, "192.168.42.1"},
		{networks.Network{Gateway: net.ParseIP("fd00::1")}, "fd00::1"},
	} {
		assert.Equal(t, fmtGateway(&tc.nw), tc.want)
	}
}

func TestNetworksViewRows(t *testing.T) {
	s, _ := newNetworksTestState(t, netShared, netBridged)
	assert.DeepEqual(t, listTexts(s), []string{fmtNetwork(netShared), fmtNetwork(netBridged)})
	assert.Equal(t, s.currentKey(), "vmnet")

	s, _ = newNetworksTestState(t)
	assert.Equal(t, len(listTexts(s)), 1)
	assert.Assert(t, strings.Contains(listTexts(s)[0], "No Lima networks found"))
	assert.Equal(t, s.currentRow(), -1)
}

func TestNetworksViewFileMenu(t *testing.T) {
	s, _ := newNetworksTestState(t)
	assert.DeepEqual(t, actionNames(s.fileMenu()), []string{"New network...", "", "Exit"})
}

func TestNetworksViewEditMenu(t *testing.T) {
	s, _ := newNetworksTestState(t, netShared)
	assert.DeepEqual(t, actionNames(s.editMenu()), []string{"Info", "Delete"})

	s, _ = newNetworksTestState(t)
	assert.Equal(t, len(s.editMenu()), 0)
}

func TestNetworksViewCreate(t *testing.T) {
	s, ran := newNetworksTestState(t)
	assert.Assert(t, pressRune(s, 'c') == nil)
	typeIntoFocus(s, "mynet")
	sendKey(s, tcell.KeyTab) // to the Mode drop-down, which defaults to user-v2
	sendKey(s, tcell.KeyTab) // to the Gateway field
	typeIntoFocus(s, "192.168.42.1/24")
	sendKey(s, tcell.KeyTab) // to the Create button: the Interface drop-down is disabled
	button, ok := s.app.GetFocus().(*tview.Button)
	assert.Assert(t, ok && button.GetLabel() == "Create", "%T", s.app.GetFocus())
	sendKey(s, tcell.KeyEnter)
	assert.DeepEqual(t, *ran, [][]string{{"mynet", "create", "mynet", "--mode", "user-v2", "--gateway", "192.168.42.1/24"}})
}

func TestNetworksViewCreateBridged(t *testing.T) {
	s, ran := newNetworksTestState(t)
	pressRune(s, 'c')
	typeIntoFocus(s, "br")
	sendKey(s, tcell.KeyTab)
	mode, ok := s.app.GetFocus().(*tview.DropDown)
	assert.Assert(t, ok, "%T", s.app.GetFocus())
	mode.SetCurrentOption(slices.Index(networks.Modes, networks.ModeBridged))
	assert.Equal(t, s.app.GetFocus(), tview.Primitive(mode), "selecting a mode does not move the focus")
	// The Gateway field is disabled, so Tab goes to the Interface drop-down.
	sendKey(s, tcell.KeyTab)
	intf, ok := s.app.GetFocus().(*tview.DropDown)
	assert.Assert(t, ok && intf != mode, "%T", s.app.GetFocus())
	_, option := intf.GetCurrentOption()
	assert.Equal(t, option, "en0")
	intf.SetCurrentOption(1)     // en1
	sendKey(s, tcell.KeyBacktab) // back to Mode
	for i, m := range networks.Modes {
		if m == networks.ModeBridged {
			continue
		}
		mode.SetCurrentOption(i)
		_, option = intf.GetCurrentOption()
		assert.Equal(t, option, "", m)
	}
	mode.SetCurrentOption(slices.Index(networks.Modes, networks.ModeBridged))
	sendKey(s, tcell.KeyTab) // back to Interface
	sendKey(s, tcell.KeyTab) // to the Create button
	sendKey(s, tcell.KeyEnter)
	assert.DeepEqual(t, *ran, [][]string{{"br", "create", "br", "--mode", "bridged", "--interface", "en1"}})
}

func TestLinuxBridges(t *testing.T) {
	dir := t.TempDir()
	for _, path := range []string{"eth0", "br0/bridge", "lima-shared/bridge"} {
		assert.NilError(t, os.MkdirAll(filepath.Join(dir, path), 0o700))
	}
	assert.DeepEqual(t, linuxBridges(dir), []string{"br0"})
}

func TestNetworkCreateArgsNameLength(t *testing.T) {
	const gateway = "192.168.42.1"
	for _, mode := range []string{networks.ModeShared, networks.ModeHost} {
		_, err := networkCreateArgs("my-network", mode, gateway, "")
		assert.NilError(t, err)
		_, err = networkCreateArgs("my-network1", mode, gateway, "")
		if runtime.GOOS == "linux" {
			assert.ErrorContains(t, err, "too long")
		} else {
			assert.NilError(t, err)
		}
	}
	_, err := networkCreateArgs("my-network1", networks.ModeUserV2, gateway, "")
	assert.NilError(t, err)
	_, err = networkCreateArgs("my-network1", networks.ModeBridged, "", "br0")
	assert.NilError(t, err)
}

func TestNetworkCreateArgs(t *testing.T) {
	args, err := networkCreateArgs("br", networks.ModeBridged, "", "en0")
	assert.NilError(t, err)
	assert.DeepEqual(t, args, []string{"create", "br", "--mode", "bridged", "--interface", "en0"})

	args, err = networkCreateArgs("h", networks.ModeHost, "192.168.42.1", "")
	assert.NilError(t, err)
	assert.DeepEqual(t, args, []string{"create", "h", "--mode", "host", "--gateway", "192.168.42.1"})

	for _, tc := range []struct {
		name, mode, gateway, intf, err string
	}{
		{"", networks.ModeUserV2, "192.168.42.1", "", "must be specified"},
		{"bad name", networks.ModeUserV2, "192.168.42.1", "", "invalid network name"},
		{"n", "vde", "192.168.42.1", "", "invalid network mode"},
		{"n", networks.ModeBridged, "192.168.42.1", "en0", "does not support specifying the gateway"},
		{"n", networks.ModeBridged, "", "", "requires specifying the interface"},
		{"n", networks.ModeBridged, "", "en 0", "invalid interface"},
		{"n", networks.ModeShared, "", "", "requires specifying the gateway"},
		{"n", networks.ModeShared, "192.168.42.1", "en0", "does not support specifying the interface"},
		{"n", networks.ModeShared, "not-an-ip", "", "invalid gateway"},
		{"n", networks.ModeShared, "127.0.0.1", "", "invalid gateway address"},
		{"n", networks.ModeShared, "0.0.0.0/24", "", "invalid gateway address"},
	} {
		_, err := networkCreateArgs(tc.name, tc.mode, tc.gateway, tc.intf)
		assert.ErrorContains(t, err, tc.err, "%+v", tc)
	}
}

func TestNetworksViewCreateKeepsFormOnError(t *testing.T) {
	s, ran := newNetworksTestState(t)
	pressRune(s, 'c')
	typeIntoFocus(s, "mynet")
	// The gateway is missing.
	for range 3 {
		sendKey(s, tcell.KeyTab) // Mode, Gateway, and the Create button
	}
	sendKey(s, tcell.KeyEnter)
	assert.Equal(t, len(*ran), 0)
	assert.Assert(t, s.app.GetFocus() != s.list, "the error is shown")

	// Closing the error goes back to the form, which keeps the values.
	sendKey(s, tcell.KeyEnter) // OK
	button, ok := s.app.GetFocus().(*tview.Button)
	assert.Assert(t, ok, "the form is open again: %T", s.app.GetFocus())
	assert.Equal(t, button.GetLabel(), "Create")
	for range 3 {
		sendKey(s, tcell.KeyBacktab) // Gateway (skipping the disabled Interface), Mode, and Name
	}
	name, ok := s.app.GetFocus().(*tview.InputField)
	assert.Assert(t, ok, "%T", s.app.GetFocus())
	assert.Equal(t, name.GetText(), "mynet")
}

func TestNetworksViewCreateRejectsExistingName(t *testing.T) {
	s, ran := newNetworksTestState(t, netShared)
	v := s.currentView().(*networksView)
	_, err := v.createArgs(netShared.Name, networks.ModeUserV2, "192.168.42.1/24", "")
	assert.ErrorContains(t, err, "already exists")
	_, err = v.createArgs("other", networks.ModeUserV2, "192.168.42.1/24", "")
	assert.NilError(t, err)

	pressRune(s, 'c')
	typeIntoFocus(s, netShared.Name)
	sendKey(s, tcell.KeyTab) // to Mode
	sendKey(s, tcell.KeyTab) // to Gateway
	typeIntoFocus(s, "192.168.42.1/24")
	sendKey(s, tcell.KeyTab) // to the Create button
	sendKey(s, tcell.KeyEnter)
	assert.Equal(t, len(*ran), 0, "the command is not run for a name that is taken")
	assert.Assert(t, s.app.GetFocus() != s.list, "the error is shown")
}

func TestNetworksViewDeleteLastUserNet(t *testing.T) {
	userNet := func(name string) *network {
		return &network{Name: name, Network: networks.Network{
			Mode:    networks.ModeUserV2,
			Gateway: net.ParseIP("192.168.104.1").To4(),
			NetMask: net.ParseIP("255.255.255.0").To4(),
		}}
	}
	text := func(del *network, nws ...*network) string {
		s, _ := newNetworksTestState(t, nws...)
		return s.currentView().(*networksView).deleteConfirmText(del)
	}
	def, mine := userNet("user-v2"), userNet("mynet")

	// The only user-v2 network is re-created by Lima, so the confirmation says so.
	assert.Assert(t, strings.Contains(text(def, netShared, def), "will be re-created"))
	assert.Assert(t, strings.Contains(text(mine, mine, netShared), "will be re-created"))

	// With another user-v2 network left, nothing is re-created.
	got := text(mine, mine, def)
	assert.Assert(t, strings.Contains(got, "DELETE network 'mynet'"), got)
	assert.Assert(t, !strings.Contains(got, "re-created"), got)

	// A network of another mode is not affected either.
	assert.Assert(t, !strings.Contains(text(netShared, netShared, def), "re-created"))
}

func TestNetworksViewInfo(t *testing.T) {
	s, _ := newNetworksTestState(t, netShared)
	assert.Assert(t, pressRune(s, 'i') == nil)
	tv, ok := s.app.GetFocus().(*tview.TextView)
	assert.Assert(t, ok)
	assert.Equal(t, tv.GetTitle(), " vmnet ")
	assert.Assert(t, strings.Contains(tv.GetText(false), `"gateway": "192.168.105.1"`), tv.GetText(false))
}

func TestNetworksViewDeleteAsksFirst(t *testing.T) {
	s, ran := newNetworksTestState(t, netShared)
	assert.Assert(t, pressRune(s, 'd') == nil)
	assert.Equal(t, len(*ran), 0, "nothing is deleted before confirming")
	sendKey(s, tcell.KeyLeft)  // Select Yes (confirmation defaults to No).
	sendKey(s, tcell.KeyEnter) // Yes
	assert.DeepEqual(t, *ran, [][]string{{"", "delete", "--force", "vmnet"}})
}

func TestNetworksViewDeleteSelectsNeighbor(t *testing.T) {
	a := &network{Name: "a", Network: networks.Network{Mode: networks.ModeBridged, Interface: "en0"}}
	b := &network{Name: "b", Network: networks.Network{Mode: networks.ModeBridged, Interface: "en0"}}
	c := &network{Name: "c", Network: networks.Network{Mode: networks.ModeBridged, Interface: "en0"}}
	s, ran := newNetworksTestState(t, a, b, c)
	v := s.currentView().(*networksView)
	assert.Equal(t, v.neighbor(a), "b")
	assert.Equal(t, v.neighbor(b), "c")
	assert.Equal(t, v.neighbor(c), "b", "the last network is followed by nothing")
	assert.Equal(t, v.neighbor(&network{Name: "other"}), "")

	// After deleting b, the row of c is selected rather than the first row.
	s.list.SetCurrentItem(1)
	pressRune(s, 'd')
	sendKey(s, tcell.KeyLeft)  // Select Yes (confirmation defaults to No).
	sendKey(s, tcell.KeyEnter) // Yes
	assert.DeepEqual(t, *ran, [][]string{{"c", "delete", "--force", "b"}})

	s, _ = newNetworksTestState(t, a)
	assert.Equal(t, s.currentView().(*networksView).neighbor(a), "")
}

func TestNetworksViewRunsLimactlNetwork(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as limactl")
	}
	// The fake limactl records its arguments, and lists no networks.
	dir := t.TempDir()
	limactl := filepath.Join(dir, "limactl")
	script := "#!/bin/sh\nif [ \"$2\" != ls ]; then echo \"$@\" >>" + filepath.Join(dir, "args") + "; fi\n"
	assert.NilError(t, os.WriteFile(limactl, []byte(script), 0o755))

	s := &State{ctx: t.Context(), app: tview.NewApplication(), limactl: limactl}
	s.runAsync = func(work, done func()) {
		work()
		done()
	}
	s.setViews(newNetworksView(s))
	s.buildUI()
	s.populateList()
	v := s.currentView().(*networksView)
	v.run("", "delete", "--force", "vmnet")
	got, err := os.ReadFile(filepath.Join(dir, "args"))
	assert.NilError(t, err)
	assert.Equal(t, string(got), "network delete --force vmnet\n")
	assert.Assert(t, s.cancelCmd == nil)
}

func TestNetworksViewShowsListWarning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as limactl")
	}
	limactl := filepath.Join(t.TempDir(), "limactl")
	script := `#!/bin/sh
echo '{"name":"shared","mode":"shared","gateway":"192.168.105.1","netmask":"255.255.255.0"}'
echo 'time="2026-12-07T10:00:00-06:00" level=warning msg="No network matching foo found."' >&2
`
	assert.NilError(t, os.WriteFile(limactl, []byte(script), 0o755))
	s, _ := newNetworksTestState(t)
	s.limactl = limactl
	s.runAsync = func(work, done func()) {
		work()
		done()
	}
	s.loadView("")
	assert.Equal(t, listTexts(s)[0][:6], "shared")
	// The warning is shown in the status line, which does not replace the list.
	assert.Equal(t, s.app.GetFocus(), tview.Primitive(s.list))
	assert.Assert(t, s.status != nil)
	text := s.status.GetText(true)
	assert.Assert(t, strings.Contains(text, "limactl network ls:"), text)
	assert.Assert(t, strings.Contains(text, "No network matching"), text)
}
