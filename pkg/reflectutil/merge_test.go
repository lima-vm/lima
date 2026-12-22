// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package reflectutil

import (
	"testing"

	"gotest.tools/v3/assert"
)

type mergeInner struct {
	P             *int
	S             []string
	NestedSkipped *string
}

type mergeOuter struct {
	A       *string
	B       *string
	C       *string
	Slice   []int
	Empty   []int
	Map     map[string]string
	Inner   mergeInner
	Skipped *string
	Plain   string
}

func TestMergeFields(t *testing.T) {
	y := &mergeOuter{
		A:     new("y"),
		B:     new("y"),
		Slice: []int{2},
		Empty: []int{},
		Map:   map[string]string{"k1": "y", "k2": "y"},
		Inner: mergeInner{S: []string{"y"}},
		Plain: "y",
	}
	d := &mergeOuter{
		A:       new("d"),
		C:       new("d"),
		Slice:   []int{3},
		Map:     map[string]string{"k1": "d", "k3": "d"},
		Inner:   mergeInner{P: new(1), S: []string{"d"}, NestedSkipped: new("d")},
		Skipped: new("d"),
		Plain:   "d",
	}
	o := &mergeOuter{
		B:       new("o"),
		Slice:   []int{1},
		Map:     map[string]string{"k2": "o"},
		Skipped: new("o"),
		Plain:   "o",
	}
	MergeFields(y, d, o, "Skipped", "Inner.NestedSkipped")
	assert.DeepEqual(t, &mergeOuter{
		A:     new("y"),
		B:     new("o"),
		C:     new("d"),
		Slice: []int{1, 2, 3},
		Empty: nil,
		Map:   map[string]string{"k1": "y", "k2": "o", "k3": "d"},
		Inner: mergeInner{P: new(1), S: []string{"y", "d"}},
		Plain: "y",
	}, y)
}

func TestMergeFieldsEmptyMap(t *testing.T) {
	y, d, o := &mergeOuter{}, &mergeOuter{}, &mergeOuter{}
	MergeFields(y, d, o)
	assert.Assert(t, y.Map != nil)
	assert.Equal(t, len(y.Map), 0)
}

func TestFillNilPointers(t *testing.T) {
	dst := &mergeOuter{A: new("dst"), Slice: []int{1}}
	src := &mergeOuter{A: new("src"), B: new("src"), Slice: []int{2}, Inner: mergeInner{P: new(1)}}
	FillNilPointers(dst, src)
	assert.DeepEqual(t, &mergeOuter{
		A:     new("dst"),
		B:     new("src"),
		Slice: []int{1},
		Inner: mergeInner{P: new(1)},
	}, dst)
}
