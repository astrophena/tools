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

func previousRun(p StatsProps) (stats.RunSummary, bool) {
	if p.Index+1 >= len(p.Runs) {
		return stats.RunSummary{}, false
	}
	return p.Runs[p.Index+1], true
}

// The store keeps only the top feeds in each ranking. A feed can appear in all three.
func problemFeeds(r *stats.Run) []stats.FeedStats {
	var feeds []stats.FeedStats
	seen := make(map[string]bool)
	for _, group := range [][]stats.FeedStats{r.TopErrorFeeds, r.TopSlowestFeeds, r.TopNewItemFeeds} {
		for _, f := range group {
			if seen[f.URL] || (f.Failures == 0 && f.Retries == 0 && f.LastStatusClass < 4) {
				continue
			}
			seen[f.URL] = true
			feeds = append(feeds, f)
		}
	}
	return feeds
}

func healthyFeeds(run stats.RunSummary) int { return run.SuccessFeeds + run.NotModifiedFeeds }

func percent(part, total int) float64 {
	if total <= 0 {
		return 0
	}
	return float64(part) / float64(total) * 100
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
	return sign + magnitude, tone
}

func delta(latest, previous float64, hasPrevious bool, betterHigher bool, precision int, unit string) (string, string) {
	if !hasPrevious {
		return "n/a", "neutral"
	}
	diff := latest - previous
	if math.Abs(diff) < 0.0001 {
		return "—", "neutral"
	}
	return signedDelta(diff > 0, betterHigher, fmt.Sprintf("%.*f%s", precision, math.Abs(diff), unit))
}

func memoryDelta(latest, previous uint64, hasPrevious bool) (string, string) {
	if !hasPrevious {
		return "n/a", "neutral"
	}
	increased := latest > previous
	var diff uint64
	if increased {
		diff = latest - previous
	} else {
		diff = previous - latest
	}
	if diff < 1024 {
		return "—", "neutral"
	}
	return signedDelta(increased, false, humanfmt.Bytes(diff))
}

func durationDelta(latest, previous time.Duration, hasPrevious bool) (string, string) {
	if !hasPrevious {
		return "n/a", "neutral"
	}
	if latest == previous {
		return "—", "neutral"
	}
	increased := latest > previous
	diff := previous - latest
	if increased {
		diff = latest - previous
	}
	return signedDelta(increased, false, formatDuration(diff))
}

func statsURL(startedAt int64, autoRefresh bool, view string) string {
	query := url.Values{}
	if startedAt != 0 {
		query.Set("started_at_unix", strconv.FormatInt(startedAt, 10))
	}
	if autoRefresh {
		query.Set("auto_refresh", "true")
	}
	switch view {
	case "charts":
		query.Set("details", "true")
	case "history":
		query.Set("view", "history")
	}
	if encoded := query.Encode(); encoded != "" {
		return "/stats?" + encoded
	}
	return "/stats"
}
