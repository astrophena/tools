// © 2025 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package cache

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"crawshaw.dev/jsonfile"
)

// JSONFile stores cache entries in a JSON file.
type JSONFile struct {
	path        string
	metricsPath string
	f           *jsonfile.JSONFile[jsonStore]
	ttl         time.Duration
	persisted   persistedStats

	cancel    context.CancelFunc
	wg        sync.WaitGroup
	closeOnce sync.Once
	closeErr  error

	gets           atomic.Uint64
	getHits        atomic.Uint64
	getMisses      atomic.Uint64
	expired        atomic.Uint64
	sets           atomic.Uint64
	rewrites       atomic.Uint64
	rewriteBytes   atomic.Uint64
	cleanupDeletes atomic.Uint64
}

// JSONFileStats reports cache activity for this session and across restarts.
type JSONFileStats struct {
	Path                string
	MetricsPath         string
	TTL                 time.Duration
	Gets                uint64
	GetHits             uint64
	GetMisses           uint64
	Expired             uint64
	Sets                uint64
	Rewrites            uint64
	RewriteBytes        uint64
	CleanupDeletes      uint64
	TotalGets           uint64
	TotalGetHits        uint64
	TotalGetMisses      uint64
	TotalExpired        uint64
	TotalSets           uint64
	TotalRewrites       uint64
	TotalRewriteBytes   uint64
	TotalCleanupDeletes uint64
	FileSizeBytes       int64
}

type jsonStore struct {
	Data map[string]entry `json:"data"`
}

type persistedStats struct {
	Gets           uint64 `json:"gets"`
	GetHits        uint64 `json:"get_hits"`
	GetMisses      uint64 `json:"get_misses"`
	Expired        uint64 `json:"expired"`
	Sets           uint64 `json:"sets"`
	Rewrites       uint64 `json:"rewrites"`
	RewriteBytes   uint64 `json:"rewrite_bytes"`
	CleanupDeletes uint64 `json:"cleanup_deletes"`
}

// NewJSONFile opens or creates a cache file.
// The context controls the lifetime of its background eviction loop.
func NewJSONFile(ctx context.Context, path string, ttl time.Duration) (*JSONFile, error) {
	f, err := jsonfile.Load[jsonStore](path)
	if errors.Is(err, fs.ErrNotExist) {
		f, err = jsonfile.New[jsonStore](path)
	}
	if err != nil {
		return nil, err
	}

	metricsPath := path + ".metrics.json"
	persisted, err := loadPersistedStats(metricsPath)
	if err != nil {
		return nil, err
	}

	evictCtx, cancel := context.WithCancel(ctx)
	jf := &JSONFile{
		path:        path,
		metricsPath: metricsPath,
		f:           f,
		ttl:         ttl,
		persisted:   persisted,
		cancel:      cancel,
	}
	jf.evictExpired()
	jf.wg.Go(func() {
		evictPeriodically(evictCtx, ttl, jf.evictExpired)
	})

	return jf, nil
}

func (jf *JSONFile) evictExpired() {
	var deleted uint64
	err := jf.f.Write(func(js *jsonStore) error {
		for key, e := range js.Data {
			if time.Since(e.LastAccessed) > jf.ttl {
				delete(js.Data, key)
				deleted++
			}
		}
		return nil
	})
	if err == nil && deleted > 0 {
		jf.cleanupDeletes.Add(deleted)
		jf.recordRewrite()
	}
}

