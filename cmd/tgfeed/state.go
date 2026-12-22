// © 2025 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"time"

	"go.astrophena.name/base/filelock"
	"go.astrophena.name/tools/cmd/tgfeed/internal/format"
	"go.astrophena.name/tools/cmd/tgfeed/internal/state"
	"go.astrophena.name/tools/internal/starlark/interpreter"

	"github.com/mmcdole/gofeed"
	"go.starlark.net/starlark"
)

type feed struct {
	url                string
	title              string
	messageThreadID    int64
	blockRule          *starlark.Function
	keepRule           *starlark.Function
	digest             bool
	format             *starlark.Function
	alwaysSendNewItems bool
}

func newFeedBuiltin(feeds *[]*feed) *starlark.Builtin {
	return starlark.NewBuiltin("feed", func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		if len(args) > 0 {
			return nil, errors.New("unexpected positional arguments")
		}

		f := new(feed)
		if err := starlark.UnpackArgs("feed", args, kwargs,
			"url", &f.url,
			"title?", &f.title,
			"message_thread_id?", &f.messageThreadID,
			"block_rule?", &f.blockRule,
			"keep_rule?", &f.keepRule,
			"digest?", &f.digest,
			"format?", &f.format,
			"always_send_new_items?", &f.alwaysSendNewItems,
		); err != nil {
			return nil, err
		}

		*feeds = append(*feeds, f)
		return starlark.None, nil
	})
}

const (
	maxConfigExecutionSteps = 10_000_000
	configEvalTimeout       = 10 * time.Second
)

func (f *fetcher) parseConfig(ctx context.Context, config string) ([]*feed, error) {
	evalCtx, cancel := context.WithTimeout(ctx, configEvalTimeout)
	defer cancel()

	var feeds []*feed
	intr := &interpreter.Interpreter{
		Predeclared: starlark.StringDict{
			"feed": newFeedBuiltin(&feeds),
		},
		MaxExecutionSteps: maxConfigExecutionSteps,
		Packages: map[string]interpreter.Loader{
			interpreter.MainPkg: interpreter.MemoryLoader(map[string]string{
				"config.star": config,
			}),
		},
		Logger: func(file string, line int, message string) {
			f.slog.Info(message, "file", file, "line", line)
		},
	}
	if err := intr.Init(evalCtx); err != nil {
		return nil, err
	}
	if _, err := intr.LoadModule(evalCtx, interpreter.MainPkg, "config.star"); err != nil {
		return nil, err
	}

	seenURLs := make(map[string]struct{}, len(feeds))
	for _, fd := range feeds {
		u, err := url.Parse(fd.url)
		if err != nil || !validFeedURL(u) {
			return nil, fmt.Errorf("invalid URL %q of feed %q", fd.url, fd.title)
		}
		if _, seen := seenURLs[fd.url]; seen {
			return nil, fmt.Errorf("duplicate feed URL %q", fd.url)
		}
		seenURLs[fd.url] = struct{}{}
		if err := f.validateFeedFormat(evalCtx, fd); err != nil {
			return nil, err
		}
	}

	return feeds, nil
}

func validFeedURL(u *url.URL) bool {
	if u.Host == "" {
		return false
	}
	switch u.Scheme {
	case "http", "https", "tgfeed":
		return true
	default:
		return false
	}
}

func (f *fetcher) validateFeedFormat(ctx context.Context, fd *feed) error {
	if fd.format == nil {
		return nil
	}

	u := format.Update{
		Feed: format.Feed{
			URL:    fd.url,
			Title:  fd.title,
			Digest: fd.digest,
		},
		Items: []*gofeed.Item{
			{
				Title:       "Sample title",
				Description: "Sample description",
				Content:     "Sample content",
				Categories:  []string{"Sample category"},
				Enclosures: []*gofeed.Enclosure{
					{
						URL:    "https://example.com/item.jpg",
						Type:   "image/jpeg",
						Length: "123",
					},
				},
				Link:      "https://example.com/item",
				GUID:      "sample-guid",
				Published: time.Now().Format(time.RFC3339),
			},
		},
	}
	items, _ := format.BuildFormatInput(u)

	value, err := format.CallStarlarkFormatter(ctx, fd.format, items, func(msg string) { f.slog.Info(msg) })
	if err != nil {
		return fmt.Errorf("format() for feed %q failed: %w", fd.url, err)
	}
	if _, err := format.ParseFormattedMessage(value); err != nil {
		return fmt.Errorf("format() for feed %q returned invalid output: %w", fd.url, err)
	}
	return nil
}

