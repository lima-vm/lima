// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"text/tabwriter"

	contfs "github.com/containerd/continuity/fs"
	"github.com/docker/go-units"
	"github.com/lima-vm/go-qcow2reader"
	"github.com/lima-vm/go-qcow2reader/image"
	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"

	"github.com/lima-vm/lima/v2/pkg/fsutil"
	"github.com/lima-vm/lima/v2/pkg/imgutil/proxyimgutil"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/store"
)

func newDiskCommand() *cobra.Command {
	diskCommand := &cobra.Command{
		Use:   "disk",
		Short: "Lima disk management",
		Example: `  Create a disk:
  $ limactl disk create DISK --size SIZE [--format qcow2]

  List existing disks:
  $ limactl disk ls

  Delete a disk:
  $ limactl disk delete DISK

  Resize a disk:
  $ limactl disk resize DISK --size SIZE`,
		SilenceUsage:  true,
		SilenceErrors: true,
		GroupID:       advancedCommand,
	}
	diskCommand.AddCommand(
		newDiskCreateCommand(),
		newDiskListCommand(),
		newDiskDeleteCommand(),
		newDiskUnlockCommand(),
		newDiskResizeCommand(),
		newDiskImportCommand(),
	)
	return diskCommand
}

func newDiskCreateCommand() *cobra.Command {
	diskCreateCommand := &cobra.Command{
		Use: "create DISK",
		Example: `
To create a new disk:
$ limactl disk create DISK --size SIZE [--format qcow2]
`,
		Short: "Create a Lima disk",
		Args:  WrapArgsError(cobra.ExactArgs(1)),
		RunE:  diskCreateAction,
	}
	diskCreateCommand.Flags().String("size", "", "Configure the disk size")
	_ = diskCreateCommand.MarkFlagRequired("size")
	diskCreateCommand.Flags().String("format", "qcow2", "Specify the disk format")
	return diskCreateCommand
}

func diskCreateAction(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	size, err := cmd.Flags().GetString("size")
	if err != nil {
		return err
	}

	format, err := cmd.Flags().GetString("format")
	if err != nil {
		return err
	}

	diskSize, err := units.RAMInBytes(size)
	if err != nil {
		return err
	}
	if diskSize <= 0 {
		return fmt.Errorf("invalid disk size %#q: must be greater than 0", size)
	}

	switch format {
	case "qcow2", "raw":
	default:
		return fmt.Errorf("disk format %#q not supported, use `qcow2` or `raw` instead", format)
	}
	diskFormat := image.Type(format)

	// only exactly one arg is allowed
	name := args[0]

	diskDir, err := store.DiskDir(name)
	if err != nil {
		return err
	}

	if _, err := os.Stat(diskDir); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("disk %#q already exists (%#q)", name, diskDir)
	}

	logrus.Infof("Creating %s disk %#q with size %s", format, name, units.BytesSize(float64(diskSize)))

	if err := os.MkdirAll(diskDir, 0o700); err != nil {
		return err
	}
	if err := fsutil.DisableCopyOnWrite(diskDir); err != nil {
		logrus.WithError(err).Warnf("Failed to disable copy-on-write for %#q (non-fatal)", diskDir)
	}

	// qemu may not be available, use it only if needed.
	dataDisk := filepath.Join(diskDir, filenames.DataDisk)
	diskUtil := proxyimgutil.NewDiskUtil(ctx)
	err = diskUtil.CreateDisk(ctx, dataDisk, diskSize, diskFormat)
	if err != nil {
		return fmt.Errorf("failed to create %s disk in %#q: %w", format, diskDir, removeFailedDiskDir(diskDir, err))
	}

	return nil
}

// removeFailedDiskDir removes diskDir after a disk create or import failed with err, so that a
// retry can reuse the disk name. It returns err, joined with any error from the removal.
func removeFailedDiskDir(diskDir string, err error) error {
	if rerr := os.RemoveAll(diskDir); rerr != nil {
		return errors.Join(err, fmt.Errorf("failed to remove a directory %#q: %w", diskDir, rerr))
	}
	return err
}

