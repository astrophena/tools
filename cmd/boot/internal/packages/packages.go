// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

// Package packages implements the Starlark pkg and pacman modules.
package packages

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	boot "go.astrophena.name/tools/cmd/boot/internal"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

// Module returns the Starlark pkg module.
func Module(rt *boot.Runtime) *starlarkstruct.Module {
	m := &module{
		rt: rt,
	}
	return &starlarkstruct.Module{
		Name: "pkg",
		Members: starlark.StringDict{
			"check_explicit_packages": boot.TaskBuiltin("pkg.check_explicit_packages", m.checkExplicitPackages),
			"configure":               starlark.NewBuiltin("pkg.configure", m.configure),
			"install":                 boot.TaskBuiltin("pkg.install", m.install),
			"manager":                 starlark.NewBuiltin("pkg.manager", m.manager),
			"update":                  boot.TaskBuiltin("pkg.update", m.update),
		},
	}
}

type module struct {
	rt *boot.Runtime

	mu          sync.Mutex
	managerName string
	pkgMu       sync.Mutex
}

func (m *module) configure(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var manager string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "manager", &manager); err != nil {
		return nil, err
	}
	if _, err := packageManagerByName(m.rt, manager); err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.managerName = manager
	m.mu.Unlock()
	return starlark.None, nil
}

func (m *module) manager(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if err := starlark.UnpackArgs(b.Name(), args, kwargs); err != nil {
		return nil, err
	}
	pm, err := m.resolveManager()
	if err != nil {
		return nil, err
	}
	return starlark.String(pm.name()), nil
}

func (m *module) install(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var packages *starlark.List
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "packages", &packages); err != nil {
		return nil, err
	}
	names, err := boot.StringList("packages", packages)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	for _, name := range names {
		if strings.HasPrefix(name, "-") {
			return nil, fmt.Errorf("%s: package name %q cannot start with '-'", b.Name(), name)
		}
	}
	if len(names) == 0 {
		return starlark.None, nil
	}
	slices.Sort(names)
	names = slices.Compact(names)

	pm, err := m.resolveManager()
	if err != nil {
		return nil, err
	}

	summary := fmt.Sprintf("install %s with %s", packageCount(len(names)), pm.name())
	currentSummary := summary
	var summaryMu sync.Mutex
	setSummary := func(next string) {
		summaryMu.Lock()
		currentSummary = next
		summaryMu.Unlock()
	}

	boot.AddAction(thread, boot.Action{
		Title:   pm.name() + " install",
		Summary: summary,
		Describe: func() string {
			summaryMu.Lock()
			defer summaryMu.Unlock()
			return currentSummary
		},
		RequiresSudo: m.rt.NeedsSudo(),
		Apply: func(ctx context.Context, dryRun bool) (boot.Result, error) {
			m.pkgMu.Lock()
			defer m.pkgMu.Unlock()

			missing, err := pm.missing(ctx, names)
			if err != nil {
				return "", err
			}
			if len(missing) == 0 {
				return boot.ResultSkip, nil
			}
			if dryRun {
				setSummary(fmt.Sprintf("install packages with %s: would install %s", pm.name(), strings.Join(missing, ", ")))
				return boot.ResultChange, nil
			}
			setSummary(fmt.Sprintf("install packages with %s: %s", pm.name(), strings.Join(missing, ", ")))
			if err := pm.install(ctx, missing); err != nil {
				return "", err
			}
			return boot.ResultChange, nil
		},
	})
	return starlark.None, nil
}

func packageCount(n int) string {
	if n == 1 {
		return "1 package"
	}
	return fmt.Sprintf("%d packages", n)
}

func (m *module) update(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	if err := starlark.UnpackArgs(b.Name(), args, kwargs); err != nil {
		return nil, err
	}

	pm, err := m.resolveManager()
	if err != nil {
		return nil, err
	}
	m.addUpdateAction(thread, pm)
	return starlark.None, nil
}

