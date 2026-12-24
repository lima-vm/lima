// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"text/template"
	"time"
	"unicode/utf8"

	"github.com/docker/go-units"
	"github.com/rivo/uniseg"
	"github.com/sirupsen/logrus"

	"github.com/lima-vm/lima/v2/pkg/driverutil"
	hostagentclient "github.com/lima-vm/lima/v2/pkg/hostagent/api/client"
	"github.com/lima-vm/lima/v2/pkg/instance/hostname"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/dirnames"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/textutil"
	"github.com/lima-vm/lima/v2/pkg/version/versionutil"
)

// Sentinel errors for recoverable broken states, appended to Instance.Errors and
// matched by callers with errors.Is.
var (
	// ErrDriverRunningHostAgentStopped indicates the VM driver process is running but the
	// host agent is not — e.g. when the host agent was killed before it could stop the VM.
	ErrDriverRunningHostAgentStopped = errors.New("driver is running but host agent is not")
	// ErrHostAgentUnreachable indicates the host agent PID file exists but its socket cannot
	// be reached — e.g. when the PID recorded in ha.pid has been reused by another process.
	ErrHostAgentUnreachable = errors.New("host agent is unreachable")
)

// markStaleHostAgent wraps err with ErrHostAgentUnreachable when it proves that nothing is
// listening on the host agent socket, i.e. that the host agent recorded in ha.pid is gone.
// Only a refused connection proves that. A timeout, a protocol error, or a socket that does
// not exist yet may all come from a live host agent — including one that has written its PID
// file but not yet bound its socket — and must not be reported as recoverable: a caller
// acting on the sentinel would remove that agent's PID file and socket and then start a
// second host agent for the same instance.
//
// On Windows this never matches: the sockets layer reports WSAECONNREFUSED, which
// syscall.Errno.Is does not map to syscall.ECONNREFUSED. The effect is that the state is
// reported as broken without being recovered from automatically, which is the safe
// direction; the recovery exists for launchd-managed instances on macOS.
func markStaleHostAgent(err error) error {
	if errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("%w: %w", ErrHostAgentUnreachable, err)
	}
	return err
}

