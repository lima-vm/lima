// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"testing"

	"gotest.tools/v3/assert"
)

func TestResolveInstanceNamesWithoutAll(t *testing.T) {
	args := []string{"instance1", "instance2"}

	names, err := resolveInstanceNames(t.Context(), false, args, true)

	assert.NilError(t, err)
	assert.DeepEqual(t, names, args)
}

func TestResolveInstanceNamesAllWithExplicitNames(t *testing.T) {
	_, err := resolveInstanceNames(
		t.Context(),
		true,
		[]string{"instance1"},
		false,
	)

	assert.ErrorContains(t, err, "--all cannot be used with instance names")
}

func TestResolveInstanceNamesAllWithNoInstances(t *testing.T) {
	t.Setenv("LIMA_HOME", t.TempDir())

	names, err := resolveInstanceNames(
		t.Context(),
		true,
		nil,
		false,
	)

	assert.NilError(t, err)
	assert.Equal(t, len(names), 0)
}
