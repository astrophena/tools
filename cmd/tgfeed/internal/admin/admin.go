// © 2025 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

//go:generate deno run -A build.ts
//go:generate go tool templ fmt .
//go:generate go tool templ generate -include-version=false

// Package admin serves the tgfeed dashboard and API.
package admin

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"strconv"
	"sync"

	"go.astrophena.name/base/filelock"
	"go.astrophena.name/base/web"
	"go.astrophena.name/tools/cmd/tgfeed/internal/state"
	"go.astrophena.name/tools/cmd/tgfeed/internal/stats"
)

const (
	maxAdminBodyBytes = 4 << 20
	maxStatsListLimit = 1000
)

var (
	errConflict      = web.StatusErr(http.StatusConflict)
	errInvalidConfig = errors.New("invalid config")
)

// Config configures the tgfeed admin HTTP server.
type Config struct {
	Addr           string
	Store          *state.Store
	StatsStore     *stats.Store
	ValidateConfig func(ctx context.Context, content string) error
	IsRunLocked    func() bool
	// LockRun acquires the run lock for the duration of a state/config write.
	// Returning nil release with nil error indicates no external lock is used.
	LockRun func() (release func() error, err error)
	// StaticHashName defaults to [web.StaticHashName].
	StaticHashName func(context.Context, string) string
}

// Handler returns an HTTP handler serving the tgfeed admin UI and API.
func Handler(cfg Config) (*http.ServeMux, error) {
	if cfg.Store == nil {
		return nil, errors.New("admin: store must not be nil")
	}
	if cfg.StatsStore == nil {
		return nil, errors.New("admin: stats store must not be nil")
	}
	if cfg.ValidateConfig == nil {
		cfg.ValidateConfig = func(context.Context, string) error { return nil }
	}
	if cfg.IsRunLocked == nil {
		cfg.IsRunLocked = func() bool { return false }
	}
	if cfg.StaticHashName == nil {
		cfg.StaticHashName = web.StaticHashName
	}

	a := &api{
		store:          cfg.Store,
		validateConfig: cfg.ValidateConfig,
		isRunLocked:    cfg.IsRunLocked,
		lockRun:        cfg.LockRun,
		statsStore:     cfg.StatsStore,
	}
	u := &ui{
		api:            a,
		staticHashName: cfg.StaticHashName,
	}

	mux := http.NewServeMux()

	mux.HandleFunc("GET /{$}", u.handleStats)
	mux.HandleFunc("GET /stats", u.handleStats)
	mux.HandleFunc("GET /config", u.handleConfiguration)
	mux.HandleFunc("POST /config", u.handleSaveAll)
	mux.HandleFunc("POST /config/config", u.handleSaveConfig)
	mux.HandleFunc("POST /config/error-template", u.handleSaveErrorTemplate)

	mux.HandleFunc("GET /api/config", a.handleGetConfig)
	mux.HandleFunc("PUT /api/config", a.handlePutConfig)
	mux.HandleFunc("GET /api/state", a.handleGetState)
	mux.HandleFunc("PUT /api/state", a.handlePutState)
	mux.HandleFunc("GET /api/error-template", a.handleGetErrorTemplate)
	mux.HandleFunc("PUT /api/error-template", a.handlePutErrorTemplate)
	mux.HandleFunc("GET /api/stats", a.handleGetStats)
	mux.HandleFunc("GET /api/stats/run", a.handleGetStatsRun)

	dbg := web.Debugger(mux)
	dbg.Link("/api/config", "Config")
	dbg.Link("/api/state", "State")
	dbg.Link("/api/error-template", "Error template")
	dbg.Link("/api/stats", "Stats")
	dbg.Link("/api/stats/run", "Stats run")

	return mux, nil
}

//go:embed static/*
var staticFS embed.FS

