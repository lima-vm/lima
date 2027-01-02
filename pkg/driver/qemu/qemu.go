// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package qemu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-semver/semver"
	"github.com/digitalocean/go-qemu/qmp"
	"github.com/digitalocean/go-qemu/qmp/raw"
	"github.com/docker/go-units"
	"github.com/lima-vm/go-qcow2reader"
	"github.com/lima-vm/go-qcow2reader/image"
	"github.com/mattn/go-shellwords"
	"github.com/sirupsen/logrus"

	"github.com/lima-vm/lima/v2/pkg/driver"
	"github.com/lima-vm/lima/v2/pkg/fileutils"
	"github.com/lima-vm/lima/v2/pkg/iso9660util"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
	"github.com/lima-vm/lima/v2/pkg/networks"
	"github.com/lima-vm/lima/v2/pkg/networks/usernet"
	"github.com/lima-vm/lima/v2/pkg/osutil"
	"github.com/lima-vm/lima/v2/pkg/qemuimgutil"
	"github.com/lima-vm/lima/v2/pkg/store"
)

type Config struct {
	Name         string
	InstanceDir  string
	LimaYAML     *limatype.LimaYAML
	SSHLocalPort int
	SSHAddress   string
	VirtioGA     bool
}

// minimumQemuVersion returns hardMin and softMin.
//
// hardMin is the hard minimum version of QEMU.
// The driver immediately returns the error when QEMU is older than this version.
//
// softMin is the oldest recommended version of QEMU.
// softMin must be >= hardMin.
//
// When updating this function, make sure to update
// `website/content/en/docs/config/vmtype/qemu.md` too.
func minimumQemuVersion() (hardMin, softMin semver.Version) {
	var h, s string
	switch runtime.GOOS {
	case "darwin":
		switch runtime.GOARCH {
		case "arm64":
			// https://gitlab.com/qemu-project/qemu/-/issues/1990
			h, s = "8.2.1", "8.2.1"
		default:
			// The code specific to QEMU < 7.0 on macOS (https://github.com/lima-vm/lima/pull/703)
			// was removed in https://github.com/lima-vm/lima/pull/3491
			h, s = "7.0.0", "8.2.1"
		}
	case "windows":
		h, s = "11.0.0", "11.0.0"
	default:
		// hardMin: Untested and maybe does not even work.
		// softMin: Ubuntu 22.04's QEMU. The oldest version that can be easily tested on GitHub Actions.
		h, s = "4.0.0", "6.2.0"
	}
	hardMin, softMin = *semver.New(h), *semver.New(s)
	if softMin.LessThan(hardMin) {
		// NOTREACHED
		logrus.Fatalf("internal error: QEMU: soft minimum version %v must be >= hard minimum version %v",
			softMin, hardMin)
	}
	return hardMin, softMin
}

// parseKVMNestedParam parses the `nested` module parameter of kvm_intel (bool: "Y"/"N") or kvm_amd (int: "1"/"0").
func parseKVMNestedParam(s string) (bool, error) {
	switch v := strings.TrimSpace(s); v {
	case "Y", "y", "1":
		return true, nil
	case "N", "n", "0":
		return false, nil
	default:
		return false, fmt.Errorf("unexpected value %#q of the `nested` parameter", v)
	}
}

// EnsureDisk creates the VM disk from the downloaded image.
// For ISO images, it renames the image to "iso" and creates an empty qcow2 disk.
// For non-ISO images, it validates and renames the image to "disk".
func EnsureDisk(ctx context.Context, cfg Config) error {
	diskPath := filepath.Join(cfg.InstanceDir, filenames.Disk)
	if _, err := os.Stat(diskPath); err == nil || !errors.Is(err, os.ErrNotExist) {
		return err
	}

	imagePath := filepath.Join(cfg.InstanceDir, filenames.Image)
	isISO, err := iso9660util.IsISO9660(imagePath)
	if err != nil {
		return err
	}
	imageInfo, err := qemuimgutil.GetInfo(ctx, imagePath)
	if err != nil {
		return fmt.Errorf("failed to get the information of %#q: %w", imagePath, err)
	}
	if err = qemuimgutil.AcceptableAsBaseDisk(imageInfo); err != nil {
		return fmt.Errorf("file %#q is not acceptable as a disk image: %w", imagePath, err)
	}
	if imageInfo.Format == "" {
		return fmt.Errorf("failed to inspect the format of %#q", imagePath)
	}
	if isISO {
		isoPath := filepath.Join(cfg.InstanceDir, filenames.ISO)
		if err = os.Rename(imagePath, isoPath); err != nil {
			return err
		}
		diskSize, _ := units.RAMInBytes(*cfg.LimaYAML.Disk)
		args := []string{"create", "-f", "qcow2", diskPath, strconv.Itoa(int(diskSize))}
		cmd := exec.CommandContext(ctx, "qemu-img", args...)
		if out, err := cmd.CombinedOutput(); err != nil {
			_ = os.Rename(isoPath, imagePath)
			return fmt.Errorf("failed to run %v: %#q: %w", cmd.Args, string(out), err)
		}
	} else {
		if err = os.Rename(imagePath, diskPath); err != nil {
			return err
		}
	}
	return nil
}

func newQmpClient(cfg Config) (*qmp.SocketMonitor, error) {
	qmpSock := filepath.Join(cfg.InstanceDir, filenames.QMPSock)
	qmpClient, err := qmp.NewSocketMonitor("unix", qmpSock, 5*time.Second)
	if err != nil {
		return nil, err
	}
	return qmpClient, nil
}

func sendHmpCommand(cfg Config, cmd, tag string) (string, error) {
	qmpClient, err := newQmpClient(cfg)
	if err != nil {
		return "", err
	}
	if err := qmpClient.Connect(); err != nil {
		return "", err
	}
	defer func() { _ = qmpClient.Disconnect() }()
	rawClient := raw.NewMonitor(qmpClient)
	logrus.Infof("Sending HMP %s command", cmd)
	hmc := fmt.Sprintf("%s %s", cmd, tag)
	out, err := rawClient.HumanMonitorCommand(hmc, nil)
	if err != nil {
		return out, err
	}
	// HMP commands such as savevm report a failure as an "Error: " line in
	// their output, while the QMP command that carries them still succeeds.
	if msg := hmpErrorMessage(out); msg != "" {
		return "", fmt.Errorf("HMP %s command failed: %s", cmd, msg)
	}
	return out, nil
}

func hmpErrorMessage(out string) string {
	for line := range strings.Lines(out) {
		if msg, ok := strings.CutPrefix(line, "Error: "); ok {
			return strings.TrimSpace(msg)
		}
	}
	return ""
}

func execImgCommand(ctx context.Context, cfg Config, args ...string) (string, error) {
	diskPath := filepath.Join(cfg.InstanceDir, filenames.Disk)
	args = append(args, diskPath)
	logrus.Debugf("Running qemu-img %v command", args)
	cmd := exec.CommandContext(ctx, "qemu-img", args...)
	b, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return string(b), err
}

func Del(ctx context.Context, cfg Config, run bool, id string) error {
	tag, err := snapshotTagForID(ctx, cfg, run, id)
	if err != nil {
		return err
	}
	if run {
		out, err := sendHmpCommand(cfg, "delvm", tag)
		// there can still be output, even if no error!
		if out != "" {
			logrus.Warnf("output: %s", strings.TrimSpace(out))
		}
		return err
	}
	// -d  deletes a snapshot
	_, err = execImgCommand(ctx, cfg, "snapshot", "-d", tag)
	return err
}

func Save(ctx context.Context, cfg Config, run bool, tag string) error {
	if run {
		out, err := sendHmpCommand(cfg, "savevm", tag)
		// there can still be output, even if no error!
		if out != "" {
			logrus.Warnf("output: %s", strings.TrimSpace(out))
		}
		return err
	}
	// -c  creates a snapshot
	_, err := execImgCommand(ctx, cfg, "snapshot", "-c", tag)
	return err
}

