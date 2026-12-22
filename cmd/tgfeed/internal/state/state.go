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
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.astrophena.name/base/safefile"
	"go.astrophena.name/base/version"
	tgfeedhttp "go.astrophena.name/tools/cmd/tgfeed/internal/admin/tgfeedhttp"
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
	// StateDir is used when RemoteURL is empty.
	StateDir string
	// RemoteURL enables remote Plug HTTP API mode.
	// A leading "/" selects a Unix socket path.
	RemoteURL string
	// HTTPClient is used for remote HTTP requests.
	// Unix socket requests use its timeout, but not its transport.
	HTTPClient *http.Client
	// DefaultErrorTemplate is returned when error.tmpl does not exist.
	DefaultErrorTemplate string
}

// Store reads and writes tgfeed persisted state.
type Store struct {
	opts   Options
	client *tgfeedhttp.Client
}

// NewStore opens local files or configures a remote Plug admin API client.
func NewStore(opts Options) *Store {
	s := &Store{opts: opts}
	if opts.RemoteURL == "" {
		return s
	}

	baseURL := opts.RemoteURL
	httpClient := opts.HTTPClient
	if strings.HasPrefix(opts.RemoteURL, "/") {
		timeout := 30 * time.Second
		if opts.HTTPClient != nil && opts.HTTPClient.Timeout > 0 {
			timeout = opts.HTTPClient.Timeout
		}
		baseURL = "http://unix"
		httpClient = &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "unix", opts.RemoteURL)
				},
			},
		}
	}

	clientOpts := []tgfeedhttp.ClientOption{
		tgfeedhttp.WithHeader("User-Agent", version.UserAgent()),
	}
	if httpClient != nil {
		clientOpts = append(clientOpts, tgfeedhttp.WithHTTPClient(httpClient))
	}
	s.client = tgfeedhttp.NewClient(baseURL, clientOpts...)
	return s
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
	remoteState, err := s.client.GetState(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch state from remote: %w", formatRemoteError(err))
	}
	out := make(map[string]*Feed, len(remoteState))
	for url, f := range remoteState {
		out[url] = fromHTTPFeedState(f)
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
	remoteState := make(map[string]tgfeedhttp.FeedState, len(stateMap))
	for url, f := range stateMap {
		if f == nil {
			remoteState[url] = tgfeedhttp.FeedState{}
			continue
		}
		remoteState[url] = toHTTPFeedState(f)
	}
	if err := s.client.SetState(ctx, tgfeedhttp.SetStateRequest{State: remoteState}); err != nil {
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
	if err := s.client.SetConfig(ctx, tgfeedhttp.SetConfigRequest{Content: config}); err != nil {
		return fmt.Errorf("failed to save config to remote: %w", formatRemoteError(err))
	}
	return nil
}

// SaveErrorTemplate writes error.tmpl.
func (s *Store) SaveErrorTemplate(ctx context.Context, content string) error {
	if s.client == nil {
		return safefile.WriteFile(filepath.Join(s.opts.StateDir, "error.tmpl"), []byte(content), 0o600)
	}
	if err := s.client.SetErrorTemplate(ctx, tgfeedhttp.SetErrorTemplateRequest{Content: content}); err != nil {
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
	err := s.client.ReenableFeed(ctx, tgfeedhttp.ReenableFeedRequest{URL: url})
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*tgfeedhttp.NotFound](err); ok {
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
	if e, ok := errors.AsType[*tgfeedhttp.Conflict](err); ok && e.Message != "" {
		return errors.New(e.Message)
	}
	if e, ok := errors.AsType[*tgfeedhttp.InvalidInput](err); ok && e.Message != "" {
		return errors.New(e.Message)
	}
	if e, ok := errors.AsType[*tgfeedhttp.NotFound](err); ok && e.Message != "" {
		return errors.New(e.Message)
	}
	if e, ok := errors.AsType[*tgfeedhttp.HTTPError](err); ok && e.Message != "" {
		return errors.New(e.Message)
	}
	return err
}

func toHTTPFeedState(f *Feed) tgfeedhttp.FeedState {
	return tgfeedhttp.FeedState{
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

func fromHTTPFeedState(f tgfeedhttp.FeedState) *Feed {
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