// Get returns a copy of the stored value and refreshes its expiration.
func (jf *JSONFile) Get(key string) ([]byte, error) {
	jf.gets.Add(1)

	// Avoid rewriting the cache file for a missing key.
	var present bool
	jf.f.Read(func(js *jsonStore) {
		_, present = js.Data[key]
	})
	if !present {
		jf.getMisses.Add(1)
		return nil, nil
	}

	var (
		val     []byte
		hit     bool
		expired bool
	)
	err := jf.f.Write(func(js *jsonStore) error {
		e, ok := js.Data[key]
		if !ok {
			return nil
		}

		if time.Since(e.LastAccessed) > jf.ttl {
			delete(js.Data, key)
			expired = true
			return nil
		}

		hit = true
		e.LastAccessed = time.Now()
		js.Data[key] = e
		val = slices.Clone(e.Value)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if hit {
		jf.getHits.Add(1)
		jf.recordRewrite()
		return val, nil
	}
	jf.getMisses.Add(1)
	if expired {
		jf.expired.Add(1)
		jf.recordRewrite()
	}
	return nil, nil
}

// Set stores a copy of val and refreshes its expiration.
func (jf *JSONFile) Set(key string, val []byte) error {
	jf.sets.Add(1)
	err := jf.f.Write(func(js *jsonStore) error {
		if js.Data == nil {
			js.Data = make(map[string]entry)
		}
		js.Data[key] = entry{
			Value:        slices.Clone(val),
			LastAccessed: time.Now(),
		}
		return nil
	})
	if err == nil {
		jf.recordRewrite()
	}
	return err
}

// Close stops background eviction and saves the cumulative cache metrics.
func (jf *JSONFile) Close() error {
	jf.closeOnce.Do(func() {
		jf.cancel()
		jf.wg.Wait()
		jf.closeErr = writePersistedStats(jf.metricsPath, jf.persisted.add(jf.sessionStats()))
	})
	return jf.closeErr
}

// Stats returns the current cache metrics.
func (jf *JSONFile) Stats() JSONFileStats {
	session := jf.sessionStats()
	totals := jf.persisted.add(session)
	stats := JSONFileStats{
		Path:                jf.path,
		MetricsPath:         jf.metricsPath,
		TTL:                 jf.ttl,
		Gets:                session.Gets,
		GetHits:             session.GetHits,
		GetMisses:           session.GetMisses,
		Expired:             session.Expired,
		Sets:                session.Sets,
		Rewrites:            session.Rewrites,
		RewriteBytes:        session.RewriteBytes,
		CleanupDeletes:      session.CleanupDeletes,
		TotalGets:           totals.Gets,
		TotalGetHits:        totals.GetHits,
		TotalGetMisses:      totals.GetMisses,
		TotalExpired:        totals.Expired,
		TotalSets:           totals.Sets,
		TotalRewrites:       totals.Rewrites,
		TotalRewriteBytes:   totals.RewriteBytes,
		TotalCleanupDeletes: totals.CleanupDeletes,
	}
	if info, err := os.Stat(stats.Path); err == nil {
		stats.FileSizeBytes = info.Size()
	}
	return stats
}

func (jf *JSONFile) recordRewrite() {
	jf.rewrites.Add(1)
	if info, err := os.Stat(jf.path); err == nil {
		jf.rewriteBytes.Add(uint64(info.Size()))
	}
}

func (jf *JSONFile) sessionStats() persistedStats {
	return persistedStats{
		Gets:           jf.gets.Load(),
		GetHits:        jf.getHits.Load(),
		GetMisses:      jf.getMisses.Load(),
		Expired:        jf.expired.Load(),
		Sets:           jf.sets.Load(),
		Rewrites:       jf.rewrites.Load(),
		RewriteBytes:   jf.rewriteBytes.Load(),
		CleanupDeletes: jf.cleanupDeletes.Load(),
	}
}

func (p persistedStats) add(other persistedStats) persistedStats {
	return persistedStats{
		Gets:           p.Gets + other.Gets,
		GetHits:        p.GetHits + other.GetHits,
		GetMisses:      p.GetMisses + other.GetMisses,
		Expired:        p.Expired + other.Expired,
		Sets:           p.Sets + other.Sets,
		Rewrites:       p.Rewrites + other.Rewrites,
		RewriteBytes:   p.RewriteBytes + other.RewriteBytes,
		CleanupDeletes: p.CleanupDeletes + other.CleanupDeletes,
	}
}

func loadPersistedStats(path string) (persistedStats, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return persistedStats{}, nil
	}
	if err != nil {
		return persistedStats{}, err
	}
	var stats persistedStats
	if err := json.Unmarshal(b, &stats); err != nil {
		// Metrics are optional. A malformed sidecar must not hide cached values.
		return persistedStats{}, nil
	}
	return stats, nil
}

func writePersistedStats(path string, stats persistedStats) error {
	b, err := json.Marshal(stats)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())

	_, writeErr := f.Write(b)
	var syncErr error
	if writeErr == nil {
		syncErr = f.Sync()
	}
	closeErr := f.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