func Load(ctx context.Context, cfg Config, run bool, id string) error {
	tag, err := snapshotTagForID(ctx, cfg, run, id)
	if err != nil {
		return err
	}
	if run {
		out, err := sendHmpCommand(cfg, "loadvm", tag)
		// there can still be output, even if no error!
		if out != "" {
			logrus.Warnf("output: %s", strings.TrimSpace(out))
		}
		return err
	}
	// -a  applies a snapshot
	_, err = execImgCommand(ctx, cfg, "snapshot", "-a", tag)
	return err
}

// List returns all snapshots stored in the instance disk.
func List(_ context.Context, cfg Config, _ bool) ([]driver.Snapshot, error) {
	diskPath := filepath.Join(cfg.InstanceDir, filenames.Disk)
	disk, err := os.Open(diskPath)
	if err != nil {
		return nil, err
	}
	defer disk.Close()

	img, err := qcow2reader.Open(disk)
	if err != nil {
		return nil, err
	}
	defer img.Close()

	snapshotReader, ok := img.(image.SnapshotReader)
	if !ok {
		return nil, fmt.Errorf("image type %q does not support snapshots", img.Type())
	}
	imageSnapshots, err := snapshotReader.Snapshots()
	if err != nil {
		return nil, err
	}

	snapshots := make([]driver.Snapshot, len(imageSnapshots))
	for i, snapshot := range imageSnapshots {
		snapshots[i] = driver.Snapshot{
			ID:        snapshot.ID,
			Tag:       snapshot.Name,
			CreatedAt: snapshot.CreatedAt,
		}
	}
	return snapshots, nil
}

func snapshotTagForID(ctx context.Context, cfg Config, run bool, id string) (string, error) {
	snapshots, err := List(ctx, cfg, run)
	if err != nil {
		return "", err
	}
	return findSnapshotTagByID(snapshots, id)
}

func findSnapshotTagByID(snapshots []driver.Snapshot, id string) (string, error) {
	var tag string
	for _, snapshot := range snapshots {
		if snapshot.ID == id {
			tag = snapshot.Tag
			break
		}
	}
	if tag == "" {
		return "", fmt.Errorf("snapshot ID %q not found", id)
	}

	for _, snapshot := range snapshots {
		if snapshot.ID != id && snapshot.Tag == tag {
			return "", fmt.Errorf("snapshot ID %q has non-unique tag %q; QEMU cannot target it unambiguously", id, tag)
		}
	}
	return tag, nil
}

func argValue(args []string, key string) (string, bool) {
	if !strings.HasPrefix(key, "-") {
		panic(fmt.Errorf("got unexpected key %#q", key))
	}
	for i, s := range args {
		if s == key {
			if i == len(args)-1 {
				return "", true
			}
			value := args[i+1]
			if strings.HasPrefix(value, "-") {
				return "", true
			}
			return value, true
		}
	}
	return "", false
}

// appendArgsIfNoConflict can be used for: -cpu, -machine, -m, -boot ...
// appendArgsIfNoConflict cannot be used for: -drive, -cdrom, ...
func appendArgsIfNoConflict(args []string, k, v string) []string {
	if !strings.HasPrefix(k, "-") {
		panic(fmt.Errorf("got unexpected key %#q", k))
	}
	switch k {
	case "-drive", "-cdrom", "-chardev", "-blockdev", "-netdev", "-device":
		panic(fmt.Errorf("appendArgsIfNoConflict() must not be called with k=%#q", k))
	}

	if v == "" {
		if _, ok := argValue(args, k); ok {
			return args
		}
		return append(args, k)
	}

	if origV, ok := argValue(args, k); ok {
		logrus.Warnf("Not adding QEMU argument %#q %#q, as it conflicts with %#q %#q", k, v, k, origV)
		return args
	}
	return append(args, k, v)
}

type features struct {
	// AccelHelp is the output of `qemu-system-x86_64 -accel help`
	// e.g. "Accelerators supported in QEMU binary:\ntcg\nhax\nhvf\n"
	// Not machine-readable, but checking strings.Contains() should be fine.
	AccelHelp []byte
	// NetdevHelp is the output of `qemu-system-x86_64 -netdev help`
	// e.g. "Available netdev backend types:\nsocket\nhubport\ntap\nuser\nvde\nbridge\vhost-user\n"
	// Not machine-readable, but checking strings.Contains() should be fine.
	NetdevHelp []byte
	// MachineHelp is the output of `qemu-system-x86_64 -machine help`
	// e.g. "Supported machines are:\nakita...\n...virt-6.2...\n...virt-7.0...\n...\n"
	// Not machine-readable, but checking strings.Contains() should be fine.
	MachineHelp []byte
	// CPUHelp is the output of `qemu-system-x86_64 -cpu help`
	// e.g. "Available CPUs:\n...\nx86 base...\nx86 host...\n...\n"
	// Not machine-readable, but checking strings.Contains() should be fine.
	CPUHelp []byte
}

func inspectHelp(ctx context.Context, exe string, args ...string) ([]byte, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("failed to run %v: stdout=%#q, stderr=%#q: %w", cmd.Args, stdout.String(), stderr.String(), err)
	}
	// on older versions qemu will write "help" output to stderr
	if stdout.Len() > 0 {
		return stdout.Bytes(), nil
	}
	return stderr.Bytes(), nil
}

func inspectFeatures(ctx context.Context, exe, machine string) (*features, error) {
	var (
		f   features
		err error
	)
	f.AccelHelp, err = inspectHelp(ctx, exe, "-M", "none", "-accel", "help")
	if err != nil {
		return nil, err
	}
	if f.NetdevHelp, err = inspectHelp(ctx, exe, "-M", "none", "-netdev", "help"); err != nil {
		logrus.Warn(err)
	}
	if f.MachineHelp, err = inspectHelp(ctx, exe, "-machine", "help"); err != nil {
		logrus.Warn(err)
	}
	// Avoid error: "No machine specified, and there is no default"
	if f.CPUHelp, err = inspectHelp(ctx, exe, "-cpu", "help", "-machine", machine); err != nil {
		logrus.Warn(err)
	}
	return &f, nil
}

// adjustMemBytesDarwinARM64HVF adjusts the memory to be <= 3 GiB, only when the following conditions are met:
//
// - Host OS   <  macOS 12.4
// - Host Arch == arm64
// - Accel     == hvf
//
// This adjustment is required for avoiding host kernel panic. The issue was fixed in macOS 12.4 Beta 1.
// See https://github.com/lima-vm/lima/issues/795 https://gitlab.com/qemu-project/qemu/-/issues/903#note_911000975
func adjustMemBytesDarwinARM64HVF(memBytes int64, accel string) int64 {
	const safeSize = 3 * 1024 * 1024 * 1024 // 3 GiB
	if memBytes <= safeSize {
		return memBytes
	}
	if runtime.GOOS != "darwin" {
		return memBytes
	}
	if runtime.GOARCH != "arm64" {
		return memBytes
	}
	if accel != "hvf" {
		return memBytes
	}
	macOSProductVersion, err := osutil.ProductVersion()
	//nolint:staticcheck,nolintlint // SA4023: always true on Linux, but valid on macOS
	if err != nil {
		logrus.Warn(err)
		return memBytes
	}
	if !macOSProductVersion.LessThan(*semver.New("12.4.0")) {
		return memBytes
	}
	logrus.Warnf("Reducing the guest memory from %s to %s, to avoid host kernel panic on macOS <= 12.3; "+
		"Please update macOS to 12.4 or later; "+
		"See https://github.com/lima-vm/lima/issues/795 for the further background.",
		units.BytesSize(float64(memBytes)), units.BytesSize(float64(safeSize)))
	memBytes = safeSize
	return memBytes
}

// qemuMachine returns string to use for -machine.
func qemuMachine(arch limatype.Arch) string {
	if arch == limatype.X8664 {
		return "q35"
	}
	return "virt"
}