// Run starts the tgfeed admin HTTP server.
func Run(ctx context.Context, cfg Config) error {
	mux, err := Handler(cfg)
	if err != nil {
		return err
	}

	csp := web.NewCSPMux()
	csp.Handle("/", web.CSP{
		DefaultSrc:           []string{web.CSPSelf},
		ScriptSrc:            []string{web.CSPSelf},
		FrameAncestors:       []string{web.CSPNone},
		FormAction:           []string{web.CSPSelf},
		BaseURI:              []string{web.CSPSelf},
		ObjectSrc:            []string{web.CSPNone},
		BlockAllMixedContent: true,
		// Needed to allow inline CSS for CodeMirror editor.
		StyleSrc: []string{web.CSPSelf, web.CSPUnsafeInline},
	})

	srv := &web.Server{
		Mux:           mux,
		Addr:          cfg.Addr,
		CSP:           csp,
		Debuggable:    true,
		NotifySystemd: true,
		StaticFS:      staticFS,
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	if idleTracker := newTracker(cancel); idleTracker != nil {
		go idleTracker.run(ctx)
		srv.Middleware = append(srv.Middleware, idleTracker.handler)
	}

	return srv.ListenAndServe(ctx)
}

type api struct {
	writeMu        sync.Mutex
	store          *state.Store
	validateConfig func(context.Context, string) error
	isRunLocked    func() bool
	lockRun        func() (func() error, error)
	statsStore     *stats.Store
}

func (a *api) withWriteLock(target string, fn func() error) error {
	a.writeMu.Lock()
	defer a.writeMu.Unlock()

	if a.lockRun != nil {
		release, err := a.lockRun()
		if err != nil {
			if errors.Is(err, filelock.ErrLocked) {
				return fmt.Errorf("%w: cannot modify %s: run is in progress", errConflict, target)
			}
			return fmt.Errorf("acquire run lock: %w", err)
		}
		if release != nil {
			defer release()
		}
	} else if a.isRunLocked() {
		return fmt.Errorf("%w: cannot modify %s: run is in progress", errConflict, target)
	}
	return fn()
}

func (a *api) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	config, err := a.store.LoadConfig(r.Context())
	if err != nil {
		web.RespondJSONError(w, r, fmt.Errorf("failed to read config: %v", err))
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write([]byte(config))
}

func (a *api) handlePutConfig(w http.ResponseWriter, r *http.Request) {
	content, ok := readBody(w, r)
	if !ok {
		return
	}
	if err := a.saveConfig(r.Context(), string(content)); err != nil {
		if errors.Is(err, errInvalidConfig) {
			err = fmt.Errorf("%w: %v", web.ErrBadRequest, err)
		}
		web.RespondJSONError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *api) handleGetState(w http.ResponseWriter, r *http.Request) {
	stateMap, err := a.store.LoadState(r.Context())
	if err != nil {
		web.RespondJSONError(w, r, fmt.Errorf("failed to read state: %v", err))
		return
	}
	content, err := state.MarshalStateMap(stateMap)
	if err != nil {
		web.RespondJSONError(w, r, fmt.Errorf("failed to encode state: %v", err))
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Write(content)
}

func (a *api) handlePutState(w http.ResponseWriter, r *http.Request) {
	content, ok := readBody(w, r)
	if !ok {
		return
	}
	err := a.withWriteLock("state", func() error {
		if err := validateState(content); err != nil {
			return err
		}
		if err := a.store.SaveStateJSON(r.Context(), content); err != nil {
			return fmt.Errorf("failed to write state: %v", err)
		}
		return nil
	})
	if err != nil {
		web.RespondJSONError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *api) handleGetErrorTemplate(w http.ResponseWriter, r *http.Request) {
	errorTemplate, err := a.store.LoadErrorTemplate(r.Context())
	if err != nil {
		web.RespondJSONError(w, r, fmt.Errorf("failed to read error template: %v", err))
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write([]byte(errorTemplate))
}

func (a *api) handlePutErrorTemplate(w http.ResponseWriter, r *http.Request) {
	content, ok := readBody(w, r)
	if !ok {
		return
	}
	if err := a.saveErrorTemplate(r.Context(), string(content)); err != nil {
		web.RespondJSONError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxAdminBodyBytes)
	content, err := io.ReadAll(r.Body)
	if err != nil {
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
			web.RespondJSONError(w, r, web.StatusErr(http.StatusRequestEntityTooLarge))
			return nil, false
		}
		web.RespondJSONError(w, r, fmt.Errorf("%w: failed to read request body", web.ErrBadRequest))
		return nil, false
	}
	return content, true
}

func (a *api) saveConfig(ctx context.Context, content string) error {
	return a.withWriteLock("config", func() error {
		if err := a.validateConfig(ctx, content); err != nil {
			return fmt.Errorf("%w: %v", errInvalidConfig, err)
		}
		if err := a.store.SaveConfig(ctx, content); err != nil {
			return fmt.Errorf("failed to write config: %v", err)
		}
		return nil
	})
}

func (a *api) saveErrorTemplate(ctx context.Context, content string) error {
	return a.withWriteLock("error template", func() error {
		if err := a.store.SaveErrorTemplate(ctx, content); err != nil {
			return fmt.Errorf("failed to write error template: %v", err)
		}
		return nil
	})
}

func validateState(content []byte) error {
	stateMap, err := state.UnmarshalStateMap(content)
	if err != nil {
		return fmt.Errorf("%w: invalid JSON: %v", web.ErrBadRequest, err)
	}
	for key, value := range stateMap {
		if value == nil {
			return fmt.Errorf("%w: invalid JSON: state entry %q must be an object", web.ErrBadRequest, key)
		}
	}
	return nil
}

func (a *api) handleGetStats(w http.ResponseWriter, r *http.Request) {
	limit, err := queryInt(r, "limit", 100)
	if err != nil {
		web.RespondJSONError(w, r, err)
		return
	}
	if limit > maxStatsListLimit {
		limit = maxStatsListLimit
	}
	beforeStartedAt, err := queryInt64(r, "before_started_at", false)
	if err != nil {
		web.RespondJSONError(w, r, err)
		return
	}
	includeDetails, err := queryBool(r, "include_details", true)
	if err != nil {
		web.RespondJSONError(w, r, err)
		return
	}

	var (
		response any
		count    int
	)
	if includeDetails {
		var runs []json.RawMessage
		runs, err = a.statsStore.ListRuns(r.Context(), limit, beforeStartedAt)
		response, count = runs, len(runs)
	} else {
		var runs []stats.RunSummary
		runs, err = a.statsStore.ListRunSummaries(r.Context(), limit, beforeStartedAt)
		response, count = runs, len(runs)
	}
	if errors.Is(err, fs.ErrNotExist) || (err == nil && count == 0) {
		http.Error(w, "No stats available.", http.StatusNotFound)
		return
	}
	if err != nil {
		web.RespondJSONError(w, r, fmt.Errorf("reading stats from SQLite: %w", err))
		return
	}

	body, err := json.Marshal(response)
	if err != nil {
		web.RespondJSONError(w, r, fmt.Errorf("encoding stats response: %w", err))
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Write(body)
}

func (a *api) handleGetStatsRun(w http.ResponseWriter, r *http.Request) {
	startedAt, err := queryInt64(r, "started_at_unix", true)
	if err != nil {
		web.RespondJSONError(w, r, err)
		return
	}

	response, err := a.statsStore.RunJSON(r.Context(), *startedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, fs.ErrNotExist) {
			http.Error(w, "No stats available.", http.StatusNotFound)
			return
		}
		web.RespondJSONError(w, r, fmt.Errorf("reading stats run from SQLite: %w", err))
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Write(response)
}

func queryInt(r *http.Request, key string, fallback int) (int, error) {
	value := r.URL.Query().Get(key)
	if value == "" {
		return fallback, nil
	}
	result, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("%w: invalid %q query parameter", web.ErrBadRequest, key)
	}
	if result <= 0 {
		return 0, fmt.Errorf("%w: %q query parameter must be greater than zero", web.ErrBadRequest, key)
	}
	return result, nil
}

func queryInt64(r *http.Request, key string, required bool) (*int64, error) {
	value := r.URL.Query().Get(key)
	if value == "" {
		if required {
			return nil, fmt.Errorf("%w: missing %q query parameter", web.ErrBadRequest, key)
		}
		return nil, nil
	}
	result, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid %q query parameter", web.ErrBadRequest, key)
	}
	return &result, nil
}

func queryBool(r *http.Request, key string, fallback bool) (bool, error) {
	value := r.URL.Query().Get(key)
	if value == "" {
		return fallback, nil
	}
	result, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("%w: invalid %q query parameter", web.ErrBadRequest, key)
	}
	return result, nil
}
