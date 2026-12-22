// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package admin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"time"

	"go.astrophena.name/base/web"
	"go.astrophena.name/tools/cmd/tgfeed/internal/admin/components"
	"go.astrophena.name/tools/cmd/tgfeed/internal/stats"

	"github.com/a-h/templ"
)

type ui struct {
	api            *api
	staticHashName func(context.Context, string) string
}

func (u *ui) handleStats(w http.ResponseWriter, r *http.Request) {
	p := u.page(r.Context(), "Stats")
	query, err := parseStatsQuery(r)
	if err != nil {
		p.Stats = &components.StatsProps{
			Error:       err.Error(),
			RefreshedAt: time.Now(),
		}
	} else {
		p.Stats = u.loadStats(r.Context(), query)
	}
	u.render(w, r, p, components.FragmentDashboardContent, components.FragmentStatsContent)
}

type statsQuery struct {
	SelectedAt  *int64
	AutoRefresh bool
	View        string
}

func parseStatsQuery(r *http.Request) (statsQuery, error) {
	autoRefresh, err := queryBool(r, "auto_refresh", false)
	if err != nil {
		return statsQuery{}, err
	}
	detailsOpen, err := queryBool(r, "details", false)
	if err != nil {
		return statsQuery{}, err
	}
	selectedAt, err := queryInt64(r, "started_at_unix", false)
	if err != nil {
		return statsQuery{}, err
	}
	var view string
	if detailsOpen {
		view = "charts"
	} else if r.URL.Query().Get("view") == "history" {
		view = "history"
	}
	return statsQuery{
		SelectedAt:  selectedAt,
		AutoRefresh: autoRefresh,
		View:        view,
	}, nil
}

func (u *ui) loadStats(ctx context.Context, query statsQuery) *components.StatsProps {
	props := &components.StatsProps{
		AutoRefresh: query.AutoRefresh,
		View:        query.View,
		RefreshedAt: time.Now(),
	}
	if query.SelectedAt != nil {
		props.SelectedAt = *query.SelectedAt
	}

	// Keep the run being viewed in both the history and the trend, with
	// one extra summary for comparison at the oldest visible point.
	runs, err := u.api.statsStore.ListRunSummaries(ctx, components.HistoryLimit+1, nil)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		props.Error = fmt.Sprintf("failed to read stats: %v", err)
		return props
	}
	startedAt := props.SelectedAt
	if len(runs) > 0 {
		props.Latest = runs[0].StartTime
		if startedAt == 0 {
			startedAt = runs[0].StartedAtUnix
		}
	} else if startedAt == 0 {
		return props
	}
	if len(runs) > components.HistoryLimit && startedAt < runs[components.HistoryLimit-1].StartedAtUnix {
		before := startedAt + 1
		runs, err = u.api.statsStore.ListRunSummaries(ctx, components.HistoryLimit+1, &before)
		if err != nil {
			props.Error = fmt.Sprintf("failed to read stats: %v", err)
			return props
		}
	}
	props.Index = slices.IndexFunc(runs, func(r stats.RunSummary) bool {
		return r.StartedAtUnix == startedAt
	})
	if props.Index >= 0 {
		props.Active, err = u.api.statsStore.RunByStartedAt(ctx, startedAt)
	}
	switch {
	case props.Index < 0 || errors.Is(err, sql.ErrNoRows) || errors.Is(err, fs.ErrNotExist):
		props.Error = fmt.Sprintf("selected run %d is no longer available", startedAt)
	case err != nil:
		props.Error = fmt.Sprintf("failed to read stats: %v", err)
	default:
		props.Runs = runs
	}
	return props
}

func (u *ui) handleConfiguration(w http.ResponseWriter, r *http.Request) {
	u.render(w, r, u.configurationPage(r.Context(), ""),
		components.FragmentDashboardContent,
		components.FragmentConfigPanel,
		components.FragmentErrorPanel,
	)
}

func (u *ui) configurationPage(ctx context.Context, banner string) components.PageProps {
	p := u.page(ctx, "Configuration")
	p.Banner = banner

	cfg, cfgErr := u.api.store.LoadConfig(ctx)
	if errors.Is(cfgErr, fs.ErrNotExist) {
		cfg, cfgErr = "", nil
	}
	tmpl, tmplErr := u.api.store.LoadErrorTemplate(ctx)

	p.Configuration = &components.ConfigurationProps{
		Config:        configEditorProps(cfg, cfg, cfgErr),
		ErrorTemplate: errorTemplateEditorProps(tmpl, tmpl, tmplErr),
	}
	return p
}