func newDiskListCommand() *cobra.Command {
	diskListCommand := &cobra.Command{
		Use: "list",
		Example: `
To list existing disks:
$ limactl disk list
`,
		Short:   "List existing Lima disks",
		Aliases: []string{"ls"},
		Args:    WrapArgsError(cobra.ArbitraryArgs),
		RunE:    diskListAction,
	}
	diskListCommand.Flags().Bool("json", false, "JSONify output")
	return diskListCommand
}

func nameMatches(nameName string, names []string) []string {
	matches := []string{}
	for _, name := range names {
		if name == nameName {
			matches = append(matches, name)
		}
	}
	return matches
}

func diskListAction(cmd *cobra.Command, args []string) error {
	jsonFormat, err := cmd.Flags().GetBool("json")
	if err != nil {
		return err
	}

	allDisks, err := store.Disks()
	if err != nil {
		return err
	}

	disks := []string{}
	if len(args) > 0 {
		for _, arg := range args {
			matches := nameMatches(arg, allDisks)
			if len(matches) > 0 {
				disks = append(disks, matches...)
			} else {
				logrus.Warnf("No disk matching %v found.", arg)
			}
		}
	} else {
		disks = allDisks
	}

	if jsonFormat {
		for _, diskName := range disks {
			disk, err := store.InspectDisk(diskName, nil)
			if err != nil {
				logrus.WithError(err).Errorf("disk %#q does not exist?", diskName)
				continue
			}
			j, err := json.Marshal(disk)
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), string(j))
		}
		return nil
	}

	w := tabwriter.NewWriter(cmd.OutOrStdout(), 4, 8, 4, ' ', 0)
	fmt.Fprintln(w, "NAME\tSIZE\tFORMAT\tDIR\tIN-USE-BY\tCREATED\tMODIFIED")

	if len(disks) == 0 {
		logrus.Warn("No disk found. Run `limactl disk create DISK --size SIZE` to create a disk.")
	}

	for _, diskName := range disks {
		disk, err := store.InspectDisk(diskName, nil)
		if err != nil {
			logrus.WithError(err).Errorf("disk %#q does not exist?", diskName)
			continue
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			disk.Name,
			units.BytesSize(float64(disk.Size)),
			disk.Format,
			disk.Dir,
			disk.Instance,
			store.FormatTimeAgo(disk.Created),
			store.FormatTimeAgo(disk.Modified),
		)
	}

	return w.Flush()
}

func newDiskDeleteCommand() *cobra.Command {
	diskDeleteCommand := &cobra.Command{
		Use: "delete DISK [DISK, ...]",
		Example: `
To delete a disk:
$ limactl disk delete DISK

To delete multiple disks:
$ limactl disk delete DISK1 DISK2 ...
`,
		Aliases:           []string{"remove", "rm"},
		Short:             "Delete one or more Lima disks",
		Args:              WrapArgsError(cobra.MinimumNArgs(1)),
		RunE:              diskDeleteAction,
		ValidArgsFunction: diskBashComplete,
	}
	diskDeleteCommand.Flags().BoolP("force", "f", false, "Force delete")
	return diskDeleteCommand
}

