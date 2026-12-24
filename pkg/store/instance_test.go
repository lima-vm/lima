// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rivo/uniseg"
	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/limatype"
)

const separator = string(filepath.Separator)

var (
	vmtype = limatype.QEMU
	goarch = limatype.NewArch(runtime.GOARCH)
	space  = strings.Repeat(" ", len(goarch)-4)
)

var instance = limatype.Instance{
	Name:       "foo",
	Status:     limatype.StatusStopped,
	VMType:     vmtype,
	Arch:       goarch,
	Dir:        "dir",
	SSHAddress: "127.0.0.1",
}

// width 0 means the terminal width is unknown (stdout is not a TTY), so all default columns are shown.
var table = "NAME    STATUS     VMTYPE    ARCH" + space + "    CPUS    MEMORY    DISK    CREATED    MODIFIED\n" +
	"foo     Stopped    " + vmtype + "      " + goarch + "    0       0B        0B      -          -\n"

var tableEmu = "NAME    STATUS     VMTYPE    ARCH       CPUS    MEMORY    DISK    CREATED    MODIFIED\n" +
	"foo     Stopped    " + vmtype + "      unknown    0       0B        0B      -          -\n"

var tableHome = "NAME    STATUS     SSH            VMTYPE    ARCH" + space + "    CPUS    MEMORY    DISK    CREATED    MODIFIED    DIR\n" +
	"foo     Stopped    127.0.0.1:0    " + vmtype + "      " + goarch + "    0       0B        0B      -          -           ~" + separator + "dir\n"

var tableAll = "NAME    STATUS     SSH            VMTYPE    ARCH" + space + "    CPUS    MEMORY    DISK    CREATED    MODIFIED    DIR\n" +
	"foo     Stopped    127.0.0.1:0    " + vmtype + "      " + goarch + "    0       0B        0B      -          -           dir\n"

// for width 60, VMTYPE, ARCH, and MODIFIED are hidden
var table60 = "NAME    STATUS     CPUS    MEMORY    DISK    CREATED\n" +
	"foo     Stopped    0       0B        0B      -\n"

// for width 70, identical VMTYPE and ARCH are hidden
var table70i = "NAME    STATUS     CPUS    MEMORY    DISK    CREATED    MODIFIED\n" +
	"foo     Stopped    0       0B        0B      -          -\n"

// for width 70, different arch and CREATED are shown while MODIFIED is hidden
var table70d = "NAME    STATUS     ARCH       CPUS    MEMORY    DISK    CREATED\n" +
	"foo     Stopped    unknown    0       0B        0B      -\n"

// for width 100, no default columns are hidden
var table100 = "NAME    STATUS     VMTYPE    ARCH" + space + "    CPUS    MEMORY    DISK    CREATED    MODIFIED\n" +
	"foo     Stopped    " + vmtype + "      " + goarch + "    0       0B        0B      -          -\n"

// for width 80, MODIFIED is hidden (if types/arches differ)
var tableTwo = "NAME    STATUS     VMTYPE    ARCH       CPUS    MEMORY    DISK    CREATED\n" +
	"foo     Stopped    qemu      x86_64     0       0B        0B      -\n" +
	"bar     Stopped    vz        aarch64    0       0B        0B      -\n"

func TestSSHPortFromConfig(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "ssh.config")
		content := "Host lima-default\n  Hostname 127.0.0.1\n  Port 58786\n  User foo\n"
		assert.NilError(t, os.WriteFile(f, []byte(content), 0o644))
		port, err := sshPortFromConfig(f)
		assert.NilError(t, err)
		assert.Equal(t, 58786, port)
	})
	t.Run("missing file", func(t *testing.T) {
		_, err := sshPortFromConfig(filepath.Join(t.TempDir(), "nonexistent"))
		assert.ErrorIs(t, err, os.ErrNotExist)
	})
	t.Run("no port line", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "ssh.config")
		assert.NilError(t, os.WriteFile(f, []byte("Host lima-default\n  Hostname 127.0.0.1\n"), 0o644))
		_, err := sshPortFromConfig(f)
		assert.ErrorContains(t, err, "port not found")
	})
	t.Run("invalid port", func(t *testing.T) {
		f := filepath.Join(t.TempDir(), "ssh.config")
		assert.NilError(t, os.WriteFile(f, []byte("Host lima-default\n  Port abc\n"), 0o644))
		_, err := sshPortFromConfig(f)
		assert.ErrorContains(t, err, "invalid syntax")
	})
}

