// © 2024 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	"go.astrophena.name/base/cli"
	"go.astrophena.name/base/logger"
	"go.astrophena.name/tools/internal/restrict"

	"github.com/landlock-lsm/go-landlock/landlock"
)

func main() { cli.Main(new(app)) }

type app struct {
	dry   bool
	sort  string
	start int
}

func (a *app) Flags(fs *flag.FlagSet) {
	fs.BoolVar(&a.dry, "dry", false, "Print what would be done, but don't rename files.")
	fs.StringVar(&a.sort, "sort", "name", "Sort files by `name, time, size or type`.")
	fs.IntVar(&a.start, "start", 1, "Start numbering files from this `number`.")
}

var errUnknownSortMode = errors.New("unknown sort mode")

func (a *app) Run(ctx context.Context) error {
	env := cli.GetEnv(ctx)

	if len(env.Args) != 1 {
		return fmt.Errorf("%w: exactly one directory argument is required", cli.ErrInvalidArgs)
	}
	switch a.sort {
	case "name", "time", "size", "type":
	default:
		return errUnknownSortMode
	}

	dir := env.Args[0]
	if realdir, err := filepath.EvalSymlinks(dir); err == nil {
		dir = realdir
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()

	restrict.DoUnlessTesting(ctx, landlock.RWDirs(dir))

	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	files := make([]fs.DirEntry, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			files = append(files, entry)
		}
	}

	switch a.sort {
	case "name":
		// ReadDir already sorts by name.
	case "time", "size":
		keys := make(map[string]int64, len(files))
		for _, f := range files {
			info, err := f.Info()
			if err != nil {
				return err
			}
			if a.sort == "time" {
				keys[f.Name()] = info.ModTime().UnixNano()
			} else {
				keys[f.Name()] = info.Size()
			}
		}
		slices.SortStableFunc(files, func(a, b fs.DirEntry) int {
			return cmp.Compare(keys[a.Name()], keys[b.Name()])
		})
	case "type":
		slices.SortStableFunc(files, func(a, b fs.DirEntry) int {
			return cmp.Compare(filepath.Ext(a.Name()), filepath.Ext(b.Name()))
		})
	}

	return a.rename(ctx, root, dir, entries, files)
}

func (a *app) rename(ctx context.Context, root *os.Root, dir string, entries, files []fs.DirEntry) error {
	var present map[string]bool
	if a.dry {
		present = make(map[string]bool, len(entries))
		for _, e := range entries {
			present[e.Name()] = true
		}
	}

	n := a.start
	for _, d := range files {
		var (
			ext        = filepath.Ext(d.Name())
			oldName    = d.Name()
			newName    = fmt.Sprintf("%d%s", n, ext)
			oldLogPath = filepath.Join(dir, oldName)
			newLogPath = filepath.Join(dir, newName)
		)

		if a.dry {
			if present[newName] {
				logger.Info(ctx, "file already exists, skipping", slog.String("path", newLogPath))
				n++
				continue
			}
			logger.Info(ctx, "would rename", slog.String("from", oldLogPath), slog.String("to", newLogPath))
			delete(present, oldName)
			present[newName] = true
			n++
			continue
		}

		switch _, err := root.Stat(newName); {
		case err == nil:
			logger.Info(ctx, "file already exists, skipping", slog.String("path", newLogPath))
			n++
			continue
		case !errors.Is(err, fs.ErrNotExist):
			return err
		}

		logger.Info(ctx, "renaming", slog.String("from", oldLogPath), slog.String("to", newLogPath))
		if err := root.Rename(oldName, newName); err != nil {
			return err
		}

		n++
	}
	return nil
}