func (u *ui) handleSaveConfig(w http.ResponseWriter, r *http.Request) {
	value, ok := formValue(w, r, "config")
	if !ok {
		return
	}
	p := u.configurationPage(r.Context(), "")
	ed := &p.Configuration.Config
	if ed.Error == "" {
		if err := u.api.saveConfig(r.Context(), value); err != nil {
			ed.Error = err.Error()
		} else {
			ed.Baseline = value
		}
	}
	ed.Value = value
	u.render(w, r, p, components.FragmentConfigPanel)
}

func (u *ui) handleSaveErrorTemplate(w http.ResponseWriter, r *http.Request) {
	value, ok := formValue(w, r, "error_template")
	if !ok {
		return
	}
	p := u.configurationPage(r.Context(), "")
	ed := &p.Configuration.ErrorTemplate
	if ed.Error == "" {
		if err := u.api.saveErrorTemplate(r.Context(), value); err != nil {
			ed.Error = err.Error()
		} else {
			ed.Baseline = value
		}
	}
	ed.Value = value
	u.render(w, r, p, components.FragmentErrorPanel)
}

func (u *ui) handleSaveAll(w http.ResponseWriter, r *http.Request) {
	if !parseAdminForm(w, r) {
		return
	}
	p := u.configurationPage(r.Context(), "Nothing to save")

	jobs, successes := 0, 0
	saveField := func(name string, ed *components.EditorProps, save func(context.Context, string) error) {
		if ed.Error != "" {
			return
		}
		values := r.Form[name]
		if len(values) == 0 {
			return
		}
		val := normalizeLineEndings(values[0])
		if val == normalizeLineEndings(ed.Baseline) {
			return
		}
		jobs++
		ed.Value = val
		if err := save(r.Context(), val); err != nil {
			ed.Error = err.Error()
			return
		}
		successes++
		ed.Baseline = val
		ed.Error = ""
	}

	saveField("config", &p.Configuration.Config, u.api.saveConfig)
	saveField("error_template", &p.Configuration.ErrorTemplate, u.api.saveErrorTemplate)

	if jobs > 0 && successes == jobs {
		p.Banner = "All changes saved"
	} else if jobs > 0 {
		p.Banner = "Some changes failed to save"
	}
	u.render(w, r, p, components.FragmentDashboardContent)
}

func (u *ui) page(ctx context.Context, title string) components.PageProps {
	return components.PageProps{
		Title: title,
		JS:    u.staticHashName(ctx, "static/js/app.min.js"),
		CSS:   u.staticHashName(ctx, "static/css/app.min.css"),
		Logo:  u.staticHashName(ctx, "static/icons/logo.svg"),
	}
}

func (u *ui) render(w http.ResponseWriter, r *http.Request, p components.PageProps, fragments ...string) {
	if target := r.Header.Get("HX-Target"); target != "" {
		if !slices.Contains(fragments, target) {
			web.RespondError(w, r, fmt.Errorf("%w: invalid fragment target %q", web.ErrBadRequest, target))
			return
		}
		templ.Handler(components.Page(p), templ.WithFragments(target)).ServeHTTP(w, r)
		return
	}
	templ.Handler(components.Page(p)).ServeHTTP(w, r)
}

func configEditorProps(value, baseline string, err error) components.EditorProps {
	var errMsg string
	if err != nil {
		errMsg = err.Error()
	}
	return components.EditorProps{
		ID:          "config-editor",
		Name:        "config",
		Title:       "config.star",
		Placeholder: `feed(url = "https://example.com/rss.xml")`,
		Value:       value,
		Baseline:    baseline,
		Error:       errMsg,
		SaveURL:     "/config/config",
	}
}

func errorTemplateEditorProps(value, baseline string, err error) components.EditorProps {
	var errMsg string
	if err != nil {
		errMsg = err.Error()
	}
	return components.EditorProps{
		ID:          "error-template-editor",
		Name:        "error_template",
		Title:       "error.tmpl",
		Placeholder: "Fetch failed: %v",
		Value:       value,
		Baseline:    baseline,
		Error:       errMsg,
		SaveURL:     "/config/error-template",
	}
}

func formValue(w http.ResponseWriter, r *http.Request, key string) (string, bool) {
	if !parseAdminForm(w, r) {
		return "", false
	}
	values, ok := r.Form[key]
	if !ok || len(values) == 0 {
		web.RespondError(w, r, fmt.Errorf("%w: missing %q form value", web.ErrBadRequest, key))
		return "", false
	}
	return normalizeLineEndings(values[0]), true
}

func parseAdminForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxAdminBodyBytes)
	if err := r.ParseForm(); err != nil {
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
			web.RespondError(w, r, web.StatusErr(http.StatusRequestEntityTooLarge))
			return false
		}
		web.RespondError(w, r, fmt.Errorf("%w: invalid form payload", web.ErrBadRequest))
		return false
	}
	return true
}

func normalizeLineEndings(s string) string { return strings.ReplaceAll(s, "\r\n", "\n") }
