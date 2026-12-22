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
	"io"
	"os"
	"syscall"
	"text/template"

	"go.astrophena.name/base/cli"
	"go.astrophena.name/tools/internal/restrict"

	"github.com/landlock-lsm/go-landlock/landlock"
	"github.com/tobischo/gokeepasslib/v3"
	"golang.org/x/term"
)

func main() { cli.Main(new(app)) }

var (
	errInvalidFormat = errors.New("invalid format")
	errNotFound      = errors.New("not found")
	errFailOpen      = errors.New("failed to open")
)

type app struct {
	format string
	list   bool
}

func (a *app) Flags(fs *flag.FlagSet) {
	fs.StringVar(&a.format, "f", "{{ .GetPassword }}", "Format Go `template`.")
	fs.BoolVar(&a.list, "l", false, "List all entries.")
}

func (a *app) Run(ctx context.Context) error {
	env := cli.GetEnv(ctx)

	tmpl, err := template.New("main").Parse(a.format)
	if err != nil {
		return fmt.Errorf("%w: %v", errInvalidFormat, err)
	}

	if a.list {
		if len(env.Args) != 1 {
			return fmt.Errorf("%w: expected 1 argument 'file'", cli.ErrInvalidArgs)
		}
	} else if len(env.Args) != 2 {
		return fmt.Errorf("%w: expected 2 arguments 'file' and 'entry'", cli.ErrInvalidArgs)
	}

	file := env.Args[0]

	restrict.DoUnlessTesting(ctx, landlock.ROFiles(file))

	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()

	password := env.Getenv("KP_PASSWORD")
	if password == "" {
		password, err = ask(file, env.Stderr)
		if err != nil {
			return err
		}
	}

	db, err := open(f, password)
	if err != nil {
		return fmt.Errorf("%w: %v", errFailOpen, err)
	}
	if db.Content == nil || db.Content.Root == nil {
		return fmt.Errorf("%w: database has no root group", errFailOpen)
	}

	if a.list {
		for _, g := range db.Content.Root.Groups {
			if err := listEntries(g, tmpl, env.Stdout); err != nil {
				return err
			}
		}
		return nil
	}

	title := env.Args[1]
	for _, g := range db.Content.Root.Groups {
		if e := findEntry(g, title); e != nil {
			return printEntry(tmpl, e, env.Stdout)
		}
	}
	return fmt.Errorf("entry %q %w", title, errNotFound)
}

func listEntries(g gokeepasslib.Group, tmpl *template.Template, stdout io.Writer) error {
	for i := range g.Entries {
		if err := printEntry(tmpl, &g.Entries[i], stdout); err != nil {
			return err
		}
	}
	for _, sg := range g.Groups {
		if err := listEntries(sg, tmpl, stdout); err != nil {
			return err
		}
	}
	return nil
}

func printEntry(tmpl *template.Template, e *gokeepasslib.Entry, stdout io.Writer) error {
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, e); err != nil {
		return err
	}
	buf.WriteByte('\n')
	_, err := buf.WriteTo(stdout)
	return err
}

func open(r io.Reader, password string) (*gokeepasslib.Database, error) {
	db := gokeepasslib.NewDatabase()
	db.Credentials = gokeepasslib.NewPasswordCredentials(password)
	if err := gokeepasslib.NewDecoder(r).Decode(db); err != nil {
		return nil, err
	}
	if err := db.UnlockProtectedEntries(); err != nil {
		return nil, err
	}
	return db, nil
}

func findEntry(g gokeepasslib.Group, title string) *gokeepasslib.Entry {
	for i := range g.Entries {
		if g.Entries[i].GetTitle() == title {
			return &g.Entries[i]
		}
	}
	for _, sg := range g.Groups {
		if e := findEntry(sg, title); e != nil {
			return e
		}
	}
	return nil
}

func ask(file string, stderr io.Writer) (string, error) {
	fmt.Fprintf(stderr, "Password for %s (will not be visible on the screen): ", file)
	b, err := term.ReadPassword(int(syscall.Stdin))
	if err != nil {
		return "", err
	}
	fmt.Fprintln(stderr)
	return string(b), nil
}
