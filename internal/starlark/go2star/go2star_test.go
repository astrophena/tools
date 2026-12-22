// © 2024 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package go2star

import (
	"math"
	"testing"
	"time"

	starlarktime "go.starlark.net/lib/time"
	"go.starlark.net/starlark"
)

type (
	customString string
	customBool   bool
)

func makeDict(t *testing.T, kvs ...any) *starlark.Dict {
	t.Helper()
	d := starlark.NewDict(len(kvs) / 2)
	for i := 0; i < len(kvs); i += 2 {
		if err := d.SetKey(starlark.String(kvs[i].(string)), kvs[i+1].(starlark.Value)); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func TestTo(t *testing.T) {
	prefix := []any{"a", nil}
	prefix[1] = prefix[:1]
	cases := map[string]struct {
		in   any
		want starlark.Value
	}{
		"nil":                       {nil, starlark.None},
		"true":                      {true, starlark.True},
		"false":                     {false, starlark.False},
		"string":                    {"hello", starlark.String("hello")},
		"int":                       {123, starlark.MakeInt(123)},
		"negative_int":              {int16(-1000), starlark.MakeInt(-1000)},
		"uint":                      {uint(123), starlark.MakeUint(123)},
		"float":                     {3.1415, starlark.Float(3.1415)},
		"integral_float":            {10.0, starlark.MakeInt(10)},
		"negative_integral_float32": {float32(-5.0), starlark.MakeInt(-5)},
		"max_int64_as_float":        {float64(math.MaxInt64), starlark.Float(float64(math.MaxInt64))},
		"min_int64_as_float":        {float64(math.MinInt64), starlark.MakeInt64(math.MinInt64)},
		"nan":                       {math.NaN(), starlark.Float(math.NaN())},
		"pos_inf":                   {math.Inf(1), starlark.Float(math.Inf(1))},
		"neg_inf":                   {math.Inf(-1), starlark.Float(math.Inf(-1))},
		"time": {
			time.Date(2023, 8, 15, 14, 30, 0, 0, time.UTC),
			starlarktime.Time(time.Date(2023, 8, 15, 14, 30, 0, 0, time.UTC)),
		},
		"slice": {
			[]int{1, 2, 3},
			starlark.NewList([]starlark.Value{starlark.MakeInt(1), starlark.MakeInt(2), starlark.MakeInt(3)}),
		},
		"map": {
			map[string]int{"one": 1},
			makeDict(t, "one", starlark.MakeInt(1)),
		},
		"nested_struct": {
			struct {
				Person struct{ Name string }
				Slice  []string
				Map    map[string]bool
				hidden string
			}{
				Person: struct{ Name string }{Name: "Eve"},
				Slice:  []string{"a", "b"},
				Map:    map[string]bool{"x": true},
				hidden: "ignored",
			},
			makeDict(t,
				"Person", makeDict(t, "Name", starlark.String("Eve")),
				"Slice", starlark.NewList([]starlark.Value{starlark.String("a"), starlark.String("b")}),
				"Map", makeDict(t, "x", starlark.True),
			),
		},
		"struct_tags_and_custom_types": {
			struct {
				StarlarkTag customString `starlark:"a" json:"aa"`
				JSONTag     customBool   `json:"b,omitempty"`
				OmitEmpty   string       `json:",omitempty"`
				Skipped     string       `json:"-"`
				Plain       int
			}{
				StarlarkTag: "foo",
				JSONTag:     true,
				OmitEmpty:   "keep",
				Skipped:     "secret",
				Plain:       1,
			},
			makeDict(t,
				"a", starlark.String("foo"),
				"b", starlark.True,
				"OmitEmpty", starlark.String("keep"),
				"Plain", starlark.MakeInt(1),
			),
		},
		"slice_with_own_prefix": {
			prefix,
			starlark.NewList([]starlark.Value{starlark.String("a"), starlark.NewList([]starlark.Value{starlark.String("a")})}),
		},
		"nil_starlark_list": {(*starlark.List)(nil), starlark.None},
		"starlark_value":    {starlark.MakeInt(7), starlark.MakeInt(7)},
		"pointer":           {new(42), starlark.MakeInt(42)},
		"nil_pointer":       {(*int)(nil), starlark.None},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := To(tc.in)
			if err != nil {
				t.Fatalf("To(%v) returned error: %v", tc.in, err)
			}

			if f, ok := tc.in.(float64); ok && math.IsNaN(f) {
				if gotFloat, ok := got.(starlark.Float); ok && math.IsNaN(float64(gotFloat)) {
					return
				}
				t.Errorf("To(%v) = %v, want NaN", tc.in, got)
				return
			}

			eq, err := starlark.Equal(got, tc.want)
			if err != nil {
				t.Errorf("To(%v) = %v, got error when comparing: %v", tc.in, got, err)
			}
			if !eq {
				t.Errorf("To(%v) = %v (%T), want %v (%T)", tc.in, got, got, tc.want, tc.want)
			}
		})
	}

	cycle := make([]any, 1)
	cycle[0] = cycle
	if _, err := To(cycle); err == nil {
		t.Fatal("To(cyclic slice) succeeded, want error")
	}

	type node struct{ Next *node }
	n := &node{}
	n.Next = n
	if _, err := To(n); err == nil {
		t.Fatal("To(cyclic) succeeded, want error")
	}
}
