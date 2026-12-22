// © 2025 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"go.astrophena.name/base/filelock"
	"go.astrophena.name/base/testutil"
	"go.astrophena.name/plug"
	"go.astrophena.name/plug/plugupgrade"
	"go.astrophena.name/tools/cmd/tgfeed/internal/admin/tgfeed"
	"go.astrophena.name/tools/cmd/tgfeed/internal/state"
	"go.astrophena.name/tools/cmd/tgfeed/internal/stats"
)

const testDefaultErrorTemplate = "Default error template."

func TestAdmin(t *testing.T) {
	t.Parallel()

	dial := func(t *testing.T, endpoint string) *tgfeed.Client {
		t.Helper()
		var d plugupgrade.Dialer
		raw, err := plug.DialFunc(t.Context(), func(ctx context.Context) (net.Conn, error) {
			return d.DialContext(ctx, endpoint)
		}, &tgfeed.Schema, plug.ClientOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { raw.Close() })
		return tgfeed.NewClient(raw)
	}

	setup := func(t *testing.T, fsys fs.FS) (*httptest.Server, *tgfeed.Client, *stats.Store, string) {
		t.Helper()
		stateDir := t.TempDir()

		if fsys != nil {
			if err := os.CopyFS(stateDir, fsys); err != nil {
				t.Fatalf("initializing state directory: %v", err)
			}
		}
		statsStore := stats.OpenMemory(t.Name())
		t.Cleanup(func() {
			if err := statsStore.Close(); err != nil {
				t.Fatalf("closing stats store: %v", err)
			}
		})
		if err := statsStore.Bootstrap(t.Context()); err != nil {
			t.Fatalf("bootstrapping stats store: %v", err)
		}
		if fsys != nil {
			for _, day := range []int{1, 2} {
				if err := statsStore.SaveRun(t.Context(), &stats.Run{
					StartTime:         time.Date(2023, time.January, day, 12, 0, 0, 0, time.UTC),
					FetchRetriesTotal: day,
				}); err != nil {
					t.Fatalf("saving stats run: %v", err)
				}
			}
		}

		cfg := Config{
			Store: state.NewStore(state.Options{
				StateDir:             stateDir,
				DefaultErrorTemplate: testDefaultErrorTemplate,
			}),
			ValidateConfig: func(_ context.Context, content string) error {
				if content == "invalid" {
					return errors.New("broken config")
				}
				return nil
			},
			LockRun: func() (func() error, error) {
				lock, err := filelock.Acquire(filepath.Join(stateDir, ".run.lock"))
				if err != nil {
					return nil, err
				}
				return lock.Close, nil
			},
			StatsStore: statsStore,
		}
		h, err := Handler(cfg)
		if err != nil {
			t.Fatalf("creating handler: %v", err)
		}
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)

		client := dial(t, "ws"+strings.TrimPrefix(srv.URL, "http")+"/plug")
		return srv, client, statsStore, stateDir
	}

	readFile := func(t *testing.T, path string) string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	initialFS := fstest.MapFS{
		"config.star": {Data: []byte(`feed(url="https://example.com")`)},
		"state.json":  {Data: []byte(`{"https://example.com":{"disabled":true,"error_count":3,"last_error":"boom"}}`)},
		"error.tmpl":  {Data: []byte(`Custom error: %v`)},
	}

	t.Run("config_roundtrip", func(t *testing.T) {
		_, client, _, dir := setup(t, initialFS)
		got, err := client.GetConfig(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, got, `feed(url="https://example.com")`)

		// Validation failure returns InvalidInput.
		err = client.SetConfig(t.Context(), tgfeed.SetConfigRequest{Content: "invalid"})
		if inv, ok := errors.AsType[*tgfeed.InvalidInput](err); !ok || !strings.Contains(inv.Message, "invalid config") {
			t.Fatalf("expected InvalidInput, got %v", err)
		}

		want := `feed(url="https://new.example.com")`
		if err := client.SetConfig(t.Context(), tgfeed.SetConfigRequest{Content: want}); err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, readFile(t, filepath.Join(dir, "config.star")), want)
	})

	t.Run("write_conflict_when_run_locked", func(t *testing.T) {
		_, client, _, dir := setup(t, initialFS)
		lockFile, err := filelock.Acquire(filepath.Join(dir, ".run.lock"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = lockFile.Close() })

		err = client.SetConfig(t.Context(), tgfeed.SetConfigRequest{Content: "feed()"})
		if conf, ok := errors.AsType[*tgfeed.Conflict](err); !ok || !strings.Contains(conf.Message, "run is in progress") {
			t.Fatalf("expected Conflict, got %v", err)
		}
	})

	t.Run("state_and_reenable", func(t *testing.T) {
		_, client, _, _ := setup(t, initialFS)
		st, err := client.GetState(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !st["https://example.com"].Disabled {
			t.Fatal("expected feed to start disabled")
		}

		if err := client.ReenableFeed(t.Context(), tgfeed.ReenableFeedRequest{URL: "https://example.com"}); err != nil {
			t.Fatal(err)
		}
		st, err = client.GetState(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, st["https://example.com"].Disabled, false)
		testutil.AssertEqual(t, st["https://example.com"].ErrorCount, int64(0))

		err = client.ReenableFeed(t.Context(), tgfeed.ReenableFeedRequest{URL: "https://missing.example.com"})
		if _, ok := errors.AsType[*tgfeed.NotFound](err); !ok {
			t.Fatalf("expected NotFound, got %v", err)
		}

		// SetState replaces the entire persisted state, not just the supplied keys.
		const newURL = "https://new.example.com"
		replacement := map[string]tgfeed.FeedState{newURL: {LastError: "new error"}}
		if err := client.SetState(t.Context(), tgfeed.SetStateRequest{State: replacement}); err != nil {
			t.Fatal(err)
		}
		st, err = client.GetState(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, len(st), 1)
		testutil.AssertEqual(t, st[newURL].LastError, "new error")
	})

	t.Run("error_template", func(t *testing.T) {
		_, client, _, dir := setup(t, nil)
		got, err := client.GetErrorTemplate(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, got, testDefaultErrorTemplate)

		if err := client.SetErrorTemplate(t.Context(), tgfeed.SetErrorTemplateRequest{Content: "New template"}); err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, readFile(t, filepath.Join(dir, "error.tmpl")), "New template")
	})

	t.Run("stats_list_and_get", func(t *testing.T) {
		_, client, _, _ := setup(t, initialFS)
		runs, err := client.ListRuns(t.Context(), tgfeed.ListRunsRequest{})
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, len(runs), 2)
		testutil.AssertEqual(t, runs[0].StartTime.Format(time.RFC3339), "2023-01-02T12:00:00Z")
		testutil.AssertEqual(t, runs[1].StartTime.Format(time.RFC3339), "2023-01-01T12:00:00Z")

		run, err := client.GetRun(t.Context(), tgfeed.GetRunRequest{StartedAtUnix: runs[0].StartedAtUnix})
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, run.FetchRetriesTotal, int64(2))

		_, err = client.GetRun(t.Context(), tgfeed.GetRunRequest{StartedAtUnix: 1})
		if _, ok := errors.AsType[*tgfeed.NotFound](err); !ok {
			t.Fatalf("expected NotFound, got %v", err)
		}
	})

	t.Run("large_limit_is_capped", func(t *testing.T) {
		_, client, statsStore, _ := setup(t, nil)
		for i := 1; i <= maxRunsLimit+1; i++ {
			if err := statsStore.SaveRun(t.Context(), &stats.Run{StartTime: time.Unix(int64(i), 0)}); err != nil {
				t.Fatal(err)
			}
		}

		runs, err := client.ListRuns(t.Context(), tgfeed.ListRunsRequest{Limit: plug.Some(uint32(math.MaxUint32))})
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, len(runs), maxRunsLimit)
	})

	t.Run("native_plug_upgrade_and_schema_browser", func(t *testing.T) {
		srv, _, _, _ := setup(t, initialFS)

		// Schema browser at root.
		resp, err := srv.Client().Get(srv.URL + "/index.md")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		testutil.AssertEqual(t, resp.StatusCode, http.StatusOK)

		// The JSON endpoint remains usable without the generated HTTP client.
		resp, err = srv.Client().Get(srv.URL + "/api/config")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		testutil.AssertEqual(t, resp.StatusCode, http.StatusOK)
		var config string
		if err := json.NewDecoder(resp.Body).Decode(&config); err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, config, `feed(url="https://example.com")`)

		// In addition to WebSockets, /plug still accepts a native HTTP Upgrade.
		rpcClient := dial(t, srv.URL+"/plug")
		cfgText, err := rpcClient.GetConfig(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, cfgText, `feed(url="https://example.com")`)

		runs, err := rpcClient.ListRuns(t.Context(), tgfeed.ListRunsRequest{Limit: plug.Some(uint32(1))})
		if err != nil {
			t.Fatal(err)
		}
		testutil.AssertEqual(t, len(runs), 1)
	})
}
