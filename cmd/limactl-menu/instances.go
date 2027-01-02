// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/docker/go-units"
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/store"
)

// instancesView is the view for managing the instances.
type instancesView struct {
	s     *State
	insts []*limatype.Instance
}

func newInstancesView(s *State) *instancesView {
	return &instancesView{s: s}
}

func (*instancesView) title() string { return "Instances" }

func (v *instancesView) load(ctx context.Context) (func(), error) {
	insts, err := listInstances(ctx, v.s.limactl)
	if err != nil {
		return nil, err
	}
	return func() { v.insts = insts }, nil
}

func (v *instancesView) header() string { return v.headerForWidth(0) }

func (v *instancesView) headerForWidth(width int) string {
	showCreated, showModified := v.columnsForWidth(width)
	return fmtHeaderFor(showCreated, showModified)
}

func (v *instancesView) rows() []string { return v.rowsForWidth(0) }

func (v *instancesView) rowsForWidth(width int) []string {
	showCreated, showModified := v.columnsForWidth(width)
	rows := make([]string, len(v.insts))
	for i, in := range v.insts {
		rows[i] = fmtInstFor(in, showCreated, showModified)
	}
	return rows
}

func (v *instancesView) columnsForWidth(width int) (showCreated, showModified bool) {
	return selectDateColumns(width, func(showCreated, showModified bool) int {
		maxW := len(fmtHeaderFor(showCreated, showModified))
		for _, in := range v.insts {
			w := statusIconWidth + len(fmtInstFields(in, showCreated, showModified))
			if in.Protected {
				w += len(" [PROTECTED]")
			}
			maxW = max(maxW, w)
		}
		return maxW
	})
}

func (v *instancesView) rowKey(i int) string { return v.insts[i].Name }

func (*instancesView) emptyText() string {
	return "No Lima instances found. Press [::b]F7[::-] or [::b]c[::-] to create an instance."
}

func (v *instancesView) selectRow(i int) { v.showActions(v.insts[i]) }

func (*instancesView) footer() string {
	return "[::r]F2[::-] Start/Stop  [::r]F3[::-] Info  [::r]F7[::-] Create  [::r]F8[::-] Delete"
}

func (*instancesView) help() string {
	return `  [green]F2[-] / [green]S[-]       Start / Stop toggle
  [green]F3[-] / [green]i[-]       Show instance info
  [green]F7[-] / [green]c[-]       Create a new instance
  [green]F8[-] / [green]d[-]       Delete instance
  [green]Enter[-]        Open actions menu
  [green]s[-]            Shell into instance
  [green]r[-]            Restart instance`
}

func (v *instancesView) handleKey(e *tcell.EventKey, row int) *tcell.EventKey {
	s := v.s
	if e.Key() == tcell.KeyF7 || e.Rune() == 'c' || e.Rune() == 'C' {
		s.showCreateForm()
		return nil
	}

	if row < 0 {
		return e
	}
	in := v.insts[row]

	switch e.Key() {
	case tcell.KeyF2:
		v.toggleStartStop(in)
		return nil
	case tcell.KeyF3:
		v.showInfo(in)
		return nil
	case tcell.KeyF8:
		v.confirmDelete(in)
		return nil
	case tcell.KeyRune:
		switch e.Rune() {
		case 's':
			s.execCmd("shell", in.Name)
			return nil
		case 'i', 'I':
			v.showInfo(in)
			return nil
		case 'S':
			v.toggleStartStop(in)
			return nil
		case 'r', 'R':
			v.confirmRestart(in)
			return nil
		case 'd', 'D':
			v.confirmDelete(in)
			return nil
		}
	}
	return e
}

func (v *instancesView) toggleStartStop(in *limatype.Instance) {
	if in.Status == limatype.StatusRunning {
		v.s.confirm(fmt.Sprintf("Confirm stop '%s'?", in.Name), func() { v.s.execCmd("stop", in.Name) })
	} else {
		v.s.execCmd("start", in.Name)
	}
}

func (v *instancesView) confirmRestart(in *limatype.Instance) {
	v.s.confirm(fmt.Sprintf("Confirm restart '%s'?", in.Name), func() { v.s.execCmd("restart", in.Name) })
}

func (v *instancesView) confirmDelete(in *limatype.Instance) {
	v.s.confirm(fmt.Sprintf("DELETE instance '%s'?\nThis cannot be undone.", in.Name), func() { v.s.execCmd("delete", in.Name) })
}

