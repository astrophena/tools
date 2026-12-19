// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package components

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"go.astrophena.name/tools/cmd/tgfeed/internal/stats"
)

type chartSpec struct {
	Labels    []string       `json:"labels,omitempty"`
	Datasets  []chartDataset `json:"datasets"`
	Preset    string         `json:"preset,omitempty"`
	Times     []time.Time    `json:"times,omitempty"`
	Selected  *int           `json:"selected,omitempty"`
	SelectURL []string       `json:"select_urls,omitempty"`
}

type chartDataset struct {
	Label  string    `json:"label"`
	Data   []float64 `json:"data"`
	Colors []string  `json:"colors"`
}

func chartJSON(spec chartSpec) string {
	b, err := json.Marshal(spec)
	if err != nil {
		panic(fmt.Sprintf("marshal chart specification: %v", err))
	}
	return string(b)
}

func msToSec(ms int64) float64 { return float64(ms) / 1000 }

func latencyTrendChart(p StatsProps) string {
	runs := p.Runs[:min(len(p.Runs), HistoryLimit)]
	p50 := make([]float64, 0, len(runs))
	p90 := make([]float64, 0, len(runs))
	p99 := make([]float64, 0, len(runs))
	times := make([]time.Time, 0, len(runs))
	urls := make([]string, 0, len(runs))
	for _, summary := range slices.Backward(runs) {
		p50 = append(p50, msToSec(summary.FetchLatencyMS.P50))
		p90 = append(p90, msToSec(summary.FetchLatencyMS.P90))
		p99 = append(p99, msToSec(summary.FetchLatencyMS.P99))
		times = append(times, summary.StartTime)
		urls = append(urls, statsURL(summary.StartedAtUnix, p.AutoRefresh, p.View))
	}
	selected := len(runs) - 1 - p.Index
	return chartJSON(chartSpec{
		Selected:  &selected,
		Preset:    "seconds",
		Times:     times,
		SelectURL: urls,
		Datasets: []chartDataset{
			{Label: "p50", Data: p50, Colors: []string{"good"}},
			{Label: "p90", Data: p90, Colors: []string{"link"}},
			{Label: "p99", Data: p99, Colors: []string{"bad"}},
		},
	})
}

func requestPhaseChart(run *stats.Run) string {
	phases := []stats.DurationStats{
		run.RequestTiming.DNS,
		run.RequestTiming.TCPConnect,
		run.RequestTiming.TLSHandshake,
		run.RequestTiming.RequestWrite,
		run.RequestTiming.ResponseWait,
		run.RequestTiming.ResponseBodyRead,
	}
	values := make([]float64, len(phases))
	hasData := false
	for i, phase := range phases {
		values[i] = msToSec(phase.PercentileMS.P90)
		hasData = hasData || phase.Count > 0
	}
	if !hasData {
		return ""
	}
	return barChart(
		[]string{"DNS", "TCP", "TLS", "Request write", "Response wait", "Body read"},
		"seconds",
		chartDataset{
			Label:  "P90",
			Data:   values,
			Colors: []string{"link"},
		},
	)
}

func itemDispositionChart(run *stats.Run) string {
	if run.ItemsEnqueuedTotal+run.ItemsDedupedTotal+run.ItemsSkippedOldTotal+run.ItemsFilteredTotal == 0 {
		return ""
	}
	return barChart(
		[]string{"Enqueued", "Deduplicated", "Skipped old", "Filtered"},
		"",
		chartDataset{
			Label:  "Items",
			Data:   numbers(run.ItemsEnqueuedTotal, run.ItemsDedupedTotal, run.ItemsSkippedOldTotal, run.ItemsFilteredTotal),
			Colors: []string{"good", "link", "warning", "muted"},
		},
	)
}

func deliveryFailureChart(run *stats.Run) string {
	if run.MessagesSent+run.MessagesFailed+run.MessagesFormattingFailed == 0 {
		return ""
	}
	return barChart(
		[]string{"Sent", "Send failed", "Formatting failed"},
		"",
		chartDataset{
			Label:  "Messages",
			Data:   numbers(run.MessagesSent, run.MessagesFailed, run.MessagesFormattingFailed),
			Colors: []string{"good", "bad", "warning"},
		},
	)
}

func deliveryLatencyChart(run *stats.Run) string {
	if run.MessagesAttempted == 0 {
		return ""
	}
	return barChart(
		[]string{"P50", "P90", "P99", "Max"},
		"seconds",
		chartDataset{
			Label:  "Telegram delivery",
			Data:   []float64{msToSec(run.SendLatencyMS.P50), msToSec(run.SendLatencyMS.P90), msToSec(run.SendLatencyMS.P99), msToSec(run.SendLatencyMS.Max)},
			Colors: []string{"link"},
		},
	)
}

func httpStatusChart(run *stats.Run) string {
	if run.HTTP4xxCount+run.HTTP5xxCount == 0 {
		return ""
	}
	return barChart(
		[]string{"2xx", "3xx", "4xx", "5xx"},
		"",
		chartDataset{
			Label:  "HTTP",
			Data:   numbers(run.HTTP2xxCount, run.HTTP3xxCount, run.HTTP4xxCount, run.HTTP5xxCount),
			Colors: []string{"good", "link", "warning", "bad"},
		},
	)
}

func numbers(values ...int) []float64 {
	result := make([]float64, len(values))
	for i, value := range values {
		result[i] = float64(value)
	}
	return result
}

func barChart(labels []string, preset string, dataset chartDataset) string {
	return chartJSON(chartSpec{
		Preset:   preset,
		Labels:   labels,
		Datasets: []chartDataset{dataset},
	})
}
