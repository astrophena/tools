// Copyright 2018 The LUCI Authors.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package interpreter

import (
	"context"
	"errors"
	"flag"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"go.astrophena.name/base/testutil"
	"go.astrophena.name/base/txtar"

	"go.starlark.net/starlark"
)

var update = flag.Bool("update", false, "update golden files in testdata")

func TestLoadModuleAfterCancellation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	intr := &Interpreter{
		Predeclared: starlark.StringDict{
			"interrupt": starlark.NewBuiltin("interrupt", func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error) {
				cancel()
				return starlark.None, nil
			}),
		},
		Packages: map[string]Loader{
			MainPkg: MemoryLoader(map[string]string{
				"main.star": `load("dep.star", "value"); result = value`,
				"dep.star":  `interrupt(); value = 42`,
			}),
		},
	}
	if err := intr.Init(t.Context()); err != nil {
		t.Fatal(err)
	}

	if _, err := intr.LoadModule(ctx, MainPkg, "main.star"); !errors.Is(err, context.Canceled) {
		t.Fatalf("first load: %v, want %v", err, context.Canceled)
	}
	globals, err := intr.LoadModule(t.Context(), MainPkg, "main.star")
	if err != nil {
		t.Fatalf("retry load: %v", err)
	}
	if got, want := globals["result"], starlark.MakeInt(42); got != want {
		t.Fatalf("result = %v, want %v", got, want)
	}
}

func TestConcurrentLoadDependencies(t *testing.T) {
	for name, tc := range map[string]struct {
		deps  map[string]string
		cycle bool
	}{
		"shared": {deps: map[string]string{"a": "shared", "b": "shared"}},
		"cycle":  {deps: map[string]string{"a": "middle", "middle": "b", "b": "a"}, cycle: true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var roots sync.WaitGroup
				roots.Add(2)
				intr := &Interpreter{Packages: map[string]Loader{
					MainPkg: func(path string) (starlark.StringDict, string, error) {
						if path == "a" || path == "b" {
							// Both calls must own their roots before either attempts a load.
							roots.Done()
							roots.Wait()
						}
						if dep, ok := tc.deps[path]; ok {
							return nil, `load("` + dep + `", depvalue="value"); value = depvalue`, nil
						}
						return nil, "value = 1", nil
					},
				}}
				if err := intr.Init(t.Context()); err != nil {
					t.Fatal(err)
				}
				errs := make(chan error, 2)
				for _, path := range []string{"a", "b"} {
					go func() {
						_, err := intr.LoadModule(t.Context(), MainPkg, path)
						errs <- err
					}()
				}
				for range 2 {
					err := <-errs
					if tc.cycle {
						if err == nil || !strings.Contains(err.Error(), "cycle in the module dependency graph") {
							t.Fatalf("load error: %v, want cycle", err)
						}
					} else if err != nil {
						t.Fatal(err)
					}
				}
			})
		})
	}
}

func TestResolveModule(t *testing.T) {
	t.Parallel()
	thread := new(starlark.Thread)
	thread.SetLocal(threadModKey, ModuleKey{
		Package: "cur_pkg",
		Path:    "dir/cur.star",
	})
	cases := map[string]struct {
		thread *starlark.Thread
		ref    string
		want   ModuleKey
		err    string
	}{
		"clean_absolute": {
			thread: thread,
			ref:    "//some/mod/../blah",
			want:   ModuleKey{Package: "cur_pkg", Path: "some/blah"},
		},
		"parent_relative": {
			thread: thread,
			ref:    "../mod",
			want:   ModuleKey{Package: "cur_pkg", Path: "mod"},
		},
		"empty_package": {
			thread: thread,
			ref:    "@//mod",
			err:    "package alias can't be empty",
		},
		"outside_absolute": {
			thread: thread,
			ref:    "//..",
			err:    "outside the package root",
		},
		"extra_leading_slash": {
			thread: thread,
			ref:    "///mod.star",
			err:    "outside the package root",
		},
		"missing_local": {
			thread: new(starlark.Thread),
			ref:    "//some/mod",
			err:    "no current package name",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := resolveModule(tc.thread, tc.ref)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("resolveModule() error = %v, want mention %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			testutil.AssertEqual(t, got, tc.want)
		})
	}
}

func TestInterpreterGolden(t *testing.T) {
	t.Parallel()
	testutil.RunGolden(t, "testdata/*.txtar", func(t *testing.T, match string) []byte {
		t.Parallel()
		archive, err := txtar.ParseFile(match)
		if err != nil {
			t.Fatal(err)
		}
		packages := map[string]map[string]string{
			MainPkg:   {},
			StdlibPkg: {},
			"custom":  {},
		}
		for _, file := range archive.Files {
			pkg, name := MainPkg, file.Name
			if prefix, rest, ok := strings.Cut(file.Name, "/"); ok {
				switch prefix {
				case "stdlib":
					pkg, name = StdlibPkg, rest
				case "custom":
					pkg, name = "custom", rest
				}
			}
			packages[pkg][filepath.ToSlash(name)] = string(file.Data)
		}
		result := runInterpreter(t.Context(), packages[MainPkg], packages[StdlibPkg], packages["custom"], strings.TrimSpace(string(archive.Comment)) == "custom: native")
		return []byte(result.String())
	}, *update)
}
