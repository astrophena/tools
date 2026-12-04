// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package stats

import (
	"encoding/json"
	"testing"
	"time"

	"go.astrophena.name/base/testutil"
)

func TestStore(t *testing.T) {
	t.Parallel()

	store := OpenMemory(t.Name())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Fatalf("closing stats store: %v", err)
		}
	})
	if err := store.Bootstrap(t.Context()); err != nil {
		t.Fatal(err)
	}

	older := Run{
		TotalFeeds:        1,
		SuccessFeeds:      2,
		FailedFeeds:       3,
		NotModifiedFeeds:  4,
		StartTime:         time.Date(2023, time.December, 7, 0, 0, 0, 0, time.UTC),
		Duration:          5 * time.Second,
		TotalItemsParsed:  6,
		TotalFetchTime:    7 * time.Second,
		AvgFetchTime:      8 * time.Second,
		FetchRetriesTotal: 10,
		FeedsRetriedCount: 4,
		MessagesFailed:    2,
		RequestTiming: RequestTimingStats{
			Total: DurationStats{
				Count:   2,
				TotalMS: 30,
				AvgMS:   15,
				PercentileMS: PercentileStats{
					P50: 10,
					P90: 20,
					P99: 20,
					Max: 20,
				},
			},
		},
		MemoryUsage: 9,
	}
	newer := Run{
		TotalFeeds: 2,
		StartTime:  time.Date(2023, time.December, 8, 0, 0, 0, 0, time.UTC),
	}

	if err := store.SaveRun(t.Context(), &older); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveRun(t.Context(), &newer); err != nil {
		t.Fatal(err)
	}

	// ListRuns returns newest first.
	runs, err := store.ListRuns(t.Context(), 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 {
		t.Fatalf("len(ListRuns) = %d, want 2", len(runs))
	}
	var gotOlder Run
	if err := json.Unmarshal(runs[1], &gotOlder); err != nil {
		t.Fatal(err)
	}
	testutil.AssertEqual(t, gotOlder, older)

	// Pagination via beforeStartedAt.
	before := newer.StartTime.Unix()
	paged, err := store.ListRuns(t.Context(), 10, &before)
	if err != nil {
		t.Fatal(err)
	}
	if len(paged) != 1 {
		t.Fatalf("len(paged ListRuns) = %d, want 1", len(paged))
	}

	// ListRunSummaries and RunByStartedAt.
	summaries, err := store.ListRunSummaries(t.Context(), 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(summaries) != 2 {
		t.Fatalf("len(ListRunSummaries) = %d, want 2", len(summaries))
	}
	testutil.AssertEqual(t, summaries[1].FetchRetriesTotal, older.FetchRetriesTotal)
	testutil.AssertEqual(t, summaries[1].FeedsRetriedCount, older.FeedsRetriedCount)
	testutil.AssertEqual(t, summaries[1].MessagesFailed, older.MessagesFailed)

	loaded, err := store.RunByStartedAt(t.Context(), older.StartTime.Unix())
	if err != nil {
		t.Fatal(err)
	}
	testutil.AssertEqual(t, *loaded, older)
}
