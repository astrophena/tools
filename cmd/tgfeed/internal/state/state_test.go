// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package state

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"go.astrophena.name/base/testutil"
)

// DialRemoteWithTLS exposes TLS configuration to the external integration tests.
var DialRemoteWithTLS = dialRemote

func TestStoreLoadSnapshotLocalFallbackTemplate(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.star"), []byte("feed(url=\"https://example.com\")"), 0o644); err != nil {
		t.Fatal(err)
	}

	store := NewStore(Options{
		StateDir:             dir,
		DefaultErrorTemplate: "default template",
	})
	snapshot, err := store.LoadSnapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	testutil.AssertEqual(t, snapshot.ErrorTemplate, "default template")
	testutil.AssertEqual(t, len(snapshot.State), 0)
}

func TestStateMapRoundtrip(t *testing.T) {
	t.Parallel()
	input := map[string]*Feed{
		"https://example.com": {
			LastUpdated: time.Date(2026, time.January, 1, 1, 2, 3, 0, time.UTC),
			ErrorCount:  2,
		},
	}
	b, err := MarshalStateMap(input)
	if err != nil {
		t.Fatal(err)
	}
	got, err := UnmarshalStateMap(b)
	if err != nil {
		t.Fatal(err)
	}
	testutil.AssertEqual(t, got, input)
}

func TestRPCStateCopiesFeedMaps(t *testing.T) {
	t.Parallel()
	stamp := time.Unix(-1, 123).UTC()
	feed := &Feed{
		LastUpdated:  stamp,
		SeenItems:    map[string]time.Time{"seen": stamp},
		PendingItems: map[string]time.Time{"pending": stamp},
	}
	wire := ToRPCState(map[string]*Feed{"feed": feed, "empty": nil})
	local := FromRPCState(wire)
	testutil.AssertEqual(t, local["feed"], feed)
	testutil.AssertEqual(t, local["empty"], &Feed{})

	// Mutating the wire records must not change either local copy.
	delete(wire["feed"].SeenItems, "seen")
	delete(wire["feed"].PendingItems, "pending")
	for _, f := range []*Feed{feed, local["feed"]} {
		testutil.AssertEqual(t, f.SeenItems["seen"], stamp)
		testutil.AssertEqual(t, f.PendingItems["pending"], stamp)
	}
}

func TestFeedMarkFetchFailure(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		feed           *Feed
		threshold      int
		wantDisabled   bool
		wantState      bool
		wantErrorCount int
	}{
		"below_threshold": {
			feed:           &Feed{},
			threshold:      3,
			wantErrorCount: 1,
		},
		"reaches_threshold": {
			feed:           &Feed{ErrorCount: 2},
			threshold:      3,
			wantDisabled:   true,
			wantState:      true,
			wantErrorCount: 3,
		},
		"already_disabled": {
			feed:           &Feed{Disabled: true, ErrorCount: 5},
			threshold:      3,
			wantState:      true,
			wantErrorCount: 6,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := tc.feed.MarkFetchFailure(errors.New("boom"), tc.threshold)
			testutil.AssertEqual(t, got, tc.wantDisabled)
			testutil.AssertEqual(t, tc.feed.Disabled, tc.wantState)
			testutil.AssertEqual(t, tc.feed.ErrorCount, tc.wantErrorCount)
			testutil.AssertEqual(t, tc.feed.FetchFailCount, int64(1))
			testutil.AssertEqual(t, tc.feed.LastError, "boom")
		})
	}
}

func TestFeedPrepareSeenItems(t *testing.T) {
	t.Parallel()

	const cleanupPeriod = 28 * 24 * time.Hour
	now := time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC)
	old := now.Add(-(cleanupPeriod + time.Hour))
	recent := now.Add(-time.Hour)

	cases := map[string]struct {
		feed            *Feed
		wantJustEnabled bool
		wantPruned      int
		wantKeys        []string
	}{
		"initializes_nil_map": {
			feed:            &Feed{},
			wantJustEnabled: true,
			wantKeys:        nil,
		},
		"prunes_stale_seen_and_pending": {
			feed: &Feed{
				SeenItems:    map[string]time.Time{"stale": old, "recent": recent},
				PendingItems: map[string]time.Time{"pending-stale": old},
			},
			wantPruned: 2,
			wantKeys:   []string{"recent"},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			justEnabled, pruned := tc.feed.PrepareSeenItems(now, cleanupPeriod)
			testutil.AssertEqual(t, justEnabled, tc.wantJustEnabled)
			testutil.AssertEqual(t, pruned, tc.wantPruned)
			testutil.AssertEqual(t, slices.Sorted(maps.Keys(tc.feed.SeenItems)), tc.wantKeys)
		})
	}
}
