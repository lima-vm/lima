// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"

	"github.com/docker/go-units"
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/lima-vm/lima/v2/pkg/localpathutil"
	"github.com/lima-vm/lima/v2/pkg/store"
)

// disksView is the view for managing the disks (`limactl disk`).
type disksView struct {
	s     *State
	disks []*store.Disk
	// run runs `limactl disk ARGS...` and then selects the row with the given key.
	// It is replaced in the tests.
	run func(key string, args ...string)
}

func newDisksView(s *State) view {
	v := &disksView{s: s}
	v.run = v.runDiskCmd
	return v
}

func (*disksView) title() string { return "Disks" }

func (v *disksView) load(ctx context.Context) (func(), error) {
	disks, err := listDisks(ctx, v.s.limactl)
	if err != nil {
		return nil, err
	}
	return func() { v.disks = disks }, nil
}

// diskRowFormat lays out the columns of a disk row: NAME, SIZE, FORMAT and IN-USE-BY.
const diskRowFormat = "%-16s  %-10s  %-8s  %s"

func (*disksView) header() string {
	return fmt.Sprintf(diskRowFormat, "NAME", "SIZE", "FORMAT", "IN-USE-BY")
}

func (v *disksView) rows() []string {
	rows := make([]string, len(v.disks))
	for i, d := range v.disks {
		rows[i] = fmtDisk(d)
	}
	return rows
}

func fmtDisk(d *store.Disk) string {
	name := d.Name
	if len(name) > 16 {
		name = name[:13] + "..."
	}
	inUseBy := d.Instance
	if inUseBy == "" {
		inUseBy = "-"
	}
	return tview.Escape(fmt.Sprintf(diskRowFormat, name, units.BytesSize(float64(d.Size)), d.Format, inUseBy))
}

func (v *disksView) rowKey(i int) string { return v.disks[i].Name }

func (*disksView) emptyText() string {
	return "No Lima disks found. Press [::b]F7[::-] or [::b]c[::-] to create a disk."
}

func (v *disksView) selectRow(i int) {
	d := v.disks[i]
	v.s.showActions(fmt.Sprintf(" Actions for %s ", d.Name), v.diskActions(d))
}

func (v *disksView) actions(row int) []action {
	acts := []action{
		{"Create a disk...", v.showCreate},
		{"Import a disk...", v.showImport},
	}
	if row < 0 {
		return acts
	}
	return append(acts, v.diskActions(v.disks[row])...)
}

// diskActions returns the actions for the disk.
func (v *disksView) diskActions(d *store.Disk) []action {
	acts := []action{{"Resize...", func() { v.showResize(d) }}}
	if d.Instance != "" {
		acts = append(acts, action{"Unlock", func() { v.confirmUnlock(d) }})
	}
	return append(acts, action{"Delete", func() { v.confirmDelete(d) }})
}

func (*disksView) footer() string {
	return "[::r]F7[::-] Create  [::r]F8[::-] Delete"
}

func (*disksView) help() string {
	return `  [green]F7[-] / [green]c[-]       Create a disk
  [green]F8[-] / [green]d[-]       Delete disk
  [green]Enter[-]        Open actions menu
  [green]r[-]            Resize disk
  [green]u[-]            Unlock disk`
}

func (v *disksView) handleKey(e *tcell.EventKey, row int) *tcell.EventKey {
	if e.Key() == tcell.KeyF7 || e.Rune() == 'c' || e.Rune() == 'C' {
		v.showCreate()
		return nil
	}
	if row < 0 {
		return e
	}
	d := v.disks[row]
	switch {
	case e.Key() == tcell.KeyF8, e.Rune() == 'd', e.Rune() == 'D':
		v.confirmDelete(d)
	case e.Rune() == 'r', e.Rune() == 'R':
		v.showResize(d)
	case e.Rune() == 'u', e.Rune() == 'U':
		v.confirmUnlock(d)
	default:
		return e
	}
	return nil
}

func (v *disksView) showCreate() {
	v.s.showInputForm(" Create a disk ", "Create", []inputField{
		{label: "Name"},
		{label: "Size", text: "10GiB"},
	}, func(values []string) error {
		name, size := values[0], values[1]
		if name == "" {
			return errors.New("the disk name must be specified")
		}
		if err := validateDiskSize(size); err != nil {
			return err
		}
		v.run(name, "create", name, "--size", size)
		return nil
	})
}

