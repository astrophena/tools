// © 2025 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

// Package admin serves the tgfeed Plug RPC admin server and schema browser.
package admin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"sync"
	"time"

	"go.astrophena.name/base/filelock"
	"go.astrophena.name/base/web"
	"go.astrophena.name/plug"
	"go.astrophena.name/plug/plughttp"
	"go.astrophena.name/plug/plugupgrade"
	"go.astrophena.name/tools/cmd/tgfeed/internal/admin/tgfeed"
	"go.astrophena.name/tools/cmd/tgfeed/internal/state"
	"go.astrophena.name/tools/cmd/tgfeed/internal/stats"
)

const (
	maxAdminBodyBytes = 4 << 20
	defaultRunsLimit  = 20
	maxRunsLimit      = 1000
)

// Config configures the tgfeed admin server.
type Config struct {
	Addr           string
	Store          *state.Store
	StatsStore     *stats.Store
	ValidateConfig func(ctx context.Context, content string) error
	IsRunLocked    func() bool
	LockRun        func() (func() error, error)
}

// Run starts the tgfeed admin HTTP server serving Plug RPC, JSON routes, and schema docs.
func Run(ctx context.Context, cfg Config) error {
	mux, plugSrv, upgrade, err := newMux(cfg)
	if err != nil {
		return err
	}

	srvCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var middleware []web.Middleware
	if tracker := newTracker(cancel, upgrade.IsActive); tracker != nil {
		middleware = append(middleware, tracker.handler)
		go tracker.run(srvCtx)
	}

	srv := &web.Server{
		Addr:          cfg.Addr,
		Mux:           mux,
		StaticFS:      plughttp.StaticFS(),
		Middleware:    middleware,
		NotifySystemd: true,
	}

	err = srv.ListenAndServe(srvCtx)

	shutdownCtx, shutdownCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer shutdownCancel()
	_ = upgrade.Shutdown(shutdownCtx)
	_ = plugSrv.Shutdown(shutdownCtx)

	return err
}

// Handler builds the admin HTTP handler without starting a listener.
func Handler(cfg Config) (http.Handler, error) {
	mux, _, _, err := newMux(cfg)
	if err != nil {
		return nil, err
	}
	return mux, nil
}

func newMux(cfg Config) (*http.ServeMux, *plug.Server, *plugupgrade.Server, error) {
	if cfg.Store == nil {
		return nil, nil, nil, errors.New("admin requires a state store")
	}
	if cfg.StatsStore == nil {
		return nil, nil, nil, errors.New("admin requires a stats store")
	}
	if cfg.ValidateConfig == nil {
		return nil, nil, nil, errors.New("admin requires a config validator")
	}
	if cfg.IsRunLocked == nil {
		cfg.IsRunLocked = func() bool { return false }
	}

	svc := &service{
		store:          cfg.Store,
		statsStore:     cfg.StatsStore,
		validateConfig: cfg.ValidateConfig,
		isRunLocked:    cfg.IsRunLocked,
		lockRun:        cfg.LockRun,
	}

	plugSrv, err := plug.NewServer(&tgfeed.Schema, plug.ServerOptions{
		Limits: plug.Limits{
			MaxFrameSize: maxAdminBodyBytes,
		},
	})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("create plug server: %w", err)
	}
	if err := tgfeed.RegisterHandlers(plugSrv, tgfeed.Handlers{
		GetConfig:        svc.getConfig,
		SetConfig:        svc.setConfig,
		GetErrorTemplate: svc.getErrorTemplate,
		SetErrorTemplate: svc.setErrorTemplate,
		GetState:         svc.getState,
		SetState:         svc.setState,
		ReenableFeed:     svc.reenableFeed,
		ListRuns:         svc.listRuns,
		GetRun:           svc.getRun,
	}); err != nil {
		return nil, nil, nil, fmt.Errorf("register plug handlers: %w", err)
	}

	apiHandler, err := plughttp.New(plugSrv, tgfeed.HTTPRoutes(plugSrv), plughttp.Options{
		MaxBodyBytes: maxAdminBodyBytes,
	})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("create plug HTTP handler: %w", err)
	}
	upgrade, err := plugupgrade.NewServer(plugSrv, plugupgrade.Options{})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("create plug upgrade server: %w", err)
	}
	browser, err := plughttp.NewBrowser(&tgfeed.Schema)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("create plug schema browser: %w", err)
	}

	mux := http.NewServeMux()
	mux.Handle("/plug", upgrade)
	mux.Handle("/api/", apiHandler)
	mux.Handle("/", browser)
	return mux, plugSrv, upgrade, nil
}

