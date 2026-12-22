// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

// Package news implements the Starlark news module.
package news

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"go.astrophena.name/base/request"
	"go.astrophena.name/base/version"
	boot "go.astrophena.name/tools/cmd/boot/internal"

	"github.com/mmcdole/gofeed"
	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

const maxFeedResponseBytes = 10 << 20

// Module returns the Starlark news module.
func Module(rt *boot.Runtime) *starlarkstruct.Module {
	m := &module{
		rt: rt,
	}
	return &starlarkstruct.Module{
		Name: "news",
		Members: starlark.StringDict{
			"require": boot.TaskBuiltin("news.require", m.require),
		},
	}
}

type module struct {
	rt         *boot.Runtime
	httpClient *http.Client
	mu         sync.Mutex
}

type item struct {
	id    string
	title string
	link  string
}

func (m *module) require(thread *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var (
		feedURL string
		name    string
	)
	if err := starlark.UnpackArgs(
		b.Name(), args, kwargs,
		"url", &feedURL,
		"name?", &name,
	); err != nil {
		return nil, err
	}

	feedURL = strings.TrimSpace(feedURL)
	parsedURL, err := validateFeedURL(feedURL)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", b.Name(), err)
	}
	name = strings.TrimSpace(name)

	summary := fmt.Sprintf("check news from %s", cmp.Or(name, feedURL))
	var summaryMu sync.Mutex
	setSummary := func(s string) {
		summaryMu.Lock()
		summary = s
		summaryMu.Unlock()
	}

	boot.AddAction(thread, boot.Action{
		Title:   "news " + cmp.Or(name, parsedURL.Host),
		Summary: summary,
		Describe: func() string {
			summaryMu.Lock()
			defer summaryMu.Unlock()
			return summary
		},
		Interactive: true,
		Apply: func(ctx context.Context, dryRun bool) (boot.Result, error) {
			return m.apply(ctx, feedURL, name, setSummary, dryRun)
		},
	})
	return starlark.None, nil
}

func (m *module) apply(ctx context.Context, feedURL, name string, setSummary func(string), dryRun bool) (boot.Result, error) {
	feed, err := m.fetchFeed(ctx, feedURL)
	if err != nil {
		return "", fmt.Errorf("fetch news %s: %w", feedURL, err)
	}

	displayName := sanitizeTerminalText(cmp.Or(name, strings.TrimSpace(feed.Title), feedURL))
	path, err := statePath(m.rt)
	if err != nil {
		return "", fmt.Errorf("resolve news state path: %w", err)
	}

	m.mu.Lock()
	readIDs, err := loadReadIDs(path, feedURL)
	m.mu.Unlock()
	if err != nil {
		return "", fmt.Errorf("load news state %s: %w", path, err)
	}

	unread := filterUnread(extractItems(feed), readIDs)
	if len(unread) == 0 {
		setSummary(fmt.Sprintf("check news from %s", displayName))
		return boot.ResultSkip, nil
	}

	unreadText := countLabel(len(unread), "unread news item")
	if dryRun {
		setSummary(fmt.Sprintf("review %s from %s", unreadText, displayName))
		boot.Warn(ctx, formatUnreadWarning(unread, "unread news items:"))
		return boot.ResultChange, nil
	}
	if m.rt != nil && !m.rt.Interactive {
		setSummary(fmt.Sprintf("%s from %s", unreadText, displayName))
		boot.Warn(ctx, formatUnreadWarning(unread, "unread news items (run interactively to review and acknowledge):"))
		return boot.ResultStop, nil
	}

	ok, err := askUnread(ctx, m.rt, displayName, unread)
	if err != nil {
		return "", err
	}
	if !ok {
		setSummary(fmt.Sprintf("%s from %s (not acknowledged)", unreadText, displayName))
		return boot.ResultStop, nil
	}

	ids := make([]string, len(unread))
	for i, it := range unread {
		ids[i] = it.id
	}
	m.mu.Lock()
	err = saveReadIDs(path, feedURL, ids)
	m.mu.Unlock()
	if err != nil {
		return "", fmt.Errorf("save news state %s: %w", path, err)
	}

	setSummary(fmt.Sprintf("marked %s as read from %s", countLabel(len(unread), "news item"), displayName))
	return boot.ResultChange, nil
}

func validateFeedURL(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, errors.New("url cannot be empty")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("invalid feed url %q", raw)
	}
	return u, nil
}

func (m *module) fetchFeed(ctx context.Context, feedURL string) (*gofeed.Feed, error) {
	body, err := request.Make[request.Bytes](ctx, request.Params{
		Method:           http.MethodGet,
		URL:              feedURL,
		HTTPClient:       m.httpClient,
		MaxResponseBytes: maxFeedResponseBytes,
		Headers: map[string]string{
			"User-Agent": version.UserAgent(),
		},
	})
	if err != nil {
		return nil, err
	}
	return gofeed.NewParser().Parse(bytes.NewReader(body))
}

