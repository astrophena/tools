// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"go.astrophena.name/base/cli"
	"go.astrophena.name/base/filelock"
	boot "go.astrophena.name/tools/cmd/boot/internal"
	"go.astrophena.name/tools/cmd/boot/internal/env"
	"go.astrophena.name/tools/cmd/boot/internal/fetch"
	"go.astrophena.name/tools/cmd/boot/internal/flatpak"
	"go.astrophena.name/tools/cmd/boot/internal/fs"
	"go.astrophena.name/tools/cmd/boot/internal/git"
	"go.astrophena.name/tools/cmd/boot/internal/golang"
	"go.astrophena.name/tools/cmd/boot/internal/news"
	"go.astrophena.name/tools/cmd/boot/internal/packages"
	"go.astrophena.name/tools/cmd/boot/internal/program"
	"go.astrophena.name/tools/cmd/boot/internal/rescue"
	"go.astrophena.name/tools/cmd/boot/internal/ssh"
	"go.astrophena.name/tools/cmd/boot/internal/systemd"

	"go.starlark.net/starlarkstruct"
	"golang.org/x/term"
)

const defaultEntry = "BOOT.star"

func main() { cli.Main(new(app)) }

type app struct {
	options
	flags *flag.FlagSet
	only  multiFlag
	skip  multiFlag
	tags  multiFlag
}

func (a *app) Flags(fs *flag.FlagSet) {
	a.flags = fs
	a.concurrency = 1
	fs.StringVar(&a.workspace, "C", ".", "Run as if boot was started in `dir`.")
	fs.StringVar(&a.entry, "f", defaultEntry, "Recipe entrypoint `file`.")
	fs.BoolVar(&a.failFast, "fail-fast", false, "Stop on the first failed task.")
	fs.BoolVar(&a.verbose, "verbose", false, "Print detailed action output when applying changes.")
	fs.BoolVar(&a.json, "json", false, "Print machine-readable JSON output.")
	fs.Var(&a.only, "only", "Run only the specified task ID. May be repeated.")
	fs.Var(&a.skip, "skip", "Skip the specified task ID. May be repeated.")
	fs.Var(&a.tags, "tag", "Run tasks with the specified tag. May be repeated.")
	fs.Func("j", "Number of tasks and eligible actions to run in parallel (default 1).", func(value string) error {
		n, err := strconv.Atoi(value)
		if err != nil {
			return err
		}
		if n < 1 {
			return errors.New("must be at least 1")
		}
		a.concurrency = n
		return nil
	})
}

func (a *app) Run(ctx context.Context) (err error) {
	defer func() {
		if errors.Is(ctx.Err(), context.Canceled) {
			err = errors.New("interrupted")
		}
	}()

	env := cli.GetEnv(ctx)
	if len(env.Args) != 1 {
		return fmt.Errorf("%w: command is required\nusage: boot [flags...] <list|plan|apply>\nrun 'boot -help' for details", cli.ErrInvalidArgs)
	}

	command := env.Args[0]
	if err := a.loadOptions(ctx, env); err != nil {
		return fmt.Errorf("%w: %v", cli.ErrInvalidArgs, err)
	}

	engine, err := a.engine(env)
	if err != nil {
		return err
	}
	if err := engine.Load(ctx); err != nil {
		return fmt.Errorf("%w: %v", cli.ErrInvalidArgs, err)
	}

	selection := boot.Selection{
		Only: a.only,
		Skip: a.skip,
		Tags: a.tags,
	}
	opts := boot.RunOptions{
		FailFast:    a.failFast,
		Interactive: interactive(env) && !a.json,
		Concurrency: a.concurrency,
		Color:       env.Getenv("NO_COLOR") == "",
		Verbose:     a.verbose,
		JSON:        a.json,
	}
	switch command {
	case "list":
		return engine.List(env.Stdout, selection)
	case "plan", "check":
		opts.DryRun = true
	case "apply":
		lock, err := acquireLock(rootLockPath(env, engine.Runtime.Root))
		if err != nil {
			return err
		}
		defer lock.Close()
	default:
		return fmt.Errorf("%w: no such command %q", cli.ErrInvalidArgs, command)
	}
	return engine.Run(ctx, env.Stdout, selection, opts)
}

func rootLockPath(env *cli.Env, root string) string {
	sum := sha256.Sum256([]byte(root))
	name := "boot-" + hex.EncodeToString(sum[:8]) + ".lock"
	if dir := env.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		return filepath.Join(expandHome(env, dir), "boot", name)
	}
	if dir := env.Getenv("XDG_STATE_HOME"); dir != "" {
		return filepath.Join(expandHome(env, dir), "boot", name)
	}
	if home, err := homeDir(env); err == nil && home != "" {
		return filepath.Join(home, ".local", "state", "boot", name)
	}
	return filepath.Join(os.TempDir(), name)
}

func acquireLock(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	lock, err := filelock.Acquire(path)
	if err == nil {
		return lock, nil
	}
	if errors.Is(err, filelock.ErrLocked) {
		return nil, errors.New("another boot apply is already running for this recipe")
	}
	return nil, err
}

func interactive(env *cli.Env) bool {
	if env.Getenv("CI") == "true" {
		return false
	}
	in, inOK := env.Stdin.(*os.File)
	out, outOK := env.Stdout.(*os.File)
	return inOK && outOK && term.IsTerminal(int(in.Fd())) && term.IsTerminal(int(out.Fd()))
}

func (a *app) loadOptions(ctx context.Context, env *cli.Env) error {
	cfg := a.options
	if err := loadConfig(ctx, env, &cfg); err != nil {
		return err
	}

	a.flags.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "C":
			cfg.workspace = a.workspace
		case "f":
			cfg.entry = a.entry
		case "j":
			cfg.concurrency = a.concurrency
		case "fail-fast":
			cfg.failFast = a.failFast
		case "verbose":
			cfg.verbose = a.verbose
		case "json":
			cfg.json = a.json
		}
	})
	cfg.workspace = expandHome(env, cfg.workspace)
	a.options = cfg
	return nil
}

func (a *app) engine(cliEnv *cli.Env) (*boot.Engine, error) {
	root, err := filepath.Abs(a.workspace)
	if err != nil {
		return nil, err
	}

	home, err := homeDir(cliEnv)
	if err != nil {
		return nil, err
	}

	rt := &boot.Runtime{
		Root:        root,
		Home:        home,
		Getenv:      cliEnv.Getenv,
		Stdin:       cliEnv.Stdin,
		Stdout:      cliEnv.Stdout,
		Interactive: interactive(cliEnv) && !a.json,
		Color:       cliEnv.Getenv("NO_COLOR") == "",
	}

	return &boot.Engine{
		Runtime: rt,
		Entry:   a.entry,
		Modules: []*starlarkstruct.Module{
			env.Module(rt),
			fetch.Module(rt),
			flatpak.Module(rt),
			fs.Module(rt),
			news.Module(rt),
			packages.Module(rt),
			packages.PacmanModule(rt),
			program.Module(rt),
			git.Module(rt),
			golang.Module(rt),
			rescue.Module(rt),
			ssh.Module(rt),
			systemd.Module(rt),
		},
	}, nil
}

type multiFlag []string

func (f *multiFlag) String() string { return strings.Join(*f, ",") }

func (f *multiFlag) Set(value string) error {
	*f = append(*f, value)
	return nil
}
