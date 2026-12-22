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
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.astrophena.name/base/request"
	"go.astrophena.name/base/safefile"
	"go.astrophena.name/base/version"
)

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
	// RemoteURL enables remote admin API mode.
	// A leading "/" selects a Unix socket path.
	RemoteURL string
	// HTTPClient is used for remote HTTP requests (ignored for Unix sockets).
	HTTPClient *http.Client
	// DefaultErrorTemplate is returned when error.tmpl does not exist.
	DefaultErrorTemplate string
}

// Store reads and writes tgfeed persisted state.
type Store struct {
	opts       Options
	baseURL    string
	httpClient *http.Client
}

// NewStore opens local files or configures a remote admin API client.
func NewStore(opts Options) *Store {
	s := &Store{
		opts:       opts,
		baseURL:    opts.RemoteURL,
		httpClient: opts.HTTPClient,
	}
	if strings.HasPrefix(opts.RemoteURL, "/") {
		timeout := 30 * time.Second
		if opts.HTTPClient != nil && opts.HTTPClient.Timeout > 0 {
			timeout = opts.HTTPClient.Timeout
		}
		s.baseURL = "http://unix"
		s.httpClient = &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "unix", opts.RemoteURL)
				},
			},
		}
	}
	return s
}

type errorResponse struct {
	Error string `json:"error"`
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
	if s.opts.RemoteURL == "" {
		b, err := os.ReadFile(filepath.Join(s.opts.StateDir, "config.star"))
		if err != nil {
			return "", err
		}
		return string(b), nil
	}
	b, err := s.fetch(ctx, "/api/config")
	if err != nil {
		return "", fmt.Errorf("failed to fetch config from remote: %w", err)
	}
	return string(b), nil
}

// LoadState reads state.json from disk or the remote admin API.
func (s *Store) LoadState(ctx context.Context) (map[string]*Feed, error) {
	if s.opts.RemoteURL == "" {
		b, err := os.ReadFile(filepath.Join(s.opts.StateDir, "state.json"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		return UnmarshalStateMap(b)
	}
	b, err := s.fetch(ctx, "/api/state")
	if err != nil {
		return nil, fmt.Errorf("failed to fetch state from remote: %w", err)
	}
	stateMap, err := UnmarshalStateMap(b)
	if err != nil {
		return nil, fmt.Errorf("failed to parse state JSON: %w", err)
	}
	return stateMap, nil
}

// LoadErrorTemplate reads error.tmpl from disk or the remote admin API.
func (s *Store) LoadErrorTemplate(ctx context.Context) (string, error) {
	if s.opts.RemoteURL == "" {
		b, err := os.ReadFile(filepath.Join(s.opts.StateDir, "error.tmpl"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		return cmp.Or(string(b), s.opts.DefaultErrorTemplate), nil
	}
	b, err := s.fetch(ctx, "/api/error-template")
	if err != nil {
		return "", fmt.Errorf("failed to fetch error template from remote: %w", err)
	}
	return string(b), nil
}

// SaveState encodes and writes feed state.
func (s *Store) SaveState(ctx context.Context, stateMap map[string]*Feed) error {
	b, err := MarshalStateMap(stateMap)
	if err != nil {
		return err
	}
	return s.SaveStateJSON(ctx, b)
}

// SaveStateJSON writes raw feed state JSON.
func (s *Store) SaveStateJSON(ctx context.Context, content []byte) error {
	if s.opts.RemoteURL == "" {
		return safefile.WriteFile(filepath.Join(s.opts.StateDir, "state.json"), content, 0o600)
	}
	if err := s.saveRemote(ctx, "/api/state", "application/json", content); err != nil {
		return fmt.Errorf("failed to save state to remote: %w", err)
	}
	return nil
}

// SaveConfig writes config.star.
func (s *Store) SaveConfig(ctx context.Context, config string) error {
	if s.opts.RemoteURL == "" {
		return safefile.WriteFile(filepath.Join(s.opts.StateDir, "config.star"), []byte(config), 0o600)
	}
	if err := s.saveRemote(ctx, "/api/config", "text/plain", []byte(config)); err != nil {
		return fmt.Errorf("failed to save config to remote: %w", err)
	}
	return nil
}

// SaveErrorTemplate writes error.tmpl.
func (s *Store) SaveErrorTemplate(ctx context.Context, content string) error {
	if s.opts.RemoteURL == "" {
		return safefile.WriteFile(filepath.Join(s.opts.StateDir, "error.tmpl"), []byte(content), 0o600)
	}
	if err := s.saveRemote(ctx, "/api/error-template", "text/plain", []byte(content)); err != nil {
		return fmt.Errorf("failed to save error template to remote: %w", err)
	}
	return nil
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

func (s *Store) fetch(ctx context.Context, endpoint string) ([]byte, error) {
	b, err := request.Make[request.Bytes](ctx, request.Params{
		Method:     http.MethodGet,
		Headers:    map[string]string{"User-Agent": version.UserAgent()},
		URL:        s.baseURL + endpoint,
		HTTPClient: s.httpClient,
	})
	return b, unwrapStatusError(err)
}

func (s *Store) saveRemote(ctx context.Context, endpoint, contentType string, content []byte) error {
	_, err := request.Make[request.IgnoreResponse](ctx, request.Params{
		Method:         http.MethodPut,
		URL:            s.baseURL + endpoint,
		Body:           content,
		Headers:        map[string]string{"Content-Type": contentType, "User-Agent": version.UserAgent()},
		WantStatusCode: http.StatusNoContent,
		HTTPClient:     s.httpClient,
	})
	return unwrapStatusError(err)
}

func unwrapStatusError(err error) error {
	if statusErr, ok := errors.AsType[*request.StatusError](err); ok {
		var response errorResponse
		if json.Unmarshal(statusErr.Body, &response) == nil && response.Error != "" {
			return errors.New(response.Error)
		}
	}
	return err
}