func TestPrintInstanceTable(t *testing.T) {
	var buf bytes.Buffer
	instances := []*limatype.Instance{&instance}
	err := PrintInstances(&buf, instances, "table", nil)
	assert.NilError(t, err)
	assert.Equal(t, table, buf.String())
}

func TestPrintInstanceTableEmu(t *testing.T) {
	var buf bytes.Buffer
	instance1 := instance
	instance1.Arch = "unknown"
	instances := []*limatype.Instance{&instance1}
	err := PrintInstances(&buf, instances, "table", nil)
	assert.NilError(t, err)
	assert.Equal(t, tableEmu, buf.String())
}

func TestPrintInstanceTableHome(t *testing.T) {
	var buf bytes.Buffer
	homeDir, err := os.UserHomeDir()
	assert.NilError(t, err)
	instance1 := instance
	instance1.Dir = filepath.Join(homeDir, "dir")
	instances := []*limatype.Instance{&instance1}
	err = PrintInstances(&buf, instances, "table", &PrintOptions{AllFields: true})
	assert.NilError(t, err)
	assert.Equal(t, tableHome, buf.String())
}

func TestPrintInstanceTable60(t *testing.T) {
	var buf bytes.Buffer
	instances := []*limatype.Instance{&instance}
	options := PrintOptions{TerminalWidth: 60}
	err := PrintInstances(&buf, instances, "table", &options)
	assert.NilError(t, err)
	assert.Equal(t, table60, buf.String())
}

func TestPrintInstanceTable70SameArch(t *testing.T) {
	var buf bytes.Buffer
	instances := []*limatype.Instance{&instance}
	options := PrintOptions{TerminalWidth: 70}
	err := PrintInstances(&buf, instances, "table", &options)
	assert.NilError(t, err)
	assert.Equal(t, table70i, buf.String())
}

func TestPrintInstanceTable70DiffArch(t *testing.T) {
	var buf bytes.Buffer
	instance1 := instance
	instance1.Arch = limatype.NewArch("unknown")
	instances := []*limatype.Instance{&instance1}
	options := PrintOptions{TerminalWidth: 70}
	err := PrintInstances(&buf, instances, "table", &options)
	assert.NilError(t, err)
	assert.Equal(t, table70d, buf.String())
}

func TestPrintInstanceTable100(t *testing.T) {
	var buf bytes.Buffer
	instances := []*limatype.Instance{&instance}
	options := PrintOptions{TerminalWidth: 100}
	err := PrintInstances(&buf, instances, "table", &options)
	assert.NilError(t, err)
	assert.Equal(t, table100, buf.String())
}

func TestPrintInstanceTableAll(t *testing.T) {
	var buf bytes.Buffer
	instances := []*limatype.Instance{&instance}
	options := PrintOptions{TerminalWidth: 40, AllFields: true}
	err := PrintInstances(&buf, instances, "table", &options)
	assert.NilError(t, err)
	assert.Equal(t, tableAll, buf.String())
}

// Regression test for https://github.com/lima-vm/lima/issues/3986:
// when stdout is not a TTY (TerminalWidth == 0), no columns are hidden for
// terminal width (though SSH and DIR remain hidden unless AllFields is true).
func TestPrintInstanceTableNonTTY(t *testing.T) {
	instances := []*limatype.Instance{&instance}
	t.Run("AllFields", func(t *testing.T) {
		var buf bytes.Buffer
		options := PrintOptions{AllFields: true}
		err := PrintInstances(&buf, instances, "table", &options)
		assert.NilError(t, err)
		assert.Equal(t, tableAll, buf.String())
	})
	t.Run("Default", func(t *testing.T) {
		var buf bytes.Buffer
		options := PrintOptions{}
		err := PrintInstances(&buf, instances, "table", &options)
		assert.NilError(t, err)
		assert.Equal(t, table, buf.String())
	})
}

func TestPrintInstanceTableTwo(t *testing.T) {
	var buf bytes.Buffer
	instance1 := instance
	instance1.Name = "foo"
	instance1.VMType = limatype.QEMU
	instance1.Arch = limatype.X8664
	instance2 := instance
	instance2.Name = "bar"
	instance2.VMType = limatype.VZ
	instance2.Arch = limatype.AARCH64
	instances := []*limatype.Instance{&instance1, &instance2}
	options := PrintOptions{TerminalWidth: 80}
	err := PrintInstances(&buf, instances, "table", &options)
	assert.NilError(t, err)
	assert.Equal(t, tableTwo, buf.String())
}

