// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

// Package components contains templ components for the tgfeed admin UI.
package components

import (
	"time"

	"go.astrophena.name/tools/cmd/tgfeed/internal/stats"
)

const (
	FragmentDashboardContent = "dashboard-content"
	FragmentStatsContent     = "stats-content"
	FragmentConfigPanel      = "config-panel"
	FragmentErrorPanel       = "error-template-panel"
)

// PageProps holds state for rendering an admin page.
type PageProps struct {
	Title         string
	Banner        string
	JS            string
	CSS           string
	Logo          string
	Stats         *StatsProps
	Configuration *ConfigurationProps
}

// HistoryLimit is the number of runs shown on the latency chart.
const HistoryLimit = 20

// StatsProps holds data for the statistics dashboard.
type StatsProps struct {
	Runs        []stats.RunSummary // newest first
	Latest      time.Time          // newest completed run, even outside the displayed history
	Index       int                // position of the active run in Runs
	Active      *stats.Run
	SelectedAt  int64 // 0 tracks the latest run
	AutoRefresh bool
	View        string // "history", "charts", or empty for feeds
	RefreshedAt time.Time
	Error       string
}

// ConfigurationProps holds the editable configuration panels.
type ConfigurationProps struct {
	Config        EditorProps
	ErrorTemplate EditorProps
}

// EditorProps describes a CodeMirror text editor panel.
type EditorProps struct {
	ID          string
	Name        string
	Title       string
	Placeholder string
	Value       string
	Baseline    string
	Error       string
	SaveURL     string
}

func pageTitle(title string) string { return title + " · tgfeed" }

func editorStatus(p EditorProps) string {
	if p.Value != p.Baseline {
		return "Unsaved"
	}
	return "Saved"
}