func (v *instancesView) fileActions() []action {
	return []action{
		{"New instance...", v.s.showCreateForm},
		{"Open a template file...", v.s.showOpenTemplate},
	}
}

// actions returns the items of the Edit menu: the actions for the selected instance.
func (v *instancesView) actions(row int) []action {
	if row < 0 {
		return nil
	}
	return v.instanceActions(v.insts[row])
}

func (v *instancesView) showActions(in *limatype.Instance) {
	v.s.showActions(fmt.Sprintf(" Actions for %s ", in.Name), v.instanceActions(in))
}

// instanceActions returns the actions for the instance.
func (v *instancesView) instanceActions(in *limatype.Instance) []action {
	s := v.s
	return []action{
		{"Shell", func() { s.execCmd("shell", in.Name) }},
		{"Start / Stop Toggle", func() { v.toggleStartStop(in) }},
		{"Restart", func() { v.confirmRestart(in) }},
		{"Show Info", func() { v.showInfo(in) }},
		{"Show Ports", func() { v.showPorts(in) }},
		{"Protect", func() { s.execCmd("protect", in.Name) }},
		{"Unprotect", func() {
			s.confirm(fmt.Sprintf("Confirm unprotect '%s'?", in.Name), func() { s.execCmd("unprotect", in.Name) })
		}},
		{"Delete", func() { v.confirmDelete(in) }},
	}
}

func fmtConcreteTime(t *time.Time) string {
	if t == nil || t.IsZero() {
		return "-"
	}
	return t.Format(time.RFC3339)
}

func (v *instancesView) showInfo(in *limatype.Instance) {
	prot := "No"
	if in.Protected {
		prot = "Yes"
	}
	var b strings.Builder
	fmt.Fprintf(&b, `Status:       %s
Hostname:     %s
VM Type:      %s
Architecture: %s
CPUs:         %d
Memory:       %s
Disk:         %s
SSH Port:     %d
SSH Address:  %s
Protected:    %s
Lima Version: %s
Created:      %s
Modified:     %s`, statusTag(in.Status), tview.Escape(in.Hostname), in.VMType, in.Arch, in.CPUs, units.BytesSize(float64(in.Memory)), units.BytesSize(float64(in.Disk)), in.SSHLocalPort, tview.Escape(in.SSHAddress), prot, tview.Escape(in.LimaVersion), fmtConcreteTime(in.Created), fmtConcreteTime(in.Modified))

	if len(in.Errors) > 0 {
		b.WriteString("\n\nErrors:\n")
		for _, e := range in.Errors {
			fmt.Fprintf(&b, "  - %s\n", tview.Escape(e.Error()))
		}
	}
	if in.Message != "" {
		fmt.Fprintf(&b, "\n\nMessage:\n  %s", tview.Escape(in.Message))
	}

	v.s.showTextView(" Info ", b.String())
}

func (v *instancesView) showPorts(in *limatype.Instance) {
	s := v.s
	out, err := exec.CommandContext(s.ctx, s.limactl, "list", "--format", `{{range .PortForwards}}{{.GuestIP}}:{{.GuestPort}} -> {{.HostIP}}:{{.HostPort}}{{"\n"}}{{end}}`, in.Name).CombinedOutput()
	if err != nil {
		s.showTextView(" Error ", "Failed to get ports: "+tview.Escape(err.Error()))
		return
	}
	p := strings.TrimSpace(string(out))
	if p == "" {
		p = "No port forwards configured"
	}
	s.showTextView(" Port Forwards ", "Port Forwards for "+in.Name+"\n\n"+tview.Escape(p))
}

const (
	rowFormatCompact = "%-16s  %-10s  %-8s  %-4s  %-8s  %s"
	rowFormatCreated = "%-16s  %-10s  %-8s  %-4s  %-8s  %-8s  %s"
	// rowFormat lays out the columns of a menu row: NAME, STATUS, ARCH, CPUS,
	// MEMORY, VMTYPE, CREATED and MODIFIED. fmtHeader uses the same format, so
	// that the column titles stay aligned with the values.
	rowFormat = "%-16s  %-10s  %-8s  %-4s  %-8s  %-8s  %-22s  %s"

	// statusIconWidth is the display width of the status icon plus the two
	// spaces after it. The header is indented by the same amount.
	statusIconWidth = 3
)

