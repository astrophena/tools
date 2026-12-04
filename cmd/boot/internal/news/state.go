// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package news

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	boot "go.astrophena.name/tools/cmd/boot/internal"

	"crawshaw.dev/jsonfile"
)

type stateData struct {
	Feeds map[string][]string `json:"feeds"`
}

func statePath(rt *boot.Runtime) (string, error) {
	if stateHome := rt.EnvValue("XDG_STATE_HOME"); stateHome != "" {
		if rt != nil {
			stateHome = rt.ResolveTarget(stateHome)
		}
		return filepath.Join(stateHome, "boot", "news.json"), nil
	}
	home := rt.EnvValue("HOME")
	if rt != nil && rt.Home != "" {
		home = rt.Home
	}
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return "", err
		}
	}
	return filepath.Join(home, ".local", "state", "boot", "news.json"), nil
}

func loadReadIDs(path, feedURL string) (map[string]bool, error) {
	f, err := jsonfile.Load[stateData](path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var ids map[string]bool
	f.Read(func(d *stateData) {
		saved := d.Feeds[feedURL]
		if len(saved) == 0 {
			return
		}
		ids = make(map[string]bool, len(saved))
		for _, id := range saved {
			ids[id] = true
		}
	})
	return ids, nil
}

func saveReadIDs(path, feedURL string, ids []string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := jsonfile.Load[stateData](path)
	if errors.Is(err, fs.ErrNotExist) {
		f, err = jsonfile.New[stateData](path)
	}
	if err != nil {
		return err
	}

	return f.Write(func(d *stateData) error {
		if d.Feeds == nil {
			d.Feeds = make(map[string][]string)
		}
		merged := append(slices.Clone(d.Feeds[feedURL]), ids...)
		slices.Sort(merged)
		d.Feeds[feedURL] = slices.Compact(merged)
		return nil
	})
}
