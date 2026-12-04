// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/store"
)

// newDisksTestState returns a State showing a disks view with the given disks.
// The limactl commands run by the view are recorded in *ran instead of being run.
func newDisksTestState(t *testing.T, disks ...*store.Disk) (s *State, ran *[][]string) {
	t.Helper()
	s = &State{ctx: t.Context(), app: tview.NewApplication()}
	v := newDisksView(s).(*disksView)
	v.disks = disks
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

// typeText types the text into the focused widget.
func typeText(s *State, text string) {
	for _, r := range text {
		s.app.GetFocus().InputHandler()(tcell.NewEventKey(tcell.KeyRune, r, tcell.ModNone), func(p tview.Primitive) { s.app.SetFocus(p) })
	}
}

var (
	diskData = &store.Disk{Name: "data", Size: 10 << 30, Format: "qcow2"}
	diskUsed = &store.Disk{Name: "used", Size: 1 << 30, Format: "raw", Instance: "default"}
)

func TestParseDisks(t *testing.T) {
	out := `{"name":"b","size":1073741824,"format":"raw","dir":"/d/b","instance":"default","instanceDir":"/i/default","mountPoint":"/mnt/lima-b"}
{"name":"a","size":10737418240,"format":"qcow2","dir":"/d/a","instance":"","instanceDir":"","mountPoint":"/mnt/lima-a"}
`
	disks, err := parseDisks([]byte(out))
	assert.NilError(t, err)
	assert.Equal(t, len(disks), 2)
	assert.Equal(t, disks[0].Name, "a", "the disks are sorted by name")
	assert.Equal(t, disks[1].Instance, "default")
	assert.Equal(t, disks[1].Size, int64(1<<30))

	disks, err = parseDisks(nil)
	assert.NilError(t, err)
	assert.Equal(t, len(disks), 0)

	_, err = parseDisks([]byte("{"))
	assert.ErrorContains(t, err, "")
}

func TestFmtDisk(t *testing.T) {
	assert.Equal(t, fmtDisk(diskData), "data              10GiB       qcow2     -")
	assert.Equal(t, fmtDisk(diskUsed), "used              1GiB        raw       default")
	long := &store.Disk{Name: "a-very-long-disk-name", Format: "raw"}
	assert.Assert(t, strings.HasPrefix(fmtDisk(long), "a-very-long-d... "), fmtDisk(long))
}

func TestDisksViewRows(t *testing.T) {
	s, _ := newDisksTestState(t, diskData, diskUsed)
	assert.DeepEqual(t, listTexts(s), []string{fmtDisk(diskData), fmtDisk(diskUsed)})
	assert.Equal(t, s.currentKey(), "data")

	s, _ = newDisksTestState(t)
	assert.Equal(t, len(listTexts(s)), 1)
	assert.Assert(t, strings.Contains(listTexts(s)[0], "No Lima disks found"))
	assert.Equal(t, s.currentRow(), -1)
}

func TestDisksViewEditMenu(t *testing.T) {
	s, _ := newDisksTestState(t, diskData, diskUsed)
	names := func() []string {
		var names []string
		for _, a := range s.editMenu() {
			names = append(names, a.name)
		}
		return names
	}
	assert.DeepEqual(t, names(), []string{"Create a disk...", "Import a disk...", "Resize...", "Delete"})

	// Only a disk in use by an instance can be unlocked.
	s.list.SetCurrentItem(1)
	assert.DeepEqual(t, names(), []string{"Create a disk...", "Import a disk...", "Resize...", "Unlock", "Delete"})

	s, _ = newDisksTestState(t)
	assert.DeepEqual(t, names(), []string{"Create a disk...", "Import a disk..."})
}

func TestDisksViewCreate(t *testing.T) {
	s, ran := newDisksTestState(t)
	assert.Assert(t, pressRune(s, 'c') == nil)
	typeText(s, "mydisk")
	sendKey(s, tcell.KeyEnter) // to the Size field, which defaults to 10GiB
	sendKey(s, tcell.KeyEnter) // to the Create button
	sendKey(s, tcell.KeyEnter)
	assert.DeepEqual(t, *ran, [][]string{{"mydisk", "create", "mydisk", "--size", "10GiB"}})
}

func TestDisksViewCreateNeedsName(t *testing.T) {
	s, ran := newDisksTestState(t)
	pressRune(s, 'c')
	sendKey(s, tcell.KeyEnter)
	sendKey(s, tcell.KeyEnter)
	sendKey(s, tcell.KeyEnter)
	assert.Equal(t, len(*ran), 0)
	assert.Assert(t, s.app.GetFocus() != s.list, "the error is shown and the form stays open")
}

func TestDisksViewImport(t *testing.T) {
	s, ran := newDisksTestState(t)
	s.openMenu(1)
	selectMenuItem(t, s, 1) // Import a disk...
	typeText(s, "imported")
	sendKey(s, tcell.KeyEnter)
	// The path is made absolute, so use a path that is absolute on every OS.
	file := filepath.Join(t.TempDir(), "disk.img")
	typeText(s, file)
	sendKey(s, tcell.KeyEnter)
	sendKey(s, tcell.KeyEnter)
	assert.DeepEqual(t, *ran, [][]string{{"imported", "import", "imported", file}})
}

func TestDisksViewResize(t *testing.T) {
	s, ran := newDisksTestState(t, diskData)
	pressRune(s, 'r')
	// The size field starts with the current size.
	field, ok := s.app.GetFocus().(*tview.InputField)
	assert.Assert(t, ok)
	assert.Equal(t, field.GetText(), "10GiB")
	field.SetText("20GiB")
	sendKey(s, tcell.KeyEnter)
	sendKey(s, tcell.KeyEnter)
	assert.DeepEqual(t, *ran, [][]string{{"data", "resize", "data", "--size", "20GiB"}})
}

func TestDisksViewDeleteAsksFirst(t *testing.T) {
	s, ran := newDisksTestState(t, diskData)
	assert.Assert(t, pressRune(s, 'd') == nil)
	assert.Equal(t, len(*ran), 0, "nothing is deleted before confirming")
	sendKey(s, tcell.KeyEnter) // Yes
	assert.DeepEqual(t, *ran, [][]string{{"data", "delete", "data"}})
}

func TestDisksViewUnlock(t *testing.T) {
	s, ran := newDisksTestState(t, diskData, diskUsed)
	// A disk that is not in use is not unlocked.
	pressRune(s, 'u')
	assert.Equal(t, len(*ran), 0)

	s.backToList()
	s.list.SetCurrentItem(1)
	pressRune(s, 'u')
	sendKey(s, tcell.KeyEnter) // Yes
	assert.DeepEqual(t, *ran, [][]string{{"used", "unlock", "used"}})
}

func TestValidateDiskSize(t *testing.T) {
	assert.NilError(t, validateDiskSize("10GiB"))
	assert.NilError(t, validateDiskSize("512M"))
	assert.ErrorContains(t, validateDiskSize(""), "must be specified")
	assert.ErrorContains(t, validateDiskSize("big"), "invalid disk size")
}

func TestDiskCmdProblem(t *testing.T) {
	info := `time="2026-12-03T10:00:00-06:00" level=info msg="Deleted \"data\""` + "\n"
	assert.Equal(t, diskCmdProblem([]byte(info), nil), "")

	warn := `time="2026-12-03T10:00:00-06:00" level=warning msg="Cannot unlock disk \"used\" used by running instance \"default\""` + "\n"
	assert.Equal(t, diskCmdProblem([]byte(warn), nil), `level=warning msg="Cannot unlock disk \"used\" used by running instance \"default\""`)

	fatal := `time="2026-12-03T10:00:00-06:00" level=fatal msg="disk \"data\" already exists"` + "\n"
	got := diskCmdProblem([]byte(fatal), errors.New("exit status 1"))
	assert.Assert(t, strings.HasPrefix(got, `level=fatal msg="disk \"data\" already exists"`), got)
	assert.Assert(t, strings.HasSuffix(got, "exit status 1"), got)

	assert.Equal(t, diskCmdProblem(nil, errors.New("not found")), "not found")
}

func TestRunDiskCmdShowsFailure(t *testing.T) {
	s, _ := newDisksTestState(t, diskData)
	s.runAsync = func(work, done func()) {
		work()
		done()
	}
	s.limactl = "/nonexistent/limactl"
	v := s.currentView().(*disksView)
	v.runDiskCmd("data", "delete", "data")
	tv, ok := s.app.GetFocus().(*tview.TextView)
	assert.Assert(t, ok, "the failure is shown")
	assert.Equal(t, tv.GetTitle(), " limactl disk delete data ")
}
