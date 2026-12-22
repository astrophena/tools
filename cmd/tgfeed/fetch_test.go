// © 2025 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"go.astrophena.name/base/cli"
	"go.astrophena.name/base/syncx"
	"go.astrophena.name/base/testutil"
	"go.astrophena.name/base/tgbot"
	"go.astrophena.name/tools/cmd/tgfeed/internal/state"
	"go.astrophena.name/tools/cmd/tgfeed/internal/stats"

	"github.com/mmcdole/gofeed"
	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

func TestRetryExhaustionCountsAsFailure(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) {
		var attempts atomic.Int32
		env := newDefaultTestEnv(t, map[string]http.HandlerFunc{
			atomFeedRoute: func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				http.Error(w, "service unavailable", http.StatusServiceUnavailable)
			},
		})
		f := newTestFetcher(t, env)
		if err := f.run(t.Context()); err != nil {
			t.Fatal(err)
		}

		st := env.state(t)[atomFeedURL]
		testutil.AssertEqual(t, attempts.Load(), int32(retryLimit+1))
		testutil.AssertEqual(t, st.ErrorCount, 1)
		testutil.AssertEqual(t, st.FetchFailCount, int64(1))
		if !strings.Contains(st.LastError, fmt.Sprintf("retry limit exceeded after %d retries", retryLimit)) {
			t.Fatalf("unexpected last error: %q", st.LastError)
		}

		f.stats.ReadAccess(func(s *stats.Run) {
			testutil.AssertEqual(t, s.FailedFeeds, 1)
			testutil.AssertEqual(t, s.SuccessFeeds, 0)
			testutil.AssertEqual(t, s.NotModifiedFeeds, 0)
			testutil.AssertEqual(t, s.FetchRetriesTotal, retryLimit)
			testutil.AssertEqual(t, s.FeedsRetriedCount, 1)
			testutil.AssertEqual(t, s.HTTP5xxCount, retryLimit+1)
		})
	})
}

func TestDisablingAndReenablingFailingFeed(t *testing.T) {
	t.Parallel()

	env := newDefaultTestEnv(t, map[string]http.HandlerFunc{
		atomFeedRoute: func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "I'm a teapot.", http.StatusTeapot)
		},
	})
	f := newTestFetcher(t, env)

	for range errorThreshold {
		if err := f.run(t.Context()); err != nil {
			t.Fatal(err)
		}
	}

	st := env.state(t)[atomFeedURL]
	testutil.AssertEqual(t, st.Disabled, true)
	testutil.AssertEqual(t, st.ErrorCount, errorThreshold)
	testutil.AssertEqual(t, st.LastError, "want 200, got 418: I'm a teapot.\n")
	testutil.AssertEqual(t, len(env.sentMessages), 1)

	if err := f.reenable(t.Context(), atomFeedURL); err != nil {
		t.Fatal(err)
	}
	st = env.state(t)[atomFeedURL]
	testutil.AssertEqual(t, st.Disabled, false)
	testutil.AssertEqual(t, st.ErrorCount, 0)
	testutil.AssertEqual(t, st.LastError, "")
}

func TestFetchWithIfModifiedSinceAndETag(t *testing.T) {
	t.Parallel()

	const (
		ifModifiedSince = "Tue, 25 Jun 2024 12:00:00 GMT"
		eTag            = "test"
	)

	env := newDefaultTestEnv(t, map[string]http.HandlerFunc{
		atomFeedRoute: func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("If-Modified-Since") == ifModifiedSince && r.Header.Get("If-None-Match") == eTag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Last-Modified", ifModifiedSince)
			w.Header().Set("ETag", eTag)
			w.Write(atomFeed)
		},
	})
	f := newTestFetcher(t, env)

	if err := f.run(t.Context()); err != nil {
		t.Fatal(err)
	}
	st := env.state(t)[atomFeedURL]
	testutil.AssertEqual(t, st.LastModified, ifModifiedSince)
	testutil.AssertEqual(t, st.ETag, eTag)
	f.stats.ReadAccess(func(s *stats.Run) {
		testutil.AssertEqual(t, s.NotModifiedFeeds, 0)
	})

	if err := f.run(t.Context()); err != nil {
		t.Fatal(err)
	}
	st = env.state(t)[atomFeedURL]
	testutil.AssertEqual(t, st.LastModified, ifModifiedSince)
	testutil.AssertEqual(t, st.ETag, eTag)
	f.stats.ReadAccess(func(s *stats.Run) {
		testutil.AssertEqual(t, s.NotModifiedFeeds, 1)
	})
}

