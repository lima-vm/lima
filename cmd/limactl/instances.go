// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/store"
)

func resolveInstanceNames(ctx context.Context, all bool, args []string, runningOnly bool) ([]string, error) {
	if !all {
		return args, nil
	}

	if len(args) > 0 {
		return nil, errors.New("--all cannot be used with instance names")
	}

	names, err := store.Instances()
	if err != nil {
		return nil, err
	}

	var result []string
	for _, name := range names {
		inst, err := store.Inspect(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("failed to inspect instance %q: %w", name, err)
		}

		if runningOnly && inst.Status != limatype.StatusRunning {
			continue
		}

		result = append(result, name)
	}

	return result, nil
}
