// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/lima-vm/lima/v2/cmd/limactl/editflags"
	"github.com/lima-vm/lima/v2/pkg/driverutil"
	"github.com/lima-vm/lima/v2/pkg/limatmpl"
	"github.com/lima-vm/lima/v2/pkg/limatype/dirnames"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
	"github.com/lima-vm/lima/v2/pkg/uiutil"
	"github.com/lima-vm/lima/v2/pkg/yqutil"
)

func newTemplateCommand() *cobra.Command {
	templateCommand := &cobra.Command{
		Use:           "template",
		Aliases:       []string{"tmpl"},
		Short:         "Lima template management (EXPERIMENTAL)",
		SilenceUsage:  true,
		SilenceErrors: true,
		GroupID:       advancedCommand,
		PersistentPreRun: func(*cobra.Command, []string) {
			logrus.Warn("`limactl template` is experimental")
		},
	}
	templateCommand.AddCommand(
		newTemplateCopyCommand(),
		newTemplateValidateCommand(),
		newTemplateYQCommand(),
		newTemplateURLCommand(),
	)
	return templateCommand
}

// The validate command exists for backwards compatibility, and because the template command is still hidden.
func newValidateCommand() *cobra.Command {
	validateCommand := newTemplateValidateCommand()
	validateCommand.GroupID = advancedCommand
	return validateCommand
}

var templateCopyExample = `  Template locators are local files, file://, https://, or template: URLs

  # Copy default template to STDOUT
  limactl template copy template:default -

  # Copy template from web location to local file and embed all external references
  # (this does not embed template: references)
  limactl template copy --embed https://example.com/lima.yaml mighty-machine.yaml
`

func newTemplateCopyCommand() *cobra.Command {
	templateCopyCommand := &cobra.Command{
		Use:     "copy [OPTIONS] TEMPLATE [DEST]",
		Short:   "Copy template",
		Long:    "Copy a template via locator to a local file or stdout (default)",
		Example: templateCopyExample,
		Args:    WrapArgsError(cobra.RangeArgs(1, 2)),
		RunE:    templateCopyAction,
	}
	templateCopyCommand.Flags().Bool("embed", false, "Embed external dependencies into template")
	templateCopyCommand.Flags().Bool("embed-all", false, "Embed all dependencies into template")
	templateCopyCommand.Flags().Bool("fill", false, "Fill defaults")
	templateCopyCommand.Flags().Bool("verbatim", false, "Don't make locators absolute")
	editflags.RegisterSetAndParam(templateCopyCommand, "")
	return templateCopyCommand
}

func applyTemplateFlags(ctx context.Context, flags *pflag.FlagSet, tmpl *limatmpl.Template) error {
	var params map[string]string
	if flags.Changed("param") {
		if err := tmpl.Unmarshal(); err != nil {
			return err
		}
		params = tmpl.Config.Param
	}
	yqExprs, err := editflags.YQExpressions(flags, true, params)
	if err != nil {
		return err
	}
	if len(yqExprs) == 0 {
		return nil
	}
	return modifyInPlace(ctx, tmpl, yqutil.Join(yqExprs))
}

func fillDefaults(ctx context.Context, tmpl *limatmpl.Template) error {
	limaDir, err := dirnames.LimaDir()
	if err != nil {
		return err
	}
	// Load() will merge the template with override.yaml and default.yaml via FillDefaults().
	// FillDefaults() needs the potential instance directory to validate host templates using {{.Dir}}.
	filePath := filepath.Join(limaDir, tmpl.Name+".yaml")
	tmpl.Config, err = limayaml.Load(ctx, tmpl.Bytes, filePath)
	if err != nil {
		return err
	}
	tmpl.Bytes, err = limayaml.Marshal(tmpl.Config, false)
	if err != nil {
		return err
	}
	// If VMType is not specified, we go with the default platform driver.
	if err := driverutil.ResolveVMType(tmpl.Config); err != nil {
		return err
	}
	return nil
}

func templateCopyAction(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	source := args[0]
	target := "-"
	if len(args) > 1 {
		target = args[1]
	}
	embed, err := cmd.Flags().GetBool("embed")
	if err != nil {
		return err
	}
	embedAll, err := cmd.Flags().GetBool("embed-all")
	if err != nil {
		return err
	}
	fill, err := cmd.Flags().GetBool("fill")
	if err != nil {
		return err
	}
	verbatim, err := cmd.Flags().GetBool("verbatim")
	if err != nil {
		return err
	}
	if fill {
		embedAll = true
	}
	if embedAll {
		embed = true
	}
	if embed && verbatim {
		return errors.New("--verbatim cannot be used with any of --embed, --embed-all, or --fill")
	}
	tmpl, err := limatmpl.Read(ctx, "", source)
	if err != nil {
		return err
	}
	if len(tmpl.Bytes) == 0 {
		return fmt.Errorf("don't know how to interpret %#q as a template locator", source)
	}
	if !verbatim {
		if embed {
			// Embed default base.yaml only when fill is true.
			if err := tmpl.Embed(ctx, embedAll, fill); err != nil {
				return err
			}
		} else {
			if err := tmpl.UseAbsLocators(ctx); err != nil {
				return err
			}
		}
	}
	if err := applyTemplateFlags(ctx, cmd.Flags(), tmpl); err != nil {
		return err
	}
	if fill {
		if err := fillDefaults(ctx, tmpl); err != nil {
			return err
		}
	}
	if target == "-" && uiutil.OutputIsTTY(cmd.OutOrStdout()) {
		// run the output through YQ to colorize it
		out, err := yqutil.EvaluateExpressionPlain(".", string(tmpl.Bytes), true)
		if err == nil {
			_, err = fmt.Fprint(cmd.OutOrStdout(), out)
		}
		return err
	}

	writer := cmd.OutOrStdout()
	if target != "-" {
		file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
		if err != nil {
			return err
		}
		defer file.Close()
		writer = file
	}
	_, err = fmt.Fprint(writer, string(tmpl.Bytes))
	return err
}