//go:embed testdata/feeds/atom_rules.xml
var rulesAtomFeed []byte

func TestBlockAndKeepRules(t *testing.T) {
	t.Parallel()

	testutil.RunGolden(t, "testdata/rules/*.star", func(t *testing.T, match string) []byte {
		t.Parallel()

		config := readFile(t, match)
		initial := map[string]*state.Feed{
			atomFeedURL: {LastUpdated: time.Time{}},
		}
		env := newTestEnv(t, stateArchive(t, config, initial), map[string]http.HandlerFunc{
			atomFeedRoute: func(w http.ResponseWriter, r *http.Request) {
				w.Write(rulesAtomFeed)
			},
		})

		f := newTestFetcher(t, env)
		if err := f.run(t.Context()); err != nil {
			if filepath.Base(match) == "invalid.star" {
				return []byte("rule error\n")
			}
			t.Fatal(err)
		}
		return env.sortedSentMessagesJSON(t)
	}, *updateGolden)
}

func TestDigestAndFormat(t *testing.T) {
	t.Parallel()

	testutil.RunGolden(t, "testdata/digest/*.star", func(t *testing.T, match string) []byte {
		t.Parallel()

		config := readFile(t, match)
		initial := map[string]*state.Feed{
			atomFeedURL: {LastUpdated: time.Time{}},
		}
		env := newTestEnv(t, stateArchive(t, config, initial), map[string]http.HandlerFunc{
			atomFeedRoute: func(w http.ResponseWriter, r *http.Request) {
				w.Write(atomFeed)
			},
		})

		f := newTestFetcher(t, env)
		if err := f.run(t.Context()); err != nil {
			t.Fatal(err)
		}
		return env.sortedSentMessagesJSON(t)
	}, *updateGolden)
}

func TestAlwaysSendNewItems(t *testing.T) {
	t.Parallel()

	recentDate := time.Now().Add(-24 * time.Hour).Format(time.RFC3339)
	oldDate := time.Now().Add(-20 * 24 * time.Hour).Format(time.RFC3339) // > 14 days
	newRecentDate := time.Now().Add(-2 * 24 * time.Hour).Format(time.RFC3339)

	feedContent1 := fmt.Sprintf(string(readFile(t, "testdata/new_items/feed1.xml.tmpl")), recentDate, oldDate)
	feedContent2 := fmt.Sprintf(string(readFile(t, "testdata/new_items/feed2.xml.tmpl")), recentDate, newRecentDate)
	config := readFile(t, "testdata/new_items/config.star")

	var (
		mu      sync.Mutex
		content = feedContent1
	)
	env := newTestEnv(t, stateArchive(t, config, map[string]*state.Feed{}), map[string]http.HandlerFunc{
		atomFeedRoute: func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			w.Write([]byte(content))
		},
	})

	f := newTestFetcher(t, env)
	if err := f.run(t.Context()); err != nil {
		t.Fatal(err)
	}
	testutil.AssertEqual(t, len(env.sentMessages), 0)

	s := env.state(t)[atomFeedURL]
	if _, ok := s.SeenItems["item1"]; !ok {
		t.Errorf("item1 should be in SeenItems")
	}
	if _, ok := s.SeenItems["item2"]; ok {
		t.Errorf("item2 should not be in SeenItems (too old)")
	}

	mu.Lock()
	content = feedContent2
	mu.Unlock()

	if err := f.run(t.Context()); err != nil {
		t.Fatal(err)
	}
	testutil.AssertEqual(t, len(env.sentMessages), 1)
	got := env.sentText(t, 0)
	if !strings.Contains(got, "New item with old date") || !strings.Contains(got, "#examplecom") {
		t.Errorf("sent message = %q, want title and #examplecom", got)
	}

	// Third run with identical feed sends nothing.
	if err := f.run(t.Context()); err != nil {
		t.Fatal(err)
	}
	testutil.AssertEqual(t, len(env.sentMessages), 1)
}

