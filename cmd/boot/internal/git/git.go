// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

// Package git implements the Starlark git module.
package git

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	boot "go.astrophena.name/tools/cmd/boot/internal"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

// Module returns the Starlark git module.
func Module(rt *boot.Runtime) *starlarkstruct.Module {
	m := &module{
		rt: rt,
	}
	return &starlarkstruct.Module{
		Name: "git",
		Members: starlark.StringDict{
			"clone": boot.TaskBuiltin("git.clone", m.clone),
			"pull":  boot.TaskBuiltin("git.pull", m.pull),
			"sync":  boot.TaskBuiltin("git.sync", m.sync),
		},
	}
}

type module struct {
	rt *boot.Runtime

	mu    sync.Mutex
	repos map[string]*sync.Mutex
}

func (m *module) lockRepo(dst string) func() {
	dst = filepath.Clean(dst)
	m.mu.Lock()
	if m.repos == nil {
		m.repos = make(map[string]*sync.Mutex)
	}
	lock := m.repos[dst]
	if lock == nil {
		lock = new(sync.Mutex)
		m.repos[dst] = lock
	}
	m.mu.Unlock()

	lock.Lock()
	return lock.Unlock
}

func (m *module) sync(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	return m.cloneOrSync(thread, b, args, kwargs, "sync")
}

func (m *module) clone(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	return m.cloneOrSync(thread, b, args, kwargs, "clone")
}

func (m *module) pull(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var dest string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "dest", &dest); err != nil {
		return nil, err
	}

	dst := m.rt.ResolveTarget(dest)

	boot.AddAction(thread, boot.Action{
		Title:      "git pull " + filepath.Base(dst),
		Summary:    "git pull " + dst,
		Concurrent: true,
		Apply: func(ctx context.Context, dryRun bool) (boot.Result, error) {
			unlock := m.lockRepo(dst)
			defer unlock()

			if _, err := os.Stat(filepath.Join(dst, ".git")); errors.Is(err, fs.ErrNotExist) {
				return "", fmt.Errorf("not a git repository: %s", dst)
			} else if err != nil {
				return "", err
			}

			return updateRepository(ctx, dst, "", dryRun)
		},
	})

	return starlark.None, nil
}

func (m *module) cloneOrSync(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple, verb string) (starlark.Value, error) {
	var (
		url      string
		dest     string
		revision string
	)
	if err := starlark.UnpackArgs(
		b.Name(), args, kwargs,
		"url", &url,
		"dest", &dest,
		"revision?", &revision,
	); err != nil {
		return nil, err
	}

	if strings.HasPrefix(url, "-") {
		return nil, fmt.Errorf("%s: url %q cannot start with '-'", b.Name(), url)
	}
	if strings.HasPrefix(revision, "-") {
		return nil, fmt.Errorf("%s: revision %q cannot start with '-'", b.Name(), revision)
	}

	dst := m.rt.ResolveTarget(dest)
	command := "git " + verb
	summary := fmt.Sprintf("%s %s to %s", command, url, dst)
	if revision != "" {
		summary += " at " + revision
	}

	boot.AddAction(thread, boot.Action{
		Title:      command + " " + filepath.Base(dst),
		Summary:    summary,
		Concurrent: true,
		Apply: func(ctx context.Context, dryRun bool) (boot.Result, error) {
			unlock := m.lockRepo(dst)
			defer unlock()

			if _, err := os.Stat(filepath.Join(dst, ".git")); err == nil {
				if verb == "clone" && revision == "" {
					return boot.ResultSkip, nil
				}
				return updateRepository(ctx, dst, revision, dryRun)
			} else if !errors.Is(err, fs.ErrNotExist) {
				return "", err
			}

			if dryRun {
				return boot.ResultChange, nil
			}

			if err := cloneRepository(ctx, url, dst, revision); err != nil {
				return "", err
			}

			return boot.ResultChange, nil
		},
	})

	return starlark.None, nil
}

