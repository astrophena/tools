// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package stats

import (
	"testing"
	"time"

	"go.astrophena.name/base/testutil"
)

func TestRunFinalizeRequestTimingStats(t *testing.T) {
	t.Parallel()

	run := &Run{}
	run.RecordRequestTimings(RequestTimingSample{
		DNS:              new(10 * time.Millisecond),
		ResponseBodyRead: new(50 * time.Millisecond),
		Total:            new(100 * time.Millisecond),
	})
	run.RecordRequestTimings(RequestTimingSample{
		DNS:   new(20 * time.Millisecond),
		Total: new(200 * time.Millisecond),
	})
	run.FinalizeRequestTimingStats()

	testutil.AssertEqual(t, run.RequestTiming.DNS, DurationStats{
		Count:   2,
		TotalMS: 30,
		AvgMS:   15,
		PercentileMS: PercentileStats{
			P50: 10,
			P90: 20,
			P99: 20,
			Max: 20,
		},
	})
	testutil.AssertEqual(t, run.RequestTiming.ResponseBodyRead.Count, 1)
	testutil.AssertEqual(t, run.RequestTiming.ResponseBodyRead.TotalMS, int64(50))
	testutil.AssertEqual(t, run.RequestTiming.Total.Count, 2)
	testutil.AssertEqual(t, run.RequestTiming.Total.TotalMS, int64(300))
	testutil.AssertEqual(t, run.RequestTiming.Total.AvgMS, int64(150))
}