func diskDeleteAction(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	force, err := cmd.Flags().GetBool("force")
	if err != nil {
		return err
	}

	instNames, err := store.Instances()
	if err != nil {
		return err
	}
	var instances []*limatype.Instance
	for _, instName := range instNames {
		inst, err := store.Inspect(ctx, instName)
		if err != nil {
			continue
		}
		instances = append(instances, inst)
	}

	var errs []error
	for _, diskName := range args {
		disk, err := store.InspectDisk(diskName, nil)
		if err != nil {
			if !force {
				if errors.Is(err, fs.ErrNotExist) {
					logrus.Warnf("Ignoring non-existent disk %#q", diskName)
					continue
				}
				errs = append(errs, err)
				continue
			}
			diskDir, dirErr := store.DiskDir(diskName)
			if dirErr != nil {
				errs = append(errs, dirErr)
				continue
			}
			if _, statErr := os.Stat(diskDir); statErr != nil {
				if errors.Is(statErr, fs.ErrNotExist) {
					logrus.Warnf("Ignoring non-existent disk %#q", diskName)
					continue
				}
				errs = append(errs, statErr)
				continue
			}
			logrus.WithError(err).Warnf("Force deleting uninspectable disk %#q", diskName)
			disk = &store.Disk{Name: diskName, Dir: diskDir}
		}

		if !force {
			if disk.Instance != "" {
				errs = append(errs, fmt.Errorf("cannot delete disk %#q in use by instance %#q", disk.Name, disk.Instance))
				continue
			}
			var refInstances []string
			for _, inst := range instances {
				for _, d := range inst.AdditionalDisks {
					if d.Name == diskName {
						refInstances = append(refInstances, inst.Name)
					}
				}
			}
			if len(refInstances) > 0 {
				logrus.Warnf("Skipping deleting disk %#q, disk is referenced by one or more non-running instances: %#q",
					diskName, refInstances)
				logrus.Warnf("To delete anyway, run %#q", forceDeleteCommand(diskName))
				continue
			}
		}

		if err := deleteDisk(disk); err != nil {
			errs = append(errs, fmt.Errorf("failed to delete disk %#q: %w", diskName, err))
			continue
		}
		logrus.Infof("Deleted %#q (%#q)", diskName, disk.Dir)
	}
	return errors.Join(errs...)
}

func deleteDisk(disk *store.Disk) error {
	if err := os.RemoveAll(disk.Dir); err != nil {
		return fmt.Errorf("failed to remove %#q: %w", disk.Dir, err)
	}
	return nil
}

func forceDeleteCommand(diskName string) string {
	return fmt.Sprintf("limactl disk delete --force %v", diskName)
}

func newDiskUnlockCommand() *cobra.Command {
	diskUnlockCommand := &cobra.Command{
		Use: "unlock DISK [DISK, ...]",
		Example: `
Emergency recovery! If an instance is force stopped, it may leave a disk locked while not actually using it.

To unlock a disk:
$ limactl disk unlock DISK

To unlock multiple disks:
$ limactl disk unlock DISK1 DISK2 ...
`,
		Short:             "Unlock one or more Lima disks",
		Args:              WrapArgsError(cobra.MinimumNArgs(1)),
		RunE:              diskUnlockAction,
		ValidArgsFunction: diskBashComplete,
	}
	return diskUnlockCommand
}

func diskUnlockAction(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	var errs []error
	for _, diskName := range args {
		disk, err := store.InspectDisk(diskName, nil)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				logrus.Warnf("Ignoring non-existent disk %#q", diskName)
				continue
			}
			errs = append(errs, err)
			continue
		}
		if disk.Instance == "" {
			logrus.Warnf("Ignoring unlocked disk %#q", diskName)
			continue
		}
		// if store.Inspect throws an error, the instance does not exist, and it is safe to unlock
		inst, err := store.Inspect(ctx, disk.Instance)
		if err == nil {
			if len(inst.Errors) > 0 {
				logrus.Warnf("Cannot unlock disk %#q, attached instance %#q has errors: %+v",
					diskName, disk.Instance, inst.Errors)
				continue
			}
			if inst.Status == limatype.StatusRunning {
				logrus.Warnf("Cannot unlock disk %#q used by running instance %#q", diskName, disk.Instance)
				continue
			}
		}
		if err := disk.Unlock(); err != nil {
			errs = append(errs, fmt.Errorf("failed to unlock disk %#q: %w", diskName, err))
			continue
		}
		logrus.Infof("Unlocked disk %#q (%#q)", diskName, disk.Dir)
	}
	return errors.Join(errs...)
}

