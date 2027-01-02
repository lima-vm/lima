// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"

	"github.com/lima-vm/lima/v2/pkg/autostart"
	"github.com/lima-vm/lima/v2/pkg/instance"
	"github.com/lima-vm/lima/v2/pkg/limatype/dirnames"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/networks/reconcile"
	"github.com/lima-vm/lima/v2/pkg/store"
)

func newDeleteCommand() *cobra.Command {
	deleteCommand := &cobra.Command{
		Use:               "delete INSTANCE [INSTANCE, ...]",
		Aliases:           []string{"remove", "rm"},
		Short:             "Delete an instance of Lima",
		Args:              WrapArgsError(cobra.ArbitraryArgs),
		RunE:              deleteAction,
		ValidArgsFunction: deleteBashComplete,
		GroupID:           basicCommand,
	}
	deleteCommand.Flags().BoolP("force", "f", false, "Forcibly kill the processes")
	deleteCommand.Flags().Bool("all", false, "Delete all instances")
	return deleteCommand
}

func deleteAction(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()

	all, err := cmd.Flags().GetBool("all")
	if err != nil {
		return err
	}

	force, err := cmd.Flags().GetBool("force")
	if err != nil {
		return err
	}

	if all && !force {
		return errors.New("--force is required when using --all with delete")
	}

	instNames, err := resolveInstanceNames(ctx, all, args, false)
	if err != nil {
		return err
	}

	if !all && len(instNames) == 0 {
		return cobra.MinimumNArgs(1)(cmd, args)
	}

	var errs []error
	for _, instName := range instNames {
		inst, err := store.Inspect(ctx, instName)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				if err := warnAboutMissingInstance(instName); err != nil {
					errs = append(errs, err)
				}
				continue
			}
			errs = append(errs, err)
			continue
		}
		if err := instance.Delete(ctx, inst, force); err != nil {
			errs = append(errs, fmt.Errorf("failed to delete instance %#q: %w", instName, err))
			continue
		}
		if registered, err := autostart.IsRegistered(ctx, inst); err != nil && !errors.Is(err, autostart.ErrNotSupported) {
			logrus.WithError(err).Warnf("Failed to check if the autostart entry for instance %#q is registered", instName)
		} else if registered {
			if err := autostart.UnregisterFromStartAtLogin(ctx, inst); err != nil {
				logrus.WithError(err).Warnf("Failed to unregister the autostart entry for instance %#q", instName)
			} else {
				logrus.Infof("The autostart entry for instance %#q has been unregistered", instName)
			}
		}
		logrus.Infof("Deleted %#q (%#q)", instName, inst.Dir)
	}
	if err := reconcile.Reconcile(ctx, ""); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func warnAboutMissingInstance(instName string) error {
	instDir, err := dirnames.InstanceDir(instName)
	if err != nil {
		return err
	}
	if _, statErr := os.Stat(instDir); errors.Is(statErr, os.ErrNotExist) {
		logrus.Warnf("Ignoring non-existent instance %#q", instName)
		return nil
	} else if statErr != nil {
		return statErr
	}
	return fmt.Errorf("instance %#q directory %#q exists but its %#q could not be read; "+
		"it was NOT deleted, in case it is currently being cloned into. "+
		"If no `limactl` operation is using it, remove it manually",
		instName, instDir, filenames.LimaYAML)
}

func deleteBashComplete(cmd *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	return bashCompleteInstanceNames(cmd)
}
