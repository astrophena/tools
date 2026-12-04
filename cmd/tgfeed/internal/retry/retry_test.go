// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package retry

import (
	"testing"
	"testing/synctest"
	"time"

	"go.astrophena.name/base/testutil"
)

func TestFromBody(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		host  string
		body  string
		want  time.Duration
		found bool
	}{
		"unknown_host": {
			host:  "invalid.localhost",
			body:  `{}`,
			want:  0,
			found: false,
		},
		"flood_wait": {
			host:  "tg.i-c-a.su",
			body:  `{"errors":["FLOOD_WAIT_42"]}`,
			want:  42 * time.Second,
			found: true,
		},
		"unlock_access": {
			host:  "tg.i-c-a.su",
			body:  `{"errors":["Time to unlock access: 01:02:03"]}`,
			want:  1*time.Hour + 2*time.Minute + 3*time.Second,
			found: true,
		},
		"mixed_errors_picks_first_valid": {
			host:  "tg.i-c-a.su",
			body:  `{"errors":[123,"oops","FLOOD_WAIT_5"]}`,
			want:  5 * time.Second,
			found: true,
		},
		"unknown_format": {
			host:  "tg.i-c-a.su",
			body:  `{"errors":["something else"]}`,
			want:  0,
			found: false,
		},
		"invalid_json": {
			host:  "tg.i-c-a.su",
			body:  `{`,
			want:  0,
			found: false,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, found := FromBody(tc.host, []byte(tc.body))
			testutil.AssertEqual(t, found, tc.found)
			testutil.AssertEqual(t, got, tc.want)
		})
	}
}

func TestAfter(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		header func(now time.Time) string
		want   time.Duration
		found  bool
	}{
		"empty": {
			header: func(time.Time) string { return "" },
		},
		"delay_seconds": {
			header: func(time.Time) string { return "120" },
			want:   120 * time.Second,
			found:  true,
		},
		"invalid_delay_seconds": {
			header: func(time.Time) string { return "-5" },
		},
		"http_date_future": {
			header: func(now time.Time) string { return now.Add(5 * time.Minute).Format(time.RFC1123) },
			want:   5 * time.Minute,
			found:  true,
		},
		"http_date_past": {
			header: func(now time.Time) string { return now.Add(-5 * time.Minute).Format(time.RFC1123) },
			want:   0,
			found:  true,
		},
		"invalid_format": {
			header: func(time.Time) string { return "not a date or number" },
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				got, found := After(tc.header(time.Now()))
				testutil.AssertEqual(t, found, tc.found)
				testutil.AssertEqual(t, got, tc.want)
			})
		})
	}
}
