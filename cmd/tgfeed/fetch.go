// © 2025 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	_ "embed"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.astrophena.name/base/tgbot"
	"go.astrophena.name/base/version"
	"go.astrophena.name/tools/cmd/tgfeed/internal/format"
	"go.astrophena.name/tools/cmd/tgfeed/internal/retry"
	"go.astrophena.name/tools/cmd/tgfeed/internal/state"
	"go.astrophena.name/tools/cmd/tgfeed/internal/stats"

	"github.com/microcosm-cc/bluemonday"
	"github.com/mmcdole/gofeed"
	"go.starlark.net/starlark"
)

const (
	errorThreshold        = 12 // consecutive failures before disabling a feed
	fetchConcurrencyLimit = 10
	sendConcurrencyLimit  = 2
	retryLimit            = 3
	maxFeedBytes          = 20 << 20

	maxRetryTime           = 5 * time.Minute
	lookbackPeriod         = 14 * 24 * time.Hour // always_send_new_items window
	seenItemsCleanupPeriod = 28 * 24 * time.Hour
)

//go:embed defaults/message.tmpl
var messageTemplate string

type update struct {
	feed            *feed
	items           []*gofeed.Item
	dedupeKeys      []string
	preparation     error
	acknowledge     func(context.Context, []string) error
	acknowledgeOnly bool
}

type feedStatusResult struct {
	notModified bool
	retryIn     *time.Duration
	rateLimited bool
	cause       error
}

type feedItemDecision struct {
	process    bool
	markSeen   string
	skipReason stats.SkipReason
}

func (f *fetcher) fetch(ctx context.Context, fd *feed, enqueue func(*update)) (shouldRetry, rateLimited bool, retryIn time.Duration, cause error) {
	if ctx.Err() != nil {
		return false, false, 0, nil
	}
	startTime := time.Now()

	fdState, exists := f.feedState(fd.url)
	if !exists {
		f.slog.Debug("initializing state", "feed", fd.url)
	}
	if fdState.Disabled {
		f.slog.Debug("skipping, feed is disabled", "feed", fd.url)
		return false, false, 0, nil
	}

	var etag, lastModified string
	if len(fdState.PendingItems) == 0 {
		etag, lastModified = fdState.ETag, fdState.LastModified
	}

	t := &timings{start: startTime}
	req, err := newFeedRequest(ctx, fd, etag, lastModified, t)
	if err != nil {
		f.handleFetchFailure(ctx, fd.url, err)
		return false, false, 0, nil
	}

	res, err := f.makeFeedRequest(req)
	if err != nil {
		if ctx.Err() != nil {
			return false, false, 0, nil
		}
		if isTransientError(err) {
			f.slog.Warn("transient network error, retrying", "feed", fd.url, "error", err)
			return true, false, 5 * time.Second, err
		}
		f.handleFetchFailure(ctx, fd.url, err)
		return false, false, 0, nil
	}
	res.Body = &timingReadCloser{
		ReadCloser: res.Body,
		timings:    t,
	}
	defer func() {
		res.Body.Close()
		sample := t.statsSample()
		f.logFeedResponse(ctx, fd, res, sample)
		f.stats.WriteAccess(func(s *stats.Run) {
			s.RecordRequestTimings(sample)
		})
	}()

	status, err := f.handleFeedStatus(req, res, fd)
	if err != nil {
		if ctx.Err() != nil {
			return false, false, 0, nil
		}
		f.handleFetchFailure(ctx, fd.url, err)
		return false, false, 0, nil
	}
	if status.notModified {
		fdState.MarkNotModified(time.Now())
		return false, false, 0, nil
	}
	if status.retryIn != nil {
		return true, status.rateLimited, *status.retryIn, status.cause
	}

	feedBody, err := readFeedBody(res.Body)
	if err != nil {
		if ctx.Err() != nil {
			return false, false, 0, nil
		}
		f.handleFetchFailure(ctx, fd.url, err)
		return false, false, 0, nil
	}

	parsedFeed, err := f.fp.Parse(bytes.NewReader(feedBody))
	if err != nil {
		f.stats.WriteAccess(func(s *stats.Run) {
			s.ParseErrorCount++
		})
		f.handleFetchFailure(ctx, fd.url, err)
		return false, false, 0, nil
	}

	fdState.UpdateCacheHeaders(res.Header.Get("ETag"), res.Header.Get("Last-Modified"))
	f.enqueueFeedItems(ctx, fd, fdState, exists, parsedFeed.Items, enqueue)
	fdState.MarkFetchSuccess(time.Now())
	f.markFetchSuccess(fd.url, len(parsedFeed.Items), startTime)

	return false, false, 0, nil
}