func (m *module) addUpdateAction(thread *starlark.Thread, pm packageManager) {
	summary := fmt.Sprintf("update system with %s", pm.name())
	currentSummary := summary
	var summaryMu sync.Mutex
	boot.AddAction(thread, boot.Action{
		Title:   pm.name() + " upgrade",
		Summary: summary,
		Describe: func() string {
			summaryMu.Lock()
			defer summaryMu.Unlock()
			return currentSummary
		},
		RequiresSudo: m.rt.NeedsSudo(),
		Apply: func(ctx context.Context, dryRun bool) (boot.Result, error) {
			m.pkgMu.Lock()
			defer m.pkgMu.Unlock()

			updates, err := pm.updates(ctx, dryRun)
			if err != nil {
				return "", err
			}
			if len(updates) == 0 {
				return boot.ResultSkip, nil
			}
			rebootRequired, err := pm.rebootRequired(ctx, updates)
			if err != nil {
				return "", err
			}
			if dryRun {
				summaryMu.Lock()
				currentSummary = fmt.Sprintf("%s: would update %s", summary, strings.Join(updates, ", "))
				summaryMu.Unlock()
				if len(rebootRequired) > 0 {
					boot.Warn(ctx, fmt.Sprintf("reboot will be required after updating %s", strings.Join(rebootRequired, ", ")))
				}
				return boot.ResultChange, nil
			}
			if err := pm.update(ctx); err != nil {
				return "", err
			}
			if len(rebootRequired) > 0 {
				boot.Warn(ctx, fmt.Sprintf("machine needs rebooting after updating %s", strings.Join(rebootRequired, ", ")))
			}
			return boot.ResultChange, nil
		},
	})
}

func (m *module) checkExplicitPackages(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var packages *starlark.List
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "packages", &packages); err != nil {
		return nil, err
	}
	defined, err := boot.StringList("packages", packages)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	pm, err := m.resolveManager()
	if err != nil {
		return nil, err
	}
	boot.AddAction(thread, boot.Action{
		Title:   pm.name() + " package check",
		Summary: fmt.Sprintf("check explicit packages with %s", pm.name()),
		Apply: func(ctx context.Context, _ bool) (boot.Result, error) {
			installed, err := pm.explicit(ctx)
			if err != nil {
				return "", err
			}
			known := make(map[string]bool, len(defined))
			for _, pkg := range defined {
				known[pkg] = true
			}
			var extra []string
			for _, pkg := range installed {
				if !known[pkg] {
					extra = append(extra, pkg)
				}
			}
			if len(extra) == 0 {
				return boot.ResultSkip, nil
			}
			slices.Sort(extra)
			boot.Warn(ctx, fmt.Sprintf("explicit packages missing from recipe:\n%s", boot.BulletList(extra)))
			return boot.ResultSkip, nil
		},
	})
	return starlark.None, nil
}

func (m *module) resolveManager() (packageManager, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.managerName != "" {
		return packageManagerByName(m.rt, m.managerName)
	}

	name := m.rt.EnvValue("BOOT_PACKAGE_MANAGER")
	if name == "" {
		switch {
		case commandExists("pacman"):
			name = "pacman"
		case commandExists("apt"), commandExists("pkg"):
			name = "apt"
		}
	}
	if name == "" {
		return nil, errors.New("no supported package manager found")
	}

	pm, err := packageManagerByName(m.rt, name)
	if err != nil {
		return nil, err
	}
	m.managerName = name
	return pm, nil
}