type service struct {
	writeMu        sync.Mutex
	store          *state.Store
	statsStore     *stats.Store
	validateConfig func(context.Context, string) error
	isRunLocked    func() bool
	lockRun        func() (func() error, error)
}

func (s *service) withWriteLock(target string, fn func() error) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if s.lockRun != nil {
		release, err := s.lockRun()
		if err != nil {
			if errors.Is(err, filelock.ErrLocked) {
				return &tgfeed.Conflict{
					Message: fmt.Sprintf("cannot modify %s: run is in progress", target),
				}
			}
			return fmt.Errorf("acquire run lock: %w", err)
		}
		if release != nil {
			defer release()
		}
	} else if s.isRunLocked() {
		return &tgfeed.Conflict{
			Message: fmt.Sprintf("cannot modify %s: run is in progress", target),
		}
	}
	return fn()
}

func (s *service) getConfig(ctx context.Context) (string, error) {
	return s.store.LoadConfig(ctx)
}

func (s *service) setConfig(ctx context.Context, req tgfeed.SetConfigRequest) error {
	return s.withWriteLock("config", func() error {
		if err := s.validateConfig(ctx, req.Content); err != nil {
			return &tgfeed.InvalidInput{Message: fmt.Sprintf("invalid config: %v", err)}
		}
		if err := s.store.SaveConfig(ctx, req.Content); err != nil {
			return fmt.Errorf("write config: %w", err)
		}
		return nil
	})
}

func (s *service) getErrorTemplate(ctx context.Context) (string, error) {
	return s.store.LoadErrorTemplate(ctx)
}

func (s *service) setErrorTemplate(ctx context.Context, req tgfeed.SetErrorTemplateRequest) error {
	return s.withWriteLock("error template", func() error {
		if err := s.store.SaveErrorTemplate(ctx, req.Content); err != nil {
			return fmt.Errorf("write error template: %w", err)
		}
		return nil
	})
}

func (s *service) getState(ctx context.Context) (map[string]tgfeed.FeedState, error) {
	st, err := s.store.LoadState(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]tgfeed.FeedState, len(st))
	for url, f := range st {
		if f == nil {
			out[url] = tgfeed.FeedState{}
			continue
		}
		out[url] = toRPCFeedState(f)
	}
	return out, nil
}

func (s *service) setState(ctx context.Context, req tgfeed.SetStateRequest) error {
	return s.withWriteLock("state", func() error {
		st := make(map[string]*state.Feed, len(req.State))
		for url, f := range req.State {
			st[url] = fromRPCFeedState(f)
		}
		if err := s.store.SaveState(ctx, st); err != nil {
			return fmt.Errorf("write state: %w", err)
		}
		return nil
	})
}

func (s *service) reenableFeed(ctx context.Context, req tgfeed.ReenableFeedRequest) error {
	if req.URL == "" {
		return &tgfeed.InvalidInput{Message: "feed URL is required"}
	}
	return s.withWriteLock("state", func() error {
		st, err := s.store.LoadState(ctx)
		if err != nil {
			return err
		}
		feedState, ok := st[req.URL]
		if !ok || feedState == nil {
			return &tgfeed.NotFound{Message: fmt.Sprintf("feed %q not found in state", req.URL)}
		}
		feedState.Reenable()
		if err := s.store.SaveState(ctx, st); err != nil {
			return fmt.Errorf("write state: %w", err)
		}
		return nil
	})
}

