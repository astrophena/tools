// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

// Package fs implements the Starlark fs module.
package fs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	boot "go.astrophena.name/tools/cmd/boot/internal"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

// Module returns the Starlark fs module.
func Module(rt *boot.Runtime) *starlarkstruct.Module {
	m := &module{
		rt: rt,
	}
	return &starlarkstruct.Module{
		Name: "fs",
		Members: starlark.StringDict{
			"chmod":     boot.TaskBuiltin("fs.chmod", m.chmod),
			"dir":       boot.TaskBuiltin("fs.dir", m.dir),
			"symlink":   boot.TaskBuiltin("fs.symlink", m.symlink),
			"file":      boot.TaskBuiltin("fs.file", m.file),
			"newer":     starlark.NewBuiltin("fs.newer", m.newer),
			"remove":    boot.TaskBuiltin("fs.remove", m.remove),
			"sha256":    starlark.NewBuiltin("fs.sha256", m.sha256),
			"sync_tree": boot.TaskBuiltin("fs.sync_tree", m.syncTree),
			"template":  boot.TaskBuiltin("fs.template", m.template),
		},
	}
}

type module struct {
	rt *boot.Runtime
}

const modeMask = os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky

func (m *module) chmod(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		path string
		mode int
	)
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "path", &path, "mode", &mode); err != nil {
		return nil, err
	}
	abs := m.rt.ResolveTarget(path)
	targetMode, err := boot.FileMode("mode", mode)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	boot.AddAction(thread, boot.Action{
		Title:   "chmod " + filepath.Base(abs),
		Summary: fmt.Sprintf("chmod %04o %s", mode, abs),
		Apply: func(_ context.Context, dryRun bool) (boot.Result, error) {
			info, err := os.Stat(abs)
			if err != nil {
				return "", err
			}
			if info.Mode()&modeMask == targetMode {
				return boot.ResultSkip, nil
			}
			if dryRun {
				return boot.ResultChange, nil
			}
			if err := os.Chmod(abs, targetMode); err != nil {
				return "", err
			}
			return boot.ResultChange, nil
		},
	})
	return starlark.None, nil
}

func (m *module) remove(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var path string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "path", &path); err != nil {
		return nil, err
	}
	abs := m.rt.ResolveTarget(path)
	boot.AddAction(thread, boot.Action{
		Title:   "remove " + filepath.Base(abs),
		Summary: "remove " + abs,
		Apply: func(_ context.Context, dryRun bool) (boot.Result, error) {
			_, err := os.Lstat(abs)
			if errors.Is(err, fs.ErrNotExist) {
				return boot.ResultSkip, nil
			}
			if err != nil {
				return "", err
			}
			if dryRun {
				return boot.ResultChange, nil
			}
			if err := os.RemoveAll(abs); err != nil {
				return "", err
			}
			return boot.ResultChange, nil
		},
	})
	return starlark.None, nil
}

func (m *module) syncTree(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		source       string
		target       string
		owner        string
		group        string
		sudo         bool
		onlyIfExists bool
	)
	if err := starlark.UnpackArgs(
		b.Name(), args, kwargs,
		"source", &source,
		"target", &target,
		"owner?", &owner,
		"group?", &group,
		"sudo?", &sudo,
		"only_if_exists?", &onlyIfExists,
	); err != nil {
		return nil, err
	}

	src := m.rt.ResolveSource(source)
	dst := m.rt.ResolveTarget(target)
	summary := fmt.Sprintf("sync tree %s to %s", src, dst)
	if owner != "" || group != "" {
		summary += fmt.Sprintf(" (owner %s:%s)", owner, group)
	}

	boot.AddAction(thread, boot.Action{
		Title:        "rsync " + filepath.Base(dst),
		Summary:      summary,
		RequiresSudo: sudo,
		Apply: func(ctx context.Context, dryRun bool) (boot.Result, error) {
			if _, err := os.Stat(src); errors.Is(err, fs.ErrNotExist) && onlyIfExists {
				return boot.ResultSkip, nil
			} else if err != nil {
				return "", err
			}
			if dryRun && sudo && m.rt.NeedsSudo() {
				return boot.ResultChange, nil
			}

			out, err := boot.CommandOutput(ctx, "", rsyncArgv(m.rt, sudo, true, owner, group, src, dst)...)
			if err != nil {
				return "", err
			}
			if len(bytes.TrimSpace(out)) == 0 {
				return boot.ResultSkip, nil
			}
			if dryRun {
				return boot.ResultChange, nil
			}
			if err := boot.RunCommand(ctx, "", rsyncArgv(m.rt, sudo, false, owner, group, src, dst)...); err != nil {
				return "", err
			}
			return boot.ResultChange, nil
		},
	})
	return starlark.None, nil
}