func commandExists(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

type packageManager interface {
	name() string
	missing(ctx context.Context, packages []string) ([]string, error)
	explicit(ctx context.Context) ([]string, error)
	install(ctx context.Context, packages []string) error
	updates(ctx context.Context, dryRun bool) ([]string, error)
	rebootRequired(ctx context.Context, updates []string) ([]string, error)
	update(ctx context.Context) error
}

func packageManagerByName(rt *boot.Runtime, name string) (packageManager, error) {
	switch name {
	case "apt":
		return aptManager{rt: rt}, nil
	case "pacman":
		return pacmanManager{rt: rt}, nil
	default:
		return nil, fmt.Errorf("unsupported package manager %q", name)
	}
}

type aptManager struct {
	rt *boot.Runtime
}

func (aptManager) name() string { return "apt" }

func (aptManager) missing(ctx context.Context, packages []string) ([]string, error) {
	args := append([]string{"-W", "-f=${Package} ${Status}\n", "--"}, packages...)
	cmd := exec.CommandContext(ctx, "dpkg-query", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		// dpkg-query exits 1 when one or more requested packages are not found.
		if exitErr, ok := errors.AsType[*exec.ExitError](err); !ok || exitErr.ExitCode() != 1 {
			return nil, boot.CommandError(cmd.Args, out, err)
		}
	}

	found := make(map[string]bool, len(packages))
	for line := range strings.SplitSeq(string(out), "\n") {
		if strings.Contains(line, "install ok installed") {
			if fields := strings.Fields(line); len(fields) > 0 {
				found[fields[0]] = true
			}
		}
	}

	var missing []string
	for _, pkg := range packages {
		if !found[pkg] {
			missing = append(missing, pkg)
		}
	}
	return missing, nil
}

func (aptManager) explicit(ctx context.Context) ([]string, error) {
	out, err := exec.CommandContext(ctx, "apt-mark", "showmanual").Output()
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(out)), nil
}

func (m aptManager) install(ctx context.Context, packages []string) error {
	argv := m.rt.SudoArgv(append([]string{"env", "DEBIAN_FRONTEND=noninteractive", "apt-get", "install", "-y", "--"}, packages...)...)
	return boot.RunCommand(ctx, "", argv...)
}

func (m aptManager) updates(ctx context.Context, dryRun bool) ([]string, error) {
	// Keep the simulation read-only, including the generated binary caches.
	argv := []string{
		"env", "DEBIAN_FRONTEND=noninteractive",
		"apt-get",
		"--simulate",
		"--with-new-pkgs",
		"-o", "Dir::Cache::pkgcache=",
		"-o", "Dir::Cache::srcpkgcache=",
		"upgrade",
	}
	if !dryRun {
		if err := boot.RunCommand(ctx, "", m.rt.SudoArgv("env", "DEBIAN_FRONTEND=noninteractive", "apt-get", "--error-on=any", "update")...); err != nil {
			return nil, err
		}
		argv = m.rt.SudoArgv(argv...)
	}
	out, err := boot.CommandOutput(ctx, "", argv...)
	if err != nil {
		return nil, err
	}

	var updates []string
	for line := range strings.SplitSeq(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && (fields[0] == "Inst" || fields[0] == "Conf") {
			updates = append(updates, fields[1])
		}
	}
	slices.Sort(updates)
	return slices.Compact(updates), nil
}

func (aptManager) rebootRequired(context.Context, []string) ([]string, error) { return nil, nil }

func (m aptManager) update(ctx context.Context) error {
	return boot.RunCommand(ctx, "", m.rt.SudoArgv("env", "DEBIAN_FRONTEND=noninteractive", "apt-get", "--with-new-pkgs", "--assume-yes", "upgrade")...)
}

type pacmanManager struct {
	rt *boot.Runtime
}

func (pacmanManager) name() string { return "pacman" }

func (pacmanManager) missing(ctx context.Context, packages []string) ([]string, error) {
	out, err := exec.CommandContext(ctx, "pacman", append([]string{"-T", "--"}, packages...)...).Output()
	if err != nil {
		// pacman -T exits non-zero when dependencies are missing and prints them on stdout.
		if _, ok := errors.AsType[*exec.ExitError](err); ok && len(strings.TrimSpace(string(out))) > 0 {
			return strings.Fields(string(out)), nil
		}
		return nil, err
	}
	return nil, nil
}

func (pacmanManager) explicit(ctx context.Context) ([]string, error) {
	out, err := exec.CommandContext(ctx, "pacman", "-Qqen").Output()
	if err != nil {
		return nil, err
	}
	return strings.Fields(string(out)), nil
}

func (m pacmanManager) install(ctx context.Context, packages []string) error {
	argv := m.rt.SudoArgv(append([]string{"pacman", "-S", "--noconfirm", "--needed", "--"}, packages...)...)
	return boot.RunCommand(ctx, "", argv...)
}

