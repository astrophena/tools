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
	"time"

	"go.astrophena.name/base/web"
	"go.astrophena.name/tools/cmd/tgfeed/internal/admin/components"

	"github.com/a-h/templ"
)

type ui struct {
	api            *api
	staticHashName func(context.Context, string) string
}

func (u *ui) handleStats(w http.ResponseWriter, r *http.Request) {
	p := u.page(r.Context(), "Stats", components.RouteStats)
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
	DetailsOpen bool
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
	return statsQuery{
		SelectedAt:  selectedAt,
		AutoRefresh: autoRefresh,
		DetailsOpen: detailsOpen,
	}, nil
}

func (u *ui) loadStats(ctx context.Context, query statsQuery) *components.StatsProps {
	props := &components.StatsProps{
		AutoRefresh: query.AutoRefresh,
		DetailsOpen: query.DetailsOpen,
		RefreshedAt: time.Now(),
	}
	runs, err := u.api.statsStore.ListRunSummaries(ctx, 100, nil)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			props.Error = fmt.Sprintf("failed to read stats: %v", err)
		}
		return props
	}
	props.Runs = runs

	var startedAt int64
	if query.SelectedAt != nil {
		startedAt = *query.SelectedAt
		props.SelectedAt = startedAt
	} else if len(runs) > 0 {
		startedAt = runs[0].StartedAtUnix
	}
	if startedAt == 0 {
		return props
	}

	loaded, err := u.api.statsStore.RunByStartedAt(ctx, startedAt)
	switch {
	case err == nil:
		props.Active = loaded
	case errors.Is(err, sql.ErrNoRows) || errors.Is(err, fs.ErrNotExist):
		if query.SelectedAt != nil {
			props.Error = fmt.Sprintf("failed to read stats: selected run %d is no longer available", startedAt)
		}
	default:
		props.Error = fmt.Sprintf("failed to read stats: %v", err)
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
	p := u.page(ctx, "Configuration", components.RouteConfiguration)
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
	if err := r.ParseForm(); err != nil {
		web.RespondError(w, r, fmt.Errorf("%w: invalid form payload", web.ErrBadRequest))
		return
	}
	p := u.configurationPage(r.Context(), "Nothing to save")

	jobs, successes := 0, 0
	saveField := func(name string, ed *components.EditorProps, save func(context.Context, string) error) {
		values := r.Form[name]
		if len(values) == 0 || values[0] == ed.Baseline {
			return
		}
		jobs++
		ed.Value = values[0]
		if err := save(r.Context(), values[0]); err != nil {
			ed.Error = err.Error()
			return
		}
		successes++
		ed.Baseline = values[0]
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

func (u *ui) page(ctx context.Context, title string, route components.Route) components.PageProps {
	return components.PageProps{
		Title: title,
		Route: route,
		JS:    u.staticHashName(ctx, "static/js/app.min.js"),
		CSS:   u.staticHashName(ctx, "static/css/app.min.css"),
		Icon:  u.staticHashName(ctx, "static/icons/icon.webp"),
		Logo:  u.staticHashName(ctx, "static/icons/logo.webp"),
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
		Title:       "Config",
		Description: "Starlark feed definitions and filters.",
		Placeholder: `feed(url = "https://example.com/rss.xml")`,
		Language:    "starlark",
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
		Title:       "Error Template",
		Description: "Template used for posting error notifications.",
		Placeholder: "Fetch failed: %v",
		Language:    "template",
		Value:       value,
		Baseline:    baseline,
		Error:       errMsg,
		SaveURL:     "/config/error-template",
	}
}

func formValue(w http.ResponseWriter, r *http.Request, key string) (string, bool) {
	if err := r.ParseForm(); err != nil {
		web.RespondError(w, r, fmt.Errorf("%w: invalid form payload", web.ErrBadRequest))
		return "", false
	}
	values, ok := r.Form[key]
	if !ok || len(values) == 0 {
		web.RespondError(w, r, fmt.Errorf("%w: missing %q form value", web.ErrBadRequest, key))
		return "", false
	}
	return values[0], true
}
