// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

// Package state reads and writes tgfeed configuration, feed state, and error templates.
package state

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"

	"go.astrophena.name/base/safefile"
	"go.astrophena.name/tools/cmd/tgfeed/internal/admin/tgfeed"
)

// Snapshot holds tgfeed configuration, persisted feed state, and the error template.
type Snapshot struct {
	Config        string
	State         map[string]*Feed
	ErrorTemplate string
}

// Options configures [NewStore].
type Options struct {
	// StateDir contains the local state files.
	StateDir string
	// DefaultErrorTemplate is returned when error.tmpl does not exist.
	DefaultErrorTemplate string
}

// Store reads and writes tgfeed state files.
type Store struct {
	opts Options
}

// NewStore uses the local state files in opts.StateDir.
func NewStore(opts Options) *Store { return &Store{opts: opts} }

// LoadSnapshot loads configuration, feed state, and the error template.
func (s *Store) LoadSnapshot(ctx context.Context) (*Snapshot, error) {
	config, err := s.LoadConfig(ctx)
	if err != nil {
		return nil, err
	}
	stateMap, err := s.LoadState(ctx)
	if err != nil {
		return nil, err
	}
	errorTemplate, err := s.LoadErrorTemplate(ctx)
	if err != nil {
		return nil, err
	}
	return &Snapshot{
		Config:        config,
		State:         stateMap,
		ErrorTemplate: errorTemplate,
	}, nil
}

// LoadConfig reads config.star.
func (s *Store) LoadConfig(context.Context) (string, error) {
	b, err := os.ReadFile(filepath.Join(s.opts.StateDir, "config.star"))
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// LoadState reads state.json.
func (s *Store) LoadState(context.Context) (map[string]*Feed, error) {
	b, err := os.ReadFile(filepath.Join(s.opts.StateDir, "state.json"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return UnmarshalStateMap(b)
}

// LoadErrorTemplate reads error.tmpl or returns the default template.
func (s *Store) LoadErrorTemplate(context.Context) (string, error) {
	b, err := os.ReadFile(filepath.Join(s.opts.StateDir, "error.tmpl"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	return cmp.Or(string(b), s.opts.DefaultErrorTemplate), nil
}

// SaveState encodes and writes feed state.
func (s *Store) SaveState(ctx context.Context, stateMap map[string]*Feed) error {
	b, err := MarshalStateMap(stateMap)
	if err != nil {
		return err
	}
	return s.SaveStateJSON(ctx, b)
}

// SaveStateJSON writes pre-marshaled feed state JSON.
func (s *Store) SaveStateJSON(_ context.Context, content []byte) error {
	return safefile.WriteFile(filepath.Join(s.opts.StateDir, "state.json"), content, 0o600)
}

// SaveConfig writes config.star.
func (s *Store) SaveConfig(_ context.Context, config string) error {
	return safefile.WriteFile(filepath.Join(s.opts.StateDir, "config.star"), []byte(config), 0o600)
}

// SaveErrorTemplate writes error.tmpl.
func (s *Store) SaveErrorTemplate(_ context.Context, content string) error {
	return safefile.WriteFile(filepath.Join(s.opts.StateDir, "error.tmpl"), []byte(content), 0o600)
}

// MarshalStateMap encodes feed state as indented JSON.
func MarshalStateMap(stateMap map[string]*Feed) ([]byte, error) {
	return json.MarshalIndent(stateMap, "", "  ")
}

// UnmarshalStateMap decodes feed state JSON.
// Empty input returns an empty map.
func UnmarshalStateMap(b []byte) (map[string]*Feed, error) {
	stateMap := make(map[string]*Feed)
	if len(b) == 0 {
		return stateMap, nil
	}
	if err := json.Unmarshal(b, &stateMap); err != nil {
		return nil, err
	}
	return stateMap, nil
}

// ToRPCState copies local feed state into admin RPC records.
// A nil feed encodes as an empty record.
func ToRPCState(feeds map[string]*Feed) map[string]tgfeed.FeedState {
	out := make(map[string]tgfeed.FeedState, len(feeds))
	for url, f := range feeds {
		if f == nil {
			out[url] = tgfeed.FeedState{}
			continue
		}
		out[url] = tgfeed.FeedState{
			Disabled:              f.Disabled,
			DisabledNotifyPending: f.DisabledNotifyPending,
			LastUpdated:           f.LastUpdated,
			LastModified:          f.LastModified,
			Etag:                  f.ETag,
			ErrorCount:            int64(f.ErrorCount),
			LastError:             f.LastError,
			SeenItems:             maps.Clone(f.SeenItems),
			PendingItems:          maps.Clone(f.PendingItems),
			FetchCount:            f.FetchCount,
			FetchFailCount:        f.FetchFailCount,
		}
	}
	return out
}

// FromRPCState copies admin RPC records into local feed state.
func FromRPCState(records map[string]tgfeed.FeedState) map[string]*Feed {
	out := make(map[string]*Feed, len(records))
	for url, f := range records {
		out[url] = &Feed{
			Disabled:              f.Disabled,
			DisabledNotifyPending: f.DisabledNotifyPending,
			LastUpdated:           f.LastUpdated,
			LastModified:          f.LastModified,
			ETag:                  f.Etag,
			ErrorCount:            int(f.ErrorCount),
			LastError:             f.LastError,
			SeenItems:             maps.Clone(f.SeenItems),
			PendingItems:          maps.Clone(f.PendingItems),
			FetchCount:            f.FetchCount,
			FetchFailCount:        f.FetchFailCount,
		}
	}
	return out
}
