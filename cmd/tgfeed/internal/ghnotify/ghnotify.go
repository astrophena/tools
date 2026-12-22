// © 2024 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

// Package ghnotify serves GitHub notifications as a JSON Feed.
package ghnotify

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.astrophena.name/base/request"
	"go.astrophena.name/base/web"
)

const maxResponseBytes = 10 << 20

// Handler serves GitHub notifications for token.
// When dry is true, ignored notifications are not marked as done.
func Handler(token string, logger *slog.Logger, client *http.Client, dry bool) http.Handler {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &handler{
		token:  token,
		logger: logger,
		client: client,
		dry:    dry,
	}
}

type handler struct {
	token  string
	logger *slog.Logger
	client *http.Client
	dry    bool
}

type notification struct {
	ID        string    `json:"id"`
	Reason    string    `json:"reason"`
	UpdatedAt time.Time `json:"updated_at"`
	Subject   struct {
		Title string `json:"title"`
		URL   string `json:"url"`
		Type  string `json:"type"`
	} `json:"subject"`
	Repository struct {
		FullName string `json:"full_name"`
		HTMLURL  string `json:"html_url"`
	} `json:"repository"`
}

type jsonFeed struct {
	Version     string     `json:"version"`
	Title       string     `json:"title"`
	HomePageURL string     `json:"home_page_url"`
	FeedURL     string     `json:"feed_url"`
	Items       []feedItem `json:"items"`
}

type feedItem struct {
	ID            string    `json:"id"`
	URL           string    `json:"url"`
	Title         string    `json:"title"`
	ContentText   string    `json:"content_text"`
	DatePublished time.Time `json:"date_published"`
	ExternalURL   string    `json:"external_url"`
}

const ghAPI = "https://api.github.com"

func githubHeaders(token string) map[string]string {
	return map[string]string{
		"Authorization": "Bearer " + token,
		"Accept":        "application/vnd.github.v3+json",
		"User-Agent":    "ghnotify (+https://astrophena.name/bleep-bloop)",
	}
}