func (s *service) listRuns(ctx context.Context, req tgfeed.ListRunsRequest) ([]tgfeed.RunSummary, error) {
	limit := defaultRunsLimit
	if v, ok := req.Limit.Value(); ok {
		if v == 0 {
			return nil, &tgfeed.InvalidInput{Message: "limit must be positive"}
		}
		limit = int(min(v, maxRunsLimit))
	}
	var before *int64
	if v, ok := req.BeforeStartedAt.Value(); ok {
		before = &v
	}

	summaries, err := s.statsStore.ListRunSummaries(ctx, limit, before)
	if errors.Is(err, fs.ErrNotExist) {
		return []tgfeed.RunSummary{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]tgfeed.RunSummary, len(summaries))
	for i, rs := range summaries {
		out[i] = toRPCRunSummary(rs)
	}
	return out, nil
}

func (s *service) getRun(ctx context.Context, req tgfeed.GetRunRequest) (tgfeed.Run, error) {
	if req.StartedAtUnix <= 0 {
		return tgfeed.Run{}, &tgfeed.InvalidInput{Message: "startedAtUnix must be positive"}
	}
	run, err := s.statsStore.RunByStartedAt(ctx, req.StartedAtUnix)
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, fs.ErrNotExist) {
		return tgfeed.Run{}, &tgfeed.NotFound{Message: fmt.Sprintf("run %d not found", req.StartedAtUnix)}
	}
	if err != nil {
		return tgfeed.Run{}, err
	}
	return toRPCRun(req.StartedAtUnix, run), nil
}

