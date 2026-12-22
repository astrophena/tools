// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

// Package systemd implements the Starlark systemd module.
package systemd

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	boot "go.astrophena.name/tools/cmd/boot/internal"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

// Module returns the Starlark systemd module.
func Module(rt *boot.Runtime) *starlarkstruct.Module {
	m := &module{
		rt: rt,
	}
	return &starlarkstruct.Module{
		Name: "systemd",
		Members: starlark.StringDict{
			"system_unit": boot.TaskBuiltin("systemd.system_unit", m.systemUnit),
			"user_unit":   boot.TaskBuiltin("systemd.user_unit", m.userUnit),
		},
	}
}

type module struct {
	rt *boot.Runtime
}

func (m *module) userUnit(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	return m.unit(thread, b, true, args, kwargs)
}

func (m *module) systemUnit(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	return m.unit(thread, b, false, args, kwargs)
}

func (m *module) unit(thread *starlark.Thread, b *starlark.Builtin, user bool, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		name         string
		enabled      bool
		started      bool
		daemonReload bool
	)
	if err := starlark.UnpackArgs(
		b.Name(), args, kwargs,
		"name", &name,
		"enabled?", &enabled,
		"started?", &started,
		"daemon_reload?", &daemonReload,
	); err != nil {
		return nil, err
	}
	if name == "" {
		return nil, fmt.Errorf("%s: name cannot be empty", b.Name())
	}
	if strings.HasPrefix(name, "-") {
		return nil, fmt.Errorf("%s: unit name %q cannot start with '-'", b.Name(), name)
	}

	boot.AddAction(thread, boot.Action{
		Title:        "systemd " + name,
		Summary:      "systemd " + scopeName(user) + " unit " + name,
		RequiresSudo: !user && m.rt.NeedsSudo(),
		Apply: func(ctx context.Context, dryRun bool) (boot.Result, error) {
			var needsReload, needsEnable, needsStart bool
			if daemonReload {
				var err error
				needsReload, err = unitNeedsReload(ctx, m.rt, user, name)
				if err != nil {
					return "", err
				}
			}
			if enabled {
				ok, err := systemctlQuiet(ctx, m.rt, user, "is-enabled", "--", name)
				if err != nil {
					return "", err
				}
				needsEnable = !ok
			}
			if started {
				ok, err := systemctlQuiet(ctx, m.rt, user, "is-active", "--", name)
				if err != nil {
					return "", err
				}
				needsStart = !ok
			}
			if !needsReload && !needsEnable && !needsStart {
				return boot.ResultSkip, nil
			}
			if dryRun {
				return boot.ResultChange, nil
			}
			if needsReload {
				if err := runSystemctl(ctx, m.rt, user, "daemon-reload"); err != nil {
					return "", err
				}
			}
			switch {
			case needsEnable && needsStart:
				if err := runSystemctl(ctx, m.rt, user, "enable", "--now", "--", name); err != nil {
					return "", err
				}
			case needsEnable:
				if err := runSystemctl(ctx, m.rt, user, "enable", "--", name); err != nil {
					return "", err
				}
			case needsStart:
				if err := runSystemctl(ctx, m.rt, user, "start", "--", name); err != nil {
					return "", err
				}
			}
			return boot.ResultChange, nil
		},
	})
	return starlark.None, nil
}

func unitNeedsReload(ctx context.Context, rt *boot.Runtime, user bool, name string) (bool, error) {
	argv := systemctlArgv(rt, user, false, "show", "--property=NeedDaemonReload", "--value", "--", name)
	out, err := boot.CommandOutput(ctx, "", argv...)
	if err != nil {
		return false, err
	}
	s := strings.TrimSpace(string(out))
	return s != "no" && s != "", nil
}

func systemctlQuiet(ctx context.Context, rt *boot.Runtime, user bool, args ...string) (bool, error) {
	argv := systemctlArgv(rt, user, false, args...)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return true, nil
	}
	if !isSystemctlInactiveStatus(out) {
		return false, boot.CommandError(cmd.Args, out, err)
	}
	if _, ok := errors.AsType[*exec.ExitError](err); !ok {
		return false, err
	}
	return false, nil
}

func isSystemctlInactiveStatus(out []byte) bool {
	switch strings.TrimSpace(string(out)) {
	case "disabled", "inactive", "failed", "not-found", "unknown":
		return true
	}
	return strings.Contains(string(out), "could not be found")
}

func runSystemctl(ctx context.Context, rt *boot.Runtime, user bool, args ...string) error {
	return boot.RunCommand(ctx, "", systemctlArgv(rt, user, true, args...)...)
}

func systemctlArgv(rt *boot.Runtime, user, write bool, args ...string) []string {
	argv := []string{"systemctl"}
	if user {
		argv = append(argv, "--user")
	}
	argv = append(argv, args...)
	if !user && write {
		argv = rt.SudoArgv(argv...)
	}
	return argv
}

func scopeName(user bool) string {
	if user {
		return "user"
	}
	return "system"
}
