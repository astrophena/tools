// © 2024 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"text/template"

	"go.astrophena.name/base/cli"
	"go.astrophena.name/base/logger"
	"go.astrophena.name/tools/internal/restrict"

	"github.com/dhowden/tag"
	"github.com/landlock-lsm/go-landlock/landlock"
)

func main() { cli.Main(new(app)) }

var errInvalidFormat = errors.New("invalid format")

type app struct {
	dry     bool
	format  string
	verbose bool
}

func (a *app) Flags(fs *flag.FlagSet) {
	fs.BoolVar(&a.dry, "dry", false, "Print the renaming operations without actually renaming files.")
	fs.StringVar(&a.format, "format", "{{ track . }}. {{ .Title }}", "Go `template` to format the filename.\n"+
		"See https://pkg.go.dev/github.com/dhowden/tag#Metadata for available fields.")
	fs.BoolVar(&a.verbose, "verbose", false, "Print all log messages, including those for files that are not renamed.")
}

func (a *app) Run(ctx context.Context) error {
	tmpl, err := template.New("main").Funcs(template.FuncMap{
		"track": func(m tag.Metadata) int {
			num, _ := m.Track()
			return num
		},
	}).Parse(a.format)
	if err != nil {
		return fmt.Errorf("%w: %v", errInvalidFormat, err)
	}

	env := cli.GetEnv(ctx)

	if len(env.Args) != 1 {
		return fmt.Errorf("%w: missing required argument 'dir'", cli.ErrInvalidArgs)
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

	vlog := func(msg string, attrs ...slog.Attr) {
		if a.dry || a.verbose {
			logger.Info(ctx, msg, attrs...)
		}
	}

	stripSlashes := strings.NewReplacer("/", "", "\\", "")
	// In a dry run, remember both occupied destinations and freed sources.
	// Names absent from the map still have their original filesystem state.
	planned := make(map[string]bool)
	var processed, existing, renamed int

	if err := fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}

		rel := filepath.FromSlash(path)
		f, err := root.Open(rel)
		if err != nil {
			return err
		}

		if format, typ, _ := tag.Identify(f); typ == "" || format == "" {
			f.Close()
			return nil
		}

		m, err := tag.ReadFrom(f)
		f.Close()
		if err != nil {
			return fmt.Errorf("read tags from %q: %w", path, err)
		}

		processed++

		var buf bytes.Buffer
		if err := tmpl.Execute(&buf, m); err != nil {
			return err
		}
		name := stripSlashes.Replace(buf.String())
		dest := filepath.Join(filepath.Dir(rel), name+filepath.Ext(rel))

		if rel == dest {
			vlog("already exists, no need to rename", slog.String("path", path))
			existing++
			return nil
		}
		occupied, known := planned[dest]
		if !known {
			switch _, err := root.Lstat(dest); {
			case err == nil:
				occupied = true
			case !errors.Is(err, fs.ErrNotExist):
				return err
			}
		}
		if occupied {
			logger.Warn(ctx, "destination already exists, skipping", slog.String("from", path), slog.String("to", dest))
			existing++
			return nil
		}

		logMsg := "renaming"
		if a.dry {
			logMsg = "would rename"
		}
		vlog(logMsg, slog.String("from", path), slog.String("to", dest))
		if !a.dry {
			if err := root.Rename(rel, dest); err != nil {
				return err
			}
		} else {
			planned[rel] = false
			planned[dest] = true
		}
		renamed++

		return nil
	}); err != nil {
		return err
	}

	msg := "finished"
	if a.dry {
		msg += " dry run"
	}
	logger.Info(ctx, msg, slog.Int("processed", processed), slog.Int("renamed", renamed), slog.Int("existing", existing))

	return nil
}