func toRPCFeedState(f *state.Feed) tgfeed.FeedState {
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

func fromRPCFeedState(f tgfeed.FeedState) *state.Feed {
	return &state.Feed{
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

func toRPCPercentileStats(p stats.PercentileStats) tgfeed.PercentileStats {
	return tgfeed.PercentileStats{P50: p.P50, P90: p.P90, P99: p.P99, Max: p.Max}
}

func toRPCDurationStats(d stats.DurationStats) tgfeed.DurationStats {
	return tgfeed.DurationStats{
		Count:        int64(d.Count),
		TotalMs:      d.TotalMS,
		AvgMs:        d.AvgMS,
		PercentileMs: toRPCPercentileStats(d.PercentileMS),
	}
}

func toRPCFeedStats(items []stats.FeedStats) []tgfeed.FeedStats {
	out := make([]tgfeed.FeedStats, len(items))
	for i, fs := range items {
		out[i] = tgfeed.FeedStats{
			URL:             fs.URL,
			FetchDurationMs: fs.FetchDuration.Milliseconds(),
			Failures:        int64(fs.Failures),
			ItemsEnqueued:   int64(fs.ItemsEnqueued),
			Retries:         int64(fs.Retries),
			LastStatusClass: int64(fs.LastStatusClass),
		}
	}
	return out
}

func toRPCRunSummary(rs stats.RunSummary) tgfeed.RunSummary {
	return tgfeed.RunSummary{
		StartedAtUnix:     rs.StartedAtUnix,
		StartTime:         rs.StartTime,
		DurationMs:        rs.Duration.Milliseconds(),
		TotalFeeds:        int64(rs.TotalFeeds),
		SuccessFeeds:      int64(rs.SuccessFeeds),
		FailedFeeds:       int64(rs.FailedFeeds),
		NotModifiedFeeds:  int64(rs.NotModifiedFeeds),
		MessagesAttempted: int64(rs.MessagesAttempted),
		MessagesSent:      int64(rs.MessagesSent),
		MessagesFailed:    int64(rs.MessagesFailed),
		FetchRetriesTotal: int64(rs.FetchRetriesTotal),
		FeedsRetriedCount: int64(rs.FeedsRetriedCount),
		FetchLatencyMs:    toRPCPercentileStats(rs.FetchLatencyMS),
		MemoryUsage:       rs.MemoryUsage,
	}
}

func toRPCRun(startedAtUnix int64, r *stats.Run) tgfeed.Run {
	return tgfeed.Run{
		StartedAtUnix:    startedAtUnix,
		StartTime:        r.StartTime,
		DurationMs:       r.Duration.Milliseconds(),
		TotalFeeds:       int64(r.TotalFeeds),
		SuccessFeeds:     int64(r.SuccessFeeds),
		FailedFeeds:      int64(r.FailedFeeds),
		NotModifiedFeeds: int64(r.NotModifiedFeeds),
		TotalItemsParsed: int64(r.TotalItemsParsed),
		TotalFetchTimeMs: r.TotalFetchTime.Milliseconds(),
		AvgFetchTimeMs:   r.AvgFetchTime.Milliseconds(),
		FetchLatencyMs:   toRPCPercentileStats(r.FetchLatencyMS),
		SendLatencyMs:    toRPCPercentileStats(r.SendLatencyMS),
		RequestTiming: tgfeed.RequestTimingStats{
			Dns:              toRPCDurationStats(r.RequestTiming.DNS),
			TCPConnect:       toRPCDurationStats(r.RequestTiming.TCPConnect),
			TlsHandshake:     toRPCDurationStats(r.RequestTiming.TLSHandshake),
			RequestWrite:     toRPCDurationStats(r.RequestTiming.RequestWrite),
			ResponseWait:     toRPCDurationStats(r.RequestTiming.ResponseWait),
			TimeToFirstByte:  toRPCDurationStats(r.RequestTiming.TimeToFirstByte),
			ResponseBodyRead: toRPCDurationStats(r.RequestTiming.ResponseBodyRead),
			Total:            toRPCDurationStats(r.RequestTiming.Total),
		},
		Http2xxCount:             int64(r.HTTP2xxCount),
		Http3xxCount:             int64(r.HTTP3xxCount),
		Http4xxCount:             int64(r.HTTP4xxCount),
		Http5xxCount:             int64(r.HTTP5xxCount),
		TimeoutCount:             int64(r.TimeoutCount),
		NetworkErrorCount:        int64(r.NetworkErrorCount),
		ParseErrorCount:          int64(r.ParseErrorCount),
		ItemsSeenTotal:           int64(r.ItemsSeenTotal),
		ItemsKeptTotal:           int64(r.ItemsKeptTotal),
		ItemsDedupedTotal:        int64(r.ItemsDedupedTotal),
		ItemsSkippedOldTotal:     int64(r.ItemsSkippedOldTotal),
		ItemsFilteredTotal:       int64(r.ItemsFilteredTotal),
		ItemsEnqueuedTotal:       int64(r.ItemsEnqueuedTotal),
		MessagesAttempted:        int64(r.MessagesAttempted),
		MessagesSent:             int64(r.MessagesSent),
		MessagesFailed:           int64(r.MessagesFailed),
		MessagesFormattingFailed: int64(r.MessagesFormattingFailed),
		FetchRetriesTotal:        int64(r.FetchRetriesTotal),
		FeedsRetriedCount:        int64(r.FeedsRetriedCount),
		BackoffSleepTotalMs:      r.BackoffSleepTotal.Milliseconds(),
		SpecialRateLimitRetries:  int64(r.SpecialRateLimitRetries),
		SeenItemsEntriesTotal:    int64(r.SeenItemsEntriesTotal),
		SeenItemsPrunedTotal:     int64(r.SeenItemsPrunedTotal),
		StateBytesWritten:        int64(r.StateBytesWritten),
		TopSlowestFeeds:          toRPCFeedStats(r.TopSlowestFeeds),
		TopErrorFeeds:            toRPCFeedStats(r.TopErrorFeeds),
		TopNewItemFeeds:          toRPCFeedStats(r.TopNewItemFeeds),
		MemoryUsage:              r.MemoryUsage,
	}
}
