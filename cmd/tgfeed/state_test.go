// © 2025 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package main

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestParseConfigErrors(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		config       string
		wantContains string
	}{
		"duplicate_feed_url": {
			config: `
feed(url="https://example.com/feed.xml")
feed(url="https://example.com/feed.xml", title="Duplicate")
`,
			wantContains: `duplicate feed URL "https://example.com/feed.xml"`,
		},
		"runtime_error_in_formatter_call": {
			config: `feed(
	url="https://example.com/feed.xml",
	format=lambda item: "oops" (item.title),
)`,
			wantContains: "invalid call of non-function (string)",
		},
		"invalid_formatter_output_type": {
			config: `feed(
	url="https://example.com/feed.xml",
	format=lambda item: 123,
)`,
			wantContains: `format() for feed "https://example.com/feed.xml" returned invalid output: invalid value type "int"`,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newTestFetcher(t, newTestEnv(t, nil, nil))
			_, err := f.parseConfig(t.Context(), tc.config)
			if err == nil || !strings.Contains(err.Error(), tc.wantContains) {
				t.Fatalf("error = %v, want to contain %q", err, tc.wantContains)
			}
		})
	}
}

func TestRunLockLifecycle(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	f1 := &fetcher{stateDir: dir}
	f2 := &fetcher{stateDir: dir}

	if f1.isRunLocked() {
		t.Fatal("expected a missing run lock to be unlocked")
	}
	if _, err := os.Stat(f1.runLockPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("probing a missing lock created it: stat returned %v", err)
	}

	release, err := f1.tryLockRun()
	if err != nil {
		t.Fatal(err)
	}
	if !f1.isRunLocked() {
		t.Fatal("expected run lock to be held")
	}
	if err := f2.run(t.Context()); !errors.Is(err, errAlreadyRunning) {
		t.Fatalf("second acquire error = %v, want %v", err, errAlreadyRunning)
	}

	if err := release(); err != nil {
		t.Fatal(err)
	}
	if f1.isRunLocked() {
		t.Fatal("expected run lock to be released")
	}
}