func newDiskResizeCommand() *cobra.Command {
	diskResizeCommand := &cobra.Command{
		Use: "resize DISK",
		Example: `
Resize a disk:
$ limactl disk resize DISK --size SIZE`,
		Short:             "Resize existing Lima disk",
		Args:              WrapArgsError(cobra.ExactArgs(1)),
		RunE:              diskResizeAction,
		ValidArgsFunction: diskBashComplete,
	}
	diskResizeCommand.Flags().String("size", "", "Disk size")
	_ = diskResizeCommand.MarkFlagRequired("size")
	return diskResizeCommand
}

func diskResizeAction(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	size, err := cmd.Flags().GetString("size")
	if err != nil {
		return err
	}

	diskSize, err := units.RAMInBytes(size)
	if err != nil {
		return err
	}

	diskName := args[0]
	disk, err := store.InspectDisk(diskName, nil)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("disk %#q does not exists", diskName)
		}
		return err
	}

	// Shrinking can cause a disk failure
	if diskSize < disk.Size {
		return fmt.Errorf("specified size %#q is less than the current disk size %#q. Disk shrinking is currently unavailable", units.BytesSize(float64(diskSize)), units.BytesSize(float64(disk.Size)))
	}

	if disk.Instance != "" {
		inst, err := store.Inspect(ctx, disk.Instance)
		if err == nil {
			if inst.Status == limatype.StatusRunning {
				return fmt.Errorf("cannot resize disk %#q used by running instance %#q. Please stop the VM instance", diskName, disk.Instance)
			}
		}
	}

	// qemu may not be available, use it only if needed.
	dataDisk := filepath.Join(disk.Dir, filenames.DataDisk)
	diskUtil := proxyimgutil.NewDiskUtil(ctx)
	err = diskUtil.ResizeDisk(ctx, dataDisk, diskSize)
	if err != nil {
		return fmt.Errorf("failed to resize disk %#q: %w", diskName, err)
	}

	logrus.Infof("Resized disk %#q (%#q)", diskName, disk.Dir)
	return nil
}

func diskBashComplete(cmd *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	return bashCompleteDiskNames(cmd)
}

func newDiskImportCommand() *cobra.Command {
	diskImportCommand := &cobra.Command{
		Use: "import DISK FILE",
		Example: `
Import a disk:
$ limactl disk import DISK DISKPATH
`,
		Short:             "Import an existing disk to Lima",
		Args:              WrapArgsError(cobra.ExactArgs(2)),
		RunE:              diskImportAction,
		ValidArgsFunction: diskBashComplete,
	}
	return diskImportCommand
}

func diskImportAction(_ *cobra.Command, args []string) error {
	diskName := args[0]
	fName := args[1]

	diskDir, err := store.DiskDir(diskName)
	if err != nil {
		return err
	}

	if _, err := os.Stat(diskDir); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("disk %#q already exists (%#q)", diskName, diskDir)
	}

	f, err := os.Open(fName)
	if err != nil {
		return err
	}
	defer f.Close()

	img, err := qcow2reader.Open(f)
	if err != nil {
		return err
	}

	diskSize := img.Size()
	format := img.Type()

	switch format {
	case "qcow2", "raw":
	default:
		return fmt.Errorf("disk format %#q not supported, use `qcow2` or `raw` instead", format)
	}

	if err := os.MkdirAll(diskDir, 0o755); err != nil {
		return err
	}
	if err := fsutil.DisableCopyOnWrite(diskDir); err != nil {
		logrus.WithError(err).Warnf("Failed to disable copy-on-write for %#q (non-fatal)", diskDir)
	}

	fsutil.WarnIfFullCopy(filepath.Join(diskDir, filenames.DataDisk), fName)
	if err := contfs.CopyFile(filepath.Join(diskDir, filenames.DataDisk), fName); err != nil {
		return fmt.Errorf("failed to import %#q into %#q: %w", fName, diskDir, removeFailedDiskDir(diskDir, err))
	}

	logrus.Infof("Imported %s with size %s", diskName, units.BytesSize(float64(diskSize)))

	return nil
}
