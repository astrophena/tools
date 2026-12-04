// © 2024 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package main

import (
	"io/fs"
	"path/filepath"
	"testing"
	"text/template"

	"go.astrophena.name/base/cli"
	"go.astrophena.name/base/cli/clitest"
)

func TestRun(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join("testdata", "test.kdbx")
	validEnv := map[string]string{"KP_PASSWORD": "test"}

	clitest.Run(t, func(*testing.T) *app { return new(app) }, map[string]clitest.Case[*app]{
		"nonexistent_file": {
			Parallel: true,
			Args:     []string{"nonexistent.kdbx", "foo"},
			WantErr:  fs.ErrNotExist,
		},
		"invalid_format": {
			Parallel: true,
			Args:     []string{"-f", "{{", dbPath, "foo"},
			WantErr:  errInvalidFormat,
		},
		"missing_entry_error": {
			Parallel: true,
			Args:     []string{dbPath},
			WantErr:  cli.ErrInvalidArgs,
		},
		"missing_db": {
			Parallel: true,
			WantErr:  cli.ErrInvalidArgs,
		},
		"single_entry": {
			Parallel:     true,
			Args:         []string{dbPath, "foo"},
			Env:          validEnv,
			WantInStdout: "bar",
		},
		"nonexistent_entry": {
			Parallel: true,
			Args:     []string{dbPath, "foobar"},
			Env:      validEnv,
			WantErr:  errNotFound,
		},
		"custom_template": {
			Parallel:     true,
			Args:         []string{"-f", "{{ .GetTitle }}", dbPath, "foo"},
			Env:          validEnv,
			WantInStdout: "foo",
		},
		"invalid_field_in_custom_template": {
			Parallel:    true,
			Args:        []string{"-f", "{{ .Foo }}", dbPath, "foo"},
			Env:         validEnv,
			WantErrType: template.ExecError{},
		},
		"list": {
			Parallel:     true,
			Args:         []string{"-l", dbPath},
			Env:          validEnv,
			WantInStdout: "bar\nfoo",
		},
		"list_invalid_password": {
			Parallel: true,
			Args:     []string{"-l", dbPath},
			Env:      map[string]string{"KP_PASSWORD": "foo"},
			WantErr:  errFailOpen,
		},
		"custom_format_for_list": {
			Parallel:     true,
			Args:         []string{"-l", "-f", "{{ .GetTitle }}", dbPath},
			Env:          validEnv,
			WantInStdout: "foo\nbar",
		},
	})
}
