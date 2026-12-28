// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package instance

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gotest.tools/v3/assert"
)

// A file whose removal initially fails (e.g. it is briefly held open by a
// dying hostagent or driver process on Windows, simulated here with a
// read-only directory) must be retried until it can be removed, instead of
// failing the delete right away.
func TestRemoveAllWithRetryEventuallySucceeds(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "instance")
	assert.NilError(t, os.MkdirAll(dir, 0o755))
	assert.NilError(t, os.WriteFile(filepath.Join(dir, "ha.stderr.log"), []byte("log"), 0o644))
	if err := os.Chmod(dir, 0o500); err == nil {
		// Restore write permission shortly after the first removal attempts.
		time.AfterFunc(600*time.Millisecond, func() { _ = os.Chmod(dir, 0o700) })
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	}

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	assert.NilError(t, removeAllWithRetry(ctx, dir))
	_, err := os.Stat(dir)
	assert.Assert(t, errors.Is(err, os.ErrNotExist), "err=%v", err)
}
