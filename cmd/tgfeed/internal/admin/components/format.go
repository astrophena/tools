// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package components

import (
	"fmt"
	"math"
	"time"

	"go.astrophena.name/base/humanfmt"
)

func formatDateTime(t time.Time) string {
	if t.IsZero() {
		return "n/a"
	}
	return humanfmt.DateTime(t.UTC(), "%d.%m.%Y, %T %Z")
}

func formatRelativeTime(t, now time.Time) string {
	if t.IsZero() {
		return "n/a"
	}
	difference := now.Sub(t)
	if difference < 0 {
		return "just now"
	}
	seconds := int(difference / time.Second)
	if seconds < 60 {
		return fmt.Sprintf("%ds ago", seconds)
	}
	minutes := seconds / 60
	if minutes < 60 {
		return fmt.Sprintf("%dm ago", minutes)
	}
	hours := minutes / 60
	if hours < 24 {
		return fmt.Sprintf("%dh ago", hours)
	}
	return fmt.Sprintf("%dd ago", hours/24)
}

func formatDuration(d time.Duration) string {
	if d < 0 {
		return "n/a"
	}
	if d < time.Second {
		return fmt.Sprintf("%.0f ms", float64(d)/float64(time.Millisecond))
	}
	if d < time.Minute {
		secs := math.Round(d.Seconds()*10) / 10
		if secs < 60 {
			return fmt.Sprintf("%.1f s", secs)
		}
	}
	totalSecs := int(math.Round(d.Seconds()))
	return fmt.Sprintf("%dm %ds", totalSecs/60, totalSecs%60)
}

func formatMilliseconds(value int64) string {
	if value < 0 {
		return "n/a"
	}
	return formatDuration(time.Duration(value) * time.Millisecond)
}

func formatPercent(v float64, valid bool) string {
	if !valid {
		return "n/a"
	}
	return fmt.Sprintf("%.1f%%", v)
}
