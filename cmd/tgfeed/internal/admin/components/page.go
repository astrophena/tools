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
	FragmentAppShell         = "app-shell"
	FragmentDashboardContent = "dashboard-content"
	FragmentStatsContent     = "stats-content"
	FragmentConfigPanel      = "config-panel"
	FragmentErrorPanel       = "error-template-panel"
)

// Route identifies a dashboard section.
type Route string

const (
	RouteStats         Route = "stats"
	RouteConfiguration Route = "configuration"
)

// PageProps holds state for rendering an admin page.
type PageProps struct {
	Title         string
	Route         Route
	Banner        string
	JS            string
	CSS           string
	Icon          string
	Logo          string
	Stats         *StatsProps
	Configuration *ConfigurationProps
}

// StatsProps holds data for the statistics dashboard.
type StatsProps struct {
	Runs        []stats.RunSummary
	Active      *stats.Run
	SelectedAt  int64 // 0 tracks the latest run
	AutoRefresh bool
	DetailsOpen bool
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
	Description string
	Placeholder string
	Language    string
	Value       string
	Baseline    string
	Error       string
	SaveURL     string
}

func pageTitle(title string) string { return title + " · tgfeed" }

func routeURL(route Route) string {
	if route == RouteConfiguration {
		return "/config"
	}
	return "/stats"
}

func editorStatus(p EditorProps) string {
	if p.Value != p.Baseline {
		return "Unsaved"
	}
	return "Synced"
}
