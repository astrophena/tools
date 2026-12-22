// © 2025 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

//go:generate go tool templ fmt .
//go:generate go tool templ generate -include-version=false

package main

import (
	"bytes"
	"embed"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"go.astrophena.name/base/humanfmt"
	"go.astrophena.name/base/logger"
	"go.astrophena.name/base/web"
	"go.astrophena.name/tools/internal/cache"

	"rsc.io/markdown"
)

//go:embed static/icons/*
var staticFS embed.FS

const documentationURL = "https://go.astrophena.name/tools/cmd/starlet"

func (s *server) initRoutes() {
	s.mux = http.NewServeMux()
	s.adminMux = http.NewServeMux()

	s.mux.HandleFunc("/", redirectRoot(documentationURL))
	s.mux.HandleFunc("POST /telegram", func(w http.ResponseWriter, r *http.Request) {
		s.inFlight.Add(1)
		defer s.inFlight.Add(-1)
		s.bot.HandleTelegramWebhook(w, r)
	})

	docs := sync.OnceValue(func() string {
		parser := &markdown.Parser{
			Strikethrough:      true,
			AutoLinkText:       true,
			AutoLinkAssumeHTTP: true,
			Table:              true,
			SmartDot:           true,
			SmartDash:          true,
			SmartQuote:         true,
		}
		return markdown.ToHTML(parser.Parse(s.bot.Documentation()))
	})
	s.mux.HandleFunc("GET /env", func(w http.ResponseWriter, r *http.Request) {
		css := web.StaticHashName(r.Context(), "static/css/main.css")
		var buf bytes.Buffer
		if err := environmentPage(css, docs()).Render(r.Context(), &buf); err != nil {
			web.RespondError(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		buf.WriteTo(w)
	})

	s.adminMux.HandleFunc("/", redirectRoot("/debug/"))

	dbg := web.Debugger(s.adminMux)
	dbg.MenuFunc(s.debugMenu)
	dbg.KVFunc("Loaded Starlark modules", func() any {
		return fmt.Sprintf("%+v", s.bot.Visited())
	})
	if jf, ok := s.store.(*cache.JSONFile); ok {
		dbg.KVFunc("KV cache store", func() any {
			return formatCacheStats(jf.Stats())
		})
	}
	dbg.HandleFunc("reload", "Reload", func(w http.ResponseWriter, r *http.Request) {
		if err := s.loadFromGist(r.Context()); err != nil {
			web.RespondError(w, r, err)
			return
		}
		http.Redirect(w, r, "/debug/", http.StatusFound)
	})
}

func formatCacheStats(stats cache.JSONFileStats) string {
	var b strings.Builder
	fmt.Fprintf(&b, "path=%s\n", stats.Path)
	fmt.Fprintf(&b, "metrics=%s\n", stats.MetricsPath)
	fmt.Fprintf(&b, "ttl=%s\n", stats.TTL)
	fmt.Fprintf(&b, "session_gets=%d\n", stats.Gets)
	fmt.Fprintf(&b, "session_sets=%d\n", stats.Sets)
	fmt.Fprintf(&b, "session_rewrites=%d\n", stats.Rewrites)
	fmt.Fprintf(&b, "session_rewrite_bytes=%s (%d)\n", humanfmt.Bytes(stats.RewriteBytes), stats.RewriteBytes)
	fmt.Fprintf(&b, "total_gets=%d\n", stats.TotalGets)
	fmt.Fprintf(&b, "total_sets=%d\n", stats.TotalSets)
	fmt.Fprintf(&b, "total_rewrites=%d\n", stats.TotalRewrites)
	fmt.Fprintf(&b, "total_rewrite_bytes=%s (%d)\n", humanfmt.Bytes(stats.TotalRewriteBytes), stats.TotalRewriteBytes)
	fmt.Fprintf(&b, "current_size=%s (%d)\n", humanfmt.Bytes(uint64(stats.FileSizeBytes)), stats.FileSizeBytes)
	fmt.Fprintf(&b, "expired=%d\n", stats.TotalExpired)
	fmt.Fprintf(&b, "cleanup_deletes=%d", stats.TotalCleanupDeletes)
	return b.String()
}

func redirectRoot(target string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			web.RespondError(w, r, web.ErrNotFound)
			return
		}
		http.Redirect(w, r, target, http.StatusFound)
	}
}

func (s *server) debugMenu(r *http.Request) []web.MenuItem {
	sprite := web.StaticHashName(r.Context(), "static/icons/sprite.svg")
	var buf bytes.Buffer
	if err := documentationLink(sprite).Render(r.Context(), &buf); err != nil {
		logger.Error(r.Context(), "rendering debug menu", slog.Any("err", err))
		return []web.MenuItem{
			web.LinkItem{
				Name:   "Documentation",
				Target: documentationURL,
			},
		}
	}
	// The debugger accepts trusted HTML rather than templ components.
	return []web.MenuItem{web.HTMLItem(buf.String())}
}