func readFeedBody(r io.Reader) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, maxFeedBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxFeedBytes {
		return nil, fmt.Errorf("feed response exceeds %d bytes", maxFeedBytes)
	}
	return body, nil
}

func newFeedRequest(ctx context.Context, fd *feed, etag, lastModified string, t *timings) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fd.url, nil)
	if err != nil {
		return nil, err
	}

	req = req.WithContext(httptrace.WithClientTrace(req.Context(), newTrace(t)))
	req.Header.Set("User-Agent", version.UserAgent())
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	if lastModified != "" {
		req.Header.Set("If-Modified-Since", lastModified)
	}
	return req, nil
}

func (f *fetcher) makeFeedRequest(req *http.Request) (*http.Response, error) {
	if isSpecialFeed(req.URL.String()) {
		return f.handleSpecialFeed(req)
	}
	return f.feedHTTPClient.Do(req)
}

func (f *fetcher) logFeedResponse(ctx context.Context, fd *feed, res *http.Response, sample stats.RequestTimingSample) {
	attrs := []slog.Attr{
		slog.String("feed", fd.url),
		slog.String("proto", res.Proto),
		slog.Int64("len", res.ContentLength),
		slog.Int("status", res.StatusCode),
		slog.Any("headers", res.Header),
	}
	addDuration := func(name string, d *time.Duration) {
		if d != nil {
			attrs = append(attrs, slog.Duration(name, *d))
		}
	}
	addDuration("dns_duration", sample.DNS)
	addDuration("tcp_connect_duration", sample.TCPConnect)
	addDuration("tls_handshake_duration", sample.TLSHandshake)
	addDuration("request_write_duration", sample.RequestWrite)
	addDuration("response_wait_duration", sample.ResponseWait)
	addDuration("time_to_first_byte", sample.TimeToFirstByte)
	addDuration("response_body_read_duration", sample.ResponseBodyRead)
	addDuration("total_duration", sample.Total)

	f.slog.LogAttrs(ctx, slog.LevelDebug, "fetched feed", attrs...)
}

func (f *fetcher) handleFeedStatus(req *http.Request, res *http.Response, fd *feed) (feedStatusResult, error) {
	f.stats.WriteAccess(func(s *stats.Run) {
		s.AddHTTPStatusClass(fd.url, res.StatusCode)
		if res.StatusCode == http.StatusNotModified {
			s.NotModifiedFeeds++
		}
	})

	switch res.StatusCode {
	case http.StatusNotModified:
		f.slog.Debug("unmodified feed", "feed", fd.url)
		return feedStatusResult{notModified: true}, nil
	case http.StatusOK:
		return feedStatusResult{}, nil
	}

	body, hasBody := readFeedErrorBody(res.Body)
	statusErr := fmt.Errorf("want 200, got %d: %s", res.StatusCode, body)

	if hasBody {
		if d, found := retry.FromBody(req.URL.Host, body); found {
			f.slog.Warn("rate-limited", "host", req.URL.Host, "feed", fd.url, "retry_in", d.String())
			return feedStatusResult{retryIn: &d, rateLimited: true, cause: statusErr}, nil
		}
	}

	if res.StatusCode == http.StatusTooManyRequests || res.StatusCode == http.StatusServiceUnavailable {
		if d, found := retry.After(res.Header.Get("Retry-After")); found {
			if d <= maxRetryTime {
				f.slog.Warn("rate-limited (Retry-After)", "feed", fd.url, "retry_in", d.String())
				return feedStatusResult{retryIn: &d, rateLimited: true, cause: statusErr}, nil
			}
			f.slog.Warn("rate-limited (Retry-After), but wait time is too long", "feed", fd.url, "retry_in", d.String(), "max_retry_in", maxRetryTime.String())
			return feedStatusResult{}, statusErr
		}
	}

	if res.StatusCode >= 500 && res.StatusCode < 600 {
		return feedStatusResult{retryIn: new(5 * time.Second), cause: statusErr}, nil
	}

	return feedStatusResult{}, statusErr
}