func updateRepository(ctx context.Context, dst, revision string, dryRun bool) (boot.Result, error) {
	dirty, err := isDirty(ctx, dst)
	if err != nil {
		return "", err
	}
	if dirty {
		boot.Warn(ctx, fmt.Sprintf("repository %s is dirty", dst))
		return boot.ResultSkip, nil
	}
	if revision != "" {
		return syncRevision(ctx, dst, revision, dryRun)
	}
	remote, ok := upstreamRemote(ctx, dst)
	if !ok {
		return boot.ResultSkip, nil
	}
	if dryRun {
		behind, err := behindUpstream(ctx, dst)
		if err != nil {
			return "", err
		}
		if !behind {
			return boot.ResultSkip, nil
		}
		return boot.ResultChange, nil
	}
	return fastForward(ctx, dst, remote)
}

func runGit(ctx context.Context, dst string, args ...string) error {
	return boot.RunCommand(ctx, "", append([]string{"git", "-C", dst}, args...)...)
}

func upstreamRemote(ctx context.Context, dst string) (string, bool) {
	out, err := boot.CommandOutput(ctx, "", "git", "-C", dst, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{u}")
	if err != nil {
		return "", false
	}
	remote, _, ok := strings.Cut(strings.TrimSpace(string(out)), "/")
	if !ok || remote == "" {
		return "origin", true
	}
	return remote, true
}

func behindUpstream(ctx context.Context, dst string) (bool, error) {
	out, err := boot.CommandOutput(ctx, "", "git", "-C", dst, "rev-list", "--count", "HEAD..@{u}")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(out)) != "0", nil
}

func fastForward(ctx context.Context, dst, remote string) (boot.Result, error) {
	if err := runGit(ctx, dst, "fetch", "--prune", "--", remote); err != nil {
		return "", err
	}

	behind, err := behindUpstream(ctx, dst)
	if err != nil {
		return "", err
	}
	if !behind {
		return boot.ResultSkip, nil
	}

	if err := runGit(ctx, dst, "pull", "--ff-only"); err != nil {
		return "", err
	}

	return boot.ResultChange, nil
}

func gitRevision(ctx context.Context, dst, rev string) (string, error) {
	out, err := boot.CommandOutput(ctx, "", "git", "-C", dst, "rev-parse", "--verify", "--end-of-options", rev)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func cloneRepository(ctx context.Context, url, dst, revision string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if err := boot.RunCommand(ctx, "", "git", "clone", "--", url, dst); err != nil {
		return err
	}
	if revision == "" {
		return nil
	}
	return runGit(ctx, dst, "checkout", "--detach", revision)
}

func isDirty(ctx context.Context, dst string) (bool, error) {
	out, err := boot.CommandOutput(ctx, "", "git", "-C", dst, "status", "--porcelain")
	if err != nil {
		return false, err
	}
	return len(out) > 0, nil
}

func isCommitHash(rev string) bool {
	if len(rev) != 40 && len(rev) != 64 {
		return false
	}
	for i := range rev {
		c := rev[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func syncRevision(ctx context.Context, dst, revision string, dryRun bool) (boot.Result, error) {
	current, err := gitRevision(ctx, dst, "HEAD")
	if err != nil {
		return "", err
	}
	if dryRun || isCommitHash(revision) {
		resolved, err := gitRevision(ctx, dst, revision+"^{commit}")
		if err == nil && current == resolved {
			return boot.ResultSkip, nil
		}
		if dryRun {
			return boot.ResultChange, nil
		}
	}
	if err := runGit(ctx, dst, "fetch", "--tags", "--prune", "origin"); err != nil {
		return "", err
	}
	resolved, err := gitRevision(ctx, dst, revision+"^{commit}")
	if err != nil {
		return "", err
	}
	if current == resolved {
		return boot.ResultSkip, nil
	}
	if err := runGit(ctx, dst, "checkout", "--detach", resolved); err != nil {
		return "", err
	}
	return boot.ResultChange, nil
}