// Regression test for https://github.com/lima-vm/lima/issues/4213:
// When instances have longer names, ports, or paths, the column width budget
// should account for them dynamically so that ARCH (and DIR) are hidden before
// lines overflow and wrap in narrow terminals.
func TestPrintInstanceTableDynamicWidths(t *testing.T) {
	homeDir, err := os.UserHomeDir()
	assert.NilError(t, err)
	created := time.Now().Add(-3 * 24 * time.Hour)
	modified := time.Now().Add(-2 * time.Hour)
	inst := limatype.Instance{
		Name:         "ubuntu-24.04",
		Status:       limatype.StatusRunning,
		VMType:       vmtype,
		Arch:         goarch,
		Dir:          filepath.Join(homeDir, ".lima", "ubuntu-24.04"),
		SSHAddress:   "127.0.0.1",
		SSHLocalPort: 60001,
		CPUs:         4,
		Memory:       4 * 1024 * 1024 * 1024,
		Disk:         100 * 1024 * 1024 * 1024,
		Created:      &created,
		Modified:     &modified,
	}
	instances := []*limatype.Instance{&inst}

	// At terminal width 85, a full default row with VMTYPE, ARCH, CREATED, and MODIFIED (~95 chars) would wrap.
	// VMTYPE and ARCH must be hidden dynamically to prevent wrapping while keeping CREATED and MODIFIED.
	var buf bytes.Buffer
	options := PrintOptions{TerminalWidth: 85}
	err = PrintInstances(&buf, instances, "table", &options)
	assert.NilError(t, err)
	output := buf.String()
	assert.Assert(t, !strings.Contains(output, "VMTYPE"), "expected VMTYPE to be hidden")
	assert.Assert(t, !strings.Contains(output, "ARCH"), "expected ARCH to be hidden at width 85")
	assert.Assert(t, strings.Contains(output, "CREATED"), "expected CREATED to be shown at width 85")
	assert.Assert(t, strings.Contains(output, "MODIFIED"), "expected MODIFIED to be shown at width 85")
	assert.Assert(t, strings.Contains(output, "3 days ago"), output)
	assert.Assert(t, strings.Contains(output, "2 hours ago"), output)
	for line := range strings.Lines(output) {
		assert.Assert(t, len(strings.TrimSuffix(line, "\n")) <= 85, "line overflows: %q", line)
	}
}

// for width 30, the different arch is hidden before the different type
var tableTwo30 = "NAME    STATUS     VMTYPE\n" +
	"foo     Stopped    qemu\n" +
	"bar     Stopped    vz\n"

func TestPrintInstanceTableTwo30(t *testing.T) {
	var buf bytes.Buffer
	instance1 := instance
	instance1.Name = "foo"
	instance1.VMType = limatype.QEMU
	instance1.Arch = limatype.X8664
	instance2 := instance
	instance2.Name = "bar"
	instance2.VMType = limatype.VZ
	instance2.Arch = limatype.AARCH64
	instances := []*limatype.Instance{&instance1, &instance2}
	options := PrintOptions{TerminalWidth: 30}
	err := PrintInstances(&buf, instances, "table", &options)
	assert.NilError(t, err)
	assert.Equal(t, tableTwo30, buf.String())
}

// Regression test for https://github.com/lima-vm/lima/issues/6038:
// the lines must not overflow the terminal width, as long as NAME and STATUS fit.
func TestPrintInstanceTableNarrow(t *testing.T) {
	instance1 := instance
	instance1.Name = "ubuntu-24.04"
	instance1.Status = limatype.StatusRunning
	instance1.VMType = limatype.QEMU
	instance1.Arch = limatype.X8664
	instance1.SSHLocalPort = 60001
	instance1.CPUs = 4
	instance1.Memory = 4 * 1024 * 1024 * 1024
	instance1.Disk = 100 * 1024 * 1024 * 1024
	instance1.Dir = filepath.Join("lima", "ubuntu-24.04")
	instance2 := instance1
	instance2.Name = "default"
	instance2.VMType = limatype.VZ
	instance2.Arch = limatype.AARCH64
	instance2.Dir = filepath.Join("仮想マシン", "lima", "default") // wide characters
	instances := []*limatype.Instance{&instance1, &instance2}
	const minWidth = len("ubuntu-24.04    Running")
	for width := minWidth; width <= 130; width++ {
		var buf bytes.Buffer
		options := PrintOptions{TerminalWidth: width}
		assert.NilError(t, PrintInstances(&buf, instances, "table", &options))
		output := buf.String()
		assert.Assert(t, strings.HasPrefix(output, "NAME            STATUS"), "width=%d: %q", width, output)
		for line := range strings.Lines(output) {
			assert.Assert(t, uniseg.StringWidth(strings.TrimSuffix(line, "\n")) <= width, "width=%d: line overflows: %q", width, line)
		}
	}
}