// audioDevice returns the default audio device.
func audioDevice() string {
	switch runtime.GOOS {
	case "darwin":
		return "coreaudio"
	case "linux":
		return "pa" // pulseaudio
	case "windows":
		return "dsound"
	}
	return "oss"
}

func defaultCPUType(qemuVersion *semver.Version) limatype.CPUType {
	// x86_64 + TCG + max was previously unstable until 2021.
	// https://bugzilla.redhat.com/show_bug.cgi?id=1999700
	// https://bugs.launchpad.net/qemu/+bug/1748296
	defaultX8664 := "max"
	if runtime.GOOS == "windows" && runtime.GOARCH == "amd64" {
		// https://github.com/lima-vm/lima/pull/3487#issuecomment-2846253560
		// > #931 intentionally prevented the code from setting it to max when running on Windows,
		// > and kept it at qemu64.
		//
		// TODO: remove this if "max" works with the latest qemu
		defaultX8664 = "qemu64"
	}
	cpuType := map[limatype.Arch]string{
		limatype.AARCH64: "max",
		limatype.ARMV7L:  "max",
		limatype.X8664:   defaultX8664,
		limatype.PPC64LE: "max",
		limatype.RISCV64: "max",
		limatype.S390X:   "max",
	}
	for arch := range cpuType {
		if limatype.IsNativeArch(arch) && Accel(arch) != "tcg" {
			if hasHostCPU(qemuVersion) {
				cpuType[arch] = "host"
				if arch == limatype.X8664 && runtime.GOOS == "windows" {
					// QEMU's WHPX code doesn't tell the guest that the AMX state must be aligned.
					// So on a host with AMX, a Linux guest computes the wrong state size and panics at boot.
					cpuType[arch] += ",-amx-tile,-amx-int8,-amx-bf16,-amx-fp16,-amx-complex"
				}
			}
		}
		if arch == limatype.X8664 && runtime.GOOS == "darwin" {
			// disable AVX-512, since it requires trapping instruction faults in guest
			// Enterprise Linux requires either v2 (SSE4) or v3 (AVX2), but not yet v4.
			cpuType[arch] += ",-avx512vl"

			// Disable pdpe1gb on Intel Mac
			// https://github.com/lima-vm/lima/issues/1485
			// https://stackoverflow.com/a/72863744/5167443
			cpuType[arch] += ",-pdpe1gb"
		}
	}
	return cpuType
}

func resolveCPUType(y *limatype.LimaYAML, qemuVersion *semver.Version) string {
	cpuType := defaultCPUType(qemuVersion)
	var overrideCPUType bool
	var qemuOpts limatype.QEMUOpts
	if err := limayaml.Convert(y.VMOpts[limatype.QEMU], &qemuOpts, "vmOpts.qemu"); err != nil {
		logrus.WithError(err).Warnf("Couldn't convert %#q", y.VMOpts[limatype.QEMU])
	}
	for k, v := range qemuOpts.CPUType {
		if !slices.Contains(limatype.ArchTypes, k) {
			logrus.Warnf("field `vmOpts.qemu.cpuType` uses unsupported arch %#q", k)
			continue
		}
		if v != "" {
			overrideCPUType = true
			cpuType[k] = v
		}
	}
	if overrideCPUType {
		qemuOpts.CPUType = cpuType
		if y.VMOpts == nil {
			y.VMOpts = limatype.VMOpts{}
		}
		y.VMOpts[limatype.QEMU] = qemuOpts
	}

	return cpuType[*y.Arch]
}

// graphicsDevice returns the QEMU device for the display.
func graphicsDevice(y *limatype.LimaYAML) string {
	var device string
	switch *y.Arch {
	// FIXME: use virtio-gpu on all the architectures
	case limatype.X8664, limatype.RISCV64:
		device = "virtio-vga"
	default:
		if *y.OS == limatype.WINDOWS {
			if y.Video.Width != nil || y.Video.Height != nil {
				logrus.Warn("`video.width` and `video.height` are not supported for Windows guests on this architecture. Ignoring them.")
			}
			return "ramfb"
		}
		device = "virtio-gpu"
	}
	if y.Video.Width != nil {
		device += fmt.Sprintf(",xres=%d", *y.Video.Width)
	}
	if y.Video.Height != nil {
		device += fmt.Sprintf(",yres=%d", *y.Video.Height)
	}
	return device
}

