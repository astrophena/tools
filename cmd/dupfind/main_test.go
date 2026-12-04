// © 2024 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package main

import (
	"io/fs"
	"testing"

	"go.astrophena.name/base/cli"
	"go.astrophena.name/base/cli/clitest"
	"go.astrophena.name/base/testutil"
	"go.astrophena.name/base/txtar"
)

func extractFixture(t *testing.T, path string) string {
	t.Helper()
	ar, err := txtar.ParseFile(path)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	testutil.ExtractTxtar(t, ar, dir)
	return dir
}

func TestRun(t *testing.T) {
	t.Parallel()

	clitest.Run(t, func(*testing.T) cli.AppFunc { return run }, map[string]clitest.Case[cli.AppFunc]{
		"without_directory": {
			Parallel: true,
			WantErr:  cli.ErrInvalidArgs,
		},
		"nonexistent_directory": {
			Parallel: true,
			Args:     []string{"nonexistent"},
			WantErr:  fs.ErrNotExist,
		},
		"lookup_nondup": {
			Parallel:           true,
			Args:               []string{extractFixture(t, "testdata/nondup.txtar")},
			WantNothingPrinted: true,
		},
		"lookup_dup": {
			Parallel:     true,
			Args:         []string{extractFixture(t, "testdata/dup.txtar")},
			WantInStderr: "Duplicate file b.txt of a.txt.\nDuplicate file d.txt of c.txt.",
		},
	})
}
