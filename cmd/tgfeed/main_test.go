// © 2024 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"go.astrophena.name/base/cli"
	"go.astrophena.name/base/cli/clitest"
	"go.astrophena.name/base/testutil"
	"go.astrophena.name/base/txtar"
	"go.astrophena.name/tools/cmd/tgfeed/internal/state"
)

var updateGolden = flag.Bool("update", false, "update golden files in testdata")

// Typical Telegram Bot API token, copied from docs.
const tgToken = "123456:ABC-DEF1234ghIkl-zyx57W2v1u123ew11"

var (
	//go:embed testdata/data/default.txtar
	defaultTxtar []byte
	//go:embed testdata/data/github_notifications.txtar
	githubNotificationsTxtar []byte

	//go:embed testdata/feeds/atom.xml
	atomFeed      []byte
	atomFeedRoute = "GET example.com/feed.xml"
	atomFeedURL   = "https://example.com/feed.xml"
)

func TestFetcherMain(t *testing.T) {
	t.Parallel()

	clitest.Run(t, func(t *testing.T) *fetcher {
		return newTestFetcher(t, newDefaultTestEnv(t, map[string]http.HandlerFunc{
			atomFeedRoute: func(w http.ResponseWriter, r *http.Request) {
				w.Write(atomFeed)
			},
		}))
	}, map[string]clitest.Case[*fetcher]{
		"returns_an_error_without_flags": {
			Args:    []string{},
			WantErr: cli.ErrInvalidArgs,
		},
		"run": {
			Args:               []string{"run"},
			WantNothingPrinted: true,
		},
		"run_dry": {
			Args: []string{"-dry", "run"},
		},
		"edit_without_defined_editor": {
			Args:    []string{"edit"},
			WantErr: errNoEditor,
		},
		"list_feeds": {
			Args: []string{"feeds"},
		},
		"reenable_command_without_arguments": {
			Args:    []string{"reenable"},
			WantErr: cli.ErrInvalidArgs,
		},
		"reenable_disabled_feed": {
			Args:               []string{"reenable", "https://example.com/disabled.xml"},
			WantNothingPrinted: true,
			CheckFunc: func(t *testing.T, f *fetcher) {
				st, ok := f.feedStateCopy("https://example.com/disabled.xml")
				testutil.AssertEqual(t, ok, true)
				testutil.AssertEqual(t, st.Disabled, false)
			},
		},
		"reenable_non_existent_feed": {
			Args:    []string{"reenable", "https://example.com/non-existent.xml"},
			WantErr: errNoFeed,
		},
	})
}