func (m pacmanManager) updates(ctx context.Context, dryRun bool) ([]string, error) {
	if dryRun {
		return pacmanPendingUpdates(ctx, "")
	}

	// Follow checkupdates' pattern: sync a separate pacman database and compare
	// the system local database against it so we never run pacman -Sy against the
	// system database without upgrading.
	dbpath, err := pacmanCheckDBPath(m.rt)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dbpath, 0o755); err != nil {
		return nil, err
	}
	// pacman owns db.lck; another recipe may be syncing this same cache.
	local := filepath.Join(dbpath, "local")
	if _, err := os.Lstat(local); errors.Is(err, fs.ErrNotExist) {
		if err := os.Symlink(filepath.Join(pacmanSystemDBPath(ctx), "local"), local); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}

	argv := []string{"pacman", "-Sy", "--disable-sandbox-filesystem", "--dbpath", dbpath, "--logfile", os.DevNull}
	if m.rt.NeedsSudo() {
		// fakeroot lets pacman write root-owned metadata in the cached database.
		argv = append([]string{"fakeroot", "--"}, argv...)
	}
	if err := boot.RunCommand(ctx, "", argv...); err != nil {
		return nil, err
	}
	return pacmanPendingUpdates(ctx, dbpath)
}

func (pacmanManager) rebootRequired(ctx context.Context, packages []string) ([]string, error) {
	return pacmanRebootRequired(ctx, packages)
}

func (m pacmanManager) update(ctx context.Context) error {
	return boot.RunCommand(ctx, "", m.rt.SudoArgv("pacman", "-Syu", "--noconfirm")...)
}

func pacmanPendingUpdates(ctx context.Context, dbpath string) ([]string, error) {
	args := []string{"-Qu"}
	if dbpath != "" {
		args = append(args, "--dbpath", dbpath)
	}
	// pacman exits 1 when no upgrades are available.
	out, err := exec.CommandContext(ctx, "pacman", args...).Output()
	if err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); !ok || exitErr.ExitCode() != 1 {
			return nil, err
		}
	}

	var updates []string
	for line := range strings.SplitSeq(string(out), "\n") {
		line = strings.TrimSpace(line)
		// Skip bracketed pacman notes such as ignored packages.
		if line == "" || strings.Contains(line, "[") && strings.Contains(line, "]") {
			continue
		}
		if fields := strings.Fields(line); len(fields) > 0 {
			updates = append(updates, fields[0])
		}
	}
	return updates, nil
}

func pacmanRebootRequired(ctx context.Context, packages []string) ([]string, error) {
	if len(packages) == 0 {
		return nil, nil
	}
	out, err := boot.CommandOutput(ctx, "", append([]string{"pacman", "-Ql", "--"}, packages...)...)
	if err != nil {
		return nil, err
	}

	owners := make(map[string]bool)
	for line := range strings.SplitSeq(string(out), "\n") {
		name, path, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		path = strings.TrimSpace(path)
		if path == "/usr/lib/modules" || strings.HasPrefix(path, "/usr/lib/modules/") {
			owners[name] = true
		}
	}

	var rebootRequired []string
	for _, name := range packages {
		if owners[name] {
			rebootRequired = append(rebootRequired, name)
		}
	}
	return rebootRequired, nil
}

func pacmanCheckDBPath(rt *boot.Runtime) (string, error) {
	if cacheHome := rt.EnvValue("XDG_CACHE_HOME"); cacheHome != "" {
		if rt != nil {
			cacheHome = rt.ResolveTarget(cacheHome)
		}
		return filepath.Join(cacheHome, "boot", "pacman"), nil
	}
	var home string
	if rt != nil {
		home = rt.Home
	}
	if home == "" {
		home = rt.EnvValue("HOME")
	}
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return "", err
		}
	}
	return filepath.Join(home, ".cache", "boot", "pacman"), nil
}

func pacmanSystemDBPath(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, "pacman-conf", "DBPath").Output()
	if err != nil {
		return "/var/lib/pacman"
	}
	if path := strings.TrimSpace(string(out)); path != "" {
		return path
	}
	return "/var/lib/pacman"
}
