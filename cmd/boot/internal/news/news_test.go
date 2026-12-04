// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package news

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	basetest "go.astrophena.name/base/testutil"
	boot "go.astrophena.name/tools/cmd/boot/internal"
	"go.astrophena.name/tools/cmd/boot/internal/testutil"

	"go.starlark.net/starlark"
)

const testFeedURL = "https://archlinux.org/feeds/news/"

const sampleRSS = `<?xml version="1.0" encoding="utf-8"?>
<rss version="2.0">
  <channel>
    <title>Arch Linux: Recent news updates</title>
    <item>
      <title>linux-firmware upgrade requires manual intervention</title>
      <link>https://archlinux.org/news/linux-firmware/</link>
      <guid>https://archlinux.org/news/linux-firmware/</guid>
    </item>
    <item>
      <title>Plasma 6.4 manual intervention</title>
      <link>https://archlinux.org/news/plasma-64/</link>
      <guid>https://archlinux.org/news/plasma-64/</guid>
    </item>
  </channel>
</rss>`

const updatedRSS = `<?xml version="1.0" encoding="utf-8"?>
<rss version="2.0">
  <channel>
    <title>Arch Linux: Recent news updates</title>
    <item>
      <title>New breaking change</title>
      <link>https://archlinux.org/news/new-breaking/</link>
      <guid>https://archlinux.org/news/new-breaking/</guid>
    </item>
    <item>
      <title>linux-firmware upgrade requires manual intervention</title>
      <link>https://archlinux.org/news/linux-firmware/</link>
      <guid>https://archlinux.org/news/linux-firmware/</guid>
    </item>
  </channel>
</rss>`

func TestRequire(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		feed           string
		preRead        []string
		name           string
		interactive    bool
		color          bool
		input          string
		dryRun         bool
		want           boot.Result
		wantState      bool
		wantWarnings   int
		wantInOutput   []string
		wantInWarnings []string
	}{
		"dry_run_reports_unread_without_writing_state": {
			feed:         sampleRSS,
			name:         "Arch Linux",
			dryRun:       true,
			want:         boot.ResultChange,
			wantState:    false,
			wantWarnings: 1,
			wantInWarnings: []string{
				"linux-firmware upgrade requires manual intervention (https://archlinux.org/news/linux-firmware/)",
				"Plasma 6.4 manual intervention (https://archlinux.org/news/plasma-64/)",
			},
		},
		"non_interactive_stops_with_warning": {
			feed:         sampleRSS,
			name:         "Arch Linux",
			want:         boot.ResultStop,
			wantState:    false,
			wantWarnings: 1,
			wantInWarnings: []string{
				"run interactively",
				"linux-firmware upgrade requires manual intervention",
			},
		},
		"non_interactive_skips_when_all_read": {
			feed: sampleRSS,
			preRead: []string{
				"https://archlinux.org/news/linux-firmware/",
				"https://archlinux.org/news/plasma-64/",
			},
			want:      boot.ResultSkip,
			wantState: true,
		},
		"interactive_accept_marks_read_plain": {
			feed:        sampleRSS,
			name:        "Arch Linux",
			interactive: true,
			color:       false,
			input:       "y\n",
			want:        boot.ResultChange,
			wantState:   true,
			wantInOutput: []string{
				"=== [!] 2 unread news items: Arch Linux ===",
				"  * [1] linux-firmware upgrade requires manual intervention",
				"        https://archlinux.org/news/linux-firmware/",
				"  * [2] Plasma 6.4 manual intervention",
				"        https://archlinux.org/news/plasma-64/",
				"Mark 2 unread news items as read and continue? [y/N] ",
			},
		},
		"interactive_accept_colored": {
			feed:        sampleRSS,
			interactive: true,
			color:       true,
			input:       "yes\n",
			want:        boot.ResultChange,
			wantState:   true,
			wantInOutput: []string{
				ansiBoldYellow + "=== [!] 2 unread news items: Arch Linux: Recent news updates ===" + ansiReset,
				ansiBold + "linux-firmware upgrade requires manual intervention" + ansiReset,
				ansiCyan + "https://archlinux.org/news/linux-firmware/" + ansiReset,
			},
		},
		"interactive_decline_leaves_unread": {
			feed:        sampleRSS,
			name:        "Arch Linux",
			interactive: true,
			input:       "n\n",
			want:        boot.ResultStop,
			wantState:   false,
		},
		"interactive_empty_defaults_to_no": {
			feed:        sampleRSS,
			name:        "Arch Linux",
			interactive: true,
			input:       "\n",
			want:        boot.ResultStop,
			wantState:   false,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			stateDir := t.TempDir()
			if len(tc.preRead) > 0 {
				path := filepath.Join(stateDir, "boot", "news.json")
				if err := saveReadIDs(path, testFeedURL, tc.preRead); err != nil {
					t.Fatal(err)
				}
			}

			var out strings.Builder
			rt := &boot.Runtime{
				Home: stateDir,
				Getenv: func(key string) string {
					if key == "XDG_STATE_HOME" {
						return stateDir
					}
					return ""
				},
				Stdin:       strings.NewReader(tc.input),
				Stdout:      &out,
				Interactive: tc.interactive,
				Color:       tc.color,
			}

			m := &module{
				rt:         rt,
				httpClient: feedClient(tc.feed),
			}
			h := testutil.NewTask(t, "test")

			kwargs := []starlark.Tuple{{starlark.String("url"), starlark.String(testFeedURL)}}
			if tc.name != "" {
				kwargs = append(kwargs, starlark.Tuple{starlark.String("name"), starlark.String(tc.name)})
			}
			action := h.EmitOne("news.require", m.require, nil, kwargs)

			got, warnings, err := testutil.RunAction(t.Context(), action, tc.dryRun)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("result = %s, want %s", got, tc.want)
			}
			if len(warnings) != tc.wantWarnings {
				t.Fatalf("warnings = %v, want %d", warnings, tc.wantWarnings)
			}
			for _, want := range tc.wantInOutput {
				if !strings.Contains(out.String(), want) {
					t.Errorf("output missing %q:\n%s", want, out.String())
				}
			}
			if !tc.color && strings.Contains(out.String(), "\033[") {
				t.Errorf("plain output contains ANSI escape:\n%q", out.String())
			}
			joinedWarnings := strings.Join(warnings, "\n")
			for _, want := range tc.wantInWarnings {
				if !strings.Contains(joinedWarnings, want) {
					t.Errorf("warnings missing %q:\n%s", want, joinedWarnings)
				}
			}

			_, statErr := os.Stat(filepath.Join(stateDir, "boot", "news.json"))
			stateExists := statErr == nil
			if stateExists != tc.wantState {
				t.Fatalf("state file exists = %t (err=%v), want %t", stateExists, statErr, tc.wantState)
			}
		})
	}
}

