// © 2025 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"go.astrophena.name/base/filelock"
	"go.astrophena.name/base/testutil"
	"go.astrophena.name/tools/cmd/tgfeed/internal/state"
	"go.astrophena.name/tools/cmd/tgfeed/internal/stats"
)

const testDefaultErrorTemplate = "Default error template."

type statsView struct {
	StartTime time.Time `json:"start_time"`
}

func TestAdmin(t *testing.T) {
	t.Parallel()

	setup := func(t *testing.T, fsys fs.FS) (Config, string) {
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
					StartTime: time.Date(2023, time.January, day, 12, 0, 0, 0, time.UTC),
				}); err != nil {
					t.Fatalf("saving stats run: %v", err)
				}
			}
		}

		return Config{
			Store: state.NewStore(state.Options{
				StateDir:             stateDir,
				DefaultErrorTemplate: testDefaultErrorTemplate,
			}),
			ValidateConfig: func(context.Context, string) error {
				return errors.New("broken config")
			},
			IsRunLocked: func() bool {
				return filelock.IsLocked(filepath.Join(stateDir, ".run.lock"))
			},
			StatsStore: statsStore,
			StaticHashName: func(context.Context, string) string {
				return "static-test"
			},
		}, stateDir
	}

	doRequest := func(t *testing.T, cfg Config, r *http.Request) *httptest.ResponseRecorder {
		t.Helper()
		h, err := Handler(cfg)
		if err != nil {
			t.Fatalf("creating handler: %v", err)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	runTest := func(t *testing.T, cfg Config, r *http.Request, wantCode int, wantBody string) {
		t.Helper()
		w := doRequest(t, cfg, r)
		testutil.AssertEqual(t, w.Code, wantCode)
		if wantBody != "" && !strings.Contains(w.Body.String(), wantBody) {
			t.Errorf("response body = %q, want to contain %q", w.Body.String(), wantBody)
		}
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
		"state.json":  {Data: []byte(`{}`)},
		"error.tmpl":  {Data: []byte(`Custom error: %v`)},
	}

	t.Run("get_config", func(t *testing.T) {
		cfg, _ := setup(t, initialFS)
		runTest(t, cfg, httptest.NewRequest(http.MethodGet, "/api/config", nil), http.StatusOK, `feed(url="https://example.com")`)
	})
	t.Run("put_config_success", func(t *testing.T) {
		cfg, dir := setup(t, nil)
		cfg.ValidateConfig = func(context.Context, string) error { return nil }
		body := `feed(url="https://new.example.com")`
		runTest(t, cfg, httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(body)), http.StatusNoContent, "")
		testutil.AssertEqual(t, readFile(t, filepath.Join(dir, "config.star")), body)
	})
	t.Run("put_config_invalid", func(t *testing.T) {
		cfg, _ := setup(t, nil)
		runTest(t, cfg, httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(`invalid starlark`)), http.StatusBadRequest, "invalid config")
	})
	t.Run("put_config_locked", func(t *testing.T) {
		cfg, dir := setup(t, initialFS)
		lockFile, err := filelock.Acquire(filepath.Join(dir, ".run.lock"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := lockFile.Close(); err != nil {
				t.Fatal(err)
			}
		})
		runTest(t, cfg, httptest.NewRequest(http.MethodPut, "/api/config", strings.NewReader(`feed()`)), http.StatusConflict, "run is in progress")
	})

	t.Run("get_state", func(t *testing.T) {
		cfg, _ := setup(t, initialFS)
		runTest(t, cfg, httptest.NewRequest(http.MethodGet, "/api/state", nil), http.StatusOK, `{}`)
	})
	t.Run("put_state_success", func(t *testing.T) {
		cfg, dir := setup(t, nil)
		body := `{"https://new.example.com":{}}`
		runTest(t, cfg, httptest.NewRequest(http.MethodPut, "/api/state", strings.NewReader(body)), http.StatusNoContent, "")
		testutil.AssertEqual(t, readFile(t, filepath.Join(dir, "state.json")), body)
	})
	t.Run("put_state_invalid_json", func(t *testing.T) {
		cfg, _ := setup(t, nil)
		runTest(t, cfg, httptest.NewRequest(http.MethodPut, "/api/state", strings.NewReader(`{invalid`)), http.StatusBadRequest, "invalid JSON")
	})

	t.Run("get_error_template", func(t *testing.T) {
		cfg, _ := setup(t, initialFS)
		runTest(t, cfg, httptest.NewRequest(http.MethodGet, "/api/error-template", nil), http.StatusOK, "Custom error: %v")
	})
	t.Run("get_error_template_default", func(t *testing.T) {
		cfg, _ := setup(t, nil)
		runTest(t, cfg, httptest.NewRequest(http.MethodGet, "/api/error-template", nil), http.StatusOK, testDefaultErrorTemplate)
	})
	t.Run("put_error_template", func(t *testing.T) {
		cfg, dir := setup(t, nil)
		body := "New template"
		runTest(t, cfg, httptest.NewRequest(http.MethodPut, "/api/error-template", strings.NewReader(body)), http.StatusNoContent, "")
		testutil.AssertEqual(t, readFile(t, filepath.Join(dir, "error.tmpl")), body)
	})

	t.Run("get_stats_json", func(t *testing.T) {
		cfg, _ := setup(t, initialFS)
		w := doRequest(t, cfg, httptest.NewRequest(http.MethodGet, "/api/stats", nil))
		testutil.AssertEqual(t, w.Code, http.StatusOK)
		testutil.AssertEqual(t, w.Header().Get("Content-Type"), "application/json; charset=utf-8")

		var got []statsView
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 {
			t.Fatalf("expected 2 stats entries, got %d", len(got))
		}
		// Newest first.
		testutil.AssertEqual(t, got[0].StartTime.Format(time.RFC3339), "2023-01-02T12:00:00Z")
		testutil.AssertEqual(t, got[1].StartTime.Format(time.RFC3339), "2023-01-01T12:00:00Z")
	})
	t.Run("get_stats_json_empty", func(t *testing.T) {
		cfg, _ := setup(t, nil)
		runTest(t, cfg, httptest.NewRequest(http.MethodGet, "/api/stats", nil), http.StatusNotFound, "No stats available")
	})

	t.Run("stats_page", func(t *testing.T) {
		cfg, _ := setup(t, initialFS)
		w := doRequest(t, cfg, httptest.NewRequest(http.MethodGet, "/stats", nil))
		testutil.AssertEqual(t, w.Code, http.StatusOK)
		body := w.Body.String()
		for _, want := range []string{"This chart can't be rendered.", "Refresh stats", "Fetch retries", "Across 0 feeds"} {
			if !strings.Contains(body, want) {
				t.Errorf("response body does not contain %q", want)
			}
		}
		if strings.Contains(body, "Track latest") {
			t.Error("latest-run view contains Track latest control")
		}
		saveStart := strings.Index(body, `id="save-all"`)
		if saveStart < 0 {
			t.Fatal("response body does not contain save-all control")
		}
		saveEnd := strings.Index(body[saveStart:], ">")
		if saveEnd < 0 || !strings.Contains(body[saveStart:saveStart+saveEnd], " hidden") {
			t.Fatal("save-all control is not hidden on stats page")
		}
	})
	t.Run("selected_stats_run_can_track_latest", func(t *testing.T) {
		cfg, _ := setup(t, initialFS)
		runTest(t, cfg, httptest.NewRequest(http.MethodGet, "/stats?started_at_unix=1672574400", nil), http.StatusOK, "Track latest")
	})
	t.Run("stats_fragment", func(t *testing.T) {
		cfg, _ := setup(t, initialFS)
		req := httptest.NewRequest(http.MethodGet, "/stats?auto_refresh=true", nil)
		req.Header.Set("HX-Target", "stats-content")
		w := doRequest(t, cfg, req)
		testutil.AssertEqual(t, w.Code, http.StatusOK)
		body := w.Body.String()
		if !strings.Contains(body, `id="stats-content"`) || !strings.Contains(body, `hx-trigger="every 30s"`) {
			t.Fatalf("unexpected stats fragment: %s", body)
		}
		if strings.Contains(body, "<!DOCTYPE html>") {
			t.Fatalf("fragment contains page layout: %s", body)
		}
	})
	t.Run("stats_invalid_query", func(t *testing.T) {
		cfg, _ := setup(t, initialFS)
		runTest(t, cfg, httptest.NewRequest(http.MethodGet, "/stats?auto_refresh=invalid", nil), http.StatusOK, `invalid &#34;auto_refresh&#34; query parameter`)
	})
	t.Run("stats_missing_selected_run", func(t *testing.T) {
		cfg, _ := setup(t, initialFS)
		runTest(t, cfg, httptest.NewRequest(http.MethodGet, "/stats?started_at_unix=1", nil), http.StatusOK, "selected run 1 is no longer available")
	})
	t.Run("reject_unknown_fragment", func(t *testing.T) {
		cfg, _ := setup(t, initialFS)
		req := httptest.NewRequest(http.MethodGet, "/stats", nil)
		req.Header.Set("HX-Target", "unknown")
		runTest(t, cfg, req, http.StatusBadRequest, "Your request is invalid")
	})
	t.Run("configuration_page", func(t *testing.T) {
		cfg, _ := setup(t, initialFS)
		w := doRequest(t, cfg, httptest.NewRequest(http.MethodGet, "/config", nil))
		testutil.AssertEqual(t, w.Code, http.StatusOK)
		body := w.Body.String()
		for _, want := range []string{
			`data-code-editor`, "Reload all", "Save all",
			`href="/stats"`, `href="/config"`, `formaction="/config/config"`, `formmethod="post"`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("response body does not contain %q", want)
			}
		}
	})
	t.Run("save_config_form", func(t *testing.T) {
		cfg, _ := setup(t, nil)
		cfg.ValidateConfig = func(context.Context, string) error { return nil }
		body := "config=" + url.QueryEscape(`feed(url="https://form.example.com")`)
		req := httptest.NewRequest(http.MethodPost, "/config/config", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Target", "config-panel")
		runTest(t, cfg, req, http.StatusOK, "Synced")
	})
	t.Run("save_invalid_config_form", func(t *testing.T) {
		cfg, _ := setup(t, nil)
		body := "config=" + url.QueryEscape("broken")
		req := httptest.NewRequest(http.MethodPost, "/config/config", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Target", "config-panel")
		runTest(t, cfg, req, http.StatusOK, "invalid config")
	})
	t.Run("save_locked_config_form", func(t *testing.T) {
		cfg, dir := setup(t, initialFS)
		lockFile, err := filelock.Acquire(filepath.Join(dir, ".run.lock"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := lockFile.Close(); err != nil {
				t.Error(err)
			}
		})
		body := "config=" + url.QueryEscape(`feed(url="https://form.example.com")`)
		req := httptest.NewRequest(http.MethodPost, "/config/config", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Target", "config-panel")
		runTest(t, cfg, req, http.StatusOK, "run is in progress")
	})
	t.Run("save_all_reports_partial_failure", func(t *testing.T) {
		cfg, dir := setup(t, initialFS)
		body := url.Values{
			"config":         {"broken"},
			"error_template": {"Updated template"},
		}.Encode()
		req := httptest.NewRequest(http.MethodPost, "/config", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("HX-Target", "dashboard-content")
		runTest(t, cfg, req, http.StatusOK, "Some changes failed to save")
		testutil.AssertEqual(t, readFile(t, filepath.Join(dir, "error.tmpl")), "Updated template")
	})
}
