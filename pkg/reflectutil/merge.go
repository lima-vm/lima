// SPDX-FileCopyrightText: Copyright The Lima Authors
// SPDX-License-Identifier: Apache-2.0

package reflectutil

import (
	"fmt"
	"reflect"
)

// MergeFields merges the fields of d (lower priority) and o (higher priority) into y.
// y, d, and o must be non-nil pointers to structs of the same type.
//
// The fields are merged according to their kinds:
//   - Pointers: the value from o is used if non-nil; otherwise the value from y, and finally from d.
//   - Slices: o, y, and d are appended in that order, so that o comes first.
//     The result is nil when all of them are empty.
//   - Maps: a new map is populated from d, then overwritten by y, and finally by o.
//   - Structs: merged recursively.
//   - Other kinds are left untouched.
//
// Fields whose dot-separated path (e.g., "SSH.LocalPort") is in skip are left untouched.
// Unexported fields are ignored.
func MergeFields(y, d, o any, skip ...string) {
	skipSet := make(map[string]struct{}, len(skip))
	for _, s := range skip {
		skipSet[s] = struct{}{}
	}
	yv, dv, ov := structElem(y), structElem(d), structElem(o)
	if yv.Type() != dv.Type() || yv.Type() != ov.Type() {
		panic(fmt.Errorf("type mismatch: %v, %v, %v", yv.Type(), dv.Type(), ov.Type()))
	}
	mergeStruct(yv, dv, ov, "", skipSet)
}

func mergeStruct(y, d, o reflect.Value, prefix string, skip map[string]struct{}) {
	t := y.Type()
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		path := prefix + f.Name
		if _, ok := skip[path]; ok {
			continue
		}
		yf, df, of := y.Field(i), d.Field(i), o.Field(i)
		switch f.Type.Kind() {
		case reflect.Pointer:
			if yf.IsNil() {
				yf.Set(df)
			}
			if !of.IsNil() {
				yf.Set(of)
			}
		case reflect.Slice:
			n := of.Len() + yf.Len() + df.Len()
			if n == 0 {
				yf.SetZero()
				continue
			}
			s := reflect.MakeSlice(f.Type, 0, n)
			s = reflect.AppendSlice(s, of)
			s = reflect.AppendSlice(s, yf)
			s = reflect.AppendSlice(s, df)
			yf.Set(s)
		case reflect.Map:
			m := reflect.MakeMapWithSize(f.Type, df.Len()+yf.Len()+of.Len())
			for _, src := range []reflect.Value{df, yf, of} {
				iter := src.MapRange()
				for iter.Next() {
					m.SetMapIndex(iter.Key(), iter.Value())
				}
			}
			yf.Set(m)
		case reflect.Struct:
			mergeStruct(yf, df, of, path+".", skip)
		default:
			// left untouched
		}
	}
}

// FillNilPointers sets every nil pointer field of dst to the corresponding field of src.
// Nested structs are processed recursively; slices and maps are not traversed.
// Unexported fields are ignored.
// dst and src must be non-nil pointers to structs of the same type.
func FillNilPointers(dst, src any) {
	dv, sv := structElem(dst), structElem(src)
	if dv.Type() != sv.Type() {
		panic(fmt.Errorf("type mismatch: %v, %v", dv.Type(), sv.Type()))
	}
	fillNilPointers(dv, sv)
}

func fillNilPointers(dst, src reflect.Value) {
	t := dst.Type()
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		df, sf := dst.Field(i), src.Field(i)
		switch f.Type.Kind() {
		case reflect.Pointer:
			if df.IsNil() {
				df.Set(sf)
			}
		case reflect.Struct:
			fillNilPointers(df, sf)
		default:
			// left untouched
		}
	}
}

func structElem(x any) reflect.Value {
	v := reflect.ValueOf(x)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
		panic(fmt.Errorf("expected a non-nil pointer to a struct, got %T", x))
	}
	return v.Elem()
}
