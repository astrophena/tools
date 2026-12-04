// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package env

import (
	"os"
	"path/filepath"
	"testing"

	boot "go.astrophena.name/tools/cmd/boot/internal"

	"go.starlark.net/starlark"
)

func TestGet(t *testing.T) {
	rt := &boot.Runtime{
		Getenv: func(key string) string {
			if key == "FOO" {
				return "bar"
			}
			return ""
		},
	}

	members := Module(rt).Members
	get, ok := members["get"].(*starlark.Builtin)
	if !ok {
		t.Fatal("env.get is not a builtin")
	}

	cases := map[string]struct {
		args   starlark.Tuple
		kwargs []starlark.Tuple
		want   string
	}{
		"exists": {
			args: starlark.Tuple{starlark.String("FOO")},
			want: "bar",
		},
		"missing": {
			args: starlark.Tuple{starlark.String("BAR")},
			want: "",
		},
		"missing_with_default": {
			args: starlark.Tuple{starlark.String("BAR"), starlark.String("baz")},
			want: "baz",
		},
		"missing_with_default_kwarg": {
			args:   starlark.Tuple{starlark.String("BAR")},
			kwargs: []starlark.Tuple{{starlark.String("default"), starlark.String("qux")}},
			want:   "qux",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			thread := &starlark.Thread{Name: "test"}
			got, err := get.CallInternal(thread, tc.args, tc.kwargs)
			if err != nil {
				t.Fatal(err)
			}
			if got != starlark.String(tc.want) {
				t.Fatalf("got %s, want %q", got, tc.want)
			}
		})
	}
}

func TestLoadDirOverridesRuntimeEnv(t *testing.T) {
	t.Setenv("BOOT_PACKAGE_MANAGER", "")
	root := t.TempDir()
	dir := filepath.Join(root, "environment.d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "10-base.conf"), []byte("BOOT_PACKAGE_MANAGER=pacman\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rt := &boot.Runtime{
		Root: root,
		Getenv: func(key string) string {
			if key == "BOOT_PACKAGE_MANAGER" {
				return "apt"
			}
			return ""
		},
	}
	members := Module(rt).Members
	loadDir := members["load_dir"].(*starlark.Builtin)
	if _, err := loadDir.CallInternal(&starlark.Thread{Name: "test"}, starlark.Tuple{starlark.String("environment.d")}, nil); err != nil {
		t.Fatal(err)
	}
	get := members["get"].(*starlark.Builtin)
	got, err := get.CallInternal(&starlark.Thread{Name: "test"}, starlark.Tuple{starlark.String("BOOT_PACKAGE_MANAGER")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got != starlark.String("pacman") {
		t.Fatalf("BOOT_PACKAGE_MANAGER = %s, want pacman", got)
	}
}

func TestLoadDir(t *testing.T) {
	t.Setenv("BASE", "")
	t.Setenv("QUOTED", "")
	t.Setenv("HOME", "/home/test")

	root := t.TempDir()
	dir := filepath.Join(root, "environment.d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "10-base.conf"), []byte("BASE=$HOME/base\nQUOTED=\"$BASE/quoted\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rt := &boot.Runtime{Root: root}
	loadDir := Module(rt).Members["load_dir"].(*starlark.Builtin)
	if _, err := loadDir.CallInternal(&starlark.Thread{Name: "test"}, starlark.Tuple{starlark.String("environment.d")}, nil); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("BASE"); got != "/home/test/base" {
		t.Fatalf("BASE = %q, want /home/test/base", got)
	}
	if got := os.Getenv("QUOTED"); got != "/home/test/base/quoted" {
		t.Fatalf("QUOTED = %q, want /home/test/base/quoted", got)
	}
}