func TestRequireFollowUpRunShowsOnlyNewItems(t *testing.T) {
	t.Parallel()

	stateDir := t.TempDir()
	feedBody := sampleRSS
	client := basetest.MockHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(feedBody))
	}))

	runOnce := func(input string) (boot.Result, string) {
		t.Helper()
		var out strings.Builder
		m := &module{
			rt: &boot.Runtime{
				Home: stateDir,
				Getenv: func(key string) string {
					if key == "XDG_STATE_HOME" {
						return stateDir
					}
					return ""
				},
				Stdin:       strings.NewReader(input),
				Stdout:      &out,
				Interactive: true,
			},
			httpClient: client,
		}
		h := testutil.NewTask(t, "test")
		action := h.EmitOne("news.require", m.require, starlark.Tuple{starlark.String(testFeedURL)}, []starlark.Tuple{
			{starlark.String("name"), starlark.String("Arch Linux")},
		})
		res, _, err := testutil.RunAction(t.Context(), action, false)
		if err != nil {
			t.Fatal(err)
		}
		return res, out.String()
	}

	if res, _ := runOnce("y\n"); res != boot.ResultChange {
		t.Fatalf("first run = %s, want change", res)
	}
	if res, out := runOnce(""); res != boot.ResultSkip || out != "" {
		t.Fatalf("second run = (%s, %q), want (skip, \"\")", res, out)
	}

	feedBody = updatedRSS
	res, out := runOnce("y\n")
	if res != boot.ResultChange {
		t.Fatalf("third run = %s, want change", res)
	}
	if !strings.Contains(out, "1 unread news item: Arch Linux") || !strings.Contains(out, "New breaking change") {
		t.Fatalf("third run output missing new item:\n%s", out)
	}
	if strings.Contains(out, "linux-firmware") {
		t.Fatalf("third run output repeated read item:\n%s", out)
	}
}

func TestRequireErrors(t *testing.T) {
	t.Parallel()

	t.Run("invalid_url", func(t *testing.T) {
		t.Parallel()
		h := testutil.NewTask(t, "test")
		m := &module{rt: &boot.Runtime{}}
		_, err := m.require(h.Thread, starlark.NewBuiltin("news.require", m.require), starlark.Tuple{starlark.String("not-a-url")}, nil)
		if err == nil {
			t.Fatal("expected error for invalid url")
		}
	})

	t.Run("http_error", func(t *testing.T) {
		t.Parallel()
		client := basetest.MockHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "upstream down", http.StatusBadGateway)
		}))
		m := &module{
			rt:         &boot.Runtime{Home: t.TempDir()},
			httpClient: client,
		}
		h := testutil.NewTask(t, "test")
		action := h.EmitOne("news.require", m.require, starlark.Tuple{starlark.String(testFeedURL)}, nil)
		if _, _, err := testutil.RunAction(t.Context(), action, true); err == nil {
			t.Fatal("expected error on HTTP 502")
		}
	})

	t.Run("malformed_feed", func(t *testing.T) {
		t.Parallel()
		m := &module{
			rt:         &boot.Runtime{Home: t.TempDir()},
			httpClient: feedClient("not xml at all"),
		}
		h := testutil.NewTask(t, "test")
		action := h.EmitOne("news.require", m.require, starlark.Tuple{starlark.String(testFeedURL)}, nil)
		if _, _, err := testutil.RunAction(t.Context(), action, false); err == nil {
			t.Fatal("expected error on malformed feed")
		}
	})
}

func feedClient(body string) *http.Client {
	return basetest.MockHTTPClient(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(body))
	}))
}
