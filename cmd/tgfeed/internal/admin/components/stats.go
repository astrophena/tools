// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package components

import (
	"fmt"
	"math"
	"net/url"
	"strconv"
	"time"

	"go.astrophena.name/base/humanfmt"
	"go.astrophena.name/tools/cmd/tgfeed/internal/stats"
)

type feedDisplay struct {
	Name, Note, Value string
}

func selectedIndex(p StatsProps) int {
	for i, run := range p.Runs {
		if run.StartedAtUnix == p.SelectedAt {
			return i
		}
	}
	return 0
}

func previousRun(p StatsProps) (stats.RunSummary, bool) {
	if len(p.Runs) < 2 {
		return stats.RunSummary{}, false
	}
	return p.Runs[1], true
}

func runContextLabel(p StatsProps) string {
	if p.SelectedAt != 0 {
		return "Pinned run"
	}
	return "Latest run"
}

func mapFeeds(feeds []stats.FeedStats, fn func(stats.FeedStats) feedDisplay) []feedDisplay {
	items := make([]feedDisplay, len(feeds))
	for i, f := range feeds {
		items[i] = fn(f)
	}
	return items
}

func slowFeeds(run *stats.Run) []feedDisplay {
	if run == nil {
		return nil
	}
	return mapFeeds(run.TopSlowestFeeds, func(f stats.FeedStats) feedDisplay {
		return feedDisplay{
			Name:  f.URL,
			Note:  fmt.Sprintf("Status class: %d", f.LastStatusClass),
			Value: formatDuration(f.FetchDuration),
		}
	})
}

func errorFeeds(run *stats.Run) []feedDisplay {
	if run == nil {
		return nil
	}
	return mapFeeds(run.TopErrorFeeds, func(f stats.FeedStats) feedDisplay {
		return feedDisplay{
			Name:  f.URL,
			Note:  fmt.Sprintf("Failures: %d · Retries: %d", f.Failures, f.Retries),
			Value: strconv.Itoa(f.Failures),
		}
	})
}

func itemFeeds(run *stats.Run) []feedDisplay {
	if run == nil {
		return nil
	}
	return mapFeeds(run.TopNewItemFeeds, func(f stats.FeedStats) feedDisplay {
		return feedDisplay{
			Name:  f.URL,
			Note:  fmt.Sprintf("Retries: %d", f.Retries),
			Value: fmt.Sprintf("%d items", f.ItemsEnqueued),
		}
	})
}

func healthyFeeds(run stats.RunSummary) int { return run.SuccessFeeds + run.NotModifiedFeeds }

func percent(part, total int) float64 {
	if total <= 0 {
		return 0
	}
	return float64(part) / float64(total) * 100
}

func health(runs []stats.RunSummary) (string, string, string) {
	if len(runs) == 0 {
		return "No data", "unknown", "No persisted run snapshots are available yet."
	}
	run := runs[0]
	if run.TotalFeeds <= 0 {
		return "Idle", "unknown", "Latest run processed zero feeds."
	}
	healthy := healthyFeeds(run)
	rate := percent(healthy, run.TotalFeeds)
	delivery := percent(run.MessagesSent, run.MessagesAttempted)
	if rate >= 98 && run.FailedFeeds == 0 {
		return "Healthy", "healthy", fmt.Sprintf("Healthy feeds: %d/%d (%.1f%%) · Delivery: %s", healthy, run.TotalFeeds, rate, formatPercent(delivery, run.MessagesAttempted > 0))
	}
	if rate >= 90 {
		return "Degraded", "degraded", fmt.Sprintf("Healthy feeds: %d/%d (%.1f%%) · Failures: %d", healthy, run.TotalFeeds, rate, run.FailedFeeds)
	}
	return "Failing", "failing", fmt.Sprintf("Healthy feeds: %d/%d (%.1f%%) · Failures: %d", healthy, run.TotalFeeds, rate, run.FailedFeeds)
}

func signedDelta(increased, betterHigher bool, magnitude string) (string, string) {
	sign := "-"
	if increased {
		sign = "+"
	}
	tone := "bad"
	if increased == betterHigher {
		tone = "good"
	}
	return sign + magnitude + " vs prev run", tone
}

func delta(latest, previous float64, hasPrevious bool, betterHigher bool, precision int, unit string) (string, string) {
	if !hasPrevious {
		return "vs prev run: n/a", "neutral"
	}
	diff := latest - previous
	if math.Abs(diff) < 0.0001 {
		return "no change vs prev run", "neutral"
	}
	return signedDelta(diff > 0, betterHigher, fmt.Sprintf("%.*f%s", precision, math.Abs(diff), unit))
}

func memoryDelta(latest, previous uint64, hasPrevious bool) (string, string) {
	if !hasPrevious {
		return "vs prev run: n/a", "neutral"
	}
	increased := latest > previous
	var diff uint64
	if increased {
		diff = latest - previous
	} else {
		diff = previous - latest
	}
	if diff < 1024 {
		return "no change vs prev run", "neutral"
	}
	return signedDelta(increased, false, humanfmt.Bytes(diff))
}

func durationDelta(latest, previous time.Duration, hasPrevious bool) (string, string) {
	if !hasPrevious {
		return "vs prev run: n/a", "neutral"
	}
	if latest == previous {
		return "no change vs prev run", "neutral"
	}
	increased := latest > previous
	diff := previous - latest
	if increased {
		diff = latest - previous
	}
	return signedDelta(increased, false, formatDuration(diff))
}

func statsURL(startedAt int64, autoRefresh, details bool) string {
	query := url.Values{}
	if startedAt != 0 {
		query.Set("started_at_unix", strconv.FormatInt(startedAt, 10))
	}
	if autoRefresh {
		query.Set("auto_refresh", "true")
	}
	if details {
		query.Set("details", "true")
	}
	if encoded := query.Encode(); encoded != "" {
		return "/stats?" + encoded
	}
	return "/stats"
}
