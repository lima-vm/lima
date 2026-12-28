// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package instance

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/sirupsen/logrus"

	"github.com/lima-vm/lima/v2/pkg/driver/external/server"
	"github.com/lima-vm/lima/v2/pkg/driverutil"
	"github.com/lima-vm/lima/v2/pkg/limatype"
)

func Delete(ctx context.Context, inst *limatype.Instance, force bool) error {
	if inst.Protected {
		return errors.New("instance is protected to prohibit accidental removal (Hint: use `limactl unprotect`)")
	}
	if !force && inst.Status != limatype.StatusStopped {
		return fmt.Errorf("expected status %#q, got %#q", limatype.StatusStopped, inst.Status)
	}

	StopForcibly(inst)

	if len(inst.Errors) == 0 {
		if err := unregister(ctx, inst); err != nil {
			return fmt.Errorf("failed to unregister %#q: %w", inst.Dir, err)
		}
	}
	if err := removeAllWithRetry(ctx, inst.Dir); err != nil {
		return fmt.Errorf("failed to remove %#q: %w", inst.Dir, err)
	}

	return nil
}

// removeAllWithRetry retries os.RemoveAll for up to 30 seconds.
//
// StopForcibly above only sends SIGKILL; a killed driver or hostagent
// process (or a short-lived child of it, such as an ssh tunnel) may still
// hold a file in the instance directory open for a moment after its death
// has been observed, and the OS may need a moment to release the handle.
// On Windows such a file cannot be unlinked at all ("The process cannot
// access the file because it is being used by another process"), so a
// single attempt makes `limactl delete` fail spuriously right after a
// successful stop. Retrying covers that transient window; a file that is
// genuinely held forever still surfaces as an error after the deadline.
func removeAllWithRetry(ctx context.Context, dir string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	deadline := time.Now().Add(30 * time.Second)
	var err error
	for {
		if err = os.RemoveAll(dir); err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return err
		}
		logrus.Debugf("Failed to remove %#q (%v), retrying", dir, err)
		select {
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func unregister(ctx context.Context, inst *limatype.Instance) error {
	limaDriver, err := driverutil.CreateConfiguredDriver(ctx, inst, 0)
	if err != nil {
		return fmt.Errorf("failed to create driver instance: %w", err)
	}

	if err := limaDriver.Delete(ctx); err != nil {
		return fmt.Errorf("failed to delete driver instance: %w", err)
	}
	server.Stop(inst.Dir, true)

	return nil
}
