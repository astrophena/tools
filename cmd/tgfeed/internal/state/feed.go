// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package state

import (
	"maps"
	"time"
)

// Feed is the persisted state of a feed.
type Feed struct {
	Disabled              bool                 `json:"disabled"`
	DisabledNotifyPending bool                 `json:"disabled_notify_pending,omitempty"`
	LastUpdated           time.Time            `json:"last_updated"`
	LastModified          string               `json:"last_modified,omitempty"`
	ETag                  string               `json:"etag,omitempty"`
	ErrorCount            int                  `json:"error_count,omitempty"`
	LastError             string               `json:"last_error,omitempty"`
	SeenItems             map[string]time.Time `json:"seen_items,omitempty"`
	PendingItems          map[string]time.Time `json:"pending_items,omitempty"`
	FetchCount            int64                `json:"fetch_count"`
	FetchFailCount        int64                `json:"fetch_fail_count"`
}

// NewFeed returns a feed state with LastUpdated set to now.
func NewFeed(now time.Time) *Feed { return &Feed{LastUpdated: now} }

// Clone returns a deep copy of f.
func (f *Feed) Clone() *Feed {
	if f == nil {
		return nil
	}
	cp := *f
	cp.SeenItems = maps.Clone(f.SeenItems)
	cp.PendingItems = maps.Clone(f.PendingItems)
	return &cp
}

// MarkNotModified updates f after a 304 response.
func (f *Feed) MarkNotModified(now time.Time) {
	f.LastUpdated = now
	f.ErrorCount = 0
	f.LastError = ""
}

// UpdateCacheHeaders records HTTP caching headers from a response.
func (f *Feed) UpdateCacheHeaders(etag, lastModified string) {
	f.ETag = etag
	if lastModified != "" {
		f.LastModified = lastModified
	}
}

// MarkFetchSuccess updates f after a successful fetch.
func (f *Feed) MarkFetchSuccess(now time.Time) {
	f.MarkNotModified(now)
	f.FetchCount++
}

// MarkFetchFailure records a fetch failure and reports whether f was just disabled.
func (f *Feed) MarkFetchFailure(err error, threshold int) (disabled bool) {
	f.FetchFailCount++
	f.ErrorCount++
	f.LastError = err.Error()
	if threshold > 0 && f.ErrorCount >= threshold && !f.Disabled {
		f.Disabled = true
		f.DisabledNotifyPending = true
		return true
	}
	return false
}

// Reenable clears failure state and re-enables fetching.
func (f *Feed) Reenable() {
	f.Disabled = false
	f.DisabledNotifyPending = false
	f.ErrorCount = 0
	f.LastError = ""
}

// PrepareSeenItems initializes SeenItems and removes entries older than cleanupPeriod.
// It reports whether SeenItems was initialized and how many entries were pruned.
func (f *Feed) PrepareSeenItems(now time.Time, cleanupPeriod time.Duration) (justEnabled bool, pruned int) {
	if f.SeenItems == nil {
		f.SeenItems = make(map[string]time.Time)
		justEnabled = true
	}
	pruned += pruneExpired(f.SeenItems, now, cleanupPeriod)
	pruned += pruneExpired(f.PendingItems, now, cleanupPeriod)
	return justEnabled, pruned
}

func pruneExpired(items map[string]time.Time, now time.Time, maxAge time.Duration) int {
	pruned := 0
	for guid, ts := range items {
		if now.Sub(ts) > maxAge {
			delete(items, guid)
			pruned++
		}
	}
	return pruned
}

// IsSeen reports whether guid was already processed.
func (f *Feed) IsSeen(guid string) bool {
	_, ok := f.SeenItems[guid]
	return ok
}

// MarkSeen records guid as processed at now.
func (f *Feed) MarkSeen(guid string, now time.Time) {
	if f.SeenItems == nil {
		f.SeenItems = make(map[string]time.Time)
	}
	f.SeenItems[guid] = now
}

// IsPending reports whether guid is awaiting delivery.
func (f *Feed) IsPending(guid string) bool {
	_, ok := f.PendingItems[guid]
	return ok
}

// MarkPending records guid as awaiting delivery.
func (f *Feed) MarkPending(guid string, now time.Time) {
	if guid == "" {
		return
	}
	if f.PendingItems == nil {
		f.PendingItems = make(map[string]time.Time)
	}
	f.PendingItems[guid] = now
}

// CommitPending records guid as seen and removes it from PendingItems.
func (f *Feed) CommitPending(guid string, now time.Time) {
	delete(f.PendingItems, guid)
	f.MarkSeen(guid, now)
}
