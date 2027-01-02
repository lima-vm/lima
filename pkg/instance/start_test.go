// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package instance

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sirupsen/logrus"
	"gotest.tools/v3/assert"

	hostagentevents "github.com/lima-vm/lima/v2/pkg/hostagent/events"
	"github.com/lima-vm/lima/v2/pkg/limatype"
	"github.com/lima-vm/lima/v2/pkg/limatype/filenames"
)

func TestRenderRequirementProgressTTY(t *testing.T) {
	newLine := func() (*requirementProgressLine, *logrus.Logger, *bytes.Buffer) {
		out := &bytes.Buffer{}
		line := &requirementProgressLine{w: out}
		logger := logrus.New()
		logger.SetOutput(out)
		logger.SetFormatter(&progressLogFormatter{
			Formatter: &logrus.TextFormatter{DisableTimestamp: true},
			line:      line,
		})
		return line, logger, out
	}
	pending := &hostagentevents.RequirementProgress{Step: 1, Total: 2, Description: "Foo", Suffix: " (essential)"}
	done := &hostagentevents.RequirementProgress{Step: 1, Total: 2, Description: "Foo", Done: true}

	t.Run("log entry while pending", func(t *testing.T) {
		line, logger, out := newLine()
		var lastKey string

		renderRequirementProgress(pending, line, &lastKey)
		logger.Info("[hostagent] bar")
		renderRequirementProgress(done, line, &lastKey)

		assert.Equal(t, "\r\033[K( 1/2) 🕐 Foo (essential)"+
			"\r\033[Klevel=info msg=\"[hostagent] bar\"\n( 1/2) 🕐 Foo (essential)"+
			"\r\033[K( 1/2) ✅ Foo\n", out.String())
	})
	t.Run("log entry while not pending", func(t *testing.T) {
		line, logger, out := newLine()
		var lastKey string

		renderRequirementProgress(pending, line, &lastKey)
		renderRequirementProgress(done, line, &lastKey)
		out.Reset()
		logger.Info("[hostagent] bar")

		assert.Equal(t, "level=info msg=\"[hostagent] bar\"\n", out.String())
	})
	t.Run("end terminates pending line", func(t *testing.T) {
		line, _, out := newLine()
		var lastKey string

		renderRequirementProgress(pending, line, &lastKey)
		line.end()
		line.end()

		assert.Equal(t, "\r\033[K( 1/2) 🕐 Foo (essential)\n", out.String())
	})
}