func isTransientError(err error) bool {
	if errors.Is(err, syscall.ECONNRESET) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if netErr, ok := errors.AsType[net.Error](err); ok {
		return netErr.Timeout()
	}
	return false
}

func readFeedErrorBody(r io.Reader) (body []byte, hasBody bool) {
	const readLimit = 16 << 10
	body, err := io.ReadAll(io.LimitReader(r, readLimit))
	if err != nil {
		return []byte("unable to read body"), false
	}
	return body, true
}

// Request tracing and performance statistics.
// Based on https://blainsmith.com/articles/httptrace-with-go/.

type timings struct {
	mu           sync.Mutex
	start        time.Time
	dnsStart     time.Time
	dnsDone      time.Time
	connectStart time.Time
	connectDone  time.Time
	tlsStart     time.Time
	tlsDone      time.Time
	gotConn      time.Time
	wroteRequest time.Time
	firstByte    time.Time
	done         time.Time
	bodyComplete bool
}

func (t *timings) markDone(bodyComplete bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done.IsZero() {
		t.done = time.Now()
	}
	if bodyComplete {
		t.bodyComplete = true
	}
}

func (t *timings) statsSample() stats.RequestTimingSample {
	t.mu.Lock()
	defer t.mu.Unlock()
	sample := stats.RequestTimingSample{
		DNS:             durationPtr(t.dnsStart, t.dnsDone),
		TCPConnect:      durationPtr(t.connectStart, t.connectDone),
		TLSHandshake:    durationPtr(t.tlsStart, t.tlsDone),
		RequestWrite:    durationPtr(t.gotConn, t.wroteRequest),
		ResponseWait:    durationPtr(t.wroteRequest, t.firstByte),
		TimeToFirstByte: durationPtr(t.start, t.firstByte),
		Total:           durationPtr(t.start, t.done),
	}
	if t.bodyComplete {
		sample.ResponseBodyRead = durationPtr(t.firstByte, t.done)
	}
	return sample
}

func durationPtr(start, end time.Time) *time.Duration {
	if start.IsZero() || end.IsZero() {
		return nil
	}
	d := end.Sub(start)
	return &d
}

func newTrace(t *timings) *httptrace.ClientTrace {
	set := func(dst *time.Time) {
		t.mu.Lock()
		*dst = time.Now()
		t.mu.Unlock()
	}
	return &httptrace.ClientTrace{
		DNSStart:             func(httptrace.DNSStartInfo) { set(&t.dnsStart) },
		DNSDone:              func(httptrace.DNSDoneInfo) { set(&t.dnsDone) },
		ConnectStart:         func(string, string) { set(&t.connectStart) },
		ConnectDone:          func(string, string, error) { set(&t.connectDone) },
		TLSHandshakeStart:    func() { set(&t.tlsStart) },
		TLSHandshakeDone:     func(tls.ConnectionState, error) { set(&t.tlsDone) },
		GotConn:              func(httptrace.GotConnInfo) { set(&t.gotConn) },
		WroteRequest:         func(httptrace.WroteRequestInfo) { set(&t.wroteRequest) },
		GotFirstResponseByte: func() { set(&t.firstByte) },
	}
}

type timingReadCloser struct {
	io.ReadCloser
	timings *timings
}

func (r *timingReadCloser) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		r.timings.markDone(true)
	}
	return n, err
}

func (r *timingReadCloser) Close() error {
	r.timings.markDone(false)
	return r.ReadCloser.Close()
}

