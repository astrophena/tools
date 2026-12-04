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
	Config    chartConfig `json:"config"`
	Preset    string      `json:"preset,omitempty"`
	Times     []time.Time `json:"times,omitempty"`
	SelectURL []string    `json:"select_urls,omitempty"`
}

type chartConfig struct {
	Type    string       `json:"type"`
	Data    chartData    `json:"data"`
	Options chartOptions `json:"options"`
}

type chartData struct {
	Labels   []string       `json:"labels"`
	Datasets []chartDataset `json:"datasets"`
}

type chartDataset struct {
	Label           string      `json:"label"`
	Data            []float64   `json:"data"`
	BackgroundColor chartColors `json:"backgroundColor"`
	BorderColor     string      `json:"borderColor,omitempty"`
	Tension         float64     `json:"tension,omitempty"`
}

type chartOptions struct {
	Interaction *chartInteraction `json:"interaction,omitempty"`
}

type chartInteraction struct {
	Mode      string `json:"mode"`
	Intersect bool   `json:"intersect"`
}

type chartColors []string

func (c chartColors) MarshalJSON() ([]byte, error) {
	if len(c) == 1 {
		return json.Marshal(c[0])
	}
	return json.Marshal([]string(c))
}

type detailCharts struct {
	RequestPhases string
	Items         string
	Delivery      string
	SendLatency   string
	HTTPStatus    string
}

func chartJSON(spec chartSpec) string {
	b, err := json.Marshal(spec)
	if err != nil {
		panic(fmt.Sprintf("marshal chart specification: %v", err))
	}
	return string(b)
}

func detailsCharts(run *stats.Run) detailCharts {
	if run == nil {
		return detailCharts{}
	}
	return detailCharts{
		RequestPhases: requestPhaseChart(run),
		Items:         itemDispositionChart(run),
		Delivery:      deliveryFailureChart(run),
		SendLatency:   deliveryLatencyChart(run),
		HTTPStatus:    httpStatusChart(run),
	}
}

func msToSec(ms int64) float64 { return float64(ms) / 1000 }

func latencyTrendChart(p StatsProps) string {
	runs := p.Runs[:min(len(p.Runs), 20)]
	labels := make([]string, 0, len(runs))
	p50 := make([]float64, 0, len(runs))
	p90 := make([]float64, 0, len(runs))
	p99 := make([]float64, 0, len(runs))
	times := make([]time.Time, 0, len(runs))
	urls := make([]string, 0, len(runs))
	for _, summary := range slices.Backward(runs) {
		labels = append(labels, summary.StartTime.UTC().Format("02.01 15:04"))
		p50 = append(p50, msToSec(summary.FetchLatencyMS.P50))
		p90 = append(p90, msToSec(summary.FetchLatencyMS.P90))
		p99 = append(p99, msToSec(summary.FetchLatencyMS.P99))
		times = append(times, summary.StartTime)
		urls = append(urls, statsURL(summary.StartedAtUnix, p.AutoRefresh, p.DetailsOpen))
	}
	return chartJSON(chartSpec{
		Preset:    "seconds",
		Times:     times,
		SelectURL: urls,
		Config: chartConfig{
			Type: "line",
			Data: chartData{
				Labels: labels,
				Datasets: []chartDataset{
					lineDataset("Fetch p50", p50, "#6fe1b7"),
					lineDataset("Fetch p90", p90, "#72d7f6"),
					lineDataset("Fetch p99", p99, "#ff8e95"),
				},
			},
			Options: chartOptions{
				Interaction: &chartInteraction{Mode: "index"},
			},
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
			Label:           "P90",
			Data:            values,
			BackgroundColor: chartColors{"rgba(111, 225, 183, 0.72)"},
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
			Label:           "Items",
			Data:            numbers(run.ItemsEnqueuedTotal, run.ItemsDedupedTotal, run.ItemsSkippedOldTotal, run.ItemsFilteredTotal),
			BackgroundColor: chartColors{"#6de2b7", "#72d7f6", "#f0be6e", "#8d9aa3"},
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
			Label:           "Messages",
			Data:            numbers(run.MessagesSent, run.MessagesFailed, run.MessagesFormattingFailed),
			BackgroundColor: chartColors{"#6de2b7", "#ff8e95", "#f0be6e"},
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
			Label:           "Telegram delivery",
			Data:            []float64{msToSec(run.SendLatencyMS.P50), msToSec(run.SendLatencyMS.P90), msToSec(run.SendLatencyMS.P99), msToSec(run.SendLatencyMS.Max)},
			BackgroundColor: chartColors{"rgba(126, 167, 255, 0.72)"},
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
			Label:           "HTTP",
			Data:            numbers(run.HTTP2xxCount, run.HTTP3xxCount, run.HTTP4xxCount, run.HTTP5xxCount),
			BackgroundColor: chartColors{"#6de2b7", "#72d7f6", "#f0be6e", "#ff8e95"},
		},
	)
}

func lineDataset(label string, data []float64, color string) chartDataset {
	return chartDataset{
		Label:           label,
		Data:            data,
		BackgroundColor: chartColors{color},
		BorderColor:     color,
		Tension:         0.32,
	}
}

func numbers(values ...int) []float64 {
	result := make([]float64, len(values))
	for i, value := range values {
		result[i] = float64(value)
	}
	return result
}

func barChart(labels []string, preset string, datasets ...chartDataset) string {
	return chartJSON(chartSpec{
		Preset: preset,
		Config: chartConfig{
			Type: "bar",
			Data: chartData{
				Labels:   labels,
				Datasets: datasets,
			},
		},
	})
}
