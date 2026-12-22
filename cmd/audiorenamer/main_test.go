// © 2024 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"go.astrophena.name/base/cli"
	"go.astrophena.name/base/cli/clitest"
	"go.astrophena.name/base/testutil"
)

func copyTestFiles(t *testing.T, glob string) string {
	t.Helper()
	dir := t.TempDir()
	matches, err := filepath.Glob(glob)
	if err != nil {
		t.Fatal(err)
	}
	for _, match := range matches {
		b, err := os.ReadFile(match)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(match)), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func assertDirFiles(t *testing.T, dir string, want []string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(entries))
	for _, e := range entries {
		got = append(got, e.Name())
	}
	slices.Sort(got)
	want = slices.Clone(want)
	slices.Sort(want)
	testutil.AssertEqual(t, got, want)
}

func TestRun(t *testing.T) {
	t.Parallel()

	mp3Dir := copyTestFiles(t, "testdata/mp3/*.mp3")
	notAudioDir := copyTestFiles(t, "testdata/notaudio.mp3")
	alreadyDir := copyTestFiles(t, "testdata/already/*.flac")
	dryDir := copyTestFiles(t, "testdata/mp3/*.mp3")
	dryBeforeEntries, err := os.ReadDir(dryDir)
	if err != nil {
		t.Fatal(err)
	}
	dryBefore := make([]string, 0, len(dryBeforeEntries))
	for _, e := range dryBeforeEntries {
		dryBefore = append(dryBefore, e.Name())
	}

	collisionDir := copyTestFiles(t, "testdata/mp3/*.mp3")
	if err := os.WriteFile(filepath.Join(collisionDir, "5. Fake Track 3.mp3"), []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}

	clitest.Run(t, func(*testing.T) *app { return new(app) }, map[string]clitest.Case[*app]{
		"without_directory": {
			Parallel: true,
			WantErr:  cli.ErrInvalidArgs,
		},
		"rename_mp3": {
			Parallel:     true,
			Args:         []string{mp3Dir},
			WantInStderr: `"msg":"finished","processed":4,"renamed":4,"existing":0`,
			CheckFunc: func(t *testing.T, _ *app) {
				assertDirFiles(t, mp3Dir, []string{
					"11. Fake Track 5.mp3",
					"11. Fake Track 9.mp3",
					"5. Fake Track 3.mp3",
					"6. Fake Track 4.mp3",
				})
			},
		},
		"collision_skipped": {
			Parallel:     true,
			Args:         []string{collisionDir},
			WantInStderr: `"msg":"finished","processed":4,"renamed":3,"existing":1`,
			CheckFunc: func(t *testing.T, _ *app) {
				got, err := os.ReadFile(filepath.Join(collisionDir, "5. Fake Track 3.mp3"))
				if err != nil {
					t.Fatal(err)
				}
				testutil.AssertEqual(t, string(got), "keep me")
			},
		},
		"skipped_not_audio": {
			Parallel:     true,
			Args:         []string{notAudioDir},
			WantInStderr: `"msg":"finished","processed":0,"renamed":0,"existing":0`,
		},
		"not_renamed": {
			Parallel:     true,
			Args:         []string{alreadyDir},
			WantInStderr: `"msg":"finished","processed":4,"renamed":0,"existing":4`,
			CheckFunc: func(t *testing.T, _ *app) {
				assertDirFiles(t, alreadyDir, []string{
					"11. Fake Track 5.flac",
					"11. Fake Track 9.flac",
					"5. Fake Track 3.flac",
					"6. Fake Track 4.flac",
				})
			},
		},
		"dry_run": {
			Parallel:     true,
			Args:         []string{"-dry", dryDir},
			WantInStderr: `"msg":"finished dry run","processed":4,"renamed":4,"existing":0`,
			CheckFunc: func(t *testing.T, _ *app) {
				assertDirFiles(t, dryDir, dryBefore)
			},
		},
	})
}

func TestDryRunFreedSource(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		for _, pair := range [][2]string{
			{"1.mp3", "11. Fake Track 9.mp3"},
			{"2.mp3", "z.mp3"},
		} {
			b, err := os.ReadFile(filepath.Join("testdata/mp3", pair[0]))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, pair[1]), b, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	dryDir, realDir := setup(t), setup(t)
	clitest.Run(t, func(*testing.T) *app { return new(app) }, map[string]clitest.Case[*app]{
		"dry": {
			Args:         []string{"-dry", dryDir},
			WantInStderr: `"msg":"finished dry run","processed":2,"renamed":2,"existing":0`,
			CheckFunc: func(t *testing.T, _ *app) {
				assertDirFiles(t, dryDir, []string{"11. Fake Track 9.mp3", "z.mp3"})
			},
		},
		"real": {
			Args:         []string{realDir},
			WantInStderr: `"msg":"finished","processed":2,"renamed":2,"existing":0`,
			CheckFunc: func(t *testing.T, _ *app) {
				assertDirFiles(t, realDir, []string{"5. Fake Track 3.mp3", "11. Fake Track 9.mp3"})
			},
		},
	})
}