func Cmdline(ctx context.Context, cfg Config) (exe string, args []string, err error) {
	y := cfg.LimaYAML
	exe, args, err = Exe(*y.Arch)
	if err != nil {
		return "", nil, err
	}

	features, err := inspectFeatures(ctx, exe, qemuMachine(*y.Arch))
	if err != nil {
		return "", nil, err
	}

	version, err := getQemuVersion(ctx, exe)
	if err != nil {
		logrus.WithError(err).Warning("Failed to detect QEMU version")
	} else {
		logrus.Debugf("QEMU version %s detected", version.String())
		hardMin, softMin := minimumQemuVersion()
		if version.LessThan(hardMin) {
			logrus.Fatalf("QEMU %v is too old, %v or later required", version, hardMin)
		}
		if version.LessThan(softMin) {
			logrus.Warnf("QEMU %v is too old, %v or later is recommended", version, softMin)
		}
		var qemuOpts limatype.QEMUOpts
		if err := limayaml.Convert(y.VMOpts[limatype.QEMU], &qemuOpts, "vmOpts.qemu"); err != nil {
			logrus.WithError(err).Warnf("Couldn't convert %#q", y.VMOpts[limatype.QEMU])
		}
		if qemuOpts.MinimumVersion != nil && version.LessThan(*semver.New(*qemuOpts.MinimumVersion)) {
			logrus.Fatalf("QEMU %v is too old, template requires %#q or later", version, *qemuOpts.MinimumVersion)
		}
	}

	// Architecture
	accel := Accel(*y.Arch)
	if !strings.Contains(string(features.AccelHelp), accel) {
		return "", nil, fmt.Errorf("accelerator %#q is not supported by %s", accel, exe)
	}

	// Memory
	memBytes, err := units.RAMInBytes(*y.Memory)
	if err != nil {
		return "", nil, err
	}
	memBytes = adjustMemBytesDarwinARM64HVF(memBytes, accel)
	args = appendArgsIfNoConflict(args, "-m", strconv.Itoa(int(memBytes>>20)))

	if *y.MountType == limatype.VIRTIOFS {
		args = appendArgsIfNoConflict(args, "-object",
			fmt.Sprintf("memory-backend-file,id=virtiofs-shm,size=%s,mem-path=/dev/shm,share=on", strconv.Itoa(int(memBytes))))
		args = appendArgsIfNoConflict(args, "-numa", "node,memdev=virtiofs-shm")
	}

	// CPU
	cpu := resolveCPUType(y, version)
	if runtime.GOOS == "darwin" && runtime.GOARCH == "amd64" {
		switch {
		case strings.HasPrefix(cpu, "host"), strings.HasPrefix(cpu, "max"):
			if !strings.Contains(cpu, ",-pdpe1gb") {
				logrus.Warnf("On Intel Mac, CPU type %#q typically needs `,-pdpe1gb` option (https://stackoverflow.com/a/72863744/5167443)", cpu)
			}
		}
	}
	// `qemu-system-ppc64 -help` does not show "max", but it is actually accepted
	if cpu != "max" && !strings.Contains(string(features.CPUHelp), strings.Split(cpu, ",")[0]) {
		return "", nil, fmt.Errorf("cpu %#q is not supported by %s", cpu, exe)
	}
	args = appendArgsIfNoConflict(args, "-cpu", cpu)

	// Nested virtualization
	nestedVirtEnabled := false
	if y.NestedVirtualization != nil && *y.NestedVirtualization {
		var err error
		nestedVirtEnabled, err = nestedVirtualizationEnabled(*y.Arch, accel, cpu, version)
		if err != nil {
			return "", nil, err
		}
	}

	// Machine
	switch *y.Arch {
	case limatype.X8664:
		switch accel {
		case "tcg":
			// use q35 machine with vmware io port disabled.
			args = appendArgsIfNoConflict(args, "-machine", "q35,vmport=off")
			// use tcg accelerator with multi threading with 512MB translation block size
			// https://qemu-project.gitlab.io/qemu/devel/multi-thread-tcg.html?highlight=tcg
			// https://qemu-project.gitlab.io/qemu/system/invocation.html?highlight=tcg%20opts
			// this will make sure each vCPU will be backed by 1 host user thread.
			args = appendArgsIfNoConflict(args, "-accel", "tcg,thread=multi,tb-size=512")
			// This will disable CPU S3/S4 state.
			args = append(args, "-global", "ICH9-LPC.disable_s3=1")
			args = append(args, "-global", "ICH9-LPC.disable_s4=1")
		default:
			args = appendArgsIfNoConflict(args, "-machine", "q35,accel="+accel)
		}
	case limatype.AARCH64:
		machine := "virt,accel=" + accel
		if nestedVirtEnabled {
			machine += ",virtualization=on"
		}
		args = appendArgsIfNoConflict(args, "-machine", machine)
	case limatype.RISCV64:
		// https://github.com/tianocore/edk2/blob/edk2-stable202408/OvmfPkg/RiscVVirt/README.md#test
		// > Note: the `acpi=off` machine property is specified because Linux guest
		// > support for ACPI (that is, the ACPI consumer side) is a work in progress.
		// > Currently, `acpi=off` is recommended unless you are developing ACPI support
		// > yourself.
		machine := "virt,acpi=off,accel=" + accel
		args = appendArgsIfNoConflict(args, "-machine", machine)
	case limatype.ARMV7L:
		machine := "virt,accel=" + accel
		args = appendArgsIfNoConflict(args, "-machine", machine)
	case limatype.PPC64LE:
		machine := "pseries,accel=" + accel
		args = appendArgsIfNoConflict(args, "-machine", machine)
	case limatype.S390X:
		machine := "s390-ccw-virtio,accel=" + accel
		args = appendArgsIfNoConflict(args, "-machine", machine)
	}

	// SMP
	args = appendArgsIfNoConflict(args, "-smp",
		fmt.Sprintf("%d,sockets=1,cores=%d,threads=1", *y.CPUs, *y.CPUs))

	// Firmware
	legacyBIOS := *y.Firmware.LegacyBIOS
	if legacyBIOS && *y.Arch != limatype.X8664 && *y.Arch != limatype.ARMV7L {
		logrus.Warnf("field `firmware.legacyBIOS` is not supported for architecture %#q, ignoring", *y.Arch)
		legacyBIOS = false
	}
	noFirmware := *y.Arch == limatype.PPC64LE || *y.Arch == limatype.S390X || legacyBIOS
	if !noFirmware {
		var firmware string
		downloadedFirmware := filepath.Join(cfg.InstanceDir, filenames.QemuEfiCodeFD)
		if _, stErr := os.Stat(downloadedFirmware); errors.Is(stErr, os.ErrNotExist) {
		loop:
			for _, f := range y.Firmware.Images {
				switch f.VMType {
				case "", limatype.QEMU:
					if f.Arch == *y.Arch {
						if _, err = fileutils.DownloadFile(ctx, downloadedFirmware, f.File, true, "UEFI code "+f.Location, *y.Arch, nil); err != nil {
							logrus.WithError(err).Warnf("failed to download %#q", f.Location)
							continue loop
						}
						firmware = downloadedFirmware
						logrus.Infof("Using firmware %#q (downloaded from %#q)", firmware, f.Location)
						break loop
					}
				}
			}
		} else {
			firmware = downloadedFirmware
			logrus.Infof("Using existing firmware (%#q)", firmware)
		}
		if firmware == "" {
			firmware, err = getFirmware(exe, *y.Arch)
			if err != nil {
				return "", nil, err
			}
			logrus.Infof("Using system firmware (%#q)", firmware)
		}
		if firmware != "" {
			firmwareFormat := "raw"
			if strings.HasSuffix(firmware, ".qcow2") {
				firmwareFormat = "qcow2"
			}
			args = append(args, "-drive", fmt.Sprintf("if=pflash,format=%s,readonly=on,file=%s", firmwareFormat, firmware))
		}
	}

	// Disk
	diskPath := filepath.Join(cfg.InstanceDir, filenames.Disk)
	isoPath := filepath.Join(cfg.InstanceDir, filenames.ISO)
	extraDisks := []string{}
	for _, d := range y.AdditionalDisks {
		diskName := d.Name
		disk, err := store.InspectDisk(diskName, d.FSType)
		if err != nil {
			logrus.Errorf("could not load disk %#q: %#q", diskName, err)
			return "", nil, err
		}

		logrus.Infof("Mounting disk %#q on %#q", diskName, disk.MountPoint)
		if err = disk.LockForInstance(cfg.InstanceDir); err != nil {
			logrus.Errorf("could not attach disk %#q: %s", diskName, err)
			return "", nil, err
		}
		dataDisk := filepath.Join(disk.Dir, filenames.DataDisk)
		extraDisks = append(extraDisks, dataDisk)
	}

	virtioBlk := "virtio-blk-pci"
	if *y.Arch == limatype.S390X {
		// s390x uses CCW bus, not PCI
		virtioBlk = "virtio-blk-ccw"
	}

	args = append(args, "-device", "qemu-xhci,id=usb-bus")

	isoPresent := osutil.FileExists(isoPath)
	if osutil.FileExists(diskPath) {
		if isoPresent {
			args = append(args, "-drive", fmt.Sprintf("file=%s,if=virtio,discard=on", diskPath))
		} else {
			// bootindex=1 fixes non-deterministic boot order when extra disks are present (#4936)
			args = append(args, "-drive", fmt.Sprintf("file=%s,if=none,discard=on,id=boot-disk", diskPath))
			args = append(args, "-device", fmt.Sprintf("%s,drive=boot-disk,bootindex=1", virtioBlk))
		}
	}
	if isoPresent {
		args = appendArgsIfNoConflict(args, "-boot", "order=d,splash-time=0,menu=on")
		switch *y.OS {
		case limatype.WINDOWS:
			// We don't mount the ISO file if the Windows VM was already created before.
			if isWindowsBootDone(cfg) {
				break
			}
			// For aarch64, QEMU uses `virt` machine type but it doesn't recognize CDROM drive.
			// In order to attach ISO files, we need to use USB devices instead.
			if *y.Arch == limatype.AARCH64 {
				args = append(args, "-device", "usb-kbd")
				args = append(args, "-drive", fmt.Sprintf("file=%s,if=none,id=cd0,format=raw,media=cdrom,readonly=on", isoPath))
				args = append(args, "-device", "usb-storage,drive=cd0")
			} else {
				args = append(args, "-drive", fmt.Sprintf("file=%s,format=raw,media=cdrom,readonly=on", isoPath))
			}
		default:
			args = append(args, "-drive", fmt.Sprintf("file=%s,format=raw,media=cdrom,readonly=on", isoPath))
		}
	} else {
		args = appendArgsIfNoConflict(args, "-boot", "order=c,splash-time=0,menu=on")
	}

	var winOpts limatype.WindowsOpts
	if err := limayaml.Convert(y.OsOpts[limatype.WINDOWS], &winOpts, "osOpts.Windows"); err != nil {
		return "", nil, err
	}

	// virtio-win must be mounted before cidata.iso otherwise
	// autounattend.xml can't find virtio drivers.
	// The ISO file is not mounted if the VM was already created.
	if *y.OS == limatype.WINDOWS && len(winOpts.VirtioWin) > 0 && !isWindowsBootDone(cfg) {
		if *y.Arch == limatype.AARCH64 {
			args = append(args, "-drive", fmt.Sprintf("file=%s,if=none,id=cd1,format=raw,media=cdrom,readonly=on", filepath.Join(cfg.InstanceDir, filenames.VirtioWin)))
			args = append(args, "-device", "usb-storage,drive=cd1")
		} else {
			args = append(args, "-drive", fmt.Sprintf("file=%s,format=raw,media=cdrom,readonly=on", filepath.Join(cfg.InstanceDir, filenames.VirtioWin)))
		}
	}

	for _, extraDisk := range extraDisks {
		args = append(args, "-drive", fmt.Sprintf("file=%s,if=virtio,discard=on", extraDisk))
	}

	// cloud-init
	switch *y.OS {
	case limatype.WINDOWS:
		// cidata for Windows is not mounted if the VM was already created.
		if isWindowsBootDone(cfg) {
			break
		}
		// We can't use virtio-scsi for Windows's cidata, because autounattend in cidata installs virtio-win drivers.
		// Until then, the VM can't detect virtio.
		if *y.Arch == limatype.AARCH64 {
			args = append(args, "-drive", fmt.Sprintf("file=%s,if=none,id=cd2,format=raw,media=cdrom,readonly=on", filepath.Join(cfg.InstanceDir, filenames.CIDataISO)))
			args = append(args, "-device", "usb-storage,drive=cd2")
		} else {
			args = append(args, "-drive", fmt.Sprintf("file=%s,format=raw,media=cdrom,readonly=on", filepath.Join(cfg.InstanceDir, filenames.CIDataISO)))
		}
	default:
		args = append(args,
			"-drive", "id=cdrom0,if=none,format=raw,readonly=on,file="+filepath.Join(cfg.InstanceDir, filenames.CIDataISO),
			"-device", "virtio-scsi,id=scsi0",
			"-device", "scsi-cd,bus=scsi0.0,drive=cdrom0")
	}

	// Kernel
	kernel := filepath.Join(cfg.InstanceDir, filenames.Kernel)
	kernelCmdline := filepath.Join(cfg.InstanceDir, filenames.KernelCmdline)
	initrd := filepath.Join(cfg.InstanceDir, filenames.Initrd)
	if _, err := os.Stat(kernel); err == nil {
		args = appendArgsIfNoConflict(args, "-kernel", kernel)
	}
	if b, err := os.ReadFile(kernelCmdline); err == nil {
		args = appendArgsIfNoConflict(args, "-append", string(b))
	}
	if _, err := os.Stat(initrd); err == nil {
		args = appendArgsIfNoConflict(args, "-initrd", initrd)
	}

	// TPM emulation.
	if *y.TPM {
		swtpmSock := filepath.Join(cfg.InstanceDir, filenames.SwtpmSock)
		args = append(args, "-chardev", fmt.Sprintf("socket,id=chrtpm,path=%s", swtpmSock))
		args = append(args, "-tpmdev", "emulator,id=tpm0,chardev=chrtpm")

		var tpmDevice string
		switch *y.Arch {
		case limatype.X8664:
			tpmDevice = "tpm-crb"
		case limatype.AARCH64, limatype.ARMV7L, limatype.RISCV64:
			tpmDevice = "tpm-tis-device"
		default:
			return "", nil, fmt.Errorf("TPM is not supported for architecture %#q", *y.Arch)
		}
		tpmDevice += ",tpmdev=tpm0"
		// QEMU >= 11.0 aborts under HVF when the guest has a RAM region smaller than the host page
		// size, and the TPM PPI region is 0x400 bytes.
		// https://gitlab.com/qemu-project/qemu/-/issues/4587
		if accel == "hvf" && version != nil && !version.LessThan(*semver.New("11.0.0")) {
			logrus.Warnf("Disabling the TPM PPI to work around https://gitlab.com/qemu-project/qemu/-/issues/4587 (QEMU %v with HVF); QEMU 10.1.x does not need this", version)
			tpmDevice += ",ppi=off"
		}
		args = append(args, "-device", tpmDevice)
	}

	// Network
	// Configure default usernetwork with limayaml.MACAddress(driver.Instance.Dir) for eth0 interface
	firstUsernetIndex := limayaml.FirstUsernetIndex(y)
	if firstUsernetIndex == -1 {
		args = append(args, "-netdev", fmt.Sprintf("user,id=net0,net=%s,dhcpstart=%s,hostfwd=tcp:%s:%d-:22",
			networks.SlirpNetwork, networks.SlirpIPAddress, cfg.SSHAddress, cfg.SSHLocalPort))
	} else {
		qemuSock, err := usernet.Sock(y.Networks[firstUsernetIndex].Lima, usernet.QEMUSock)
		if err != nil {
			return "", nil, err
		}
		args = append(args, "-netdev", fmt.Sprintf("socket,id=net0,fd={{ fd_connect %q }}", qemuSock))
	}
	virtioNet := "virtio-net-pci"
	if *y.Arch == limatype.S390X {
		// virtio-net-pci does not work on EL, while it works on Ubuntu
		// https://github.com/lima-vm/lima/pull/3319/files#r1986388345
		virtioNet = "virtio-net-ccw"
	}
	args = append(args, "-device", virtioNet+",netdev=net0,mac="+limayaml.MACAddress(cfg.InstanceDir))

	for i, nw := range y.Networks {
		if nw.Lima != "" {
			nwCfg, err := networks.LoadConfig()
			if err != nil {
				return "", nil, err
			}

			// Handle usernet connections
			isUsernet, err := nwCfg.Usernet(nw.Lima)
			if err != nil {
				return "", nil, err
			}
			if isUsernet {
				if i == firstUsernetIndex {
					continue
				}
				qemuSock, err := usernet.Sock(nw.Lima, usernet.QEMUSock)
				if err != nil {
					return "", nil, err
				}
				args = append(args, "-netdev", fmt.Sprintf("socket,id=net%d,fd={{ fd_connect %q }}", i+1, qemuSock))
				args = append(args, "-device", fmt.Sprintf("%s,netdev=net%d,mac=%s", virtioNet, i+1, nw.MACAddress))
			} else {
				switch runtime.GOOS {
				case "darwin":
					logrus.Debugf("Using socketVMNet (%#q)", nwCfg.Paths.SocketVMNet)
					sock, err := networks.Sock(nw.Lima)
					if err != nil {
						return "", nil, err
					}
					if strings.Contains(string(features.NetdevHelp), "stream") {
						netdev := fmt.Sprintf("stream,id=net%d,server=off,addr.type=unix,addr.path=%s", i+1, sock)
						netdev += streamReconnectOpt(version)
						args = append(args, "-netdev", netdev)
					} else {
						args = append(args, "-netdev", fmt.Sprintf("socket,id=net%d,fd={{ fd_connect %q }}", i+1, sock))
					}
				case "linux":
					// The tap device is owned by the current user and was attached to the
					// bridge by networks/reconcile before the instance was started, so QEMU
					// does not need any privileges (script=no).
					tap := networks.TapName(os.Getuid(), networks.InstanceID(cfg.InstanceDir), nw.Lima)
					logrus.Debugf("Using tap device %#q for network %#q", tap, nw.Lima)
					args = append(args, "-netdev", fmt.Sprintf("tap,id=net%d,ifname=%s,script=no,downscript=no", i+1, tap))
				default:
					return "", nil, fmt.Errorf("networks.yaml %#q configuration is only supported on macOS and Linux", nw.Lima)
				}
			}
		} else if nw.Socket != "" {
			args = append(args, "-netdev", fmt.Sprintf("socket,id=net%d,fd={{ fd_connect %q }}", i+1, nw.Socket))
		} else {
			return "", nil, fmt.Errorf("invalid network spec %+v", nw)
		}
		args = append(args, "-device", fmt.Sprintf("%s,netdev=net%d,mac=%s", virtioNet, i+1, nw.MACAddress))
	}

	// virtio-rng-pci accelerates starting up the OS, according to https://wiki.gentoo.org/wiki/QEMU/Options
	args = append(args, "-device", "virtio-rng-pci")

	// Input
	input := "mouse"

	// Sound
	if y.Audio.Device != nil && y.Audio.Interface != nil {
		audioDev := *y.Audio.Device
		audioInterface := *y.Audio.Interface

		if audioDev == "" || audioDev == "none" {
			args = append(args, "-audiodev", "none,id=snd0")
		} else {
			if audioDev == "default" {
				audioDev = audioDevice()
			}
			args = append(args, "-audiodev", fmt.Sprintf("%s,id=snd0", audioDev))
			if audioInterface == "" {
				audioInterface = "hda"
			}
			switch audioInterface {
			case "virtio":
				minVirtioVersion := semver.New("8.2.0")
				if version == nil || version.LessThan(*minVirtioVersion) {
					logrus.Warnf("virtio-sound requires QEMU 8.2.0 or newer. Falling back to intel-hda.")
					// We append the HDA hardware directly here instead of mutating the variable
					args = append(args, "-device", "ich9-intel-hda", "-device", "hda-output,audiodev=snd0")
				} else {
					args = append(args, "-device", "virtio-sound-pci,audiodev=snd0")
				}
			case "hda":
				args = append(args,
					"-device", "ich9-intel-hda",
					"-device", "hda-output,audiodev=snd0",
				)
			default:
				return "", nil, fmt.Errorf("unknown audio.interface %q", audioInterface)
			}
		}
	}
	// Graphics
	if *y.Video.Display != "" {
		display := *y.Video.Display
		if display == "vnc" {
			display += "=" + *y.Video.VNC.Display
			display += ",password=on"
			// use tablet to avoid double cursors
			input = "tablet"
		}
		args = appendArgsIfNoConflict(args, "-display", display)
	}

	if *y.Video.Display != "none" {
		args = append(args, "-device", graphicsDevice(y))
		args = append(args, "-device", "virtio-keyboard-pci")
		args = append(args, "-device", "virtio-"+input+"-pci")
	} else {
		// Suppress any machine-default VGA adapter so the guest needs no VGA
		// ROM. Only x86_64's q35/pc attach one (a std-vga needing
		// vgabios-stdvga.bin); on other architectures this is a no-op.
		args = append(args, "-vga", "none")
	}

	// Parallel
	args = append(args, "-parallel", "none")

	// Serial (default)
	// This is ttyS0 for Intel and RISC-V, ttyAMA0 for ARM.
	serialSock := filepath.Join(cfg.InstanceDir, filenames.SerialSock)
	if err := os.RemoveAll(serialSock); err != nil {
		return "", nil, err
	}
	serialLog := filepath.Join(cfg.InstanceDir, filenames.SerialLog)
	if err := os.RemoveAll(serialLog); err != nil {
		return "", nil, err
	}
	const serialChardev = "char-serial"
	args = append(args, "-chardev", fmt.Sprintf("socket,id=%s,path=%s,server=on,wait=off,logfile=%s", serialChardev, serialSock, serialLog))
	args = append(args, "-serial", "chardev:"+serialChardev)

	// Serial (PCI, ARM only)
	// On ARM, the default serial is ttyAMA0, this PCI serial is ttyS0.
	// https://gitlab.com/qemu-project/qemu/-/issues/1801#note_1494720586
	switch *y.Arch {
	case limatype.AARCH64, limatype.ARMV7L:
		serialpSock := filepath.Join(cfg.InstanceDir, filenames.SerialPCISock)
		if err := os.RemoveAll(serialpSock); err != nil {
			return "", nil, err
		}
		serialpLog := filepath.Join(cfg.InstanceDir, filenames.SerialPCILog)
		if err := os.RemoveAll(serialpLog); err != nil {
			return "", nil, err
		}
		const serialpChardev = "char-serial-pci"
		args = append(args, "-chardev", fmt.Sprintf("socket,id=%s,path=%s,server=on,wait=off,logfile=%s", serialpChardev, serialpSock, serialpLog))
		args = append(args, "-device", "pci-serial,chardev="+serialpChardev)
	}

	// Serial (virtio)
	// Skip it for Windows guest because we encountered a problem around vioser.sys.
	if *y.OS != limatype.WINDOWS {
		serialvSock := filepath.Join(cfg.InstanceDir, filenames.SerialVirtioSock)
		if err := os.RemoveAll(serialvSock); err != nil {
			return "", nil, err
		}
		serialvLog := filepath.Join(cfg.InstanceDir, filenames.SerialVirtioLog)
		if err := os.RemoveAll(serialvLog); err != nil {
			return "", nil, err
		}
		const serialvChardev = "char-serial-virtio"
		args = append(args, "-chardev", fmt.Sprintf("socket,id=%s,path=%s,server=on,wait=off,logfile=%s", serialvChardev, serialvSock, serialvLog))
		// max_ports=1 is required for https://github.com/lima-vm/lima/issues/1689 https://github.com/lima-vm/lima/issues/1691
		serialvMaxPorts := 1
		if *y.Arch == limatype.S390X {
			serialvMaxPorts++ // needed to avoid `virtio-serial-bus: Out-of-range port id specified, max. allowed: 0`
		}
		args = append(args, "-device", fmt.Sprintf("virtio-serial-pci,id=virtio-serial0,max_ports=%d", serialvMaxPorts))
		args = append(args, "-device", fmt.Sprintf("virtconsole,chardev=%s,id=console0", serialvChardev))
	}

	// We also want to enable vsock here, but QEMU does not support vsock for macOS hosts

	if *y.MountType == limatype.NINEP || *y.MountType == limatype.VIRTIOFS {
		for i, f := range y.Mounts {
			tag := limayaml.MountTag(f.Location, *f.MountPoint)
			if err := os.MkdirAll(f.Location, 0o755); err != nil {
				return "", nil, err
			}

			switch *y.MountType {
			case limatype.NINEP:
				options := "local"
				options += fmt.Sprintf(",mount_tag=%s", tag)
				options += fmt.Sprintf(",path=%s", f.Location)
				options += fmt.Sprintf(",security_model=%s", *f.NineP.SecurityModel)
				if !*f.Writable {
					options += ",readonly=on"
				}
				args = append(args, "-virtfs", options)
			case limatype.VIRTIOFS:
				chardev := fmt.Sprintf("char-virtiofs-%d", i)
				vhostSock := filepath.Join(cfg.InstanceDir, fmt.Sprintf(filenames.VhostSock, i))
				args = append(args, "-chardev", fmt.Sprintf("socket,id=%s,path=%s", chardev, vhostSock))

				options := "vhost-user-fs-pci"
				options += fmt.Sprintf(",queue-size=%d", *f.Virtiofs.QueueSize)
				options += fmt.Sprintf(",chardev=%s", chardev)
				options += fmt.Sprintf(",tag=%s", tag)
				args = append(args, "-device", options)
			}
		}
	}

	// QMP
	qmpSock := filepath.Join(cfg.InstanceDir, filenames.QMPSock)
	if err := os.RemoveAll(qmpSock); err != nil {
		return "", nil, err
	}
	const qmpChardev = "char-qmp"
	args = append(args, "-chardev", fmt.Sprintf("socket,id=%s,path=%s,server=on,wait=off", qmpChardev, qmpSock))
	args = append(args, "-qmp", "chardev:"+qmpChardev)

	if cfg.VirtioGA {
		// Guest agent via serialport
		guestSock := filepath.Join(cfg.InstanceDir, filenames.GuestAgentSock)
		args = append(args, "-chardev", fmt.Sprintf("socket,path=%s,server=on,wait=off,id=qga0", guestSock))
		args = append(args, "-device", "virtio-serial")
		args = append(args, "-device", "virtserialport,chardev=qga0,name="+filenames.VirtioPort)
	}

	// QEMU process
	args = append(args, "-name", "lima-"+cfg.Name)
	args = append(args, "-pidfile", filepath.Join(cfg.InstanceDir, filenames.PIDFile(*y.VMType)))

	return exe, args, nil
}

