// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.astrophena.name/base/cli"
)

func TestRun(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		args         []string
		setup        func(t *testing.T, root string)
		noRecipe     bool
		wantErr      error
		wantErrText  string
		wantInOutput []string
		wantMissing  []string
		check        func(t *testing.T, root string)
	}{
		"missing_command": {
			args:        nil,
			wantErr:     cli.ErrInvalidArgs,
			wantErrText: "usage: boot [flags...] <list|plan|apply>",
		},
		"missing_default_recipe": {
			args:        []string{"plan"},
			noRecipe:    true,
			wantErr:     cli.ErrInvalidArgs,
			wantErrText: "recipe BOOT.star not found",
		},
		"action_outside_task": {
			args: []string{"plan"},
			setup: func(t *testing.T, root string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(root, "BOOT.star"), []byte("program.update([\"updater\"])\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantErr:     cli.ErrInvalidArgs,
			wantErrText: "program.update: can only be called from a task",
		},
		"list": {
			args: []string{"list"},
			wantInOutput: []string{
				"ID",
				"NAME",
				"TAGS",
				"dotfiles",
				"Link dotfiles",
				"filesystem,shell",
				"cache",
				"Create cache",
			},
		},
		"plan_does_not_modify_filesystem": {
			args: []string{"plan"},
			wantInOutput: []string{
				"[1/2] Planning task dotfiles: Link dotfiles",
				"change dotfiles: dir ",
				"change dotfiles: symlink ",
				"\n2 tasks · 3 would change · 0 skipped\n",
			},
			check: func(t *testing.T, root string) {
				t.Helper()
				if _, err := os.Lstat(filepath.Join(root, "home", ".bashrc")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("planned symlink exists: %v", err)
				}
			},
		},
		"apply_is_idempotent": {
			args: []string{"apply"},
			setup: func(t *testing.T, root string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Join(root, "home", "local", "data", "bash"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(root, "bash", "rc"), filepath.Join(root, "home", ".bashrc")); err != nil {
					t.Fatal(err)
				}
			},
			wantInOutput: []string{
				"2 tasks · 1 changed · 2 skipped\n",
			},
			wantMissing: []string{"Apply", "Report:", "change dotfiles:", "skip dotfiles:"},
		},
		"apply_verbose_prints_actions": {
			args: []string{"-verbose", "apply"},
			wantInOutput: []string{
				"[1/2] Applying task dotfiles: Link dotfiles",
				"change dotfiles: dir ",
				"change dotfiles: symlink ",
				"\n2 tasks · 3 changed · 0 skipped\n",
			},
			check: func(t *testing.T, root string) {
				t.Helper()
				if _, err := os.Lstat(filepath.Join(root, "home", ".bashrc")); err != nil {
					t.Fatalf("applied symlink missing: %v", err)
				}
			},
		},
		"only_filters_tasks": {
			args: []string{"-only", "cache", "list"},
			wantInOutput: []string{
				"cache",
				"Create cache",
				"filesystem",
			},
			wantMissing: []string{
				"dotfiles",
				"Link dotfiles",
			},
		},
		"tag_filters_tasks": {
			args: []string{"-tag", "shell", "list"},
			wantInOutput: []string{
				"dotfiles",
				"Link dotfiles",
				"filesystem,shell",
			},
			wantMissing: []string{
				"cache",
				"Create cache",
			},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			if !tc.noRecipe {
				writeRecipe(t, root)
			}
			if tc.setup != nil {
				tc.setup(t, root)
			}

			var stdout, stderr bytes.Buffer
			env := &cli.Env{
				Args:   append([]string{"-C", root}, tc.args...),
				Stdout: &stdout,
				Stderr: &stderr,
				Getenv: func(key string) string {
					if key == "HOME" {
						return filepath.Join(root, "home")
					}
					if key == "NO_COLOR" {
						return "1"
					}
					return ""
				},
			}
			err := cli.Run(cli.WithEnv(t.Context(), env), new(app))
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("got error %v, want %v\nstdout:\n%s\nstderr:\n%s", err, tc.wantErr, stdout.String(), stderr.String())
			}
			if tc.wantErrText != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErrText)) {
				t.Fatalf("error does not contain %q: %v", tc.wantErrText, err)
			}
			for _, want := range tc.wantInOutput {
				if !strings.Contains(stdout.String(), want) {
					t.Errorf("stdout does not contain %q:\n%s", want, stdout.String())
				}
			}
			for _, missing := range tc.wantMissing {
				if strings.Contains(stdout.String(), missing) {
					t.Errorf("stdout contains %q:\n%s", missing, stdout.String())
				}
			}
			if tc.check != nil {
				tc.check(t, root)
			}
		})
	}
}

func writeRecipe(t *testing.T, root string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Join(root, "bash"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bash", "rc"), []byte("test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	recipe := `# vim: ft=starlark shiftwidth=4

def dotfiles():
    fs.dir("~/local/data/bash")
    fs.symlink("bash/rc", "~/.bashrc")

def cache():
    fs.dir("~/local/cache")

task(
    id="dotfiles",
    name="Link dotfiles",
    tags=["filesystem", "shell"],
    run=dotfiles,
)
task(
    id="cache",
    name="Create cache",
    tags=["filesystem"],
    run=cache,
)
`
	if err := os.WriteFile(filepath.Join(root, "BOOT.star"), []byte(recipe), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestApplySharesLockAcrossEnvironments(t *testing.T) {
	root := t.TempDir()
	writeRecipe(t, root)
	home := t.TempDir()
	lock, err := acquireLock(rootLockPath(home, root))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	for _, runtimeDir := range []string{"", t.TempDir()} {
		env := &cli.Env{Args: []string{"-C", root, "apply"}, Stdout: new(bytes.Buffer), Stderr: new(bytes.Buffer), Getenv: func(key string) string {
			switch key {
			case "HOME":
				return home
			case "XDG_RUNTIME_DIR":
				return runtimeDir
			}
			return ""
		}}
		if err := cli.Run(cli.WithEnv(t.Context(), env), new(app)); err == nil || !strings.Contains(err.Error(), "already running") {
			t.Fatalf("with XDG_RUNTIME_DIR=%q: got %v, want locked", runtimeDir, err)
		}
	}
}

func TestApplyPreservesDestinationSymlinks(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir()
	env := &cli.Env{Args: []string{"-C", root, "apply"}, Stdout: new(bytes.Buffer), Stderr: new(bytes.Buffer), Getenv: func(key string) string {
		if key == "HOME" {
			return home
		}
		return ""
	}}
	recipe := `def write():
    fs.file("link", "one")
    fs.template("other-link", "{{value}}", {"value": "two"})
task(id="write", name="Write", run=write)
`
	if err := os.WriteFile(filepath.Join(root, "BOOT.star"), []byte(recipe), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"link", "other-link"} {
		if err := os.WriteFile(filepath.Join(root, name+".target"), []byte("original"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(name+".target", filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := cli.Run(cli.WithEnv(t.Context(), env), new(app)); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"link": "one", "other-link": "two"} {
		if dest, err := os.Readlink(filepath.Join(root, name)); err != nil || dest != name+".target" {
			t.Fatalf("%s no longer links to the original target: %q, %v", name, dest, err)
		}
		if content, err := os.ReadFile(filepath.Join(root, name+".target")); err != nil || string(content) != want {
			t.Fatalf("%s target = %q, %v; want %q", name, content, err, want)
		}
	}
}