func TestDecideFeedItem(t *testing.T) {
	t.Parallel()

	now := time.Now()
	recent := now.Add(-1 * time.Hour)
	old := now.Add(-15 * 24 * time.Hour)

	cases := map[string]struct {
		fd                   *feed
		st                   *state.Feed
		item                 *gofeed.Item
		exists               bool
		seenItemsInitialized bool
		wantProcess          bool
		wantMarkSeen         string
		wantSkip             stats.SkipReason
	}{
		"always_send_prefers_published_over_updated": {
			fd:       &feed{alwaysSendNewItems: true},
			st:       &state.Feed{SeenItems: map[string]time.Time{}},
			item:     &gofeed.Item{GUID: "id", PublishedParsed: &old, UpdatedParsed: &recent},
			exists:   true,
			wantSkip: stats.SkipOld,
		},
		"always_send_falls_back_to_updated": {
			fd:           &feed{alwaysSendNewItems: true},
			st:           &state.Feed{SeenItems: map[string]time.Time{}},
			item:         &gofeed.Item{GUID: "id", UpdatedParsed: &recent},
			exists:       true,
			wantProcess:  true,
			wantMarkSeen: "id",
		},
		"always_send_suppresses_migration_run": {
			fd:                   &feed{alwaysSendNewItems: true},
			st:                   &state.Feed{SeenItems: map[string]time.Time{}},
			item:                 &gofeed.Item{GUID: "id", PublishedParsed: &recent},
			exists:               true,
			seenItemsInitialized: true,
			wantMarkSeen:         "id",
		},
		"regular_prefers_published_over_updated": {
			fd:       &feed{},
			st:       &state.Feed{LastUpdated: now},
			item:     &gofeed.Item{GUID: "id", PublishedParsed: &old, UpdatedParsed: &recent},
			exists:   true,
			wantSkip: stats.SkipOld,
		},
		"regular_falls_back_to_updated": {
			fd:           &feed{},
			st:           &state.Feed{LastUpdated: old},
			item:         &gofeed.Item{GUID: "id", UpdatedParsed: &recent},
			exists:       true,
			wantProcess:  true,
			wantMarkSeen: "id",
		},
		"regular_accepts_nil_timestamp_for_existing_feed": {
			fd:           &feed{},
			st:           &state.Feed{LastUpdated: now},
			item:         &gofeed.Item{GUID: "id"},
			exists:       true,
			wantProcess:  true,
			wantMarkSeen: "id",
		},
		"missing_identity_skipped": {
			fd:       &feed{},
			st:       &state.Feed{},
			item:     &gofeed.Item{Title: "no guid or link", PublishedParsed: &recent},
			exists:   true,
			wantSkip: stats.SkipUnknown,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := decideFeedItem(now, tc.fd, tc.st, tc.exists, tc.seenItemsInitialized, tc.item)
			testutil.AssertEqual(t, got.process, tc.wantProcess)
			testutil.AssertEqual(t, got.markSeen, tc.wantMarkSeen)
			testutil.AssertEqual(t, got.skipReason, tc.wantSkip)
		})
	}
}

type captureSender struct {
	mu       sync.Mutex
	err      error
	messages []tgbot.Message
	ctxErrs  []error
}

func (s *captureSender) Send(ctx context.Context, msg tgbot.Message) ([]int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ctxErrs = append(s.ctxErrs, ctx.Err())
	s.messages = append(s.messages, msg)
	return []int{42}, s.err
}

func TestRunCommandPreservesDeliveryError(t *testing.T) {
	t.Parallel()

	env := newDefaultTestEnv(t, map[string]http.HandlerFunc{
		atomFeedRoute: func(w http.ResponseWriter, _ *http.Request) {
			w.Write(atomFeed)
		},
	})
	f := newTestFetcher(t, env)
	wantErr := errors.New("delivery failed")
	f.sender = &captureSender{err: wantErr}

	err := f.Run(cli.WithEnv(t.Context(), &cli.Env{
		Args:   []string{"run"},
		Getenv: func(string) string { return "" },
		Stdin:  strings.NewReader(""),
		Stdout: t.Output(),
		Stderr: t.Output(),
	}))
	if !errors.Is(err, wantErr) {
		t.Fatalf("run error = %v, want delivery error", err)
	}
}

func TestDeliverUpdatesAcknowledgmentAndDrain(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		cancelContext bool
		ackErr        error
		wantErr       bool
		wantSeen      bool
	}{
		"failed_acknowledgment": {
			ackErr:  errors.New("ack failed"),
			wantErr: true,
		},
		"canceled_parent_context_drains_delivery": {
			cancelContext: true,
			wantSeen:      true,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := &fetcher{
				slog:  slog.Default(),
				state: map[string]*state.Feed{atomFeedURL: state.NewFeed(time.Now())},
			}
			f.stats = syncx.Protect(&stats.Run{})
			mock := &captureSender{}
			f.sender = mock
			ackCalls := 0

			ctx := t.Context()
			if tc.cancelContext {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			err := f.deliverUpdates(ctx, []*update{{
				feed:       &feed{url: atomFeedURL, messageThreadID: 7},
				items:      []*gofeed.Item{{Title: "hello", Link: "https://example.com/a"}},
				dedupeKeys: []string{"item-1"},
				acknowledge: func(context.Context, []string) error {
					ackCalls++
					return tc.ackErr
				},
			}})
			testutil.AssertEqual(t, err != nil, tc.wantErr)
			testutil.AssertEqual(t, ackCalls, 1)
			testutil.AssertEqual(t, mock.messages[0].ThreadID, int64(7))
			testutil.AssertEqual(t, f.state[atomFeedURL].IsSeen("item-1"), tc.wantSeen)
			if tc.cancelContext {
				testutil.AssertEqual(t, mock.ctxErrs, []error{nil})
			}
		})
	}
}

func TestDeliveryDrainDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		done := make(chan error, 1)
		go func() {
			u := &update{
				feed:            &feed{url: atomFeedURL},
				acknowledgeOnly: true,
				acknowledge: func(ctx context.Context, _ []string) error {
					<-ctx.Done()
					return ctx.Err()
				},
			}
			done <- new(fetcher).deliverUpdates(ctx, []*update{u})
		}()
		synctest.Wait()

		// A slow delivery has no drain deadline until the parent is canceled.
		time.Sleep(2 * deliveryDrainTimeout)
		canceledAt := time.Now()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("delivery error = %v, want cancellation", err)
		}
		if elapsed := time.Since(canceledAt); elapsed != deliveryDrainTimeout {
			t.Fatalf("drained for %v, want %v", elapsed, deliveryDrainTimeout)
		}
	})
}

func TestRunReturnsDeliveryFailureWithoutCommittingSeenItems(t *testing.T) {
	t.Parallel()

	var failDelivery atomic.Bool
	failDelivery.Store(true)
	stateMap := map[string]*state.Feed{
		atomFeedURL: {LastUpdated: time.Time{}},
	}
	env := newTestEnv(t, stateArchive(t, []byte(`feed(url="https://example.com/feed.xml")`), stateMap), map[string]http.HandlerFunc{
		atomFeedRoute: func(w http.ResponseWriter, _ *http.Request) {
			w.Write(atomFeed)
		},
		sendTelegram: func(w http.ResponseWriter, _ *http.Request) {
			if failDelivery.Load() {
				http.Error(w, "telegram unavailable", http.StatusServiceUnavailable)
				return
			}
			w.Write([]byte(`{"ok":true,"result":{"message_id":42}}`))
		},
	})
	f := newTestFetcher(t, env)

	err := f.run(t.Context())
	if err == nil || !strings.Contains(err.Error(), "sending update") {
		t.Fatalf("run error = %v, want delivery failure", err)
	}
	failedState := env.state(t)[atomFeedURL]
	if got := len(failedState.SeenItems); got != 0 {
		t.Fatalf("seen items = %d, want 0 after failed delivery", got)
	}
	if got := len(failedState.PendingItems); got == 0 {
		t.Fatal("failed delivery was not persisted as pending")
	}

	failDelivery.Store(false)
	if err := f.run(t.Context()); err != nil {
		t.Fatal(err)
	}
	deliveredState := env.state(t)[atomFeedURL]
	if got := len(deliveredState.PendingItems); got != 0 {
		t.Fatalf("pending items = %d, want 0 after retry succeeds", got)
	}
	if got := len(deliveredState.SeenItems); got == 0 {
		t.Fatal("successful retry did not commit seen items")
	}
}

func TestFormatterFailureDoesNotCommitSeenItem(t *testing.T) {
	t.Parallel()

	globals, err := starlark.ExecFileOptions(&syntax.FileOptions{}, &starlark.Thread{Name: "test"},
		"format.star", "def format(item):\n  return 1 / 0\n", nil)
	if err != nil {
		t.Fatal(err)
	}

	f := &fetcher{
		slog:   slog.Default(),
		state:  map[string]*state.Feed{atomFeedURL: state.NewFeed(time.Now())},
		sender: &captureSender{},
	}
	f.stats = syncx.Protect(&stats.Run{})
	err = f.sendUpdate(t.Context(), &update{
		feed:       &feed{url: atomFeedURL, format: globals["format"].(*starlark.Function)},
		items:      []*gofeed.Item{{Title: "hello", Link: "https://example.com/a"}},
		dedupeKeys: []string{"item-1"},
	})
	if err == nil || !strings.Contains(err.Error(), "formatting update") {
		t.Fatalf("send error = %v, want formatting failure", err)
	}
	if f.state[atomFeedURL].IsSeen("item-1") {
		t.Fatal("formatter failure committed item as seen")
	}
	f.stats.ReadAccess(func(s *stats.Run) {
		testutil.AssertEqual(t, s.MessagesFormattingFailed, 1)
	})
}