func TestRenderRequirementProgressNonTTY(t *testing.T) {
	out := &bytes.Buffer{}
	logger := logrus.StandardLogger()
	origOut, origFormatter := logger.Out, logger.Formatter
	t.Cleanup(func() {
		logger.SetOutput(origOut)
		logger.SetFormatter(origFormatter)
	})
	logger.SetOutput(out)
	logger.SetFormatter(&logrus.TextFormatter{DisableTimestamp: true})
	var lastKey string

	renderRequirementProgress(&hostagentevents.RequirementProgress{Step: 1, Total: 2, Description: "Foo", Suffix: " (essential)"}, nil, &lastKey)
	renderRequirementProgress(&hostagentevents.RequirementProgress{Step: 1, Total: 2, Description: "Foo", Done: true}, nil, &lastKey)
	renderRequirementProgress(&hostagentevents.RequirementProgress{Step: 2, Total: 2, Description: "Bar", Failed: true}, nil, &lastKey)

	assert.Equal(t, "level=info msg=\"( 1/2) 🕐 Foo (essential)\"\n"+
		"level=info msg=\"( 1/2) ✅ Foo\"\n"+
		"level=info msg=\"( 2/2) ❌ Bar\"\n", out.String())
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func appendHostAgentEvent(t *testing.T, path string, ev hostagentevents.Event) {
	t.Helper()
	b, err := json.Marshal(ev)
	assert.NilError(t, err)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	assert.NilError(t, err)
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	assert.NilError(t, err)
}

func appendLine(t *testing.T, path, line string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	assert.NilError(t, err)
	defer f.Close()
	_, err = f.WriteString(line + "\n")
	assert.NilError(t, err)
}

func waitForOutput(t *testing.T, out *syncBuffer, substr string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(out.String(), substr) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	assert.Assert(t, strings.Contains(out.String(), substr), "timed out waiting for %q in output:\n%s", substr, out.String())
}

func TestWatchHostAgentEventsSerial(t *testing.T) {
	setup := func(t *testing.T, vmType limatype.VMType) (*limatype.Instance, string, string, *syncBuffer) {
		t.Helper()
		dir := t.TempDir()
		haStdout := filepath.Join(dir, filenames.HostAgentStdoutLog)
		haStderr := filepath.Join(dir, filenames.HostAgentStderrLog)
		assert.NilError(t, os.WriteFile(haStdout, nil, 0o600))
		assert.NilError(t, os.WriteFile(haStderr, nil, 0o600))

		out := &syncBuffer{}
		logger := logrus.StandardLogger()
		origOut, origFormatter := logger.Out, logger.Formatter
		t.Cleanup(func() {
			logger.SetOutput(origOut)
			logger.SetFormatter(origFormatter)
		})
		logger.SetOutput(out)
		logger.SetFormatter(&logrus.TextFormatter{DisableTimestamp: true})

		plain := false
		inst := &limatype.Instance{
			Name:   "test",
			Dir:    dir,
			VMType: vmType,
			Config: &limatype.LimaYAML{Plain: &plain},
		}
		return inst, haStdout, haStderr, out
	}

	t.Run("default omits serial log", func(t *testing.T) {
		inst, haStdout, haStderr, out := setup(t, limatype.QEMU)
		serialPath := filepath.Join(inst.Dir, filenames.SerialLog)
		appendLine(t, serialPath, "hidden serial line")
		appendHostAgentEvent(t, haStdout, hostagentevents.Event{
			Time:   time.Now(),
			Status: hostagentevents.Status{Running: true},
		})

		ctx := WithWatchHostAgentTimeout(t.Context(), 5*time.Second)
		err := watchHostAgentEvents(ctx, inst, haStdout, haStderr, time.Time{}, false)
		assert.NilError(t, err)
		assert.Assert(t, !strings.Contains(out.String(), "[serial]"))
		assert.Assert(t, !strings.Contains(out.String(), "hidden serial line"))
	})

	t.Run("opt-in tails serial log and cleans up on running", func(t *testing.T) {
		inst, haStdout, haStderr, out := setup(t, limatype.QEMU)
		serialPath := filepath.Join(inst.Dir, filenames.SerialLog)

		ctx := WithShowSerial(WithWatchHostAgentTimeout(t.Context(), 5*time.Second))
		errCh := make(chan error, 1)
		go func() {
			errCh <- watchHostAgentEvents(ctx, inst, haStdout, haStderr, time.Time{}, false)
		}()

		appendLine(t, serialPath, "boot line 1")
		appendLine(t, serialPath, "boot\x1b[31m line 2")
		waitForOutput(t, out, "[serial] boot line 1")
		waitForOutput(t, out, "[serial] boot[31m line 2")

		appendHostAgentEvent(t, haStdout, hostagentevents.Event{
			Time:   time.Now(),
			Status: hostagentevents.Status{Running: true},
		})
		assert.NilError(t, <-errCh)

		appendLine(t, serialPath, "post-ready line")
		time.Sleep(50 * time.Millisecond)
		assert.Assert(t, !strings.Contains(out.String(), "post-ready line"))
	})

	t.Run("opt-in tails serialv.log and cleans up on failure", func(t *testing.T) {
		inst, haStdout, haStderr, out := setup(t, limatype.QEMU)
		serialPath := filepath.Join(inst.Dir, filenames.SerialVirtioLog)

		ctx := WithShowSerial(WithWatchHostAgentTimeout(t.Context(), 5*time.Second))
		errCh := make(chan error, 1)
		go func() {
			errCh <- watchHostAgentEvents(ctx, inst, haStdout, haStderr, time.Time{}, false)
		}()

		appendLine(t, serialPath, "vz boot line")
		waitForOutput(t, out, "[serial] vz boot line")

		appendHostAgentEvent(t, haStdout, hostagentevents.Event{
			Time:   time.Now(),
			Status: hostagentevents.Status{Exiting: true},
		})
		err := <-errCh
		assert.ErrorContains(t, err, "exiting")

		appendLine(t, serialPath, "post-exit line")
		time.Sleep(50 * time.Millisecond)
		assert.Assert(t, !strings.Contains(out.String(), "post-exit line"))
	})
}

func TestSerialContextOptions(t *testing.T) {
	ctx := WithLaunchingShell(WithWatchHostAgentTimeout(t.Context(), 5*time.Second))
	assert.Assert(t, !showSerial(ctx))
	ctx = WithShowSerial(ctx)
	assert.Assert(t, showSerial(ctx))
	assert.Assert(t, isLaunchingShell(ctx))
	assert.Equal(t, watchHostAgentTimeout(ctx), 5*time.Second)
	assert.Assert(t, !isLaunchingShell(WithShowSerial(t.Context())))
}
