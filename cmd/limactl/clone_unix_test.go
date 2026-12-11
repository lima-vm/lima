//go:build unix

// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
	"github.com/lima-vm/lima/v2/pkg/store"
)

const cloneTestLimaYAML = `images:
- location: /does/not/exist.img
cpus: 2
memory: 2GiB
disk: 10GiB
mounts: []
`

// newCloneTestLimaHome returns a short LIMA_HOME: CloneOrRename rejects instance
// names whose socket path exceeds UNIX_PATH_MAX, which t.TempDir() paths built
// from a long test name can hit.
func newCloneTestLimaHome(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "l") //nolint:usetesting // t.TempDir() embeds the test name, which is too long for the socket path
	assert.NilError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func writeCloneTestInstance(t *testing.T, limaHome, name string) string {
	t.Helper()
	instDir := filepath.Join(limaHome, name)
	assert.NilError(t, os.MkdirAll(instDir, 0o700))
	assert.NilError(t, os.WriteFile(filepath.Join(instDir, filenames.LimaYAML), []byte(cloneTestLimaYAML), 0o644))
	return instDir
}

func runCloneOrRename(t *testing.T, args ...string) error {
	t.Helper()
	app := newApp()
	app.SetArgs(args)
	app.SilenceErrors = true
	app.SilenceUsage = true
	return app.Execute()
}

func assertNotExist(t *testing.T, path, msg string) {
	t.Helper()
	_, err := os.Stat(path)
	assert.Assert(t, os.IsNotExist(err), msg)
}

func assertLimaYAMLUnchanged(t *testing.T, path string) {
	t.Helper()
	got, err := os.ReadFile(path)
	assert.NilError(t, err, "%s must exist", path)
	assert.Equal(t, string(got), cloneTestLimaYAML)
}

func assertCPUs(t *testing.T, name string, want int) {
	t.Helper()
	inst, err := store.Inspect(t.Context(), name)
	assert.NilError(t, err, "instance %q must be inspectable", name)
	assert.Equal(t, *inst.Config.CPUs, want)
}

// An invalid edit flag must be rejected before the directory is moved, so the
// source instance keeps its name and configuration.
func TestRenameInvalidEditFlagKeepsSource(t *testing.T) {
	limaHome := newCloneTestLimaHome(t)
	t.Setenv("LIMA_HOME", limaHome)
	origDir := writeCloneTestInstance(t, limaHome, "orig")

	err := runCloneOrRename(t, "rename", "--cpus=-1", "orig", "new")
	assert.ErrorContains(t, err, "invalid value for number of cpus")

	assertNotExist(t, filepath.Join(limaHome, "new"), "a rejected rename must not create the destination")
	assertLimaYAMLUnchanged(t, filepath.Join(origDir, filenames.LimaYAML))
	assertCPUs(t, "orig", 2)
}

// An invalid edit flag must be rejected before the directory is copied, so a
// failed clone leaves no half-edited destination behind.
func TestCloneInvalidEditFlagLeavesNoDestination(t *testing.T) {
	limaHome := newCloneTestLimaHome(t)
	t.Setenv("LIMA_HOME", limaHome)
	origDir := writeCloneTestInstance(t, limaHome, "orig")

	err := runCloneOrRename(t, "clone", "--cpus=-1", "orig", "new")
	assert.ErrorContains(t, err, "invalid value for number of cpus")

	assertNotExist(t, filepath.Join(limaHome, "new"), "a rejected clone must not create the destination")
	assertLimaYAMLUnchanged(t, filepath.Join(origDir, filenames.LimaYAML))
	assertCPUs(t, "orig", 2)
}

// A rejected edit flag is reported instead of the destination-name conflict,
// which pins the validation to before the directory move.
func TestRenameInvalidEditFlagPrecedesNameConflict(t *testing.T) {
	limaHome := newCloneTestLimaHome(t)
	t.Setenv("LIMA_HOME", limaHome)
	origDir := writeCloneTestInstance(t, limaHome, "orig")
	takenDir := writeCloneTestInstance(t, limaHome, "new")

	err := runCloneOrRename(t, "rename", "--cpus=-1", "orig", "new")
	assert.ErrorContains(t, err, "invalid value for number of cpus")

	assertLimaYAMLUnchanged(t, filepath.Join(origDir, filenames.LimaYAML))
	assertLimaYAMLUnchanged(t, filepath.Join(takenDir, filenames.LimaYAML))
	assertCPUs(t, "orig", 2)
}

// A failure that happens only after the rename has moved the directory (here an
// unwritable lima.yaml rejects the new configuration) must move the instance back.
func TestRenamePostMoveFailureRestoresSource(t *testing.T) {
	limaHome := newCloneTestLimaHome(t)
	t.Setenv("LIMA_HOME", limaHome)
	origDir := writeCloneTestInstance(t, limaHome, "orig")
	yamlPath := filepath.Join(origDir, filenames.LimaYAML)
	assert.NilError(t, os.Chmod(yamlPath, 0o444))
	t.Cleanup(func() { _ = os.Chmod(yamlPath, 0o644) })

	err := runCloneOrRename(t, "rename", "--cpus=1", "orig", "new")
	assert.Assert(t, err != nil, "renaming with an unwritable lima.yaml must fail")

	assertNotExist(t, filepath.Join(limaHome, "new"), "a failed rename must not leave the destination behind")
	assertLimaYAMLUnchanged(t, yamlPath)
	assertCPUs(t, "orig", 2)
}

// A failure that happens only after the clone has copied the directory must
// remove the incomplete copy.
func TestClonePostMoveFailureLeavesNoDestination(t *testing.T) {
	limaHome := newCloneTestLimaHome(t)
	t.Setenv("LIMA_HOME", limaHome)
	origDir := writeCloneTestInstance(t, limaHome, "orig")
	// saveRejectedYAML writes lima.REJECTED.yaml to the working directory.
	t.Chdir(t.TempDir())

	// The QEMU driver rejects hostLoopback=false, which limayaml.Validate does
	// not check, so the rejection can only happen after the copy.
	err := runCloneOrRename(t, "clone", "--vm-type=qemu", "--set", ".networkOpts.hostLoopback = false", "orig", "new")
	assert.Assert(t, err != nil, "the driver must reject the edited configuration")

	assertNotExist(t, filepath.Join(limaHome, "new"), "a failed clone must not leave the copy behind")
	assertLimaYAMLUnchanged(t, filepath.Join(origDir, filenames.LimaYAML))
	assertCPUs(t, "orig", 2)
}

// The success path still renames the instance and applies the edit flags.
func TestRenameAppliesEditFlags(t *testing.T) {
	limaHome := newCloneTestLimaHome(t)
	t.Setenv("LIMA_HOME", limaHome)
	writeCloneTestInstance(t, limaHome, "orig")

	assert.NilError(t, runCloneOrRename(t, "rename", "--cpus=1", "orig", "new"))

	assertNotExist(t, filepath.Join(limaHome, "orig"), "a successful rename must remove the source")
	got, err := os.ReadFile(filepath.Join(limaHome, "new", filenames.LimaYAML))
	assert.NilError(t, err)
	assert.Assert(t, strings.Contains(string(got), "cpus: "+strconv.Itoa(1)), "the edited lima.yaml must contain the new cpus value")
	assertCPUs(t, "new", 1)
}
