// © 2024 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"go.astrophena.name/base/cli"
	"go.astrophena.name/tools/internal/restrict"

	"github.com/landlock-lsm/go-landlock/landlock"
)

func main() { cli.Main(cli.AppFunc(run)) }

func run(ctx context.Context) error {
	env := cli.GetEnv(ctx)

	if len(env.Args) != 1 {
		return fmt.Errorf("%w: missing required argument 'dir'", cli.ErrInvalidArgs)
	}

	dir := env.Args[0]

	if realdir, err := filepath.EvalSymlinks(dir); err == nil {
		dir = realdir
	}

	restrict.DoUnlessTesting(ctx, landlock.RODirs(dir))

	dups, err := lookup(dir)
	if err != nil {
		return err
	}

	for _, d := range dups {
		fmt.Fprintf(env.Stderr, "Duplicate file %s of %s.\n", d.cur, d.prev)
	}

	return nil
}

type dup struct {
	cur, prev string
}

func lookup(dir string) ([]dup, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	type candidate struct {
		rel  string
		size int64
	}
	var (
		candidates []candidate
		sizeCounts = make(map[int64]int)
	)
	if err := fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		size := info.Size()
		candidates = append(candidates, candidate{
			rel:  filepath.FromSlash(path),
			size: size,
		})
		sizeCounts[size]++
		return nil
	}); err != nil {
		return nil, err
	}

	var (
		dups   []dup
		hashes = make(map[[sha256.Size]byte]string)
	)
	for _, c := range candidates {
		if sizeCounts[c.size] < 2 {
			continue
		}
		sum, err := hashFile(root, c.rel)
		if err != nil {
			return nil, err
		}
		if prev, ok := hashes[sum]; ok {
			dups = append(dups, dup{
				cur:  c.rel,
				prev: prev,
			})
			continue
		}
		hashes[sum] = c.rel
	}

	return dups, nil
}

func hashFile(root *os.Root, rel string) ([sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	f, err := root.Open(rel)
	if err != nil {
		return sum, err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return sum, err
	}
	h.Sum(sum[:0])
	return sum, nil
}
