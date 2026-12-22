// © 2026 Ilya Mateyko. All rights reserved.
// Use of this source code is governed by the ISC
// license that can be found in the LICENSE.md file.

package stats

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tailscale/sqlite"
)

const (
	dbFileName       = "stats.sqlite3"
	defaultListLimit = 100
)

var migrations = [...]string{
	"migrations/1-initial.sql",
	"migrations/2-jsonb.sql",
}

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Store persists and queries run snapshots from a SQLite database.
type Store struct {
	db       *sql.DB
	dbMu     sync.Mutex
	path     string
	uri      string
	readOnly bool
	memdb    bool
}

// OpenWriter opens a read-write store for tgfeed run mode.
func OpenWriter(stateDir string) *Store {
	path := filepath.Join(stateDir, dbFileName)
	return &Store{
		path: path,
		uri:  sqliteFileURI(path),
	}
}

// OpenReader opens a read-only store for tgfeed admin mode.
func OpenReader(stateDir string) *Store {
	path := filepath.Join(stateDir, dbFileName)
	return &Store{
		path:     path,
		uri:      sqliteFileURI(path) + "?mode=ro",
		readOnly: true,
	}
}

// OpenMemory opens a shared in-memory store suitable for tests.
func OpenMemory(name string) *Store {
	name = strings.NewReplacer("/", "_", "\\", "_", " ", "_").Replace(name)
	if name == "" {
		name = "tgfeed_stats"
	}
	uri := "file:/" + name + "?vfs=memdb"
	return &Store{
		path:  uri,
		uri:   uri,
		memdb: true,
	}
}

// Close releases the underlying database handle.
func (s *Store) Close() error {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()

	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}

// Bootstrap creates schema and configures SQLite pragmas.
func (s *Store) Bootstrap(ctx context.Context) error {
	if s.readOnly {
		return nil
	}
	if !s.memdb {
		if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
			return err
		}
	}
	db, err := s.open(ctx)
	if err != nil {
		return err
	}
	return s.applyMigrations(ctx, db)
}