func FindVirtiofsd(ctx context.Context, qemuExe string) (string, *semver.Version, error) {
	type vhostUserBackend struct {
		BackendType string `json:"type"`
		Binary      string `json:"binary"`
	}

	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", nil, err
	}

	const relativePath = "share/qemu/vhost-user"

	binDir := filepath.Dir(qemuExe)                  // "/usr/local/bin"
	usrDir := filepath.Dir(binDir)                   // "/usr/local"
	userLocalDir := filepath.Join(homeDir, ".local") // "$HOME/.local"

	candidates := []string{
		filepath.Join(userLocalDir, relativePath),
		filepath.Join(usrDir, relativePath),
	}

	if usrDir != "/usr" {
		candidates = append(candidates, filepath.Join("/usr", relativePath))
	}

	for _, vhostCfgsDir := range candidates {
		logrus.Debugf("Checking vhost directory %s", vhostCfgsDir)

		cfgEntries, err := os.ReadDir(vhostCfgsDir)
		if err != nil {
			logrus.Debugf("Failed to list vhost directory: %v", err)
			continue
		}

		for _, cfgEntry := range cfgEntries {
			logrus.Debugf("Checking vhost vhostCfg %s", cfgEntry.Name())
			if !strings.HasSuffix(cfgEntry.Name(), ".json") {
				continue
			}

			var vhostCfg vhostUserBackend
			contents, err := os.ReadFile(filepath.Join(vhostCfgsDir, cfgEntry.Name()))
			if err == nil {
				err = json.Unmarshal(contents, &vhostCfg)
			}

			if err != nil {
				logrus.Warnf("Failed to load vhost-user config %s: %v", cfgEntry.Name(), err)
				continue
			}
			logrus.Debugf("%v", vhostCfg)

			if vhostCfg.BackendType != "fs" {
				continue
			}

			// Only rust virtiofsd supports --version, so use that to make sure this isn't
			// QEMU's virtiofsd, which requires running as root.
			cmd := exec.CommandContext(ctx, vhostCfg.Binary, "--version")
			output, err := cmd.CombinedOutput()
			if err != nil {
				logrus.Warnf("Failed to run %s --version (is this QEMU virtiofsd?): %s: %s",
					vhostCfg.Binary, err, output)
				continue
			}

			version, err := parseVirtiofsdVersion(string(output))
			if err != nil {
				logrus.WithError(err).Warnf("Failed to detect the version of %s", vhostCfg.Binary)
				version = nil
			}

			return vhostCfg.Binary, version, nil
		}
	}

	return "", nil, errors.New("failed to locate virtiofsd")
}