// Inspect returns err only when the instance does not exist (os.ErrNotExist).
// Other errors are returned as *Instance.Errors.
func Inspect(ctx context.Context, instName string) (*limatype.Instance, error) {
	inst := &limatype.Instance{
		Name: instName,
		// TODO: support customizing hostname
		Hostname: hostname.FromInstName(instName),
		Status:   limatype.StatusUnknown,
	}
	// InstanceDir validates the instName but does not check whether the instance exists
	instDir, err := dirnames.InstanceDir(instName)
	if err != nil {
		return nil, err
	}
	// Make sure inst.Dir is set, even when YAML validation fails
	inst.Dir = instDir
	inst.Created, inst.Modified = statCreatedAndModified(instDir)
	yamlPath := filepath.Join(instDir, filenames.LimaYAML)
	y, err := LoadYAMLByFilePath(ctx, yamlPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		inst.Errors = append(inst.Errors, err)
		return inst, nil
	}
	inst.Config = y
	inst.Arch = *y.Arch
	inst.VMType = *y.VMType
	inst.SSHAddress = "127.0.0.1"
	inst.SSHLocalPort = *y.SSH.LocalPort // maybe 0
	inst.SSHConfigFile = filepath.Join(instDir, filenames.SSHConfig)
	inst.HostAgentPID, err = ReadPIDFile(filepath.Join(instDir, filenames.HostAgentPID))
	if err != nil {
		inst.Status = limatype.StatusBroken
		inst.Errors = append(inst.Errors, err)
	}

	if inst.HostAgentPID != 0 {
		haSock := filepath.Join(instDir, filenames.HostAgentSock)
		haClient, err := hostagentclient.NewHostAgentClient(haSock)
		if err != nil {
			inst.Status = limatype.StatusBroken
			inst.Errors = append(inst.Errors, fmt.Errorf("failed to connect to %#q: %w", haSock, err))
		} else {
			ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			info, err := haClient.Info(ctx)
			if err != nil {
				inst.Status = limatype.StatusBroken
				inst.Errors = append(inst.Errors, fmt.Errorf("failed to get Info from %#q: %w", haSock, markStaleHostAgent(err)))
			} else {
				inst.SSHLocalPort = info.SSHLocalPort
				inst.AutoStartedIdentifier = info.AutoStartedIdentifier
			}
		}
	}
	if inst.SSHLocalPort == 0 {
		sshConfigPath := filepath.Join(instDir, filenames.SSHConfig)
		if port, err := sshPortFromConfig(sshConfigPath); err == nil {
			inst.SSHLocalPort = port
		} else if !errors.Is(err, os.ErrNotExist) {
			inst.Errors = append(inst.Errors, fmt.Errorf("failed to extract SSH local port from %#q: %w", sshConfigPath, err))
		}
	}

	inst.CPUs = *y.CPUs
	memory, err := units.RAMInBytes(*y.Memory)
	if err == nil {
		inst.Memory = memory
	}
	disk, err := units.RAMInBytes(*y.Disk)
	if err == nil {
		inst.Disk = disk
	}
	inst.AdditionalDisks = y.AdditionalDisks
	inst.Networks = y.Networks

	// 0 out values since not configurable on WSL2
	if inst.VMType == limatype.WSL2 {
		inst.Memory = 0
		inst.CPUs = 0
		inst.Disk = 0
	}

	protected := filepath.Join(instDir, filenames.Protected)
	if _, err := os.Lstat(protected); !errors.Is(err, os.ErrNotExist) {
		inst.Protected = true
	}

	inspectStatus(ctx, instDir, inst, y)

	tmpl, err := template.New("format").Parse(y.Message)
	if err != nil {
		inst.Errors = append(inst.Errors, fmt.Errorf("message %#q is not a valid template: %w", y.Message, err))
		inst.Status = limatype.StatusBroken
	} else {
		data, err := AddGlobalFields(inst)
		if err != nil {
			inst.Errors = append(inst.Errors, fmt.Errorf("cannot add global fields to instance data: %w", err))
			inst.Status = limatype.StatusBroken
		} else {
			data.Param = y.Param
			var message strings.Builder
			err = tmpl.Execute(&message, data)
			if err != nil {
				inst.Errors = append(inst.Errors, fmt.Errorf("cannot execute template %#q: %w", y.Message, err))
				inst.Status = limatype.StatusBroken
			} else {
				inst.Message = message.String()
			}
		}
	}

	limaVersionFile := filepath.Join(instDir, filenames.LimaVersion)
	if version, err := os.ReadFile(limaVersionFile); err == nil {
		inst.LimaVersion = strings.TrimSpace(string(version))
		if _, err = versionutil.Parse(inst.LimaVersion); err != nil {
			logrus.Warnf("treating lima version %#q from %#q as very latest release", inst.LimaVersion, limaVersionFile)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		inst.Errors = append(inst.Errors, err)
	}
	inst.Param = y.Param
	return inst, nil
}

func inspectStatus(ctx context.Context, instDir string, inst *limatype.Instance, y *limatype.LimaYAML) {
	status, err := driverutil.InspectStatus(ctx, inst)
	if err != nil {
		inst.Status = limatype.StatusBroken
		inst.Errors = append(inst.Errors, fmt.Errorf("failed to inspect status: %w", err))
		return
	}

	if status == "" {
		inspectStatusWithPIDFiles(instDir, inst, y)
		return
	}

	inst.Status = limatype.Status(status)
}

func inspectStatusWithPIDFiles(instDir string, inst *limatype.Instance, y *limatype.LimaYAML) {
	var err error
	inst.DriverPID, err = ReadPIDFile(filepath.Join(instDir, filenames.PIDFile(*y.VMType)))
	if err != nil {
		inst.Status = limatype.StatusBroken
		inst.Errors = append(inst.Errors, err)
	}

	if inst.Status == limatype.StatusUnknown {
		switch {
		case inst.HostAgentPID > 0 && inst.DriverPID > 0:
			inst.Status = limatype.StatusRunning
		case inst.HostAgentPID == 0 && inst.DriverPID == 0:
			inst.Status = limatype.StatusStopped
		case inst.HostAgentPID > 0 && inst.DriverPID == 0:
			inst.Errors = append(inst.Errors, errors.New("host agent is running but driver is not"))
			inst.Status = limatype.StatusBroken
		default:
			inst.Errors = append(inst.Errors, fmt.Errorf("%s %w", inst.VMType, ErrDriverRunningHostAgentStopped))
			inst.Status = limatype.StatusBroken
		}
	}
}

// ReadPIDFile returns 0 if the PID file does not exist, was written during a previous boot
// of the host, or the process has already terminated (in which case the PID file will be
// removed).
func ReadPIDFile(path string) (int, error) {
	// The boot is checked before the PID is read, so that a PID file of a previous boot is
	// never trusted, not even when another process refreshes the marker in between.
	if previousBoot, err := pidFileFromPreviousBoot(path); err != nil {
		return 0, err
	} else if previousBoot {
		// The PID was recorded before the last reboot, so it is meaningless now: it may
		// have been reused by an unrelated process, which must not be signaled. Removing
		// the file is left to WritePIDFile, which knows that no other process is writing
		// a PID file of the current boot into the same directory.
		logrus.Debugf("Ignoring PID file %#q left behind by a previous boot", path)
		return 0, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return 0, err
	}
	proc, err := os.FindProcess(pid)
	if runtime.GOOS == "windows" {
		// On Windows, os.FindProcess will fail if the process does not exist.
		if err == nil {
			return pid, nil
		}
		var errno syscall.Errno
		const ErrorInvalidParameter syscall.Errno = 0x57
		if errors.As(err, &errno) && errno == ErrorInvalidParameter {
			_ = os.Remove(path)
			return 0, nil
		}
	}
	if err != nil {
		return 0, err
	}
	err = proc.Signal(syscall.Signal(0))
	if err != nil {
		if errors.Is(err, os.ErrProcessDone) {
			_ = os.Remove(path)
			return 0, nil
		}
		// We may not have permission to send the signal (e.g. to network daemon running as root).
		// But if we get a permissions error, it means the process is still running.
		if !errors.Is(err, os.ErrPermission) {
			return 0, err
		}
	}
	return pid, nil
}

// sshPortFromConfig extracts the SSH port from an ssh config file.
func sshPortFromConfig(configPath string) (int, error) {
	b, err := os.ReadFile(configPath)
	if err != nil {
		return 0, err
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		line = strings.TrimSpace(line)
		if port, ok := strings.CutPrefix(line, "Port "); ok {
			return strconv.Atoi(port)
		}
	}
	return 0, fmt.Errorf("port not found in %#q", configPath)
}

type FormatData struct {
	limatype.Instance `yaml:",inline"`

	// Using these host attributes is deprecated; they will be removed in Lima 3.0
	// The values are available from `limactl info` as hostOS, hostArch, limaHome, and identifyFile.
	HostOS       string `json:"HostOS" yaml:"HostOS" lima:"deprecated"`
	HostArch     string `json:"HostArch" yaml:"HostArch" lima:"deprecated"`
	LimaHome     string `json:"LimaHome" yaml:"LimaHome" lima:"deprecated"`
	IdentityFile string `json:"IdentityFile" yaml:"IdentityFile" lima:"deprecated"`
}

var FormatHelp = "\n" +
	"These functions are available to go templates:\n\n" +
	textutil.IndentString(2,
		strings.Join(textutil.FuncHelp, "\n")+"\n")

func AddGlobalFields(inst *limatype.Instance) (FormatData, error) {
	var data FormatData
	data.Instance = *inst
	// Add HostOS
	data.HostOS = runtime.GOOS
	// Add HostArch
	data.HostArch = limatype.NewArch(runtime.GOARCH)
	// Add IdentityFile
	configDir, err := dirnames.LimaConfigDir()
	if err != nil {
		return FormatData{}, err
	}
	data.IdentityFile = filepath.Join(configDir, filenames.UserPrivateKey)
	// Add LimaHome
	data.LimaHome, err = dirnames.LimaDir()
	if err != nil {
		return FormatData{}, err
	}
	return data, nil
}

// Parameters of the tabwriter used for the "table" format.
const (
	tableMinWidth = 4
	tableTabWidth = 8
	tablePadding  = 4
)

func formatDir(dir, homeDir string) string {
	if homeDir != "" && strings.HasPrefix(dir, homeDir) {
		return strings.Replace(dir, homeDir, "~", 1)
	}
	return dir
}

// tableColumn is a column of the "table" format.
type tableColumn struct {
	header          string
	hiddenByDefault bool
	value           func(inst *limatype.Instance, homeDir string) string
}

// tableColumns lists the columns of the "table" format, in the order they are printed.
var tableColumns = []tableColumn{
	{"NAME", false, func(inst *limatype.Instance, _ string) string { return inst.Name }},
	{"STATUS", false, func(inst *limatype.Instance, _ string) string { return string(inst.Status) }},
	{"SSH", true, func(inst *limatype.Instance, _ string) string {
		return fmt.Sprintf("%s:%d", inst.SSHAddress, inst.SSHLocalPort)
	}},
	{"VMTYPE", false, func(inst *limatype.Instance, _ string) string { return inst.VMType }},
	{"ARCH", false, func(inst *limatype.Instance, _ string) string { return inst.Arch }},
	{"CPUS", false, func(inst *limatype.Instance, _ string) string { return strconv.Itoa(inst.CPUs) }},
	{"MEMORY", false, func(inst *limatype.Instance, _ string) string { return units.BytesSize(float64(inst.Memory)) }},
	{"DISK", false, func(inst *limatype.Instance, _ string) string { return units.BytesSize(float64(inst.Disk)) }},
	{"CREATED", false, func(inst *limatype.Instance, _ string) string { return FormatTimeAgo(inst.Created) }},
	{"MODIFIED", false, func(inst *limatype.Instance, _ string) string { return FormatTimeAgo(inst.Modified) }},
	{"DIR", true, func(inst *limatype.Instance, homeDir string) string { return formatDir(inst.Dir, homeDir) }},
}

// tableHidingRule is a rule for hiding a column of the "table" format.
type tableHidingRule struct {
	header string
	// cond reports whether the rule is applicable to the instances.
	// nil means that the rule is always applicable.
	cond func(instances []*limatype.Instance) bool
}

// tableHidingRules lists the rules for hiding columns of the "table" format
// when the table does not fit in the terminal width.
//
// The applicable rules are applied in this order, one by one, until the table fits.
// A column may appear in multiple rules with different conditions.
// The columns that do not appear here (NAME and STATUS) are never hidden.
var tableHidingRules = []tableHidingRule{
	// Columns that carry no information
	{"VMTYPE", allInstancesHaveSameVMType},
	{"ARCH", allInstancesHaveHostArch},
	// Columns that are rarely useful
	{"DIR", nil},
	{"SSH", nil},
	// Other columns, from right to left
	{"MODIFIED", nil},
	{"CREATED", nil},
	{"DISK", nil},
	{"MEMORY", nil},
	{"CPUS", nil},
	{"ARCH", nil},
	{"VMTYPE", nil},
}

func allInstancesHaveSameVMType(instances []*limatype.Instance) bool {
	for _, inst := range instances {
		if inst.VMType != instances[0].VMType {
			return false
		}
	}
	return len(instances) > 0
}

func allInstancesHaveHostArch(instances []*limatype.Instance) bool {
	hostArch := limatype.NewArch(runtime.GOARCH)
	for _, inst := range instances {
		if inst.Arch != hostArch {
			return false
		}
	}
	return len(instances) > 0
}

func tableColumnIndex(header string) int {
	i := slices.IndexFunc(tableColumns, func(col tableColumn) bool { return col.header == header })
	if i < 0 {
		panic(fmt.Errorf("unknown table column %q", header))
	}
	return i
}

// tableWidth returns the display width of the widest line that the tabwriter prints for the rows,
// excluding the hidden columns.
func tableWidth(rows [][]string, hidden []bool) int {
	last := -1
	for i := range hidden {
		if !hidden[i] {
			last = i
		}
	}
	// The tabwriter aligns the columns by counting runes, not by the display width.
	colWidths := make([]int, len(hidden))
	for i := range hidden {
		if hidden[i] || i == last {
			continue
		}
		for _, row := range rows {
			colWidths[i] = max(colWidths[i], utf8.RuneCountInString(row[i]))
		}
		colWidths[i] = max(colWidths[i]+tablePadding, tableMinWidth)
	}
	width := 0
	for _, row := range rows {
		lineWidth := 0
		for i, cell := range row {
			if hidden[i] {
				continue
			}
			// The display width of a cell may differ from the number of runes,
			// e.g. for wide (CJK) characters and combining characters.
			lineWidth += uniseg.StringWidth(cell)
			// The tabwriter pads every cell except the last one of each line.
			if i != last {
				lineWidth += colWidths[i] - utf8.RuneCountInString(cell)
			}
		}
		width = max(width, lineWidth)
	}
	return width
}

// tableHiddenColumns returns the columns to be hidden for fitting the rows in the terminal width.
func tableHiddenColumns(rows [][]string, instances []*limatype.Instance, options *PrintOptions) []bool {
	hidden := make([]bool, len(tableColumns))
	if options != nil && options.AllFields {
		return hidden
	}
	for i, col := range tableColumns {
		hidden[i] = col.hiddenByDefault
	}
	// TerminalWidth == 0 means that the terminal width is unknown (e.g. stdout is not a TTY),
	// in which case we treat it as unlimited and never hide any column.
	if options == nil || options.TerminalWidth <= 0 {
		return hidden
	}
	for _, rule := range tableHidingRules {
		if tableWidth(rows, hidden) <= options.TerminalWidth {
			break
		}
		if rule.cond == nil || rule.cond(instances) {
			hidden[tableColumnIndex(rule.header)] = true
		}
	}
	return hidden
}

func printInstanceTable(w io.Writer, instances []*limatype.Instance, options *PrintOptions) error {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	rows := make([][]string, 0, 1+len(instances))
	header := make([]string, len(tableColumns))
	for i, col := range tableColumns {
		header[i] = col.header
	}
	rows = append(rows, header)
	for _, inst := range instances {
		row := make([]string, len(tableColumns))
		for i, col := range tableColumns {
			row[i] = col.value(inst, homeDir)
		}
		rows = append(rows, row)
	}

	hidden := tableHiddenColumns(rows, instances, options)
	tw := tabwriter.NewWriter(w, tableMinWidth, tableTabWidth, tablePadding, ' ', 0)
	for _, row := range rows {
		var cells []string
		for i, cell := range row {
			if !hidden[i] {
				cells = append(cells, cell)
			}
		}
		fmt.Fprintln(tw, strings.Join(cells, "\t"))
	}
	return tw.Flush()
}

type PrintOptions struct {
	AllFields     bool
	TerminalWidth int
}

// PrintInstances prints instances in a requested format to a given io.Writer.
// Supported formats are "json", "yaml", "table", or a go template.
func PrintInstances(w io.Writer, instances []*limatype.Instance, format string, options *PrintOptions) error {
	switch format {
	case "json":
		format = "{{json .}}"
	case "yaml":
		format = "{{yaml .}}"
	case "table":
		return printInstanceTable(w, instances, options)
	default:
		// NOP
	}
	tmpl, err := template.New("format").Funcs(textutil.TemplateFuncMap).Parse(format)
	if err != nil {
		return fmt.Errorf("invalid go template: %w", err)
	}
	for _, instance := range instances {
		data, err := AddGlobalFields(instance)
		if err != nil {
			return err
		}
		data.Message = strings.TrimSuffix(instance.Message, "\n")
		err = tmpl.Execute(w, data)
		if err != nil {
			return err
		}
		fmt.Fprintln(w)
	}
	return nil
}