const templateYQHelp = `Use the builtin YQ evaluator to extract information from a template.
External references are embedded and default values are filled in
before the YQ expression is evaluated.

Example:
  limactl template yq template:default '.images[].location'

The example command is equivalent to using an external yq command like this:
  limactl template copy --fill template:default - | yq '.images[].location'
`

func newTemplateYQCommand() *cobra.Command {
	templateYQCommand := &cobra.Command{
		Use:   "yq TEMPLATE EXPR",
		Short: "Query template expressions",
		Long:  templateYQHelp,
		Args:  WrapArgsError(cobra.ExactArgs(2)),
		RunE:  templateYQAction,
	}
	return templateYQCommand
}

func templateYQAction(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	locator := args[0]
	expr := args[1]
	tmpl, err := limatmpl.Read(ctx, "", locator)
	if err != nil {
		return err
	}
	if len(tmpl.Bytes) == 0 {
		return fmt.Errorf("don't know how to interpret %#q as a template locator", locator)
	}
	if err := tmpl.Embed(cmd.Context(), true, true); err != nil {
		return err
	}
	if err := fillDefaults(ctx, tmpl); err != nil {
		return err
	}
	colorsEnabled := uiutil.OutputIsTTY(cmd.OutOrStdout())
	out, err := yqutil.EvaluateExpressionPlain(expr, string(tmpl.Bytes), colorsEnabled)
	if err == nil {
		_, err = fmt.Fprint(cmd.OutOrStdout(), out)
	}
	return err
}

func newTemplateValidateCommand() *cobra.Command {
	templateValidateCommand := &cobra.Command{
		Use:   "validate TEMPLATE [TEMPLATE, ...]",
		Short: "Validate YAML templates",
		Args:  WrapArgsError(cobra.MinimumNArgs(1)),
		RunE:  templateValidateAction,
	}
	templateValidateCommand.Flags().Bool("fill", false, "Fill defaults")
	editflags.RegisterSetAndParam(templateValidateCommand, "")
	return templateValidateCommand
}

func templateValidateAction(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	fill, err := cmd.Flags().GetBool("fill")
	if err != nil {
		return err
	}
	limaDir, err := dirnames.LimaDir()
	if err != nil {
		return err
	}

	for _, arg := range args {
		tmpl, err := limatmpl.Read(ctx, "", arg)
		if err != nil {
			return err
		}
		if len(tmpl.Bytes) == 0 {
			return fmt.Errorf("don't know how to interpret %#q as a template locator", arg)
		}
		if tmpl.Name == "" {
			return fmt.Errorf("can't determine instance name from template locator %#q", arg)
		}
		// Embed default base.yaml only when fill is true.
		if err := tmpl.Embed(cmd.Context(), true, fill); err != nil {
			return err
		}
		if err := applyTemplateFlags(ctx, cmd.Flags(), tmpl); err != nil {
			return fmt.Errorf("failed to modify template %#q: %w", arg, err)
		}
		// Load() will merge the template with override.yaml and default.yaml via FillDefaults().
		// FillDefaults() needs the potential instance directory to validate host templates using {{.Dir}}.
		filePath := filepath.Join(limaDir, tmpl.Name+".yaml")
		y, err := limayaml.Load(ctx, tmpl.Bytes, filePath)
		if err != nil {
			return err
		}
		// If VMType is not specified, we go with the default platform driver.
		if err := driverutil.ResolveVMType(y); err != nil {
			return err
		}
		if err := limayaml.Validate(y, false); err != nil {
			return fmt.Errorf("failed to validate YAML file %#q: %w", arg, err)
		}
		logrus.Infof("%#q: OK", arg)
		if fill {
			b, err := limayaml.Marshal(y, len(args) > 1)
			if err != nil {
				return fmt.Errorf("failed to marshal template %#q again after filling defaults: %w", arg, err)
			}
			fmt.Fprint(cmd.OutOrStdout(), string(b))
		}
	}

	return nil
}

func newTemplateURLCommand() *cobra.Command {
	templateURLCommand := &cobra.Command{
		Use:   "url CUSTOM_URL",
		Short: "Transform custom template URLs to regular file or https URLs",
		Args:  WrapArgsError(cobra.ExactArgs(1)),
		RunE:  templateURLAction,
	}
	return templateURLCommand
}

func templateURLAction(cmd *cobra.Command, args []string) error {
	url, err := limatmpl.TransformCustomURL(cmd.Context(), args[0])
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), url)
	return err
}