func rsyncArgv(rt *boot.Runtime, sudo, dryRun bool, owner, group, src, dst string) []string {
	// Omit directory mtimes so unrelated file churn in target directories does
	// not trigger false changes.
	flags := "-a"
	if dryRun {
		flags = "-ani"
	}
	argv := []string{"rsync", flags, "--omit-dir-times"}
	if owner != "" || group != "" {
		argv = append(argv, "--chown="+owner+":"+group)
	}
	argv = append(argv, "--", withTrailingSeparator(src), withTrailingSeparator(dst))
	if sudo {
		argv = rt.SudoArgv(argv...)
	}
	return argv
}

func withTrailingSeparator(path string) string {
	if strings.HasSuffix(path, string(os.PathSeparator)) {
		return path
	}
	return path + string(os.PathSeparator)
}

func (m *module) file(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		path    string
		content string
		mode    = 0o644
	)
	if err := starlark.UnpackArgs(
		b.Name(), args, kwargs,
		"path", &path,
		"content", &content,
		"mode?", &mode,
	); err != nil {
		return nil, err
	}
	fileMode, err := boot.FileMode("mode", mode)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	m.addFile(thread, path, content, fileMode)
	return starlark.None, nil
}

func (m *module) addFile(thread *starlark.Thread, path, content string, mode os.FileMode) {
	abs := m.rt.ResolveTarget(path)
	boot.AddAction(thread, boot.Action{
		Title:   "write " + filepath.Base(abs),
		Summary: "file " + abs,
		Apply: func(_ context.Context, dryRun bool) (boot.Result, error) {
			// Update a symlink's referent, not the directory entry holding the link.
			target := abs
			info, err := os.Lstat(abs)
			if err == nil && info.Mode()&os.ModeSymlink != 0 {
				target, err = filepath.EvalSymlinks(abs)
				if err != nil {
					return "", fmt.Errorf("resolve symlink %s: %w", abs, err)
				}
				info, err = os.Stat(target)
			}
			if err == nil {
				if info.IsDir() {
					return "", errors.New("exists and is a directory")
				}
				got, err := os.ReadFile(target)
				if err != nil {
					return "", err
				}
				if string(got) == content && info.Mode()&modeMask == mode {
					return boot.ResultSkip, nil
				}
			} else if !errors.Is(err, fs.ErrNotExist) {
				return "", err
			}

			if dryRun {
				return boot.ResultChange, nil
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return "", err
			}
			if err := boot.WriteFileAtomic(target, []byte(content), mode); err != nil {
				return "", err
			}
			return boot.ResultChange, nil
		},
	})
}

func (m *module) template(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		path   string
		text   string
		values *starlark.Dict
		mode   = 0o644
	)
	if err := starlark.UnpackArgs(
		b.Name(), args, kwargs,
		"path", &path,
		"template", &text,
		"values", &values,
		"mode?", &mode,
	); err != nil {
		return nil, err
	}
	fileMode, err := boot.FileMode("mode", mode)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	content, err := renderTemplate(text, values)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	m.addFile(thread, path, content, fileMode)
	return starlark.None, nil
}

func renderTemplate(text string, values *starlark.Dict) (string, error) {
	pairs := make([]string, 0, values.Len()*2)
	for _, key := range values.Keys() {
		name, ok := starlark.AsString(key)
		if !ok {
			return "", fmt.Errorf("template value key %s is not a string", key)
		}
		value, _, _ := values.Get(key)
		replacement, ok := starlark.AsString(value)
		if !ok {
			replacement = value.String()
		}
		pairs = append(pairs, "{{"+name+"}}", replacement)
	}
	return strings.NewReplacer(pairs...).Replace(text), nil
}

func (m *module) sha256(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var path string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "path", &path); err != nil {
		return nil, err
	}
	sum, err := boot.FileSHA256(m.rt.ResolveTarget(path))
	if err != nil {
		return nil, err
	}
	return starlark.String(sum), nil
}

