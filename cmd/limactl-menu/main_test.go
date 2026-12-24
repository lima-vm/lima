// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/rivo/tview"
	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/limatype"
)

func TestFmtInstUsesBinaryMemoryUnits(t *testing.T) {
	inst := &limatype.Instance{
		Name: "default", Status: limatype.StatusRunning, CPUs: 4, Memory: 4 << 30,
	}
	formatted := fmtInst(inst)
	assert.Assert(t, strings.Contains(formatted, "4GiB"), formatted)
	assert.Assert(t, !strings.Contains(formatted, "CPU"), formatted)
}

func TestFmtInstHasSeparateCPUsAndMemoryCells(t *testing.T) {
	inst := &limatype.Instance{
		Name: "default", Status: limatype.StatusRunning, Arch: limatype.AARCH64,
		CPUs: 4, Memory: 4 << 30, VMType: limatype.VZ,
	}
	fields := strings.Fields(fmtInst(inst))
	assert.DeepEqual(t, fields[1:], []string{"default", "Running", "aarch64", "4", "4GiB", "vz", "-", "-"})
}

func TestFmtHeaderTitles(t *testing.T) {
	assert.DeepEqual(t, strings.Fields(fmtHeader()),
		[]string{"NAME", "STATUS", "ARCH", "CPUS", "MEMORY", "VMTYPE", "CREATED", "MODIFIED"})
}

func TestFmtHeaderIsAlignedWithRow(t *testing.T) {
	inst := &limatype.Instance{
		Name: "default", Status: limatype.StatusRunning, Arch: limatype.AARCH64,
		CPUs: 4, Memory: 4 << 30, VMType: limatype.VZ,
	}
	_, row, found := strings.Cut(fmtInst(inst), "  ")
	assert.Assert(t, found, fmtInst(inst))
	header := strings.TrimPrefix(fmtHeader(), strings.Repeat(" ", statusIconWidth))
	assert.DeepEqual(t, fieldStarts(header), fieldStarts(row))
}

func fieldStarts(s string) []int {
	var starts []int
	inField := false
	for i, r := range s {
		switch {
		case r == ' ':
			inField = false
		case !inField:
			starts = append(starts, i)
			inField = true
		}
	}
	return starts
}

func TestFmtInstEscapesProtectedMarker(t *testing.T) {
	inst := &limatype.Instance{
		Name: "default", Status: limatype.StatusRunning, CPUs: 4, Memory: 4 << 30,
		VMType: limatype.VZ, Protected: true,
	}
	assert.Assert(t, strings.HasSuffix(fmtInst(inst), " [PROTECTED[]"), fmtInst(inst))
}

func TestFmtInstShowsVMType(t *testing.T) {
	inst := &limatype.Instance{
		Name: "default", Status: limatype.StatusRunning, CPUs: 4, Memory: 4 << 30,
		VMType: limatype.VZ, SSHAddress: "127.0.0.1", SSHLocalPort: 60022,
	}
	formatted := fmtInst(inst)
	assert.Assert(t, strings.Contains(formatted, limatype.VZ), formatted)
	assert.Assert(t, !strings.Contains(formatted, "60022"), formatted)

	inst.VMType = ""
	assert.DeepEqual(t, strings.Fields(fmtInst(inst))[1:], []string{"default", "Running", "4", "4GiB", "-", "-", "-"})
}

func TestFmtInstShowsDates(t *testing.T) {
	created := time.Now().Add(-3 * 24 * time.Hour)
	modified := time.Now().Add(-2 * time.Hour)
	inst := &limatype.Instance{
		Name: "default", Status: limatype.StatusRunning, Arch: limatype.X8664,
		CPUs: 2, Memory: 2 << 30, VMType: limatype.QEMU,
		Created: &created, Modified: &modified,
	}
	formatted := fmtInst(inst)
	assert.Assert(t, strings.Contains(formatted, "3 days ago"), formatted)
	assert.Assert(t, strings.Contains(formatted, "2 hours ago"), formatted)
}

func TestGenDocContentModeCLI(t *testing.T) {
	dir := t.TempDir()
	app := newApp()
	app.SetArgs([]string{"generate-doc", "--content-mode=cli", dir})
	assert.NilError(t, app.Execute())

	b, err := os.ReadFile(filepath.Join(dir, "limactl_menu.md"))
	assert.NilError(t, err)
	assert.Assert(t, strings.Contains(string(b), "title: menu\n"), string(b))
	assert.Assert(t, strings.Contains(string(b), "limactl menu"), string(b))
	_, err = os.Stat(filepath.Join(dir, "limactl_menu_generate-doc.md"))
	assert.Assert(t, os.IsNotExist(err), "hidden command should not be documented")
}

func TestListInstancesBadOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as limactl")
	}
	limactl := filepath.Join(t.TempDir(), "limactl")
	assert.NilError(t, os.WriteFile(limactl, []byte("#!/bin/sh\necho '{bad'\n"), 0o755))
	_, err := listInstances(t.Context(), limactl)
	assert.ErrorContains(t, err, "failed to parse")
}

func TestInstancesViewShowInfoIncludesDates(t *testing.T) {
	created := time.Date(2026, time.December, 20, 10, 0, 0, 0, time.UTC)
	modified := time.Date(2026, time.December, 23, 12, 30, 0, 0, time.UTC)
	inst := &limatype.Instance{
		Name:     "default",
		Status:   limatype.StatusStopped,
		Created:  &created,
		Modified: &modified,
	}
	s := newTestState(t, &fakeView{name: "Instances"})
	v := newInstancesView(s)
	v.showInfo(inst)
	tv, ok := s.app.GetFocus().(*tview.TextView)
	assert.Assert(t, ok)
	text := tv.GetText(false)
	assert.Assert(t, strings.Contains(text, "Created:      2026-12-20T10:00:00Z"), text)
	assert.Assert(t, strings.Contains(text, "Modified:     2026-12-23T12:30:00Z"), text)
}

func TestInstancesViewNarrowWidthKeepsProtectedVisible(t *testing.T) {
	created := time.Now().Add(-3 * 24 * time.Hour)
	modified := time.Now().Add(-2 * time.Hour)
	inst := &limatype.Instance{
		Name: "default", Status: limatype.StatusRunning, Arch: limatype.X8664,
		CPUs: 4, Memory: 4 << 30, VMType: limatype.QEMU, Protected: true,
		Created: &created, Modified: &modified,
	}
	s := newTestState(t, &fakeView{name: "Instances"})
	v := newInstancesView(s)
	v.insts = []*limatype.Instance{inst}
	s.setViews(v)
	s.listWidth = 76 // 80-column terminal inner width
	s.buildUI()
	s.populateList()

	assert.DeepEqual(t, strings.Fields(s.header.GetText(false)), []string{"NAME", "STATUS", "ARCH", "CPUS", "MEMORY", "VMTYPE"})
	row := listTexts(s)[0]
	assert.Assert(t, strings.Contains(row, "[PROTECTED[]"), row)
	assert.Assert(t, tview.TaggedStringWidth(row) <= 76, "width=%d row=%q", tview.TaggedStringWidth(row), row)
}
