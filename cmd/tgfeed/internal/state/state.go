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
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"

	"go.astrophena.name/base/safefile"
	"go.astrophena.name/tools/cmd/tgfeed/internal/admin/tgfeed"
)

// ErrFeedNotFound is returned when a feed is not present in persisted state.
var ErrFeedNotFound = errors.New("feed not found")

// Snapshot is the persisted state returned by [Store.LoadSnapshot].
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

// Store reads and writes tgfeed persisted state.
type Store struct {
	opts   Options
	client *tgfeed.Client
}

// NewStore uses the local state files in opts.StateDir.
func NewStore(opts Options) *Store {
	return &Store{opts: opts}
}

// Close releases a remote connection. It has no effect on a local store.
func (s *Store) Close() error {
	if s.client == nil {
		return nil
	}
	return s.client.Close()
}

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

// LoadConfig reads config.star from disk or the remote admin API.
func (s *Store) LoadConfig(ctx context.Context) (string, error) {
	if s.client == nil {
		b, err := os.ReadFile(filepath.Join(s.opts.StateDir, "config.star"))
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	ctx, cancel := context.WithTimeout(ctx, remoteTimeout)
	defer cancel()
	cfg, err := s.client.GetConfig(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to fetch config from remote: %w", formatRemoteError(err))
	}
	return cfg, nil
}

// LoadState reads state.json from disk or the remote admin API.
func (s *Store) LoadState(ctx context.Context) (map[string]*Feed, error) {
	if s.client == nil {
		b, err := os.ReadFile(filepath.Join(s.opts.StateDir, "state.json"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		return UnmarshalStateMap(b)
	}
	ctx, cancel := context.WithTimeout(ctx, remoteTimeout)
	defer cancel()
	remoteState, err := s.client.GetState(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch state from remote: %w", formatRemoteError(err))
	}
	out := make(map[string]*Feed, len(remoteState))
	for url, f := range remoteState {
		out[url] = FeedFromRPC(f)
	}
	return out, nil
}

// LoadErrorTemplate reads error.tmpl from disk or the remote admin API.
func (s *Store) LoadErrorTemplate(ctx context.Context) (string, error) {
	if s.client == nil {
		b, err := os.ReadFile(filepath.Join(s.opts.StateDir, "error.tmpl"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		return cmp.Or(string(b), s.opts.DefaultErrorTemplate), nil
	}
	ctx, cancel := context.WithTimeout(ctx, remoteTimeout)
	defer cancel()
	tmpl, err := s.client.GetErrorTemplate(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to fetch error template from remote: %w", formatRemoteError(err))
	}
	return tmpl, nil
}

// SaveState encodes and writes feed state.
func (s *Store) SaveState(ctx context.Context, stateMap map[string]*Feed) error {
	if s.client == nil {
		b, err := MarshalStateMap(stateMap)
		if err != nil {
			return err
		}
		return s.SaveStateJSON(ctx, b)
	}
	remoteState := make(map[string]tgfeed.FeedState, len(stateMap))
	for url, f := range stateMap {
		remoteState[url] = f.RPC()
	}
	ctx, cancel := context.WithTimeout(ctx, remoteTimeout)
	defer cancel()
	if err := s.client.SetState(ctx, tgfeed.SetStateRequest{State: remoteState}); err != nil {
		return fmt.Errorf("failed to save state to remote: %w", formatRemoteError(err))
	}
	return nil
}

// SaveStateJSON writes pre-marshaled feed state JSON.
func (s *Store) SaveStateJSON(ctx context.Context, content []byte) error {
	if s.client == nil {
		return safefile.WriteFile(filepath.Join(s.opts.StateDir, "state.json"), content, 0o600)
	}
	stateMap, err := UnmarshalStateMap(content)
	if err != nil {
		return err
	}
	return s.SaveState(ctx, stateMap)
}

// SaveConfig writes config.star.
func (s *Store) SaveConfig(ctx context.Context, config string) error {
	if s.client == nil {
		return safefile.WriteFile(filepath.Join(s.opts.StateDir, "config.star"), []byte(config), 0o600)
	}
	ctx, cancel := context.WithTimeout(ctx, remoteTimeout)
	defer cancel()
	if err := s.client.SetConfig(ctx, tgfeed.SetConfigRequest{Content: config}); err != nil {
		return fmt.Errorf("failed to save config to remote: %w", formatRemoteError(err))
	}
	return nil
}

// SaveErrorTemplate writes error.tmpl.
func (s *Store) SaveErrorTemplate(ctx context.Context, content string) error {
	if s.client == nil {
		return safefile.WriteFile(filepath.Join(s.opts.StateDir, "error.tmpl"), []byte(content), 0o600)
	}
	ctx, cancel := context.WithTimeout(ctx, remoteTimeout)
	defer cancel()
	if err := s.client.SetErrorTemplate(ctx, tgfeed.SetErrorTemplateRequest{Content: content}); err != nil {
		return fmt.Errorf("failed to save error template to remote: %w", formatRemoteError(err))
	}
	return nil
}

// ReenableFeed re-enables a disabled feed locally or via the remote admin API.
func (s *Store) ReenableFeed(ctx context.Context, url string) error {
	if s.client == nil {
		st, err := s.LoadState(ctx)
		if err != nil {
			return err
		}
		feedState, ok := st[url]
		if !ok || feedState == nil {
			return ErrFeedNotFound
		}
		feedState.Reenable()
		return s.SaveState(ctx, st)
	}
	ctx, cancel := context.WithTimeout(ctx, remoteTimeout)
	defer cancel()
	err := s.client.ReenableFeed(ctx, tgfeed.ReenableFeedRequest{URL: url})
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*tgfeed.NotFound](err); ok {
		return ErrFeedNotFound
	}
	return fmt.Errorf("failed to reenable feed on remote: %w", formatRemoteError(err))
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

func formatRemoteError(err error) error {
	if e, ok := errors.AsType[*tgfeed.Conflict](err); ok && e.Message != "" {
		return errors.New(e.Message)
	}
	if e, ok := errors.AsType[*tgfeed.InvalidInput](err); ok && e.Message != "" {
		return errors.New(e.Message)
	}
	if e, ok := errors.AsType[*tgfeed.NotFound](err); ok && e.Message != "" {
		return errors.New(e.Message)
	}
	return err
}

// RPC returns a wire representation of the feed. A nil feed encodes as an empty record.
func (f *Feed) RPC() tgfeed.FeedState {
	if f == nil {
		return tgfeed.FeedState{}
	}
	return tgfeed.FeedState{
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

// FeedFromRPC converts an admin RPC record to local feed state.
func FeedFromRPC(f tgfeed.FeedState) *Feed {
	return &Feed{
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