func (f *fetcher) enqueueFeedItems(ctx context.Context, fd *feed, st *state.Feed, exists bool, items []*gofeed.Item, enqueue func(*update)) {
	var (
		validItems []*gofeed.Item
		dedupeKeys []string
	)

	seenItemsInitialized := f.prepareSeenItemsState(fd, st)
	f.stats.WriteAccess(func(s *stats.Run) {
		s.ItemsSeenTotal += len(items)
	})

	now := time.Now()
	acknowledge := f.specialFeedAcknowledger(fd.url)
	enqueueAck := func(key string) {
		enqueue(&update{
			feed:            fd,
			dedupeKeys:      appendDedupeKey(nil, key),
			acknowledge:     acknowledge,
			acknowledgeOnly: true,
		})
	}

	for _, feedItem := range items {
		decision := decideFeedItem(now, fd, st, exists, seenItemsInitialized, feedItem)
		if !decision.process {
			if decision.markSeen != "" {
				st.MarkSeen(decision.markSeen, now)
			}
			f.stats.WriteAccess(func(s *stats.Run) {
				s.RecordSkip(decision.skipReason)
			})
			continue
		}
		st.MarkPending(decision.markSeen, now)

		passes, err := f.feedItemPassesRules(ctx, fd, feedItem, itemToStarlark(feedItem))
		if err != nil {
			enqueue(&update{feed: fd, preparation: err})
			continue
		}
		if !passes {
			f.stats.WriteAccess(func(s *stats.Run) {
				s.ItemsFilteredTotal++
			})
			if acknowledge != nil {
				enqueueAck(decision.markSeen)
			} else if decision.markSeen != "" {
				st.CommitPending(decision.markSeen, now)
			}
			continue
		}

		f.recordItemEnqueued(fd.url)
		if fd.digest {
			validItems = append(validItems, feedItem)
			dedupeKeys = appendDedupeKey(dedupeKeys, decision.markSeen)
			continue
		}

		enqueue(&update{
			feed:        fd,
			items:       []*gofeed.Item{feedItem},
			dedupeKeys:  appendDedupeKey(nil, decision.markSeen),
			acknowledge: acknowledge,
		})
	}
	if len(validItems) > 0 {
		enqueue(&update{
			feed:        fd,
			items:       validItems,
			dedupeKeys:  dedupeKeys,
			acknowledge: acknowledge,
		})
	}
}

func appendDedupeKey(keys []string, key string) []string {
	if key == "" {
		return keys
	}
	return append(keys, key)
}

func (f *fetcher) recordItemEnqueued(feedURL string) {
	f.stats.WriteAccess(func(s *stats.Run) {
		s.ItemsKeptTotal++
		s.ItemsEnqueuedTotal++
		s.FeedStats(feedURL).ItemsEnqueued++
	})
}

func (f *fetcher) prepareSeenItemsState(fd *feed, st *state.Feed) bool {
	seenItemsInitialized, pruned := st.PrepareSeenItems(time.Now(), seenItemsCleanupPeriod)
	f.stats.WriteAccess(func(s *stats.Run) {
		s.SeenItemsPrunedTotal += pruned
	})
	return fd.alwaysSendNewItems && seenItemsInitialized
}

func decideFeedItem(now time.Time, fd *feed, st *state.Feed, exists, seenItemsInitialized bool, feedItem *gofeed.Item) feedItemDecision {
	guid := cmp.Or(feedItem.GUID, feedItem.Link)
	if guid == "" {
		return feedItemDecision{skipReason: stats.SkipUnknown}
	}
	if st.IsSeen(guid) {
		return feedItemDecision{skipReason: stats.SkipSeen}
	}
	if st.IsPending(guid) {
		return feedItemDecision{process: true, markSeen: guid}
	}

	itemDate := cmp.Or(feedItem.PublishedParsed, feedItem.UpdatedParsed)
	if fd.alwaysSendNewItems {
		if itemDate != nil && now.Sub(*itemDate) > lookbackPeriod {
			return feedItemDecision{skipReason: stats.SkipOld}
		}
		if !exists || seenItemsInitialized {
			return feedItemDecision{markSeen: guid}
		}
		return feedItemDecision{process: true, markSeen: guid}
	}

	if itemDate != nil && itemDate.Before(st.LastUpdated) {
		return feedItemDecision{skipReason: stats.SkipOld}
	}
	if itemDate == nil && !exists {
		return feedItemDecision{markSeen: guid}
	}
	return feedItemDecision{process: true, markSeen: guid}
}