func selectDateColumns(width int, maxWidthFn func(showCreated, showModified bool) int) (showCreated, showModified bool) {
	if width <= 0 || maxWidthFn(true, true) <= width {
		return true, true
	}
	if maxWidthFn(true, false) <= width {
		return true, false
	}
	return false, false
}

func fmtHeader() string {
	return fmtHeaderFor(true, true)
}

func fmtHeaderFor(showCreated, showModified bool) string {
	var cols string
	switch {
	case showCreated && showModified:
		cols = fmt.Sprintf(rowFormat, "NAME", "STATUS", "ARCH", "CPUS", "MEMORY", "VMTYPE", "CREATED", "MODIFIED")
	case showCreated:
		cols = fmt.Sprintf(rowFormatCreated, "NAME", "STATUS", "ARCH", "CPUS", "MEMORY", "VMTYPE", "CREATED")
	default:
		cols = fmt.Sprintf(rowFormatCompact, "NAME", "STATUS", "ARCH", "CPUS", "MEMORY", "VMTYPE")
	}
	return strings.Repeat(" ", statusIconWidth) + cols
}

func fmtInstFields(in *limatype.Instance, showCreated, showModified bool) string {
	name := in.Name
	if len(name) > 16 {
		name = name[:13] + "..."
	}

	cpus := strconv.Itoa(in.CPUs)
	memory := units.BytesSize(float64(in.Memory))

	vmType := in.VMType
	if vmType == "" {
		vmType = "-"
	}

	switch {
	case showCreated && showModified:
		return fmt.Sprintf(rowFormat, name, in.Status, in.Arch, cpus, memory, vmType, store.FormatTimeAgo(in.Created), store.FormatTimeAgo(in.Modified))
	case showCreated:
		return fmt.Sprintf(rowFormatCreated, name, in.Status, in.Arch, cpus, memory, vmType, store.FormatTimeAgo(in.Created))
	default:
		return fmt.Sprintf(rowFormatCompact, name, in.Status, in.Arch, cpus, memory, vmType)
	}
}

func fmtInst(in *limatype.Instance) string {
	return fmtInstFor(in, true, true)
}

func fmtInstFor(in *limatype.Instance, showCreated, showModified bool) string {
	icon := map[limatype.Status]string{
		limatype.StatusRunning:    "[green]●[-]",
		limatype.StatusStopped:    "[red]●[-]",
		limatype.StatusBroken:     "[yellow]●[-]",
		limatype.StatusInstalling: "[blue]◐[-]",
	}[in.Status]
	if icon == "" {
		icon = "[gray]○[-]"
	}

	prot := ""
	if in.Protected {
		prot = " " + tview.Escape("[PROTECTED]")
	}

	return fmt.Sprintf("%s  %s%s", icon, fmtInstFields(in, showCreated, showModified), prot)
}

func listInstances(ctx context.Context, limactl string) ([]*limatype.Instance, error) {
	cmd := exec.CommandContext(ctx, limactl, "list", "--json")
	// Buffer stderr rather than writing it to the terminal, so that warnings such as
	// "No instance found. Run `limactl create` ..." do not reappear when the menu
	// suspends the TUI to run another limactl command.
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	// The output is read at once rather than decoded while limactl runs, so that
	// limactl is always waited for, even when the output cannot be decoded.
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("failed to run `limactl list --json`: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	var res []*limatype.Instance
	dec := json.NewDecoder(bytes.NewReader(out))
	for dec.More() {
		var in limatype.Instance
		if err := dec.Decode(&in); err != nil {
			return nil, fmt.Errorf("failed to parse `limactl list --json`: %w", err)
		}
		res = append(res, &in)
	}
	slices.SortFunc(res, func(a, b *limatype.Instance) int {
		if (a.Status == limatype.StatusRunning) != (b.Status == limatype.StatusRunning) {
			if a.Status == limatype.StatusRunning {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return res, nil
}

func statusTag(st limatype.Status) string {
	return map[limatype.Status]string{
		limatype.StatusRunning:    "[green]RUNNING[-]",
		limatype.StatusStopped:    "[red]STOPPED[-]",
		limatype.StatusBroken:     "[yellow]BROKEN[-]",
		limatype.StatusInstalling: "[blue]INSTALLING[-]",
	}[st]
}
