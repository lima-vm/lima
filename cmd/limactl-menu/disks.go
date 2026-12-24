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
	"slices"
	"strconv"
	"strings"

	"github.com/docker/go-units"
	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/lima-vm/lima/v2/pkg/identifiers"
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
	disks, warning, err := listDisks(ctx, v.s.limactl)
	if err != nil {
		return nil, err
	}
	return func() {
		v.disks = disks
		if warning != "" {
			// The status line does not replace the screen, unlike a dialog
			// (e.g., when a form is open while the disks are loaded).
			v.s.showStatus(fmtListWarning("disk", warning))
		}
	}, nil
}

const (
	diskRowFormatCompact = "%-16s  %-10s  %-8s  %s"
	diskRowFormatCreated = "%-16s  %-10s  %-8s  %-16s  %s"
	// diskRowFormat lays out the columns of a disk row: NAME, SIZE, FORMAT, IN-USE-BY, CREATED and MODIFIED.
	diskRowFormat = "%-16s  %-10s  %-8s  %-16s  %-22s  %s"
)

func (v *disksView) header() string { return v.headerForWidth(0) }

func (v *disksView) headerForWidth(width int) string {
	showCreated, showModified := v.columnsForWidth(width)
	return fmtDiskHeaderFor(showCreated, showModified)
}

func fmtDiskHeaderFor(showCreated, showModified bool) string {
	switch {
	case showCreated && showModified:
		return fmt.Sprintf(diskRowFormat, "NAME", "SIZE", "FORMAT", "IN-USE-BY", "CREATED", "MODIFIED")
	case showCreated:
		return fmt.Sprintf(diskRowFormatCreated, "NAME", "SIZE", "FORMAT", "IN-USE-BY", "CREATED")
	default:
		return fmt.Sprintf(diskRowFormatCompact, "NAME", "SIZE", "FORMAT", "IN-USE-BY")
	}
}

func (v *disksView) rows() []string { return v.rowsForWidth(0) }

func (v *disksView) rowsForWidth(width int) []string {
	showCreated, showModified := v.columnsForWidth(width)
	rows := make([]string, len(v.disks))
	for i, d := range v.disks {
		rows[i] = fmtDiskFor(d, showCreated, showModified)
	}
	return rows
}

func (v *disksView) columnsForWidth(width int) (showCreated, showModified bool) {
	return selectDateColumns(width, func(showCreated, showModified bool) int {
		maxW := len(fmtDiskHeaderFor(showCreated, showModified))
		for _, d := range v.disks {
			maxW = max(maxW, len(fmtDiskPlain(d, showCreated, showModified)))
		}
		return maxW
	})
}

func fmtDiskPlain(d *store.Disk, showCreated, showModified bool) string {
	name := d.Name
	if len(name) > 16 {
		name = name[:13] + "..."
	}
	inUseBy := d.Instance
	if inUseBy == "" {
		inUseBy = "-"
	} else if len(inUseBy) > 16 {
		inUseBy = inUseBy[:13] + "..."
	}
	switch {
	case showCreated && showModified:
		return fmt.Sprintf(diskRowFormat, name, units.BytesSize(float64(d.Size)), d.Format, inUseBy, store.FormatTimeAgo(d.Created), store.FormatTimeAgo(d.Modified))
	case showCreated:
		return fmt.Sprintf(diskRowFormatCreated, name, units.BytesSize(float64(d.Size)), d.Format, inUseBy, store.FormatTimeAgo(d.Created))
	default:
		return fmt.Sprintf(diskRowFormatCompact, name, units.BytesSize(float64(d.Size)), d.Format, inUseBy)
	}
}

func fmtDisk(d *store.Disk) string {
	return fmtDiskFor(d, true, true)
}

func fmtDiskFor(d *store.Disk, showCreated, showModified bool) string {
	return tview.Escape(fmtDiskPlain(d, showCreated, showModified))
}

func (v *disksView) rowKey(i int) string { return v.disks[i].Name }

func (*disksView) emptyText() string {
	return "No Lima disks found. Press [::b]F7[::-] or [::b]c[::-] to create a disk."
}

func (v *disksView) selectRow(i int) {
	d := v.disks[i]
	v.s.showActions(fmt.Sprintf(" Actions for %s ", d.Name), v.diskActions(d))
}

func (v *disksView) fileActions() []action {
	return []action{
		{"New disk...", v.showCreate},
		{"Import a disk...", v.showImport},
	}
}

// actions returns the items of the Edit menu: the actions for the selected disk.
func (v *disksView) actions(row int) []action {
	if row < 0 {
		return nil
	}
	return v.diskActions(v.disks[row])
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
		if err := validateDiskName(name); err != nil {
			return err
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
		{label: "File", width: 60, exact: true},
	}, func(values []string) error {
		name := values[0]
		if err := validateDiskName(name); err != nil {
			return err
		}
		if strings.TrimSpace(values[1]) == "" {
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
		{label: "Size", text: fmtDiskSize(d.Size)},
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

// fmtDiskSize formats the size for the resize form. The human-readable size is
// rounded (e.g., "1.001GiB"), so the exact number of bytes is used when the rounded
// size would change the disk size.
func fmtDiskSize(size int64) string {
	s := units.BytesSize(float64(size))
	if n, err := units.RAMInBytes(s); err == nil && n == size {
		return s
	}
	return strconv.FormatInt(size, 10)
}

// validateDiskName checks the name like `limactl disk create` does.
func validateDiskName(name string) error {
	if name == "" {
		return errors.New("the disk name must be specified")
	}
	if err := identifiers.Validate(name); err != nil {
		return fmt.Errorf("invalid disk name %q: %w", name, err)
	}
	return nil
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

// runDiskCmd runs `limactl disk ARGS...` in the background, and then selects the row with the given key.
func (v *disksView) runDiskCmd(key string, args ...string) {
	v.s.runCaptured(key, "disk", args...)
}

// listDisks returns the disks, and the warnings and errors that `limactl disk ls`
// printed (e.g., for a disk that cannot be inspected), or "" if none.
func listDisks(ctx context.Context, limactl string) (disks []*store.Disk, warning string, err error) {
	cmd := exec.CommandContext(ctx, limactl, "disk", "ls", "--json")
	// Buffer stderr rather than writing it to the terminal, like listInstances.
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, "", fmt.Errorf("failed to run `limactl disk ls --json`: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	disks, err = parseDisks(out)
	if err != nil {
		return nil, "", fmt.Errorf("failed to parse `limactl disk ls --json`: %w", err)
	}
	return disks, strings.TrimSpace(logTimeRegexp.ReplaceAllString(stderr.String(), "")), nil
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
