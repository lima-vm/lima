// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package hostagent

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
	"unicode"

	"gotest.tools/v3/assert"
	"gotest.tools/v3/assert/cmp"

	"github.com/lima-vm/lima/v2/pkg/hostagent/events"
)

func TestEmitCloudInitProgressEventStripsControlChars(t *testing.T) {
	var buf bytes.Buffer
	a := &HostAgent{eventEnc: json.NewEncoder(&buf)}

	// A compromised guest can put arbitrary bytes in its cloud-init log, including
	// an ANSI escape sequence that would rewrite the operator's terminal.
	const payload = "starting\x1b[2Kspoofed\x07 line"
	a.emitCloudInitProgressEvent(t.Context(), &events.CloudInitProgress{LogLine: payload})

	var ev events.Event
	assert.NilError(t, json.Unmarshal(buf.Bytes(), &ev))
	assert.Assert(t, ev.Status.CloudInitProgress != nil)
	got := ev.Status.CloudInitProgress.LogLine
	for _, r := range got {
		assert.Assert(t, unicode.IsPrint(r), "control char %#q survived in %#q", r, got)
	}
	assert.Equal(t, got, "starting[2Kspoofed line")
	assert.Assert(t, !strings.ContainsRune(got, '\x1b'))
}

func TestEmitEventDoesNotRepeatOneShotFields(t *testing.T) {
	var buf bytes.Buffer
	a := &HostAgent{eventEnc: json.NewEncoder(&buf)}
	a.emitCloudInitProgressEvent(t.Context(), &events.CloudInitProgress{LogLine: "line"})
	a.emitVsockEvent(t.Context(), &events.VsockEvent{Type: events.VsockEventStarted})
	a.emitPortForwardEvent(t.Context(), &events.PortForwardEvent{Type: events.PortForwardEventForwarding, Protocol: "tcp"})
	a.emitRequirementProgress(t.Context(), &events.RequirementProgress{Step: 1, Total: 1})
	a.emitCloudInitProgressEvent(t.Context(), &events.CloudInitProgress{Completed: true})

	dec := json.NewDecoder(&buf)
	for _, field := range []string{"cloudInitProgress", "vsock", "portForward", "requirementProgress", "cloudInitProgress"} {
		var ev struct {
			Status map[string]json.RawMessage `json:"status"`
		}
		assert.NilError(t, dec.Decode(&ev))
		assert.Check(t, cmp.DeepEqual(slices.Sorted(maps.Keys(ev.Status)), []string{field}), "fields of the %s event", field)
	}
}
