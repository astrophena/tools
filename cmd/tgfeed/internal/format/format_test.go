// © 2025 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package format

import (
	"errors"
	"testing"

	"go.astrophena.name/base/testutil"

	"github.com/mmcdole/gofeed"
	"go.starlark.net/starlark"
)

func starDict(t *testing.T, kvs ...string) *starlark.Dict {
	t.Helper()
	d := starlark.NewDict(len(kvs) / 2)
	for i := 0; i < len(kvs); i += 2 {
		if err := d.SetKey(starlark.String(kvs[i]), starlark.String(kvs[i+1])); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func TestParseFormattedMessage(t *testing.T) {
	t.Parallel()

	keyboard := starlark.NewList([]starlark.Value{
		starlark.NewList([]starlark.Value{
			starDict(t, "text", "Open", "url", "https://example.com"),
		}),
	})
	media := starlark.NewList([]starlark.Value{
		starDict(t, "type", "image/jpeg", "url", "https://example.com/a.jpg"),
	})

	cases := map[string]struct {
		input        starlark.Value
		wantText     string
		wantKeyboard bool
		wantMedia    bool
		wantReason   string
	}{
		"string": {
			input:    starlark.String("hello"),
			wantText: "hello",
		},
		"tuple_with_keyboard": {
			input:        starlark.Tuple{starlark.String("formatted"), keyboard},
			wantText:     "formatted",
			wantKeyboard: true,
		},
		"tuple_malformed_first_element": {
			input:      starlark.Tuple{starlark.MakeInt(1)},
			wantReason: "invalid_field_type",
		},
		"tuple_empty_title": {
			input:      starlark.Tuple{starlark.String("")},
			wantReason: "empty_title",
		},
		"tuple_with_media": {
			input:     starlark.Tuple{starlark.String("formatted"), starlark.NewList(nil), media},
			wantText:  "formatted",
			wantMedia: true,
		},
		"tuple_malformed_keyboard": {
			input:      starlark.Tuple{starlark.String("formatted"), starlark.MakeInt(1)},
			wantReason: "invalid_field_type",
		},
		"tuple_invalid_length": {
			input:      starlark.Tuple{starlark.String("one"), starlark.NewList(nil), starlark.NewList(nil), starlark.String("four")},
			wantReason: "invalid_tuple_length",
		},
		"unsupported": {
			input:      starlark.MakeInt(1),
			wantReason: "invalid_type",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := ParseFormattedMessage(tc.input)
			if tc.wantReason != "" {
				vErr, ok := errors.AsType[*ValidationError](err)
				if !ok {
					t.Fatalf("error = %v (%T), want *ValidationError", err, err)
				}
				testutil.AssertEqual(t, vErr.Reason, tc.wantReason)
				return
			}

			testutil.AssertEqual(t, err, nil)
			testutil.AssertEqual(t, got.Text, tc.wantText)
			testutil.AssertEqual(t, len(got.Keyboard) > 0, tc.wantKeyboard)
			testutil.AssertEqual(t, len(got.Media) > 0, tc.wantMedia)
			if tc.wantKeyboard {
				testutil.AssertEqual(t, got.Keyboard[0][0].Text, "Open")
				testutil.AssertEqual(t, got.Keyboard[0][0].URL, "https://example.com")
			}
			if tc.wantMedia {
				testutil.AssertEqual(t, got.Media[0].Type, "image/jpeg")
				testutil.AssertEqual(t, got.Media[0].URL, "https://example.com/a.jpg")
			}
		})
	}
}

func TestBuildFormatInput(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		update    Update
		wantTitle string
	}{
		"single_item_uses_fallback_title": {
			update: Update{
				Items: []*gofeed.Item{{Link: "https://example.com/a"}},
			},
			wantTitle: "https://example.com/a",
		},
		"digest_uses_feed_url_when_title_is_empty": {
			update: Update{
				Feed:  Feed{Digest: true, URL: "https://example.com/feed.xml"},
				Items: []*gofeed.Item{{Title: "Item", Link: "https://example.com/a"}},
			},
			wantTitle: "Updates from https://example.com/feed.xml",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, gotTitle := BuildFormatInput(tc.update)
			testutil.AssertEqual(t, gotTitle, tc.wantTitle)
		})
	}
}

func TestDefaultUpdateMessage(t *testing.T) {
	t.Parallel()

	rendered := DefaultUpdateMessage(Update{
		Items: []*gofeed.Item{
			{
				Title: "Title",
				Link:  "https://example.com/post",
				GUID:  "https://news.ycombinator.com/item?id=1",
			},
		},
	}, "Title", "%s\n%s")

	testutil.AssertEqual(t, rendered.Keyboard[0][0].Text, "↪ Hacker News")
	testutil.AssertEqual(t, rendered.Keyboard[0][0].URL, "https://news.ycombinator.com/item?id=1")
}