func parseVirtiofsdVersion(output string) (*semver.Version, error) {
	lines := strings.Split(output, "\n")
	regex := regexp.MustCompile(`^virtiofsd (\d+\.\d+\.\d+)`)
	matches := regex.FindStringSubmatch(lines[0])
	if len(matches) == 2 {
		return semver.New(matches[1]), nil
	}
	return &semver.Version{}, fmt.Errorf("failed to parse %v", output)
}

// virtiofsdSupportsReadonly reports whether virtiofsd supports the --readonly flag,
// which was added in virtiofsd v1.13.0.
// https://gitlab.com/virtio-fs/virtiofsd/-/issues/97
func virtiofsdSupportsReadonly(version *semver.Version) bool {
	return version != nil && !version.LessThan(*semver.New("1.13.0"))
}

// VirtiofsdCmdline returns the arguments of the virtiofsd instance for the mount.
// version is the virtiofsd version returned by [FindVirtiofsd], or nil when it is unknown.
func VirtiofsdCmdline(cfg Config, mountIndex int, version *semver.Version) ([]string, error) {
	mount := cfg.LimaYAML.Mounts[mountIndex]

	vhostSock := filepath.Join(cfg.InstanceDir, fmt.Sprintf(filenames.VhostSock, mountIndex))
	// qemu_driver has to wait for the socket to appear, so make sure any old ones are removed here.
	if err := os.Remove(vhostSock); err != nil && !errors.Is(err, fs.ErrNotExist) {
		logrus.Warnf("Failed to remove old vhost socket: %v", err)
	}

	args := []string{
		"--socket-path", vhostSock,
		"--shared-dir", mount.Location,
	}
	if mount.Writable == nil || !*mount.Writable {
		switch {
		case virtiofsdSupportsReadonly(version):
			args = append(args, "--readonly")
		case version == nil:
			logrus.Warnf("Unknown virtiofsd version, assuming that --readonly is not supported (requires virtiofsd >= 1.13.0); "+
				"the guest will be able to remount %q as writable", mount.Location)
		default:
			logrus.Warnf("virtiofsd %s does not support --readonly (requires virtiofsd >= 1.13.0); "+
				"the guest will be able to remount %q as writable", version, mount.Location)
		}
	}
	return args, nil
}