func (f *fetcher) applyRule(ctx context.Context, rule *starlark.Function, item *gofeed.Item, starlarkVal starlark.Value) (bool, error) {
	val, err := format.CallStarlarkFormatter(ctx, rule, starlarkVal, func(msg string) { f.slog.Info(msg) })
	if err != nil {
		return false, fmt.Errorf("applying rule for item %q: %w", item.Link, err)
	}

	ret, ok := val.(starlark.Bool)
	if !ok {
		return false, fmt.Errorf("rule for item %q returned %s, want bool", item.Link, val.Type())
	}
	return bool(ret), nil
}

var bmStripper = bluemonday.StrictPolicy()

func itemToStarlark(item *gofeed.Item) starlark.Value {
	cleaned := *item
	cleaned.Content = html.UnescapeString(bmStripper.Sanitize(cleaned.Content))
	cleaned.Description = html.UnescapeString(bmStripper.Sanitize(cleaned.Description))
	return format.ItemToStarlark(&cleaned)
}

func (f *fetcher) feedItemPassesRules(ctx context.Context, fd *feed, feedItem *gofeed.Item, starlarkVal starlark.Value) (bool, error) {
	if fd.blockRule != nil {
		blocked, err := f.applyRule(ctx, fd.blockRule, feedItem, starlarkVal)
		if err != nil {
			return false, err
		}
		if blocked {
			f.slog.Debug("blocked by block rule", "item", feedItem.Link)
			return false, nil
		}
	}

	if fd.keepRule != nil {
		keep, err := f.applyRule(ctx, fd.keepRule, feedItem, starlarkVal)
		if err != nil {
			return false, err
		}
		if !keep {
			f.slog.Debug("skipped by keep rule", "item", feedItem.Link)
			return false, nil
		}
	}

	return true, nil
}

func (f *fetcher) markFetchSuccess(url string, parsedItems int, startTime time.Time) {
	f.stats.WriteAccess(func(s *stats.Run) {
		elapsed := time.Since(startTime)
		s.TotalItemsParsed += parsedItems
		s.SuccessFeeds++
		s.TotalFetchTime += elapsed
		s.FetchLatencySamples = append(s.FetchLatencySamples, elapsed)
		s.FeedStats(url).FetchDuration += elapsed
	})
}

func (f *fetcher) sendUpdate(ctx context.Context, u *update) error {
	if u.preparation != nil {
		return fmt.Errorf("preparing update for feed %q: %w", u.feed.url, u.preparation)
	}
	if u.acknowledgeOnly {
		if f.dry {
			return nil
		}
		if err := u.acknowledge(ctx, u.dedupeKeys); err != nil {
			return fmt.Errorf("acknowledging skipped update for feed %q: %w", u.feed.url, err)
		}
		f.markFeedItemsSeen(u.feed.url, u.dedupeKeys, time.Now())
		return nil
	}

	rendered, err := f.buildUpdateMessage(ctx, u)
	if err != nil {
		f.stats.WriteAccess(func(s *stats.Run) {
			s.MessagesFormattingFailed++
		})
		return err
	}

	f.slog.Debug("sending message", "feed", u.feed.url, "message", rendered.Text)
	if f.dry {
		return nil
	}

	f.stats.WriteAccess(func(s *stats.Run) {
		s.MessagesAttempted++
	})

	start := time.Now()
	_, sendErr := f.sender.Send(ctx, tgbot.Message{
		ChatID:             f.chatID,
		ThreadID:           u.feed.messageThreadID,
		Text:               strings.TrimSpace(rendered.Text),
		Media:              rendered.Media,
		Keyboard:           rendered.Keyboard,
		DisableLinkPreview: rendered.DisableLinkPreview,
	})
	elapsed := time.Since(start)
	f.stats.WriteAccess(func(s *stats.Run) {
		s.SendLatencySamples = append(s.SendLatencySamples, elapsed)
		if sendErr != nil {
			s.MessagesFailed++
		} else {
			s.MessagesSent++
		}
	})
	if sendErr != nil {
		f.slog.Warn("failed to send message", "chat_id", f.chatID, "error", sendErr)
		return fmt.Errorf("sending update for feed %q: %w", u.feed.url, sendErr)
	}

	if u.acknowledge != nil {
		if err := u.acknowledge(ctx, u.dedupeKeys); err != nil {
			return fmt.Errorf("acknowledging update for feed %q: %w", u.feed.url, err)
		}
	}
	f.markFeedItemsSeen(u.feed.url, u.dedupeKeys, time.Now())
	return nil
}