// The columns must be hidden in the order of tableHidingRules.
func TestPrintInstanceTableHidingOrder(t *testing.T) {
	instance1 := instance
	instance1.Name = "foo"
	instance1.VMType = limatype.QEMU
	instance1.Arch = limatype.X8664
	instance2 := instance
	instance2.Name = "bar"
	instance2.VMType = limatype.VZ
	instance2.Arch = limatype.AARCH64
	testCases := []struct {
		name      string
		instances []*limatype.Instance
		headers   map[int]string // terminal width -> header line
	}{
		{
			name:      "same type and host arch",
			instances: []*limatype.Instance{&instance},
			headers: map[int]string{
				100: "NAME STATUS VMTYPE ARCH CPUS MEMORY DISK CREATED MODIFIED",
				80:  "NAME STATUS ARCH CPUS MEMORY DISK CREATED MODIFIED",
				70:  "NAME STATUS CPUS MEMORY DISK CREATED MODIFIED",
				60:  "NAME STATUS CPUS MEMORY DISK CREATED",
				50:  "NAME STATUS CPUS MEMORY DISK",
				40:  "NAME STATUS CPUS MEMORY",
				30:  "NAME STATUS CPUS",
				20:  "NAME STATUS",
			},
		},
		{
			name:      "different types and arches",
			instances: []*limatype.Instance{&instance1, &instance2},
			headers: map[int]string{
				90: "NAME STATUS VMTYPE ARCH CPUS MEMORY DISK CREATED MODIFIED",
				80: "NAME STATUS VMTYPE ARCH CPUS MEMORY DISK CREATED",
				70: "NAME STATUS VMTYPE ARCH CPUS MEMORY DISK",
				60: "NAME STATUS VMTYPE ARCH CPUS MEMORY",
				50: "NAME STATUS VMTYPE ARCH CPUS",
				40: "NAME STATUS VMTYPE ARCH",
				30: "NAME STATUS VMTYPE",
				20: "NAME STATUS",
			},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			for width, expected := range tc.headers {
				var buf bytes.Buffer
				options := PrintOptions{TerminalWidth: width}
				assert.NilError(t, PrintInstances(&buf, tc.instances, "table", &options))
				header, _, _ := strings.Cut(buf.String(), "\n")
				assert.Equal(t, expected, strings.Join(strings.Fields(header), " "), "width=%d", width)
			}
		})
	}
}

func TestTableHidingRules(t *testing.T) {
	for _, rule := range tableHidingRules {
		assert.Assert(t, slices.ContainsFunc(tableColumns, func(col tableColumn) bool { return col.header == rule.header }),
			"unknown column %q", rule.header)
	}
}

// tableWidth must be consistent with the actual output of the tabwriter.
func TestTableWidth(t *testing.T) {
	for _, label := range []string{
		"ubuntu-24.04",
		"仮想マシン",      // wide characters
		"cafe\u0301", // combining character
	} {
		inst1 := instance
		inst2 := instance
		inst2.Name = label
		inst2.SSHLocalPort = 60001
		inst2.Dir = filepath.Join(label, "lima", "ubuntu-24.04")
		instances := []*limatype.Instance{&inst1, &inst2}
		for width := 1; width <= 120; width++ {
			var buf bytes.Buffer
			options := PrintOptions{TerminalWidth: width}
			assert.NilError(t, PrintInstances(&buf, instances, "table", &options))
			var rows [][]string
			expected := 0
			for line := range strings.Lines(buf.String()) {
				rows = append(rows, strings.Fields(line))
				expected = max(expected, uniseg.StringWidth(strings.TrimSuffix(line, "\n")))
			}
			hidden := make([]bool, len(rows[0]))
			assert.Equal(t, expected, tableWidth(rows, hidden), "label=%q, width=%d", label, width)
		}
	}
}