func (m *module) newer(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var source, target string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "source", &source, "target", &target); err != nil {
		return nil, err
	}
	src, err := os.Stat(m.rt.ResolveTarget(source))
	if err != nil {
		return nil, err
	}
	dst, err := os.Stat(m.rt.ResolveTarget(target))
	if errors.Is(err, fs.ErrNotExist) {
		return starlark.True, nil
	}
	if err != nil {
		return nil, err
	}
	return starlark.Bool(src.ModTime().After(dst.ModTime())), nil
}

func (m *module) dir(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var path string
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "path", &path); err != nil {
		return nil, err
	}
	abs := m.rt.ResolveTarget(path)
	boot.AddAction(thread, boot.Action{
		Title:   "mkdir " + filepath.Base(abs),
		Summary: "dir " + abs,
		Apply: func(_ context.Context, dryRun bool) (boot.Result, error) {
			info, err := os.Stat(abs)
			switch {
			case err == nil && info.IsDir():
				return boot.ResultSkip, nil
			case err == nil:
				return "", errors.New("exists and is not a directory")
			case !errors.Is(err, fs.ErrNotExist):
				return "", err
			case dryRun:
				return boot.ResultChange, nil
			default:
				if err := os.MkdirAll(abs, 0o755); err != nil {
					return "", err
				}
				return boot.ResultChange, nil
			}
		},
	})
	return starlark.None, nil
}

func (m *module) symlink(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		source string
		target string
		backup bool
	)
	if err := starlark.UnpackArgs(
		b.Name(), args, kwargs,
		"source", &source,
		"target", &target,
		"backup?", &backup,
	); err != nil {
		return nil, err
	}
	src := m.rt.ResolveSource(source)
	dst := m.rt.ResolveTarget(target)

	boot.AddAction(thread, boot.Action{
		Title:   "link " + filepath.Base(dst),
		Summary: fmt.Sprintf("symlink %s -> %s", dst, src),
		Apply: func(_ context.Context, dryRun bool) (boot.Result, error) {
			info, err := os.Lstat(dst)
			if errors.Is(err, fs.ErrNotExist) {
				info = nil
			} else if err != nil {
				return "", err
			}
			if info != nil && info.Mode()&os.ModeSymlink != 0 {
				link, err := os.Readlink(dst)
				if err != nil {
					return "", err
				}
				if link == src {
					return boot.ResultSkip, nil
				}
			}

			if dryRun {
				return boot.ResultChange, nil
			}
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return "", err
			}
			if !backup && (info == nil || !info.IsDir()) {
				if err := replaceSymlinkAtomic(src, dst); err != nil {
					return "", err
				}
				return boot.ResultChange, nil
			}
			backupDst, err := replacePath(dst, backup)
			if err != nil {
				return "", err
			}
			if err := os.Symlink(src, dst); err != nil {
				if backupDst != "" {
					_ = os.Rename(backupDst, dst)
				}
				return "", err
			}
			return boot.ResultChange, nil
		},
	})
	return starlark.None, nil
}

func replaceSymlinkAtomic(src, dst string) error {
	tmp, err := os.CreateTemp(filepath.Dir(dst), "."+filepath.Base(dst)+".link-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	tmp.Close()
	if err := os.Remove(tmpPath); err != nil {
		return err
	}
	if err := os.Symlink(src, tmpPath); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		os.Remove(tmpPath)
		return err
	}
	return nil
}

func replacePath(path string, backup bool) (string, error) {
	if !backup {
		return "", os.RemoveAll(path)
	}
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	dst, err := backupPath(path)
	if err != nil {
		return "", err
	}
	if err := os.Rename(path, dst); err != nil {
		return "", err
	}
	return dst, nil
}

func backupPath(path string) (string, error) {
	stamp := time.Now().UTC().Format("20060102T150405Z")
	candidate := path + ".backup-" + stamp
	for i := 2; ; i++ {
		_, err := os.Lstat(candidate)
		if errors.Is(err, fs.ErrNotExist) {
			return candidate, nil
		}
		if err != nil {
			return "", err
		}
		candidate = fmt.Sprintf("%s.backup-%s-%d", path, stamp, i)
	}
}
