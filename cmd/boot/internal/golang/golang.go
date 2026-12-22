// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

// Package golang implements the Starlark go module.
package golang

import (
	"cmp"
	"context"
	"debug/buildinfo"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"go.astrophena.name/base/request"
	"go.astrophena.name/base/version"
	boot "go.astrophena.name/tools/cmd/boot/internal"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
	modulepkg "golang.org/x/mod/module"
)

const (
	defaultProxyURL = "https://proxy.golang.org"
	defaultLDFlags  = "-s -w -buildid="
)

// Module returns the Starlark go module.
func Module(rt *boot.Runtime) *starlarkstruct.Module {
	m := &module{
		rt:       rt,
		proxyURL: defaultProxyURL,
	}
	return &starlarkstruct.Module{
		Name: "go",
		Members: starlark.StringDict{
			"install":       boot.TaskBuiltin("go.install", m.install),
			"install_local": boot.TaskBuiltin("go.install_local", m.installLocal),
		},
	}
}

type module struct {
	rt       *boot.Runtime
	proxyURL string
}

type installSpec struct {
	pkg          string
	cwd          string
	ldflags      string
	trimpath     bool
	conditionDir string
	requireDir   bool
}

func (m *module) install(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		packages *starlark.List
		cwd      string
		ldflags  = defaultLDFlags
		trimpath = true
	)
	if err := starlark.UnpackArgs(
		b.Name(), args, kwargs,
		"packages", &packages,
		"cwd?", &cwd,
		"ldflags?", &ldflags,
		"trimpath?", &trimpath,
	); err != nil {
		return nil, err
	}
	names, err := boot.StringList("packages", packages)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	for _, name := range names {
		if strings.HasPrefix(name, "-") {
			return nil, fmt.Errorf("%s: package %q cannot start with '-'", b.Name(), name)
		}
	}
	for _, name := range names {
		m.addInstallAction(thread, installSpec{
			pkg:      name,
			cwd:      cwd,
			ldflags:  ldflags,
			trimpath: trimpath,
		})
	}
	return starlark.None, nil
}

func (m *module) installLocal(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		pkg            string
		cwd            string
		fallbackLatest = true
		ldflags        = defaultLDFlags
		trimpath       = true
	)
	if err := starlark.UnpackArgs(
		b.Name(), args, kwargs,
		"package", &pkg,
		"cwd", &cwd,
		"fallback_latest?", &fallbackLatest,
		"ldflags?", &ldflags,
		"trimpath?", &trimpath,
	); err != nil {
		return nil, err
	}
	if strings.TrimSpace(pkg) == "" {
		return nil, fmt.Errorf("%s: package cannot be empty", b.Name())
	}
	if strings.HasPrefix(pkg, "-") {
		return nil, fmt.Errorf("%s: package %q cannot start with '-'", b.Name(), pkg)
	}
	if strings.TrimSpace(cwd) == "" {
		return nil, fmt.Errorf("%s: cwd cannot be empty", b.Name())
	}
	m.addInstallAction(thread, installSpec{
		pkg:          pkg,
		cwd:          cwd,
		ldflags:      ldflags,
		trimpath:     trimpath,
		conditionDir: cwd,
		requireDir:   true,
	})
	if fallbackLatest {
		m.addInstallAction(thread, installSpec{
			pkg:          pkg + "@latest",
			ldflags:      ldflags,
			trimpath:     trimpath,
			conditionDir: cwd,
		})
	}
	return starlark.None, nil
}

func (m *module) addInstallAction(thread *starlark.Thread, spec installSpec) {
	argv := []string{"go", "install"}
	if spec.ldflags != "" {
		argv = append(argv, "-ldflags="+spec.ldflags)
	}
	if spec.trimpath {
		argv = append(argv, "-trimpath")
	}
	argv = append(argv, "--", spec.pkg)

	var dir string
	summary := strings.Join(argv, " ")
	if spec.cwd != "" {
		dir = m.rt.ResolveTarget(spec.cwd)
		summary += " (cwd " + dir + ")"
	}

	boot.AddAction(thread, boot.Action{
		Title:   "go install " + binaryName(packagePath(spec.pkg)),
		Summary: summary,
		Apply: func(ctx context.Context, dryRun bool) (boot.Result, error) {
			if spec.conditionDir != "" {
				_, err := os.Stat(m.rt.ResolveTarget(spec.conditionDir))
				exists := err == nil
				if err != nil && !errors.Is(err, fs.ErrNotExist) {
					return "", err
				}
				if exists != spec.requireDir {
					return boot.ResultSkip, nil
				}
			}
			upToDate, err := m.installUpToDate(ctx, spec.pkg, dir)
			if err != nil {
				return "", err
			}
			if upToDate {
				return boot.ResultSkip, nil
			}
			if dryRun {
				return boot.ResultChange, nil
			}
			if err := boot.RunCommand(ctx, dir, argv...); err != nil {
				return "", err
			}
			return boot.ResultChange, nil
		},
	})
}

func (m *module) installUpToDate(ctx context.Context, pkg, dir string) (bool, error) {
	bin, err := binaryPath(ctx, pkg)
	if err != nil {
		return false, err
	}
	info, err := buildinfo.ReadFile(bin)
	if err != nil || info.Path != packagePath(pkg) {
		return false, nil
	}
	if dir != "" {
		return localUpToDate(ctx, dir, info), nil
	}
	return proxyUpToDate(ctx, m.proxyURL, pkg, info)
}

