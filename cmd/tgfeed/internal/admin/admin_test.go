// © 2025 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package admin

import (
	"context"
	"errors"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.astrophena.name/base/filelock"
	"go.astrophena.name/base/request"
	"go.astrophena.name/base/testutil"
	"go.astrophena.name/plug"
	"go.astrophena.name/plug/plugupgrade"
	"go.astrophena.name/tools/cmd/tgfeed/internal/admin/tgfeed"
	"go.astrophena.name/tools/cmd/tgfeed/internal/state"
	"go.astrophena.name/tools/cmd/tgfeed/internal/stats"
)

const (
	testDefaultErrorTemplate = "Default error template."
	testConfig               = `feed(url="https://example.com")`
)

type adminFixture struct {
	server *httptest.Server
	client *tgfeed.Client
	runs   *stats.Store
	dir    string
}

func newAdminFixture(t *testing.T, scheme string, files map[string]string) *adminFixture {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runs := stats.OpenMemory(t.Name())
	t.Cleanup(func() {
		if err := runs.Close(); err != nil {
			t.Errorf("closing stats store: %v", err)
		}
	})
	if err := runs.Bootstrap(t.Context()); err != nil {
		t.Fatal(err)
	}

	cfg := Config{
		Store: state.NewStore(state.Options{
			StateDir:             dir,
			DefaultErrorTemplate: testDefaultErrorTemplate,
		}),
		ValidateConfig: func(_ context.Context, content string) error {
			if content == "invalid" {
				return errors.New("broken config")
			}
			return nil
		},
		LockRun: func() (func() error, error) {
			lock, err := filelock.Acquire(filepath.Join(dir, ".run.lock"))
			if err != nil {
				return nil, err
			}
			return lock.Close, nil
		},
		StatsStore: runs,
	}
	h, err := Handler(cfg)
	if err != nil {
		t.Fatalf("creating handler: %v", err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	endpoint := scheme + "://" + srv.Listener.Addr().String() + "/plug"
	var dialer plugupgrade.Dialer
	raw, err := plug.DialFunc(t.Context(), func(ctx context.Context) (net.Conn, error) {
		return dialer.DialContext(ctx, endpoint)
	}, &tgfeed.Schema, plug.ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	return &adminFixture{server: srv, client: tgfeed.NewClient(raw), runs: runs, dir: dir}
}

func TestAdmin(t *testing.T) {
	t.Parallel()

	readFile := func(t *testing.T, path string) string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	t.Run("config_roundtrip", func(t *testing.T) {
		f := newAdminFixture(t, "ws", map[string]string{"config.star": testConfig})
		got, err := f.client.GetConfig(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, got, testConfig)

		err = f.client.SetConfig(t.Context(), tgfeed.SetConfigRequest{Content: "invalid"})
		if inv, ok := errors.AsType[*tgfeed.InvalidInput](err); !ok || !strings.Contains(inv.Message, "invalid config") {
			t.Fatalf("expected InvalidInput, got %v", err)
		}

		want := `feed(url="https://new.example.com")`
		if err := f.client.SetConfig(t.Context(), tgfeed.SetConfigRequest{Content: want}); err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, readFile(t, filepath.Join(f.dir, "config.star")), want)
	})

	t.Run("write_conflict_when_run_locked", func(t *testing.T) {
		f := newAdminFixture(t, "ws", nil)
		lockFile, err := filelock.Acquire(filepath.Join(f.dir, ".run.lock"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = lockFile.Close() })

		err = f.client.SetConfig(t.Context(), tgfeed.SetConfigRequest{Content: "feed()"})
		if conf, ok := errors.AsType[*tgfeed.Conflict](err); !ok || !strings.Contains(conf.Message, "run is in progress") {
			t.Fatalf("expected Conflict, got %v", err)
		}
	})

	t.Run("state_and_reenable", func(t *testing.T) {
		f := newAdminFixture(t, "ws", map[string]string{
			"state.json": `{"https://example.com":{"disabled":true,"error_count":3,"last_error":"boom"}}`,
		})
		st, err := f.client.GetState(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !st["https://example.com"].Disabled {
			t.Fatal("expected feed to start disabled")
		}

		if err := f.client.ReenableFeed(t.Context(), tgfeed.ReenableFeedRequest{URL: "https://example.com"}); err != nil {
			t.Fatal(err)
		}
		st, err = f.client.GetState(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		feed, ok := st["https://example.com"]
		if !ok {
			t.Fatal("reenabled feed disappeared")
		}
		testutil.AssertEqual(t, feed.Disabled, false)
		testutil.AssertEqual(t, feed.ErrorCount, int64(0))

		err = f.client.ReenableFeed(t.Context(), tgfeed.ReenableFeedRequest{URL: "https://missing.example.com"})
		if _, ok := errors.AsType[*tgfeed.NotFound](err); !ok {
			t.Fatalf("expected NotFound, got %v", err)
		}

		// SetState replaces the entire persisted state, not just the supplied keys.
		const newURL = "https://new.example.com"
		at := time.Date(2023, time.January, 1, 0, 0, 0, 0, time.UTC)
		replacement := map[string]tgfeed.FeedState{newURL: {
			LastError:    "new error",
			SeenItems:    map[string]time.Time{"seen": at},
			PendingItems: map[string]time.Time{"pending": at},
		}}
		if err := f.client.SetState(t.Context(), tgfeed.SetStateRequest{State: replacement}); err != nil {
			t.Fatal(err)
		}
		st, err = f.client.GetState(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, st, replacement)
	})

	t.Run("error_template", func(t *testing.T) {
		f := newAdminFixture(t, "ws", nil)
		got, err := f.client.GetErrorTemplate(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, got, testDefaultErrorTemplate)

		if err := f.client.SetErrorTemplate(t.Context(), tgfeed.SetErrorTemplateRequest{Content: "New template"}); err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, readFile(t, filepath.Join(f.dir, "error.tmpl")), "New template")
	})

	t.Run("stats_list_and_get", func(t *testing.T) {
		f := newAdminFixture(t, "ws", nil)
		for _, day := range []int{1, 2} {
			if err := f.runs.SaveRun(t.Context(), &stats.Run{
				StartTime:         time.Date(2023, time.January, day, 12, 0, 0, 0, time.UTC),
				FetchRetriesTotal: day,
			}); err != nil {
				t.Fatal(err)
			}
		}
		runs, err := f.client.ListRuns(t.Context(), tgfeed.ListRunsRequest{})
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, len(runs), 2)
		testutil.AssertEqual(t, runs[0].StartTime.Format(time.RFC3339), "2023-01-02T12:00:00Z")
		testutil.AssertEqual(t, runs[1].StartTime.Format(time.RFC3339), "2023-01-01T12:00:00Z")

		limited, err := f.client.ListRuns(t.Context(), tgfeed.ListRunsRequest{Limit: plug.Some(uint32(1))})
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, limited, runs[:1])

		run, err := f.client.GetRun(t.Context(), tgfeed.GetRunRequest{StartedAtUnix: runs[0].StartedAtUnix})
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, run.FetchRetriesTotal, int64(2))

		_, err = f.client.GetRun(t.Context(), tgfeed.GetRunRequest{StartedAtUnix: 1})
		if _, ok := errors.AsType[*tgfeed.NotFound](err); !ok {
			t.Fatalf("expected NotFound, got %v", err)
		}
	})

	t.Run("large_limit_is_capped", func(t *testing.T) {
		f := newAdminFixture(t, "ws", nil)
		for i := 1; i <= maxRunsLimit+1; i++ {
			if err := f.runs.SaveRun(t.Context(), &stats.Run{StartTime: time.Unix(int64(i), 0)}); err != nil {
				t.Fatal(err)
			}
		}

		runs, err := f.client.ListRuns(t.Context(), tgfeed.ListRunsRequest{Limit: plug.Some(uint32(math.MaxUint32))})
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, len(runs), maxRunsLimit)
	})

	t.Run("native_plug_upgrade_and_schema_browser", func(t *testing.T) {
		f := newAdminFixture(t, "http", map[string]string{"config.star": testConfig})
		cfg, err := f.client.GetConfig(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, cfg, testConfig)

		// The schema browser and JSON route also work without a Plug client.
		if _, err := request.Make[request.IgnoreResponse](t.Context(), request.Params{
			Method:     http.MethodGet,
			URL:        f.server.URL + "/index.md",
			HTTPClient: f.server.Client(),
		}); err != nil {
			t.Fatal(err)
		}
		cfg, err = request.Make[string](t.Context(), request.Params{
			Method:     http.MethodGet,
			URL:        f.server.URL + "/api/config",
			HTTPClient: f.server.Client(),
		})
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, cfg, testConfig)
	})
}