func TestRemoteClientDoesNotCreateStateDir(t *testing.T) {
	t.Parallel()

	mux := http.NewServeMux()
	mux.HandleFunc("/api/config", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`"feed(url=\"https://example.com/feed.xml\")"`))
	})
	mux.HandleFunc("/api/state", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{}`))
	})
	mux.HandleFunc("/api/error-template", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`"test"`))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	xdgStateHome := t.TempDir()
	env := &cli.Env{
		Args: []string{"-remote", server.URL, "feeds"},
		Getenv: func(key string) string {
			if key == "XDG_STATE_HOME" {
				return xdgStateHome
			}
			return ""
		},
		Stdin:  strings.NewReader(""),
		Stdout: io.Discard,
		Stderr: io.Discard,
	}
	if err := cli.Run(cli.WithEnv(t.Context(), env), new(fetcher)); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(xdgStateHome, "tgfeed")); !os.IsNotExist(err) {
		t.Fatalf("remote client created state directory: %v", err)
	}
}

func TestListFeeds(t *testing.T) {
	t.Parallel()

	testutil.RunGolden(t, "testdata/list/*.txtar", func(t *testing.T, tc string) []byte {
		t.Parallel()

		env := newTestEnv(t, txtarToFS(txtar.Parse(readFile(t, tc))), nil)
		f := newTestFetcher(t, env)

		var buf bytes.Buffer
		if err := f.listFeeds(t.Context(), &buf); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}, *updateGolden)
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func stateArchive(t *testing.T, config []byte, stateMap map[string]*state.Feed) fs.FS {
	t.Helper()

	ar := &txtar.Archive{
		Files: []txtar.File{{Name: "config.star", Data: config}},
	}
	if stateMap != nil {
		ar.Files = append(ar.Files, txtar.File{
			Name: "state.json",
			Data: toJSON(t, stateMap),
		})
	}
	return txtarToFS(ar)
}

func newDefaultTestEnv(t *testing.T, overrides map[string]http.HandlerFunc) *testEnv {
	t.Helper()
	return newTestEnv(t, txtarToFS(txtar.Parse(defaultTxtar)), overrides)
}

func newTestFetcher(t *testing.T, env *testEnv) *fetcher {
	t.Helper()
	client := testutil.MockHTTPClient(env.mux)
	f := &fetcher{
		httpc:          client,
		feedHTTPClient: client,
		logf:           t.Logf,
		ghToken:        "superdupersecret",
		stateDir:       env.stateDir,
		tgToken:        tgToken,
		chatID:         "test",
	}
	f.init.Do(func() { f.doInit(t.Context()) })
	return f
}

type testEnv struct {
	mux          *http.ServeMux
	mu           sync.Mutex
	stateDir     string
	sentMessages []map[string]any
}

func (env *testEnv) state(t *testing.T) map[string]*state.Feed {
	t.Helper()
	env.mu.Lock()
	defer env.mu.Unlock()

	content, err := os.ReadFile(filepath.Join(env.stateDir, "state.json"))
	if err != nil {
		t.Fatalf("reading state.json: %v", err)
	}
	return testutil.UnmarshalJSON[map[string]*state.Feed](t, content)
}

func (env *testEnv) sentText(t *testing.T, index int) string {
	t.Helper()
	env.mu.Lock()
	defer env.mu.Unlock()

	text, ok := env.sentMessages[index]["text"].(string)
	if !ok {
		t.Fatalf("sent message %d has no text field", index)
	}
	return text
}

func (env *testEnv) sortedSentMessagesJSON(t *testing.T) []byte {
	t.Helper()
	env.mu.Lock()
	defer env.mu.Unlock()

	sent := slices.Clone(env.sentMessages)
	slices.SortFunc(sent, compareMessages)
	return toJSON(t, sent)
}

const sendTelegram = "POST api.telegram.org/{token}/sendMessage"

func newTestEnv(t *testing.T, baseState fs.FS, overrides map[string]http.HandlerFunc) *testEnv {
	t.Helper()
	env := &testEnv{
		mux:      http.NewServeMux(),
		stateDir: t.TempDir(),
	}
	if baseState != nil {
		if err := os.CopyFS(env.stateDir, baseState); err != nil {
			t.Fatalf("initializing state directory: %v", err)
		}
	}

	sendHandler := overrides[sendTelegram]
	if sendHandler == nil {
		sendHandler = func(w http.ResponseWriter, r *http.Request) {
			testutil.AssertEqual(t, tgToken, strings.TrimPrefix(r.PathValue("token"), "bot"))
			sentMessage := read(t, r.Body)
			env.mu.Lock()
			env.sentMessages = append(env.sentMessages, testutil.UnmarshalJSON[map[string]any](t, sentMessage))
			env.mu.Unlock()
			w.Write([]byte(`{"ok":true,"result":{"message_id":42}}`))
		}
	}
	env.mux.HandleFunc(sendTelegram, sendHandler)
	for pat, h := range overrides {
		if pat != sendTelegram {
			env.mux.HandleFunc(pat, h)
		}
	}
	return env
}

func txtarToFS(ar *txtar.Archive) fs.FS {
	fsys := make(fstest.MapFS, len(ar.Files))
	for _, file := range ar.Files {
		fsys[file.Name] = &fstest.MapFile{Data: file.Data}
	}
	return fsys
}

func read(t *testing.T, r io.Reader) []byte {
	t.Helper()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func compareMessages(map1, map2 map[string]any) int {
	text1, ok1 := map1["text"].(string)
	text2, ok2 := map2["text"].(string)
	if !ok1 {
		if !ok2 {
			return 0
		}
		return 1
	}
	if !ok2 {
		return -1
	}
	return strings.Compare(text1, text2)
}

func toJSON(t *testing.T, val any) []byte {
	t.Helper()
	b, err := json.MarshalIndent(val, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestEditEditor(t *testing.T) {
	env := newDefaultTestEnv(t, nil)
	editor := "  \t "
	cliEnv := &cli.Env{Args: []string{"edit"}, Getenv: func(key string) string {
		if key == "EDITOR" {
			return editor
		}
		return ""
	}, Stdin: strings.NewReader(""), Stdout: io.Discard, Stderr: io.Discard}
	run := func() error { return cli.Run(cli.WithEnv(t.Context(), cliEnv), newTestFetcher(t, env)) }
	if err := run(); !errors.Is(err, errNoEditor) {
		t.Fatalf("blank EDITOR: got %v, want %v", err, errNoEditor)
	}
	if runtime.GOOS == "windows" {
		t.Skip("fake editor is a shell script")
	}
	dir := t.TempDir()
	editor = filepath.Join(dir, "editor with spaces")
	if err := os.WriteFile(editor, []byte("#!/bin/sh\ntest -f \"$1\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
}

func TestFeedAndAPIProxyPolicy(t *testing.T) {
	// Supply a local proxy as the default transport would for HTTP_PROXY.
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host != "api.example.test" {
			t.Errorf("unexpected proxy request: %s", r.URL)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer proxy.Close()
	u, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	orig := http.DefaultTransport
	transport := orig.(*http.Transport).Clone()
	transport.Proxy = http.ProxyURL(u)
	http.DefaultTransport = transport
	defer func() { http.DefaultTransport = orig; transport.CloseIdleConnections() }()
	f := new(fetcher)
	f.doInit(t.Context())
	if f.feedHTTPClient.Transport.(*http.Transport).Proxy != nil {
		t.Fatal("configured feeds would inherit the proxy")
	}
	res, err := f.httpc.Get("http://api.example.test/")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("API via proxy: %s", res.Status)
	}
}