func (f *fetcher) buildUpdateMessage(ctx context.Context, u *update) (format.Rendered, error) {
	fmtUpdate := format.Update{
		Feed: format.Feed{
			URL:    u.feed.url,
			Title:  u.feed.title,
			Digest: u.feed.digest,
		},
		Items: u.items,
	}

	items, defaultTitle := format.BuildFormatInput(fmtUpdate)
	if u.feed.format == nil {
		return format.DefaultUpdateMessage(fmtUpdate, defaultTitle, messageTemplate), nil
	}

	val, err := format.CallStarlarkFormatter(ctx, u.feed.format, items, func(msg string) { f.slog.Info(msg) })
	if err != nil {
		return format.Rendered{}, fmt.Errorf("formatting update for feed %q: %w", u.feed.url, err)
	}

	rendered, err := format.ParseFormattedMessage(val)
	if err != nil {
		attrs := []any{slog.String("feed", u.feed.url), slog.String("value_type", val.Type())}
		if vErr, ok := errors.AsType[*format.ValidationError](err); ok {
			attrs = append(attrs,
				slog.String("reason", vErr.Reason),
				slog.Int("tuple_len", vErr.TupleLen),
				slog.String("field", vErr.Field),
				slog.String("field_type", vErr.FieldType),
			)
		}
		f.slog.Warn("format function returned invalid output", attrs...)
		return format.Rendered{}, fmt.Errorf("formatting update for feed %q: %w", u.feed.url, err)
	}
	rendered.DisableLinkPreview = u.feed.digest
	return rendered, nil
}

func (f *fetcher) errNotify(ctx context.Context, err error) error {
	if f.dry {
		return nil
	}
	tmpl := cmp.Or(f.errorTemplate, defaultErrorTemplate)
	errMsg := strings.ReplaceAll(err.Error(), "```", "``\u200b`")
	text := tmpl + "\n\n" + errMsg
	if strings.Contains(tmpl, "%v") {
		text = strings.Replace(tmpl, "%v", errMsg, 1)
	} else if strings.Contains(tmpl, "%s") {
		text = strings.Replace(tmpl, "%s", errMsg, 1)
	}
	_, sendErr := f.sender.Send(ctx, tgbot.Message{
		ChatID:             f.chatID,
		ThreadID:           f.errorThreadID,
		Text:               text,
		DisableLinkPreview: true,
	})
	return sendErr
}

func (f *fetcher) handleFetchFailure(ctx context.Context, url string, err error) {
	f.stats.WriteAccess(func(s *stats.Run) {
		s.FailedFeeds++
		s.ClassifyFailure(url, err)
		s.FeedStats(url).Failures++
	})

	st, _ := f.feedState(url)
	disabled := st.MarkFetchFailure(err, errorThreshold)

	f.slog.Debug("fetch failed", "feed", url, "error", err)

	if disabled && !f.dry {
		notifyErr := disabledFeedError(url, st.ErrorCount, err)
		if sendErr := f.errNotify(ctx, notifyErr); sendErr != nil {
			f.slog.Warn("failed to send error notification", "error", sendErr)
		} else {
			st.DisabledNotifyPending = false
		}
	}
}