// qemuArch returns the arch string used by qemu.
func qemuArch(arch limatype.Arch) string {
	switch arch {
	case limatype.ARMV7L:
		return "arm"
	case limatype.PPC64LE:
		return "ppc64"
	default:
		return arch
	}
}

// qemuEdk2 returns the arch string used by `/usr/local/share/qemu/edk2-*-code.fd`.
func qemuEdk2Arch(arch limatype.Arch) string {
	if arch == limatype.RISCV64 {
		return "riscv"
	}
	return qemuArch(arch)
}

func Exe(arch limatype.Arch) (exe string, args []string, err error) {
	exeBase := "qemu-system-" + qemuArch(arch)
	envK := "QEMU_SYSTEM_" + strings.ToUpper(qemuArch(arch))
	if envV := os.Getenv(envK); envV != "" {
		ss, err := shellwords.Parse(envV)
		if err != nil {
			return "", nil, fmt.Errorf("failed to parse %s value %#q: %w", envK, envV, err)
		}
		exeBase, args = ss[0], ss[1:]
		if len(args) != 0 {
			logrus.Warnf("Specifying args (%v) via $%s is supported only for debugging!", args, envK)
		}
	}
	exe, err = exec.LookPath(exeBase)
	if err != nil {
		return "", nil, err
	}
	// QEMU is started in the instance directory, not in the current directory,
	// so a relative path (e.g., from $QEMU_SYSTEM_X86_64) has to be resolved here.
	exe, err = filepath.Abs(exe)
	if err != nil {
		return "", nil, err
	}
	return exe, args, nil
}

var hvSupport = sync.OnceValues(func() (string, error) {
	return osutil.Sysctl(context.TODO(), "kern.hv_support")
})

func Accel(arch limatype.Arch) string {
	if limatype.IsNativeArch(arch) {
		switch runtime.GOOS {
		case "darwin":
			s, err := hvSupport()
			if err != nil || s != "1" {
				logrus.WithError(err).Warn("Hypervisor API (kern.hv_support) is not available. Disabling HVF. Expect very poor performance.")
				return "tcg"
			}
			return "hvf"
		case "linux":
			if _, err := os.Stat("/dev/kvm"); err != nil {
				logrus.WithError(err).Warn("/dev/kvm is not available. Disabling KVM. Expect very poor performance.")
				return "tcg"
			}
			return "kvm"
		case "netbsd":
			return "nvmm"
		case "dragonfly":
			return "nvmm"
		case "windows":
			return "whpx"
		}
	}
	return "tcg"
}

func findSwtpm() (string, error) {
	exe, err := exec.LookPath("swtpm")
	if err != nil {
		return "", fmt.Errorf("swtpm not found in PATH: %w (hint: install swtpm)", err)
	}
	return exe, nil
}

func SwtpmCmdline(cfg Config) (exe string, args []string, err error) {
	if runtime.GOOS == "windows" {
		return "", nil, errors.New("swtpm is not supported on Windows host")
	}

	swtpmExe, err := findSwtpm()
	if err != nil {
		return "", nil, err
	}

	stateDir := filepath.Join(cfg.InstanceDir, filenames.SwtpmDir)
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return "", nil, fmt.Errorf("failed to create swtpm state directory: %w", err)
	}

	swtpmSock := filepath.Join(cfg.InstanceDir, filenames.SwtpmSock)
	_ = os.Remove(swtpmSock)
	_ = os.Remove(filepath.Join(stateDir, ".lock"))

	args = []string{
		"socket",
		"--tpmstate", "dir=" + stateDir,
		"--ctrl", "type=unixio,path=" + swtpmSock,
		"--tpm2",
		"--terminate",
		"--log", "level=1",
	}

	return swtpmExe, args, nil
}