// SaveRun appends a run snapshot.
func (s *Store) SaveRun(ctx context.Context, run *Run) error {
	payload, err := json.Marshal(run)
	if err != nil {
		return err
	}
	started := run.StartTime.UTC().Unix()
	finished := run.StartTime.Add(run.Duration).UTC().Unix()
	durationMS := run.Duration.Milliseconds()
	hash := sha256.Sum256(payload)
	hashHex := hex.EncodeToString(hash[:])

	db, err := s.open(ctx)
	if err != nil {
		return err
	}

	_, err = db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO runs(started_at_unix, finished_at_unix, duration_ms, payload_json, payload_sha256)
		VALUES(?, ?, ?, jsonb(?), ?);`,
		started,
		finished,
		durationMS,
		string(payload),
		hashHex,
	)
	return err
}

// ListRuns returns the latest run payloads, optionally before beforeStartedAt.
func (s *Store) ListRuns(ctx context.Context, limit int, beforeStartedAt *int64) ([]json.RawMessage, error) {
	rows, err := s.queryRuns(ctx, `SELECT json(payload_json) FROM runs`, limit, beforeStartedAt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var res []json.RawMessage
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		res = append(res, json.RawMessage(payload))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return res, nil
}

// ListRunSummaries returns lightweight run rows for dashboard overview panels.
func (s *Store) ListRunSummaries(ctx context.Context, limit int, beforeStartedAt *int64) ([]RunSummary, error) {
	const query = `SELECT
	started_at_unix,
	duration_ms,
	total_feeds,
	success_feeds,
	failed_feeds,
	COALESCE(CAST(json_extract(payload_json, '$.not_modified_feeds') AS INTEGER), 0) AS not_modified_feeds,
	COALESCE(CAST(json_extract(payload_json, '$.messages_attempted') AS INTEGER), 0) AS messages_attempted,
	COALESCE(CAST(json_extract(payload_json, '$.messages_sent') AS INTEGER), 0) AS messages_sent,
	messages_failed,
	COALESCE(CAST(json_extract(payload_json, '$.fetch_retries_total') AS INTEGER), 0) AS fetch_retries_total,
	COALESCE(CAST(json_extract(payload_json, '$.feeds_retried_count') AS INTEGER), 0) AS feeds_retried_count,
	COALESCE(CAST(json_extract(payload_json, '$.fetch_latency_ms.p50') AS INTEGER), 0) AS fetch_latency_p50,
	COALESCE(CAST(json_extract(payload_json, '$.fetch_latency_ms.p90') AS INTEGER), 0) AS fetch_latency_p90,
	COALESCE(CAST(json_extract(payload_json, '$.fetch_latency_ms.p99') AS INTEGER), 0) AS fetch_latency_p99,
	COALESCE(CAST(json_extract(payload_json, '$.fetch_latency_ms.max') AS INTEGER), 0) AS fetch_latency_max,
	COALESCE(CAST(json_extract(payload_json, '$.memory_usage') AS INTEGER), 0) AS memory_usage
FROM runs`
	rows, err := s.queryRuns(ctx, query, limit, beforeStartedAt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var res []RunSummary
	for rows.Next() {
		var (
			item       RunSummary
			durationMS int64
			memory     int64
		)
		if err := rows.Scan(
			&item.StartedAtUnix,
			&durationMS,
			&item.TotalFeeds,
			&item.SuccessFeeds,
			&item.FailedFeeds,
			&item.NotModifiedFeeds,
			&item.MessagesAttempted,
			&item.MessagesSent,
			&item.MessagesFailed,
			&item.FetchRetriesTotal,
			&item.FeedsRetriedCount,
			&item.FetchLatencyMS.P50,
			&item.FetchLatencyMS.P90,
			&item.FetchLatencyMS.P99,
			&item.FetchLatencyMS.Max,
			&memory,
		); err != nil {
			return nil, err
		}
		item.StartTime = time.Unix(item.StartedAtUnix, 0).UTC()
		item.Duration = time.Duration(durationMS) * time.Millisecond
		item.MemoryUsage = uint64(max(memory, 0))
		res = append(res, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return res, nil
}

// RunJSON returns the raw JSON payload for the run starting at startedAtUnix.
func (s *Store) RunJSON(ctx context.Context, startedAtUnix int64) (json.RawMessage, error) {
	db, err := s.open(ctx)
	if err != nil {
		return nil, err
	}

	var payload string
	if err := db.QueryRowContext(
		ctx,
		`SELECT json(payload_json) FROM runs WHERE started_at_unix = ? LIMIT 1;`,
		startedAtUnix,
	).Scan(&payload); err != nil {
		return nil, err
	}
	return json.RawMessage(payload), nil
}

// RunByStartedAt returns the decoded run starting at startedAtUnix.
func (s *Store) RunByStartedAt(ctx context.Context, startedAtUnix int64) (*Run, error) {
	payload, err := s.RunJSON(ctx, startedAtUnix)
	if err != nil {
		return nil, err
	}
	run := new(Run)
	if err := json.Unmarshal(payload, run); err != nil {
		return nil, fmt.Errorf("decode run started at %d: %w", startedAtUnix, err)
	}
	return run, nil
}

func (s *Store) queryRuns(ctx context.Context, query string, limit int, before *int64) (*sql.Rows, error) {
	db, err := s.open(ctx)
	if err != nil {
		return nil, err
	}

	if limit <= 0 {
		limit = defaultListLimit
	}
	var args []any
	if before != nil {
		query += ` WHERE started_at_unix < ?`
		args = append(args, *before)
	}
	query += ` ORDER BY started_at_unix DESC LIMIT ?;`
	return db.QueryContext(ctx, query, append(args, limit)...)
}

func (s *Store) open(ctx context.Context) (*sql.DB, error) {
	s.dbMu.Lock()
	defer s.dbMu.Unlock()

	if s.db != nil {
		return s.db, nil
	}
	if s.readOnly && !s.memdb {
		if _, err := os.Stat(s.path); err != nil {
			return nil, fmt.Errorf("stat SQLite %q: %w", s.path, err)
		}
	}

	db := sql.OpenDB(sqlite.Connector(s.uri, s.initConn, nil))
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping SQLite %q: %w", s.path, err)
	}
	s.db = db
	return db, nil
}

func (s *Store) initConn(ctx context.Context, conn driver.ConnPrepareContext) error {
	execer, ok := conn.(driver.ExecerContext)
	if !ok {
		return nil
	}
	pragmas := []string{
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA temp_store = MEMORY;",
		"PRAGMA foreign_keys = ON;",
	}
	if s.readOnly {
		pragmas = append(pragmas, "PRAGMA query_only = ON;")
	} else if !s.memdb {
		pragmas = append(pragmas, "PRAGMA journal_mode = WAL;", "PRAGMA synchronous = NORMAL;")
	}
	for _, stmt := range pragmas {
		if _, err := execer.ExecContext(ctx, stmt, nil); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) applyMigrations(ctx context.Context, db *sql.DB) error {
	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version;`).Scan(&version); err != nil {
		return fmt.Errorf("query stats schema version: %w", err)
	}
	if version > len(migrations) {
		return fmt.Errorf("stats schema version %d is newer than supported version %d", version, len(migrations))
	}

	for i, path := range migrations {
		target := i + 1
		if target <= version {
			continue
		}
		sqlBytes, err := fs.ReadFile(migrationsFS, path)
		if err != nil {
			return fmt.Errorf("read stats migration %q: %w", path, err)
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin stats migration %q: %w", path, err)
		}
		if err := execScript(ctx, tx, string(sqlBytes)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("apply stats migration %q: %w", path, err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d;", target)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("set stats schema version %d: %w", target, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit stats migration %q: %w", path, err)
		}
	}
	return nil
}

func sqliteFileURI(path string) string {
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String()
}

func execScript(ctx context.Context, tx *sql.Tx, script string) error {
	for stmt := range strings.SplitSeq(script, ";") {
		stmt = strings.TrimSpace(stmt)
		if stmt == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}