func extractItems(feed *gofeed.Feed) []item {
	items := make([]item, 0, len(feed.Items))
	seen := make(map[string]bool, len(feed.Items))
	for _, entry := range feed.Items {
		if entry == nil {
			continue
		}
		id := itemID(entry)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true

		link := sanitizeTerminalText(strings.TrimSpace(entry.Link))
		title := sanitizeTerminalText(cmp.Or(strings.TrimSpace(entry.Title), link, id))
		items = append(items, item{
			id:    id,
			title: title,
			link:  link,
		})
	}
	return items
}

func sanitizeTerminalText(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			return ' '
		case unicode.IsControl(r) || r == '\u2028' || r == '\u2029':
			return -1
		default:
			return r
		}
	}, s)
}

func itemID(entry *gofeed.Item) string {
	if guid := strings.TrimSpace(entry.GUID); guid != "" {
		return guid
	}
	if link := strings.TrimSpace(entry.Link); link != "" {
		return link
	}
	title := strings.TrimSpace(entry.Title)
	published := cmp.Or(strings.TrimSpace(entry.Published), strings.TrimSpace(entry.Updated))
	if title == "" && published == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(title + "\n" + published))
	return hex.EncodeToString(sum[:])
}

func filterUnread(items []item, readIDs map[string]bool) []item {
	var unread []item
	for _, it := range items {
		if !readIDs[it.id] {
			unread = append(unread, it)
		}
	}
	return unread
}

func formatUnreadWarning(items []item, heading string) string {
	lines := make([]string, 0, len(items))
	for _, it := range items {
		if it.link != "" && it.link != it.title {
			lines = append(lines, fmt.Sprintf("%s (%s)", it.title, it.link))
		} else {
			lines = append(lines, it.title)
		}
	}
	return fmt.Sprintf("%s\n%s", heading, boot.BulletList(lines))
}

const (
	ansiReset      = "\033[0m"
	ansiBold       = "\033[1m"
	ansiYellow     = "\033[33m"
	ansiBoldYellow = "\033[1;33m"
	ansiCyan       = "\033[36m"
)

func paint(s, code string, color bool) string {
	if !color {
		return s
	}
	return code + s + ansiReset
}

func formatUnreadBlock(name string, items []item, color bool) string {
	header := fmt.Sprintf("=== [!] %s: %s ===", countLabel(len(items), "unread news item"), name)
	rule := strings.Repeat("=", utf8.RuneCountInString(header))

	var buf strings.Builder
	fmt.Fprintln(&buf, paint(header, ansiBoldYellow, color))
	for i, it := range items {
		prefix := fmt.Sprintf("  * [%d] ", i+1)
		fmt.Fprintf(&buf, "%s%s\n", paint(prefix, ansiYellow, color), paint(it.title, ansiBold, color))
		if it.link != "" {
			fmt.Fprintf(&buf, "%s%s\n", strings.Repeat(" ", len(prefix)), paint(it.link, ansiCyan, color))
		}
	}
	fmt.Fprintln(&buf, paint(rule, ansiBoldYellow, color))
	return buf.String()
}

func askUnread(ctx context.Context, rt *boot.Runtime, name string, items []item) (bool, error) {
	in := io.Reader(os.Stdin)
	out := io.Writer(os.Stdout)
	color := true
	if rt != nil {
		if rt.Stdin != nil {
			in = rt.Stdin
		}
		if rt.Stdout != nil {
			out = rt.Stdout
		}
		color = rt.Color
	}

	if _, err := io.WriteString(out, formatUnreadBlock(name, items, color)); err != nil {
		return false, err
	}
	prompt := fmt.Sprintf("Mark %s as read and continue? [y/N] ", countLabel(len(items), "unread news item"))
	if _, err := io.WriteString(out, prompt); err != nil {
		return false, err
	}

	return readConfirmation(ctx, in, out)
}

func readConfirmation(ctx context.Context, in io.Reader, out io.Writer) (bool, error) {
	if file, ok := in.(*os.File); ok && ctx.Done() != nil {
		in = promptReader{
			ctx:  ctx,
			file: file,
		}
	}
	line, err := readLineUnbuffered(in)
	if canceled := ctx.Err(); canceled != nil {
		fmt.Fprintln(out)
		return false, canceled
	}
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true, nil
	default:
		return false, nil
	}
}

func readLineUnbuffered(r io.Reader) (string, error) {
	var (
		buf []byte
		b   [1]byte
	)
	for {
		n, err := r.Read(b[:])
		if n > 0 {
			buf = append(buf, b[0])
			if b[0] == '\n' {
				return string(buf), nil
			}
		}
		if err != nil {
			return string(buf), err
		}
	}
}

func countLabel(n int, singular string) string {
	if n == 1 {
		return "1 " + singular
	}
	return fmt.Sprintf("%d %ss", n, singular)
}

type promptReader struct {
	ctx  context.Context
	file *os.File
}