func parseQemuVersion(output string) (*semver.Version, error) {
	lines := strings.Split(output, "\n")
	regex := regexp.MustCompile(`^QEMU emulator version (\d+\.\d+\.\d+)`)
	matches := regex.FindStringSubmatch(lines[0])
	if len(matches) == 2 {
		return semver.New(matches[1]), nil
	}
	return &semver.Version{}, fmt.Errorf("failed to parse %v", output)
}

func getQemuVersion(ctx context.Context, qemuExe string) (*semver.Version, error) {
	var (
		stdout bytes.Buffer
		stderr bytes.Buffer
	)
	cmd := exec.CommandContext(ctx, qemuExe, "--version")
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("failed to run %v: stdout=%#q, stderr=%#q", cmd.Args, stdout.String(), stderr.String())
	}

	return parseQemuVersion(stdout.String())
}

func getFirmware(qemuExe string, arch limatype.Arch) (string, error) {
	switch arch {
	case limatype.X8664, limatype.AARCH64, limatype.ARMV7L, limatype.RISCV64:
	default:
		return "", fmt.Errorf("unexpected architecture: %#q", arch)
	}

	homeDir, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}

	binDir := filepath.Dir(qemuExe)                  // "/usr/local/bin"
	localDir := filepath.Dir(binDir)                 // "/usr/local"
	userLocalDir := filepath.Join(homeDir, ".local") // "$HOME/.local"

	relativePath := fmt.Sprintf("share/qemu/edk2-%s-code.fd", qemuEdk2Arch(arch))
	relativePathWin := fmt.Sprintf("share/edk2-%s-code.fd", qemuEdk2Arch(arch))
	candidates := []string{
		filepath.Join(userLocalDir, relativePath), // XDG-like
		filepath.Join(localDir, relativePath),     // macOS (homebrew)
		filepath.Join(binDir, relativePathWin),    // Windows installer
	}

	switch arch {
	case limatype.X8664:
		// 4MB images are preferred over 2MB ones, as some distros (e.g., Fedora 43)
		// build the 2MB images without TPM2 support, which is required by Windows 11.
		// Archlinux package "edk2-ovmf"
		// @see: https://archlinux.org/packages/extra/any/edk2-ovmf/files
		candidates = append(candidates, "/usr/share/edk2/x64/OVMF_CODE.4m.fd")
		// Debian package "ovmf"
		candidates = append(candidates, "/usr/share/OVMF/OVMF_CODE_4M.fd")
		// Fedora package "edk2-ovmf"
		candidates = append(candidates, "/usr/share/edk2/ovmf/OVMF_CODE_4M.qcow2")
		// openSUSE package "qemu-ovmf-x86_64"
		candidates = append(candidates, "/usr/share/qemu/ovmf-x86_64-4m.bin")
		// 2MB images
		// Debian package "ovmf"
		candidates = append(candidates, "/usr/share/OVMF/OVMF_CODE.fd")
		// Fedora package "edk2-ovmf"
		candidates = append(candidates, "/usr/share/edk2/ovmf/OVMF_CODE.fd")
		// openSUSE package "qemu-ovmf-x86_64"
		candidates = append(candidates, "/usr/share/qemu/ovmf-x86_64.bin")
	case limatype.AARCH64:
		// Archlinux package "edk2-aarch64"
		// @see: https://archlinux.org/packages/extra/any/edk2-aarch64/files
		candidates = append(candidates, "/usr/share/edk2/aarch64/QEMU_CODE.fd")
		// Debian package "qemu-efi-aarch64"
		// Fedora package "edk2-aarch64"
		candidates = append(candidates, "/usr/share/AAVMF/AAVMF_CODE.fd")
		// Debian package "qemu-efi-aarch64" (unpadded, backwards compatibility)
		candidates = append(candidates, "/usr/share/qemu-efi-aarch64/QEMU_EFI.fd")
		// openSUSE package "qemu-uefi-aarch64"
		candidates = append(candidates, "/usr/share/qemu/aavmf-aarch64-code.bin")
	case limatype.ARMV7L:
		// Archlinux package "edk2-arm"
		// @see: https://archlinux.org/packages/extra/any/edk2-arm/files
		candidates = append(candidates, "/usr/share/edk2/arm/QEMU_CODE.fd")
		// Debian package "qemu-efi-arm"
		// Fedora package "edk2-arm"
		candidates = append(candidates, "/usr/share/AAVMF/AAVMF32_CODE.fd")
	case limatype.RISCV64:
		// Debian package "qemu-efi-riscv64"
		candidates = append(candidates, "/usr/share/qemu-efi-riscv64/RISCV_VIRT_CODE.fd")
		// Fedora package "edk2-riscv64"
		candidates = append(candidates, "/usr/share/edk2/riscv/RISCV_VIRT_CODE.fd")
	}

	logrus.Debugf("firmware candidates = %v", candidates)

	for _, f := range candidates {
		if _, err := os.Stat(f); err == nil {
			return f, nil
		}
	}

	if arch == limatype.X8664 {
		return "", fmt.Errorf("could not find firmware for %#q (hint: try setting `firmware.legacyBIOS` to `true`)", arch)
	}
	qemuArch := strings.TrimPrefix(filepath.Base(qemuExe), "qemu-system-")
	return "", fmt.Errorf("could not find firmware for %#q (hint: try copying the `edk2-%s-code.fd` firmware to $HOME/.local/share/qemu/)", arch, qemuArch)
}

var hasSMEDarwin = sync.OnceValue(func() bool {
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		return false
	}
	// golang.org/x/sys/cpu does not support inspecting the availability of SME yet
	s, err := osutil.Sysctl(context.Background(), "hw.optional.arm.FEAT_SME")
	if err != nil {
		logrus.WithError(err).Debug("failed to check hw.optional.arm.FEAT_SME")
	}
	return s == "1"
})

// streamReconnectOpt returns the reconnect option for a "stream" netdev,
// or an empty string when the QEMU version is unknown or too old.
func streamReconnectOpt(qemuVersion *semver.Version) string {
	switch {
	case qemuVersion == nil:
		return ""
	case !qemuVersion.LessThan(*semver.New("9.2.0")):
		return ",reconnect-ms=500"
	case !qemuVersion.LessThan(*semver.New("8.0.0")):
		return ",reconnect=1"
	}
	return ""
}

func hasHostCPU(qemuVersion *semver.Version) bool {
	switch runtime.GOOS {
	case "darwin":
		if hasSMEDarwin() {
			// [2025-02-05]
			// SME is available since Apple M4 running macOS 15.2, but it was broken on macOS 15.2.
			// It has been fixed in 15.3.
			//
			// https://github.com/lima-vm/lima/issues/3032
			// https://gitlab.com/qemu-project/qemu/-/issues/2665
			// https://gitlab.com/qemu-project/qemu/-/issues/2721

			// [2025-02-12]
			// SME got broken again after upgrading QEMU from 9.2.0 to 9.2.1 (Homebrew bottle).
			// Possibly this regression happened in some build process rather than in QEMU itself?
			// https://github.com/lima-vm/lima/issues/3226
			return false
		}
		return true
	case "linux":
		return true
	case "windows":
		// Should have been 11.1.0, but it contained a regression when running in nested virt
		if qemuVersion == nil || qemuVersion.LessThan(*semver.New("11.1.1")) {
			return false
		}
		return true
	case "netbsd":
		return false
	}
	// Not reached
	return false
}

// isWindowsBootDone returns true if the Windows VM instance was already created and all installation was finished before.
func isWindowsBootDone(cfg Config) bool {
	if *cfg.LimaYAML.OS != limatype.WINDOWS {
		return false
	}

	if _, err := os.Stat(filepath.Join(cfg.InstanceDir, filenames.WinDoneInstallation)); err != nil {
		return false
	}
	return true
}
