// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

// Package env implements the Starlark env module.
package env

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode"

	boot "go.astrophena.name/tools/cmd/boot/internal"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

// Module returns the Starlark env module.
func Module(rt *boot.Runtime) *starlarkstruct.Module {
	m := &module{
		rt: rt,
	}
	return &starlarkstruct.Module{
		Name: "env",
		Members: starlark.StringDict{
			"command_exists": starlark.NewBuiltin("env.command_exists", commandExists),
			"get":            starlark.NewBuiltin("env.get", m.get),
			"hostname":       starlark.NewBuiltin("env.hostname", m.hostname),
			"load_dir":       starlark.NewBuiltin("env.load_dir", m.loadDir),
		},
	}
}

func commandExists(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var name string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "name", &name); err != nil {
		return nil, err
	}
	_, err := exec.LookPath(name)
	return starlark.Bool(err == nil), nil
}

type module struct {
	rt *boot.Runtime
}

func (m *module) get(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		key        string
		defaultVal string
	)
	if err := starlark.UnpackArgs(
		b.Name(), args, kwargs,
		"key", &key,
		"default?", &defaultVal,
	); err != nil {
		return nil, err
	}

	val := m.rt.EnvValue(key)
	if val == "" {
		val = defaultVal
	}
	return starlark.String(val), nil
}

func (m *module) hostname(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if err := starlark.UnpackArgs(b.Name(), args, kwargs); err != nil {
		return nil, err
	}

	name, err := m.rt.Hostname()
	if err != nil {
		return nil, err
	}
	return starlark.String(name), nil
}

func (m *module) loadDir(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var path string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "path", &path); err != nil {
		return nil, err
	}
	dir := m.rt.ResolveSource(path)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return starlark.None, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".conf") {
			continue
		}
		match := filepath.Join(dir, entry.Name())
		if err := loadFile(m.rt, match); err != nil {
			return nil, fmt.Errorf("%s: %w", match, err)
		}
	}
	return starlark.None, nil
}

func loadFile(rt *boot.Runtime, path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "export"); ok && len(rest) > 0 && unicode.IsSpace(rune(rest[0])) {
			line = strings.TrimSpace(rest)
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		expand := true
		if len(value) >= 2 && value[0] == '\'' && value[len(value)-1] == '\'' {
			value = value[1 : len(value)-1]
			expand = false
		} else if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
			value = value[1 : len(value)-1]
		}
		if expand {
			value = os.Expand(value, rt.EnvValue)
		}
		if err := rt.SetEnv(key, value); err != nil {
			return err
		}
	}
	return nil
}
