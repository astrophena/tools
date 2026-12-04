// © 2024 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package main

import (
	"flag"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"go.astrophena.name/base/cli"
	"go.astrophena.name/base/cli/clitest"
	"go.astrophena.name/base/testutil"
	"go.astrophena.name/base/txtar"
)

var update = flag.Bool("update", false, "update golden files in testdata")

func TestRun(t *testing.T) {
	t.Parallel()

	dryDir := t.TempDir()
	ar, err := txtar.ParseFile("testdata/name.txtar")
	if err != nil {
		t.Fatal(err)
	}
	testutil.ExtractTxtar(t, ar, dryDir)
	dryBefore := testutil.BuildTxtar(t, dryDir)

	clitest.Run(t, func(*testing.T) *app { return new(app) }, map[string]clitest.Case[*app]{
		"usage_no_directory_passed": {
			Parallel: true,
			WantErr:  cli.ErrInvalidArgs,
		},
		"rename_unknown_sort_mode": {
			Parallel: true,
			Args:     []string{"-sort", "foo", t.TempDir()},
			WantErr:  errUnknownSortMode,
		},
		"dry_run": {
			Parallel:     true,
			Args:         []string{"-dry", dryDir},
			WantInStderr: `"msg":"would rename"`,
			CheckFunc: func(t *testing.T, _ *app) {
				testutil.AssertEqual(t, testutil.BuildTxtar(t, dryDir), dryBefore)
			},
		},
	})
}

func TestRenameGolden(t *testing.T) {
	t.Parallel()

	testutil.RunGolden(t, "testdata/*.txtar", func(t *testing.T, match string) []byte {
		t.Parallel()
		ar, err := txtar.ParseFile(match)
		if err != nil {
			t.Fatal(err)
		}

		dir := t.TempDir()
		testutil.ExtractTxtar(t, ar, dir)

		var args []string
		switch strings.TrimSuffix(filepath.Base(match), ".txtar") {
		case "size":
			args = []string{"-sort", "size", dir}
		case "type":
			args = []string{"-sort", "type", dir}
		default:
			args = []string{dir}
		}

		env := &cli.Env{
			Args:   args,
			Stdout: io.Discard,
			Stderr: io.Discard,
		}
		if err := cli.Run(cli.WithEnv(t.Context(), env), new(app)); err != nil {
			t.Fatal(err)
		}
		return testutil.BuildTxtar(t, dir)
	}, *update)
}