func binaryPath(ctx context.Context, pkg string) (string, error) {
	name := binaryName(packagePath(pkg))
	out, err := boot.CommandOutput(ctx, "", "go", "env", "GOBIN", "GOPATH", "GOEXE")
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	for len(lines) < 3 {
		lines = append(lines, "")
	}
	if lines[0] != "" {
		return filepath.Join(lines[0], name+lines[2]), nil
	}
	gopath, _, _ := strings.Cut(lines[1], string(os.PathListSeparator))
	if gopath == "" {
		return "", errors.New("go env GOPATH is empty")
	}
	return filepath.Join(gopath, "bin", name+lines[2]), nil
}

// binaryName matches `go install` naming: for paths ending in a major version
// suffix (/v2, /v3, ...), Go names the binary after the preceding path element.
func binaryName(pkgPath string) string {
	base := path.Base(pkgPath)
	if isMajorVersionSuffix(base) {
		parent := path.Base(path.Dir(pkgPath))
		if parent != "" && parent != "." && parent != "/" {
			return parent
		}
	}
	return base
}

func isMajorVersionSuffix(elem string) bool {
	if len(elem) < 2 || elem[0] != 'v' || elem[1] < '2' || elem[1] > '9' {
		return false
	}
	for i := 2; i < len(elem); i++ {
		if elem[i] < '0' || elem[i] > '9' {
			return false
		}
	}
	return true
}

func packagePath(pkg string) string {
	p, _, _ := strings.Cut(pkg, "@")
	return p
}

func buildSetting(info *buildinfo.BuildInfo, key string) string {
	for _, s := range info.Settings {
		if s.Key == key {
			return s.Value
		}
	}
	return ""
}

func localUpToDate(ctx context.Context, cwd string, info *buildinfo.BuildInfo) bool {
	head, err := commandText(ctx, cwd, "git", "rev-parse", "HEAD")
	if err != nil {
		return false
	}
	dirty, err := commandText(ctx, cwd, "git", "status", "--porcelain")
	if err != nil {
		return false
	}
	return buildSetting(info, "vcs.revision") == head && buildSetting(info, "vcs.modified") == "false" && dirty == ""
}

func proxyUpToDate(ctx context.Context, proxyURL, pkg string, info *buildinfo.BuildInfo) (bool, error) {
	if info.Main.Path == "" || info.Main.Version == "" {
		return false, nil
	}
	_, ver, hasVersion := strings.Cut(pkg, "@")
	if hasVersion && ver != "latest" {
		return info.Main.Version == ver, nil
	}
	latestVer, err := resolveLatestVersion(ctx, proxyURL, info.Main.Path)
	if err != nil {
		return false, err
	}
	return info.Main.Version == latestVer, nil
}

func resolveLatestVersion(ctx context.Context, proxyURL, modPath string) (string, error) {
	if proxyURL != "" && proxyURL != defaultProxyURL {
		info, err := latestModule(ctx, proxyURL, modPath)
		return info.Version, err
	}
	if out, err := boot.CommandOutput(ctx, "", "go", "env", "GOPROXY", "GONOPROXY", "GOPRIVATE"); err == nil {
		lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
		for len(lines) < 3 {
			lines = append(lines, "")
		}
		goproxy, gonoproxy, goprivate := lines[0], lines[1], lines[2]
		if modulepkg.MatchPrefixPatterns(gonoproxy, modPath) || modulepkg.MatchPrefixPatterns(goprivate, modPath) {
			return commandText(ctx, "", "go", "list", "-m", "-f", "{{.Version}}", "--", modPath+"@latest")
		}
		if first := firstHTTPProxy(goproxy); first != "" {
			info, err := latestModule(ctx, first, modPath)
			return info.Version, err
		}
		if goproxy != "" {
			return commandText(ctx, "", "go", "list", "-m", "-f", "{{.Version}}", "--", modPath+"@latest")
		}
	}
	info, err := latestModule(ctx, cmp.Or(proxyURL, defaultProxyURL), modPath)
	return info.Version, err
}

func firstHTTPProxy(goproxy string) string {
	for entry := range strings.FieldsFuncSeq(goproxy, func(r rune) bool { return r == ',' || r == '|' }) {
		entry = strings.TrimSpace(entry)
		if strings.HasPrefix(entry, "https://") || strings.HasPrefix(entry, "http://") {
			return entry
		}
		if entry == "direct" || entry == "off" {
			return ""
		}
	}
	return ""
}

type moduleInfo struct {
	Version string
}

func latestModule(ctx context.Context, proxyURL, modPath string) (moduleInfo, error) {
	escaped, err := modulepkg.EscapePath(modPath)
	if err != nil {
		return moduleInfo{}, err
	}
	info, err := request.Make[moduleInfo](ctx, request.Params{
		Method:           http.MethodGet,
		URL:              strings.TrimRight(proxyURL, "/") + "/" + escaped + "/@latest",
		MaxResponseBytes: 1 << 20,
		Headers: map[string]string{
			"User-Agent": version.UserAgent(),
		},
	})
	if err != nil {
		return moduleInfo{}, err
	}
	if info.Version == "" {
		return moduleInfo{}, fmt.Errorf("proxy returned no latest version for %s", modPath)
	}
	return info, nil
}

func commandText(ctx context.Context, dir string, argv ...string) (string, error) {
	out, err := boot.CommandOutput(ctx, dir, argv...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