func tokenScrubber(token string) *strings.Replacer {
	if token == "" {
		return nil
	}
	return strings.NewReplacer(token, "REDACTED")
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	headers := githubHeaders(h.token)
	scrubber := tokenScrubber(h.token)

	var allNotifications []notification
	for page := 1; page <= 10; page++ {
		u := fmt.Sprintf("%s/notifications?page=%d&per_page=100", ghAPI, page)
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, u, nil)
		if err != nil {
			web.RespondJSONError(w, r, err)
			return
		}

		for key, value := range headers {
			req.Header.Set(key, value)
		}

		if lastModified := r.Header.Get("If-Modified-Since"); lastModified != "" {
			req.Header.Set("If-Modified-Since", lastModified)
		}

		res, err := h.client.Do(req)
		if err != nil {
			web.RespondJSONError(w, r, err)
			return
		}

		if res.StatusCode == http.StatusNotModified {
			res.Body.Close()
			// If the first page is not modified, then nothing is modified.
			if page == 1 {
				h.logger.DebugContext(r.Context(), "notifications not modified")
				w.WriteHeader(http.StatusNotModified)
				return
			}
			break
		}

		b, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes+1))
		res.Body.Close()
		if err != nil {
			web.RespondJSONError(w, r, err)
			return
		}
		if len(b) > maxResponseBytes {
			web.RespondJSONError(w, r, fmt.Errorf("notifications response exceeds %d bytes", maxResponseBytes))
			return
		}

		if res.StatusCode != http.StatusOK {
			if retryAfter := res.Header.Get("Retry-After"); retryAfter != "" {
				w.Header().Set("Retry-After", retryAfter)
			}
			web.RespondJSONError(w, r, fmt.Errorf("%w: %s", web.StatusErr(res.StatusCode), b))
			return
		}

		// The first page's Date supplies the feed's conditional request timestamp.
		if page == 1 {
			w.Header().Set("Last-Modified", res.Header.Get("Date"))
		}

		var notifications []notification
		if err := json.Unmarshal(b, &notifications); err != nil {
			web.RespondJSONError(w, r, err)
			return
		}

		h.logger.DebugContext(r.Context(), "fetched notifications page",
			slog.Int("page", page),
			slog.Int("count", len(notifications)),
		)

		allNotifications = append(allNotifications, notifications...)

		if len(notifications) < 100 {
			break
		}
	}

	h.logger.InfoContext(r.Context(), "fetched all notifications",
		slog.Int("total_count", len(allNotifications)),
	)

	var (
		items      []feedItem
		ignoredIDs []string
	)
	for _, n := range allNotifications {
		h.logger.DebugContext(r.Context(), "processing notification",
			slog.String("id", n.ID),
			slog.String("type", n.Subject.Type),
			slog.String("title", n.Subject.Title),
		)

		if n.Subject.Type == "PullRequest" && strings.HasPrefix(n.Subject.URL, ghAPI+"/") {
			pr, err := request.Make[pullRequest](r.Context(), request.Params{
				URL:              n.Subject.URL,
				Headers:          headers,
				HTTPClient:       h.client,
				Scrubber:         scrubber,
				MaxResponseBytes: maxResponseBytes,
			})
			switch {
			case err != nil:
				h.logger.ErrorContext(r.Context(), "fetching GitHub PR details failed",
					slog.Any("err", err),
					slog.String("pr_url", n.Subject.URL),
				)
			case pr.User.Login == ignoredAuthor:
				h.logger.InfoContext(r.Context(), "skipping GitHub PR notification from ignored author",
					slog.String("author", pr.User.Login),
					slog.String("pr_url", n.Subject.URL),
				)
				ignoredIDs = append(ignoredIDs, n.ID)
				continue
			}
		}

		itemURL := rewriteURL(n.Subject.URL)
		if itemURL == "" {
			itemURL = n.Repository.HTMLURL
		}
		if n.Reason == "ci_activity" {
			itemURL = n.Repository.HTMLURL + "/actions"
		}
		itemID := n.ID
		if !n.UpdatedAt.IsZero() {
			itemID = n.ID + ":" + n.UpdatedAt.UTC().Format(time.RFC3339)
		}
		item := feedItem{
			ID:            itemID,
			URL:           itemURL,
			Title:         fmt.Sprintf("%s: %s", n.Repository.FullName, n.Subject.Title),
			ContentText:   fmt.Sprintf("%s (%s)", n.Subject.Title, n.Reason),
			DatePublished: n.UpdatedAt,
			ExternalURL:   n.Repository.HTMLURL,
		}
		items = append(items, item)
	}

	feed := jsonFeed{
		Version:     "https://jsonfeed.org/version/1.1",
		Title:       "GitHub Notifications",
		HomePageURL: "https://github.com",
		Items:       items,
	}
	if !h.dry {
		// Ignored notifications can be marked read immediately.
		if err := MarkAsDone(r.Context(), h.token, h.client, ignoredIDs); err != nil {
			web.RespondJSONError(w, r, fmt.Errorf("mark ignored notifications as done: %w", err))
			return
		}
	}

	web.RespondJSON(w, feed)
}

// MarkAsDone marks GitHub notification threads as read after delivery succeeds.
func MarkAsDone(ctx context.Context, token string, client *http.Client, ids []string) error {
	headers := githubHeaders(token)
	scrubber := tokenScrubber(token)
	for _, id := range ids {
		threadID, _, _ := strings.Cut(id, ":")
		if threadID == "" {
			continue
		}
		_, err := request.Make[request.IgnoreResponse](ctx, request.Params{
			Method:         http.MethodDelete,
			URL:            fmt.Sprintf("%s/notifications/threads/%s", ghAPI, url.PathEscape(threadID)),
			Headers:        headers,
			WantStatusCode: http.StatusNoContent,
			HTTPClient:     client,
			Scrubber:       scrubber,
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func rewriteURL(raw string) string {
	if rest, ok := strings.CutPrefix(raw, "https://api.github.com/repos/"); ok {
		raw = "https://github.com/" + rest
	}
	// Replace only the last /pulls/ so repositories named "pulls" are preserved.
	if i := strings.LastIndex(raw, "/pulls/"); i != -1 {
		raw = raw[:i] + "/pull/" + raw[i+len("/pulls/"):]
	}
	return raw
}

const ignoredAuthor = "google-labs-jules[bot]"

type pullRequest struct {
	User struct {
		Login string `json:"login"`
	} `json:"user"`
}
