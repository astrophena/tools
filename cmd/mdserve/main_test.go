// © 2024 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package main

import (
	"errors"
	"flag"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"testing/fstest"

	"go.astrophena.name/base/cli"
	"go.astrophena.name/base/testutil"
	"go.astrophena.name/base/txtar"
)

var update = flag.Bool("update", false, "update golden files in testdata")

func TestSetup(t *testing.T) {
	t.Parallel()

	t.Run("default_addr", func(t *testing.T) {
		t.Parallel()
		a := new(app)
		fset := flag.NewFlagSet("mdserve", flag.ContinueOnError)
		a.Flags(fset)
		if err := fset.Parse(nil); err != nil {
			t.Fatal(err)
		}

		ctx := cli.WithEnv(t.Context(), &cli.Env{})
		srv, _, closeRoot, err := a.setup(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer closeRoot()

		addr, err := netip.ParseAddrPort(srv.Addr)
		if err != nil {
			t.Fatalf("listening address must be numeric: %v", err)
		}
		if !addr.Addr().IsLoopback() {
			t.Errorf("listening address must be loopback, got %v", addr)
		}
		testutil.AssertEqual(t, addr.Port(), uint16(3000))
	})

	t.Run("custom_addr", func(t *testing.T) {
		t.Parallel()
		a := &app{addr: "127.0.0.1:3001"}
		ctx := cli.WithEnv(t.Context(), &cli.Env{Args: []string{t.TempDir()}})
		srv, _, closeRoot, err := a.setup(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer closeRoot()

		testutil.AssertEqual(t, srv.Addr, "127.0.0.1:3001")
	})
}

func TestServe(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		files      map[string]string
		path       string
		wantStatus int
		wantInBody string
		failRead   bool
	}{
		"not_found": {
			path:       "/404.md",
			wantStatus: http.StatusNotFound,
			wantInBody: "404 Not Found",
		},
		"infers_index_md_when_both_index_md_and_readme_md_exist": {
			files: map[string]string{
				"README.md": "Hello, world from README.md!",
				"index.md":  "Hello, world from index.md!",
			},
			path:       "/",
			wantStatus: http.StatusOK,
			wantInBody: "<p>Hello, world from index.md!</p>",
		},
		"serves_static_file": {
			files: map[string]string{
				"hello.js": `alert("Hello, world!");`,
			},
			path:       "/hello.js",
			wantStatus: http.StatusOK,
			wantInBody: `alert("Hello, world!");`,
		},
		"returns_404_when_requesting_directory": {
			files: map[string]string{
				"hello/world": "foobar",
			},
			path:       "/hello/",
			wantStatus: http.StatusNotFound,
			wantInBody: "404 Not Found",
		},
		"correctly_handles_files_in_directory": {
			files: map[string]string{
				"hello/world": "foobar",
			},
			path:       "/hello/world",
			wantStatus: http.StatusOK,
			wantInBody: "foobar",
		},
		"dot_path_serves_index": {
			files: map[string]string{
				"index.md": "Hello from index!",
			},
			path:       "/.",
			wantStatus: http.StatusOK,
			wantInBody: "<p>Hello from index!</p>",
		},
		"returns_500_when_fails_to_read": {
			path:       "/hello",
			wantStatus: http.StatusInternalServerError,
			wantInBody: "500 Internal Server Error",
			failRead:   true,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			fsys := filesToFS(tc.files)
			if tc.failRead {
				fsys = failFS{}
			}
			s := newServer("", fsys)

			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.path, nil)
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)

			if w.Code != tc.wantStatus {
				t.Errorf("want status %d, got %d", tc.wantStatus, w.Code)
			}
			if tc.wantInBody != "" && !strings.Contains(w.Body.String(), tc.wantInBody) {
				t.Errorf("body must contain %q, got %q", tc.wantInBody, w.Body.String())
			}
		})
	}
}

func TestPage(t *testing.T) {
	t.Parallel()

	testutil.RunGolden(t, "testdata/*.txtar", func(t *testing.T, match string) []byte {
		t.Parallel()
		ar, err := txtar.ParseFile(match)
		if err != nil {
			t.Fatal(err)
		}
		files := make(fstest.MapFS)
		for _, f := range ar.Files {
			files[f.Name] = &fstest.MapFile{Data: f.Data}
		}

		s := newServer("", files)
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)

		testutil.AssertEqual(t, w.Code, http.StatusOK)
		testutil.AssertEqual(t, w.Header().Get("Content-Type"), "text/html; charset=utf-8")

		// Asset hashes depend on CSS and JS, not on the page being tested.
		body := w.Body.String()
		for _, name := range []string{"static/css/app.css", "static/js/app.js"} {
			body = strings.ReplaceAll(body, s.srv.StaticHashName(name), name)
		}
		return []byte(body)
	}, *update)
}

func TestStaticAssets(t *testing.T) {
	t.Parallel()

	s := newServer("", filesToFS(map[string]string{"index.md": "# Hello"}))
	asset := s.srv.StaticHashName("static/css/app.css")

	w := httptest.NewRecorder()
	s.srv.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	if !strings.Contains(w.Body.String(), `"/`+asset+`"`) {
		t.Fatalf("page does not reference hashed asset %q", asset)
	}

	w = httptest.NewRecorder()
	s.srv.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/"+asset, nil))
	testutil.AssertEqual(t, w.Code, http.StatusOK)
	want, err := staticFS.ReadFile("static/css/app.css")
	if err != nil {
		t.Fatal(err)
	}
	testutil.AssertEqual(t, w.Body.Bytes(), want)
}

func filesToFS(files map[string]string) fs.FS {
	fsys := make(fstest.MapFS, len(files))
	for name, content := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(content)}
	}
	return fsys
}

type failFS struct{}

func (failFS) Open(string) (fs.File, error) { return nil, errors.New("failed") }
