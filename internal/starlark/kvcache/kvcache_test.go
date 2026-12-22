// © 2025 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package kvcache

import (
	"testing"
	"time"

	"go.astrophena.name/tools/internal/cache"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

func TestSetGet(t *testing.T) {
	t.Parallel()
	mod := Module(cache.NewMem(t.Context(), time.Minute))
	thread := &starlark.Thread{Name: t.Name()}

	set := func(key string, val starlark.Value) {
		t.Helper()
		if _, err := starlark.Call(thread, mod.Members["set"], starlark.Tuple{starlark.String(key), val}, nil); err != nil {
			t.Fatalf("set(%q, %v) failed: %v", key, val, err)
		}
	}
	get := func(key string) starlark.Value {
		t.Helper()
		got, err := starlark.Call(thread, mod.Members["get"], starlark.Tuple{starlark.String(key)}, nil)
		if err != nil {
			t.Fatalf("get(%q) failed: %v", key, err)
		}
		return got
	}
	wantEqual := func(key string, got, want starlark.Value) {
		t.Helper()
		if eq, _ := starlark.Equal(got, want); !eq {
			t.Errorf("get(%q) = %v, want %v", key, got, want)
		}
	}

	set("mykey", starlark.String("myvalue"))
	set("anotherkey", starlark.MakeInt(123))

	wantEqual("mykey", get("mykey"), starlark.String("myvalue"))
	wantEqual("anotherkey", get("anotherkey"), starlark.MakeInt(123))
	if got := get("nokey"); got != starlark.None {
		t.Errorf("get(%q) = %v, want None", "nokey", got)
	}

	set("mykey", starlark.True)
	wantEqual("mykey", get("mykey"), starlark.True)
}

func TestSerialization(t *testing.T) {
	t.Parallel()
	dict := starlark.NewDict(1)
	if err := dict.SetKey(starlark.String("c"), starlark.MakeInt(3)); err != nil {
		t.Fatal(err)
	}
	reservedDict := starlark.NewDict(2)
	if err := reservedDict.SetKey(starlark.String(typeKey), starlark.String("tuple")); err != nil {
		t.Fatal(err)
	}
	if err := reservedDict.SetKey(starlark.String("values"), starlark.String("literal")); err != nil {
		t.Fatal(err)
	}

	cases := map[string]struct {
		value    starlark.Value
		wantJSON string
	}{
		"none":          {value: starlark.None},
		"bool":          {value: starlark.True},
		"int":           {value: starlark.MakeInt(123)},
		"max_int64":     {value: starlark.MakeInt64(1<<63 - 1)},
		"float":         {value: starlark.Float(123.456)},
		"string":        {value: starlark.String("hello")},
		"list":          {value: starlark.NewList([]starlark.Value{starlark.String("a"), starlark.MakeInt(1)})},
		"reserved_dict": {value: reservedDict},
		"tuple": {
			value:    starlark.Tuple{starlark.String("b"), starlark.MakeInt(2)},
			wantJSON: `{"__starlark_type__":"tuple","values":["b",2]}`,
		},
		"dict": {value: dict},
		"struct": {
			value: starlarkstruct.FromStringDict(starlark.String("struct"), starlark.StringDict{
				"d": starlark.MakeInt(4),
			}),
			wantJSON: `{"__starlark_type__":"struct","values":{"d":4}}`,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			data, err := starlarkToJSON(tc.value)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantJSON != "" && string(data) != tc.wantJSON {
				t.Fatalf("encoded = %s, want %s", data, tc.wantJSON)
			}

			got, err := jsonToStarlark(data)
			if err != nil {
				t.Fatal(err)
			}
			eq, err := starlark.Equal(tc.value, got)
			if err != nil {
				t.Fatal(err)
			}
			if !eq {
				t.Errorf("got %s, want %s", got.String(), tc.value.String())
			}
		})
	}

	cyclic := starlark.NewList(nil)
	if err := cyclic.Append(cyclic); err != nil {
		t.Fatal(err)
	}
	if _, err := starlarkToJSON(cyclic); err == nil {
		t.Fatal("encoding cyclic list succeeded, want error")
	}
}
