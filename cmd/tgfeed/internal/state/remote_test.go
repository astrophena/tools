// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package state_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"go.astrophena.name/tools/cmd/tgfeed/internal/admin"
	"go.astrophena.name/tools/cmd/tgfeed/internal/state"
	"go.astrophena.name/tools/cmd/tgfeed/internal/stats"
)

func testAdmin(t *testing.T) http.Handler {
	t.Helper()
	local := state.NewStore(state.Options{StateDir: t.TempDir(), DefaultErrorTemplate: "default"})
	if err := local.SaveConfig(t.Context(), "feed()"); err != nil {
		t.Fatal(err)
	}
	reader := stats.OpenMemory(t.Name())
	t.Cleanup(func() { reader.Close() })
	handler, err := admin.Handler(admin.Config{
		Store: local, StatsStore: reader,
		LockRun:        func() (func() error, error) { return func() error { return nil }, nil },
		ValidateConfig: func(context.Context, string) error { return errors.New("bad config") },
	})
	if err != nil {
		t.Fatal(err)
	}
	return handler
}

func TestRemoteTLS(t *testing.T) {
	t.Parallel()
	handler := testAdmin(t)
	done := make(chan struct{})
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "user" || pass != "test" || r.URL.RequestURI() != "/custom?key=value" || r.UserAgent() == "" {
			t.Errorf("unexpected admin handshake: %s %s (auth=%v)", r.Method, r.URL.Path, ok)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		r.URL.Path = "/plug" // Reverse proxy forwards the custom endpoint to tgfeed.
		handler.ServeHTTP(w, r)
		close(done)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	address := strings.Replace(srv.URL, "https://", "wss://user:test@", 1) + "/custom?key=value"
	if store, err := state.DialRemote(t.Context(), address); err == nil {
		store.Close()
		t.Fatal("untrusted TLS certificate was accepted")
	}
	store, err := state.DialRemoteWithTLS(t.Context(), address, srv.Client().Transport.(*http.Transport).TLSClientConfig)
	if err != nil {
		t.Fatal(err)
	}
	if snap, err := store.LoadSnapshot(t.Context()); err != nil || snap.Config != "feed()" || snap.ErrorTemplate != "default" {
		t.Errorf("load snapshot: %+v, %v", snap, err)
	}
	if err := store.SaveConfig(t.Context(), "invalid"); err == nil || !strings.Contains(err.Error(), "invalid config: bad config") {
		t.Errorf("expected remote validation error, got %v", err)
	}
	store.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("admin handler still active after the client closed")
	}
}

func TestRemoteUnix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix socket path")
	}
	// Use a short socket name; t.TempDir includes the full test name.
	dir, err := os.MkdirTemp("", "tgf-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	srv := &http.Server{Handler: testAdmin(t)}
	path := filepath.Join(dir, "admin.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	defer srv.Close()
	store, err := state.DialRemote(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if snap, err := store.LoadSnapshot(t.Context()); err != nil || snap.Config != "feed()" {
		t.Fatalf("load snapshot over Unix socket: %+v, %v", snap, err)
	}
}
