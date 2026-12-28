// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package limayaml

import (
	"os"
	"path/filepath"
	"testing"

	"gotest.tools/v3/assert"

	"github.com/lima-vm/lima/v2/pkg/limatype"
)

func writeContainerdTemplate(t *testing.T, content string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("LIMA_TEMPLATES_PATH", dir)
	subDir := filepath.Join(dir, "_default")
	assert.NilError(t, os.MkdirAll(subDir, 0o755))
	assert.NilError(t, os.WriteFile(filepath.Join(subDir, "containerd.yaml"), []byte(content), 0o644))
}

func TestDefaultContainerdArchivesFromTemplate(t *testing.T) {
	writeContainerdTemplate(t, `
containerd:
  archives:
  - location: https://example.com/nerdctl-full-test-linux-amd64.tar.gz
    arch: x86_64
    digest: sha256:0000000000000000000000000000000000000000000000000000000000000000
`)
	archives := defaultContainerdArchives()
	assert.Equal(t, len(archives), 1)
	assert.Equal(t, archives[0].Location, "https://example.com/nerdctl-full-test-linux-amd64.tar.gz")
	assert.Equal(t, archives[0].Arch, limatype.X8664)
}

func TestDefaultContainerdArchivesEmbeddedFallback(t *testing.T) {
	// No template file in the (empty) templates directory: the embedded copy is used.
	t.Setenv("LIMA_TEMPLATES_PATH", t.TempDir())
	archives := defaultContainerdArchives()
	assert.Assert(t, len(archives) >= 2)
	assert.Assert(t, archives[0].Location != "")
	assert.Assert(t, archives[0].Digest != "")
}

func TestDefaultContainerdArchivesInvalidTemplateFallback(t *testing.T) {
	writeContainerdTemplate(t, "containerd:\n  archives: [unclosed\n")
	archives := defaultContainerdArchives()
	assert.Assert(t, len(archives) >= 2)
	assert.Assert(t, archives[0].Location != "")
}

func TestDefaultContainerdArchivesEmptyTemplateFallback(t *testing.T) {
	writeContainerdTemplate(t, "containerd:\n  user: true\n")
	archives := defaultContainerdArchives()
	assert.Assert(t, len(archives) >= 2)
	assert.Assert(t, archives[0].Location != "")
}

// TestRepoContainerdTemplateMatchesEmbedded checks that the on-disk template
// shipped in templates/_default/containerd.yaml defines the same archives as
// the embedded fallback in pkg/limayaml/containerd.yaml.
func TestRepoContainerdTemplateMatchesEmbedded(t *testing.T) {
	// Point LIMA_TEMPLATES_PATH at the repository templates directory.
	// This test file is in pkg/limayaml, two levels below the repo root.
	repoTemplatesDir := filepath.Join("..", "..", "templates")
	if _, err := os.Stat(filepath.Join(repoTemplatesDir, "_default", "containerd.yaml")); err != nil {
		t.Skipf("repository templates not available: %v", err)
	}
	t.Setenv("LIMA_TEMPLATES_PATH", repoTemplatesDir)
	fromDisk := defaultContainerdArchives()
	t.Setenv("LIMA_TEMPLATES_PATH", t.TempDir())
	embedded := defaultContainerdArchives()
	assert.DeepEqual(t, fromDisk, embedded)
}
