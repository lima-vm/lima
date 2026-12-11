// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/lima-vm/lima/v2/cmd/limactl/editflags"
	"github.com/lima-vm/lima/v2/pkg/driver/external/server"
	"github.com/lima-vm/lima/v2/pkg/driverutil"
	"github.com/lima-vm/lima/v2/pkg/instance"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
	"github.com/lima-vm/lima/v2/pkg/networks/reconcile"
	"github.com/lima-vm/lima/v2/pkg/store"
	"github.com/lima-vm/lima/v2/pkg/yqutil"
)

func newCloneCommand() *cobra.Command {
	cloneCommand := &cobra.Command{
		Use:   "clone OLDINST NEWINST",
		Short: "Clone an instance of Lima",
		Long: `Clone an instance of Lima.

Not to be confused with 'limactl copy' ('limactl cp').
`,
		Args:              WrapArgsError(cobra.ExactArgs(2)),
		RunE:              cloneOrRenameAction,
		ValidArgsFunction: cloneBashComplete,
		GroupID:           advancedCommand,
	}
	cloneCommand.Flags().Bool("start", false, "Start the instance after cloning")
	editflags.RegisterEdit(cloneCommand, "[limactl edit] ")
	return cloneCommand
}

func newRenameCommand() *cobra.Command {
	renameCommand := &cobra.Command{
		Use: "rename OLDINST NEWINST",
		// No "mv" alias, to avoid confusion with a theoretical equivalent of `limactl cp` but s/cp/mv/.
		Short:             "Rename an instance of Lima",
		Args:              WrapArgsError(cobra.ExactArgs(2)),
		RunE:              cloneOrRenameAction,
		ValidArgsFunction: cloneBashComplete,
		GroupID:           advancedCommand,
	}
	renameCommand.Flags().Bool("start", false, "Start the instance after renaming")
	editflags.RegisterEdit(renameCommand, "[limactl edit] ")
	return renameCommand
}

func cloneOrRenameAction(cmd *cobra.Command, args []string) error {
	rename := cmd.Name() == "rename"
	ctx := cmd.Context()
	flags := cmd.Flags()
	tty, err := flags.GetBool("tty")
	if err != nil {
		return err
	}

	oldInstName, newInstName := args[0], args[1]
	oldInst, err := store.Inspect(ctx, oldInstName)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("instance %#q not found", oldInstName)
		}
		return err
	}

	// Apply and validate the edit flags on the source instance before
	// CloneOrRename moves or copies the instance directory, so that a rejected
	// edit cannot delete the source or leave a broken destination behind.
	edited, err := editConfig(ctx, oldInst, flags)
	if err != nil {
		return err
	}

	newInst, err := instance.CloneOrRename(ctx, oldInst, newInstName, rename)
	if err != nil {
		return err
	}

	var start bool
	if edited != nil {
		filePath := filepath.Join(newInst.Dir, filenames.LimaYAML)
		// Reload the edited YAML as the destination instance: the driver
		// validates the instance it creates, whose per-instance templates
		// such as {{.Dir}} are expanded from the destination path.
		config, err := limayaml.LoadWithWarnings(ctx, edited.bytes, filePath)
		if err != nil {
			return rollbackCloneOrRename(err, newInst, oldInst, rename)
		}
		if err := driverutil.ResolveVMType(config); err != nil {
			return rollbackCloneOrRename(err, newInst, oldInst, rename)
		}
		newInst.Config = config
		limaDriver, err := driverutil.CreateConfiguredDriver(ctx, newInst, 0)
		if err != nil {
			return rollbackCloneOrRename(err, newInst, oldInst, rename)
		}
		defer func() {
			if !start {
				server.Stop(newInst.Dir, true)
			}
		}()
		// The driver validates the instance directory, which only exists after
		// CloneOrRename, so a rejection here has to be rolled back.
		if err := limaDriver.Validate(ctx); err != nil {
			return rollbackCloneOrRename(saveRejectedYAML(edited.bytes, err), newInst, oldInst, rename)
		}
		// Validate again: the driver configured the instance for its own directory.
		if err := limayaml.Validate(newInst.Config, true); err != nil {
			return rollbackCloneOrRename(saveRejectedYAML(edited.bytes, err), newInst, oldInst, rename)
		}
		if err := os.WriteFile(filePath, edited.bytes, 0o644); err != nil {
			return rollbackCloneOrRename(err, newInst, oldInst, rename)
		}
		inspected, err := store.Inspect(ctx, newInst.Name)
		if err != nil {
			return rollbackCloneOrRename(err, newInst, oldInst, rename)
		}
		newInst = inspected
	}

	start, err = flags.GetBool("start")
	if err != nil {
		return err
	}

	if tty && !flags.Changed("start") {
		start, err = askWhetherToStart(cmd)
		if err != nil {
			return err
		}
	}
	if !start {
		return nil
	}
	err = reconcile.Reconcile(ctx, newInst.Name)
	if err != nil {
		return err
	}
	return instance.Start(ctx, newInst, false, false)
}

// editedConfig is the configuration edited by the edit flags, validated before
// CloneOrRename changes the instance directory.
type editedConfig struct {
	bytes []byte
}

// editConfig applies the edit flags to inst's lima.yaml and validates the
// result. It returns nil when no edit flag is set. Nothing is written to
// inst.Dir, so an error leaves the instance untouched.
func editConfig(ctx context.Context, inst *limatype.Instance, flags *pflag.FlagSet) (*editedConfig, error) {
	yqExprs, err := editflags.YQExpressions(flags, false, inst.Config.Param)
	if err != nil {
		return nil, err
	}
	if len(yqExprs) == 0 {
		return nil, nil
	}
	filePath := filepath.Join(inst.Dir, filenames.LimaYAML)
	yContent, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}
	yBytes, err := yqutil.EvaluateExpression(ctx, yqutil.Join(yqExprs), yContent)
	if err != nil {
		return nil, err
	}
	y, err := limayaml.LoadWithWarnings(ctx, yBytes, filePath)
	if err != nil {
		return nil, err
	}
	// If VMType is not specified, we go with the default platform driver.
	if err := driverutil.ResolveVMType(y); err != nil {
		return nil, err
	}
	if err := limayaml.Validate(y, false); err != nil {
		return nil, saveRejectedYAML(yBytes, err)
	}
	if err := limayaml.ValidateAgainstLatestConfig(ctx, yBytes, yContent); err != nil {
		return nil, saveRejectedYAML(yBytes, err)
	}
	return &editedConfig{bytes: yBytes}, nil
}

// rollbackCloneOrRename undoes a failed clone or rename: the renamed instance
// is moved back, and the incomplete clone is removed.
func rollbackCloneOrRename(cause error, newInst, oldInst *limatype.Instance, rename bool) error {
	// An external driver server may have been started for the destination, and
	// its pid file would be lost when the directory disappears.
	server.Stop(newInst.Dir, true)
	var err error
	if rename {
		err = os.Rename(newInst.Dir, oldInst.Dir)
	} else {
		err = os.RemoveAll(newInst.Dir)
	}
	if err != nil {
		return errors.Join(cause, fmt.Errorf("failed to roll back %#q: %w", newInst.Name, err))
	}
	return cause
}

func cloneBashComplete(cmd *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	return bashCompleteInstanceNames(cmd)
}