func (v *disksView) showImport() {
	v.s.showInputForm(" Import a disk ", "Import", []inputField{
		{label: "Name"},
		{label: "File", width: 60},
	}, func(values []string) error {
		name := values[0]
		if name == "" {
			return errors.New("the disk name must be specified")
		}
		if values[1] == "" {
			return errors.New("the disk file must be specified")
		}
		file, err := localpathutil.Expand(values[1])
		if err != nil {
			return err
		}
		v.run(name, "import", name, file)
		return nil
	})
}

func (v *disksView) showResize(d *store.Disk) {
	v.s.showInputForm(fmt.Sprintf(" Resize %s ", d.Name), "Resize", []inputField{
		{label: "Size", text: units.BytesSize(float64(d.Size))},
	}, func(values []string) error {
		if err := validateDiskSize(values[0]); err != nil {
			return err
		}
		v.run(d.Name, "resize", d.Name, "--size", values[0])
		return nil
	})
}

func (v *disksView) confirmUnlock(d *store.Disk) {
	if d.Instance == "" {
		v.s.showTextView(" Unlock ", fmt.Sprintf("Disk %q is not in use.", d.Name))
		return
	}
	v.s.confirm(fmt.Sprintf("Unlock disk '%s' from instance '%s'?", d.Name, d.Instance), func() {
		v.run(d.Name, "unlock", d.Name)
	})
}

func (v *disksView) confirmDelete(d *store.Disk) {
	v.s.confirm(fmt.Sprintf("DELETE disk '%s'?\nThis cannot be undone.", d.Name), func() {
		v.run(d.Name, "delete", d.Name)
	})
}

// validateDiskSize checks the size like `limactl disk create --size` does.
func validateDiskSize(size string) error {
	if size == "" {
		return errors.New("the disk size must be specified")
	}
	if _, err := units.RAMInBytes(size); err != nil {
		return fmt.Errorf("invalid disk size %q (e.g., 10GiB)", size)
	}
	return nil
}

// runDiskCmd runs `limactl disk ARGS...` in the background, while showing a message.
//
// The output is captured rather than shown on the terminal, because `limactl disk`
// reports some failures (e.g., a disk that cannot be unlocked or deleted) only as
// warnings, and they would be hidden when the menu comes back. The output is shown
// when the command fails or warns.
func (v *disksView) runDiskCmd(key string, args ...string) {
	s := v.s
	cmdline := "limactl disk " + strings.Join(args, " ")
	m := tview.NewModal().SetText("Running `" + cmdline + "` ...")
	styleModal(m)
	s.app.SetRoot(m, false)

	var out []byte
	var err error
	s.runAsync(func() {
		out, err = exec.CommandContext(s.ctx, s.limactl, append([]string{"disk"}, args...)...).CombinedOutput()
	}, func() {
		s.backToList()
		s.loadView(key)
		if problem := diskCmdProblem(out, err); problem != "" {
			s.showTextView(" "+cmdline+" ", tview.Escape(problem))
		}
	})
}

// logTimeRegexp matches the timestamp at the start of a log line of limactl.
var logTimeRegexp = regexp.MustCompile(`(?m)^time="[^"]*" `)

// diskCmdProblem returns the output of `limactl disk` to show to the user,
// or "" when the command succeeded without warnings.
func diskCmdProblem(out []byte, err error) string {
	// Drop the timestamps of the log lines, to make them easier to read.
	text := strings.TrimSpace(logTimeRegexp.ReplaceAllString(string(out), ""))
	if err != nil {
		if text == "" {
			return err.Error()
		}
		return text + "\n\n" + err.Error()
	}
	for _, level := range []string{"level=warning", "level=error", "level=fatal"} {
		if strings.Contains(text, level) {
			return text
		}
	}
	return ""
}

func listDisks(ctx context.Context, limactl string) ([]*store.Disk, error) {
	cmd := exec.CommandContext(ctx, limactl, "disk", "ls", "--json")
	// Buffer stderr rather than writing it to the terminal, like listInstances.
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("failed to run `limactl disk ls --json`: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	disks, err := parseDisks(out)
	if err != nil {
		return nil, fmt.Errorf("failed to parse `limactl disk ls --json`: %w", err)
	}
	return disks, nil
}

// parseDisks parses the output of `limactl disk ls --json`: one JSON object per disk.
func parseDisks(out []byte) ([]*store.Disk, error) {
	var res []*store.Disk
	dec := json.NewDecoder(bytes.NewReader(out))
	for dec.More() {
		var d store.Disk
		if err := dec.Decode(&d); err != nil {
			return nil, err
		}
		res = append(res, &d)
	}
	slices.SortFunc(res, func(a, b *store.Disk) int { return strings.Compare(a.Name, b.Name) })
	return res, nil
}