// loadSnapshot reads a snapshot and releases the remote connection before parsing
// the configuration or running an editor.
func (f *fetcher) loadSnapshot(ctx context.Context) (*state.Snapshot, error) {
	if f.remoteURL == "" {
		return f.store.LoadSnapshot(ctx)
	}
	store, err := state.DialRemote(ctx, f.remoteURL)
	if err != nil {
		return nil, err
	}
	defer store.Close()
	return store.LoadSnapshot(ctx)
}

func (f *fetcher) loadState(ctx context.Context) error {
	snapshot, err := f.loadSnapshot(ctx)
	if err != nil {
		return err
	}
	feeds, err := f.parseConfig(ctx, snapshot.Config)
	if err != nil {
		return err
	}
	if snapshot.State == nil {
		snapshot.State = map[string]*state.Feed{}
	}

	f.config = snapshot.Config
	f.feeds = feeds
	f.errorTemplate = snapshot.ErrorTemplate
	f.stateMu.Lock()
	f.state = snapshot.State
	f.stateMu.Unlock()
	return nil
}

func (f *fetcher) feedState(url string) (*state.Feed, bool) {
	f.stateMu.Lock()
	defer f.stateMu.Unlock()

	if f.state == nil {
		f.state = map[string]*state.Feed{}
	}
	st, exists := f.state[url]
	if !exists {
		st = state.NewFeed(time.Now())
		f.state[url] = st
	}
	return st, exists
}

func (f *fetcher) existingFeedState(url string) (*state.Feed, bool) {
	f.stateMu.RLock()
	defer f.stateMu.RUnlock()
	st, ok := f.state[url]
	return st, ok
}

func (f *fetcher) feedStateCopy(url string) (*state.Feed, bool) {
	f.stateMu.RLock()
	defer f.stateMu.RUnlock()

	st, ok := f.state[url]
	if !ok {
		return nil, false
	}
	return st.Clone(), true
}

func (f *fetcher) feedStateSnapshot() map[string]*state.Feed {
	f.stateMu.RLock()
	defer f.stateMu.RUnlock()

	out := make(map[string]*state.Feed, len(f.state))
	for k, v := range f.state {
		out[k] = v.Clone()
	}
	return out
}

func (f *fetcher) saveFeedState(ctx context.Context) error {
	return f.store.SaveState(ctx, f.feedStateSnapshot())
}

func (f *fetcher) markFeedItemsSeen(url string, keys []string, now time.Time) {
	f.stateMu.Lock()
	defer f.stateMu.Unlock()

	st, ok := f.state[url]
	if !ok {
		return
	}
	for _, key := range keys {
		st.CommitPending(key, now)
	}
}

func (f *fetcher) pruneFeedState(keep map[string]struct{}) {
	f.stateMu.Lock()
	defer f.stateMu.Unlock()

	for url := range f.state {
		if _, ok := keep[url]; !ok {
			delete(f.state, url)
		}
	}
}

func (f *fetcher) runLockPath() string { return filepath.Join(f.stateDir, ".run.lock") }

func (f *fetcher) tryLockRun() (func() error, error) {
	lock, err := filelock.Acquire(f.runLockPath())
	if err != nil {
		return nil, err
	}
	return func() error { return releaseRunLock(lock) }, nil
}

func (f *fetcher) lockForEdit() (func() error, error) {
	release, err := f.tryLockRun()
	if errors.Is(err, filelock.ErrLocked) {
		return nil, fmt.Errorf("%w: lock file exists at %s", errAlreadyRunning, f.runLockPath())
	}
	return release, err
}
