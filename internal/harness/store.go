package harness

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	sqlite "modernc.org/sqlite"
)

const (
	dbSchemaVersion  = 2
	sqliteBusyCode   = 5
	sqliteLockedCode = 6
	busyRetryBudget  = 5 * time.Second
)

const schemaV1SQL = `
CREATE TABLE IF NOT EXISTS schema_meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS runs (
	run_id TEXT PRIMARY KEY,
	revision INTEGER NOT NULL CHECK (revision >= 1),
	status TEXT NOT NULL,
	character_id TEXT NOT NULL,
	objective TEXT NOT NULL,
	fixture TEXT NOT NULL,
	decisions INTEGER NOT NULL CHECK (decisions >= 0 AND decisions <= max_decisions),
	max_decisions INTEGER NOT NULL CHECK (max_decisions >= 1),
	commands INTEGER NOT NULL CHECK (commands >= 0),
	reason TEXT NOT NULL,
	gold_known INTEGER NOT NULL CHECK (gold_known IN (0, 1)),
	gold INTEGER CHECK (gold IS NULL OR gold >= 0),
	bread INTEGER NOT NULL CHECK (bread >= 0 AND bread <= 1),
	bread_price INTEGER NOT NULL CHECK (bread_price >= 0),
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS events (
	run_id TEXT NOT NULL,
	seq INTEGER NOT NULL CHECK (seq >= 1),
	revision INTEGER NOT NULL CHECK (revision >= 1),
	type TEXT NOT NULL,
	actor TEXT NOT NULL,
	summary TEXT NOT NULL,
	data_json TEXT NOT NULL,
	created_at TEXT NOT NULL,
	PRIMARY KEY (run_id, seq),
	FOREIGN KEY (run_id) REFERENCES runs(run_id)
);

CREATE TABLE IF NOT EXISTS idempotency_keys (
	request_id TEXT PRIMARY KEY,
	operation TEXT NOT NULL,
	run_id TEXT NOT NULL,
	request_hash TEXT NOT NULL,
	response_json TEXT NOT NULL,
	created_at TEXT NOT NULL
);
`

// DefaultDBPath resolves the SQLite database path from PAWN_DB or the user's config directory.
// It never defaults to a path inside the repository working directory.
func DefaultDBPath() (string, error) {
	if envPath := strings.TrimSpace(os.Getenv("PAWN_DB")); envPath != "" {
		return envPath, nil
	}
	cfgDir, err := os.UserConfigDir()
	if err != nil || strings.TrimSpace(cfgDir) == "" {
		return "", UnavailableError("storage unavailable")
	}
	return filepath.Join(cfgDir, "pawn-harness", "state.db"), nil
}

// Store encapsulates pure-Go SQLite persistence with atomic transactions and multi-process safety.
type Store struct {
	db *sql.DB
}

// OpenStore opens (and initializes schema v1 on) a SQLite database file at path.
// All raw OS and SQL errors are sanitized to UnavailableError.
func OpenStore(ctx context.Context, path string) (*Store, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, UnavailableError("storage unavailable")
	}

	if info, err := os.Stat(path); err == nil && info.IsDir() {
		return nil, UnavailableError("storage unavailable")
	}

	parent := filepath.Dir(path)
	if parent != "" && parent != "." {
		if err := os.MkdirAll(parent, 0o700); err != nil {
			return nil, UnavailableError("storage unavailable")
		}
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, UnavailableError("storage unavailable")
	}
	// Single connection per process serializes in-process writes cleanly;
	// WAL + busy_timeout + BEGIN IMMEDIATE serialize concurrent processes safely.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	s := &Store{db: db}
	if err := s.init(ctx); err != nil {
		_ = db.Close()
		return nil, SanitizeError(err)
	}
	return s, nil
}

// Close closes the underlying database handle.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) init(ctx context.Context) error {
	return retryOnBusy(ctx, func() error {
		conn, err := s.db.Conn(ctx)
		if err != nil {
			return err
		}
		defer conn.Close()

		pragmas := []string{
			"PRAGMA busy_timeout = 10000;",
			"PRAGMA journal_mode = WAL;",
			"PRAGMA synchronous = FULL;",
			"PRAGMA foreign_keys = ON;",
		}
		for _, p := range pragmas {
			if _, err := conn.ExecContext(ctx, p); err != nil {
				return err
			}
		}

		if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE;"); err != nil {
			return err
		}
		committed := false
		defer func() {
			if !committed {
				_, _ = conn.ExecContext(context.Background(), "ROLLBACK;")
			}
		}()

		var userVersion int
		if err := conn.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&userVersion); err != nil {
			return err
		}
		if userVersion > dbSchemaVersion {
			return UnavailableError("unsupported storage schema version")
		}

		if _, err := conn.ExecContext(ctx, schemaV1SQL); err != nil {
			return err
		}
		if err := migrateRunsPolicyColumns(ctx, conn); err != nil {
			return err
		}
		if _, err := conn.ExecContext(
			ctx,
			`INSERT OR REPLACE INTO schema_meta(key, value) VALUES ('schema_version', ?);`,
			fmt.Sprintf("%d", dbSchemaVersion),
		); err != nil {
			return err
		}
		if userVersion < dbSchemaVersion {
			if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d;", dbSchemaVersion)); err != nil {
				return err
			}
		}

		if _, err := conn.ExecContext(ctx, "COMMIT;"); err != nil {
			return err
		}
		committed = true
		return nil
	})
}

// withWriteTx executes fn inside a single atomic BEGIN IMMEDIATE transaction.
// It retries acquiring/committing when another process holds a transient SQLite lock.
func (s *Store) withWriteTx(ctx context.Context, fn func(conn *sql.Conn) error) error {
	err := retryOnBusy(ctx, func() error {
		conn, err := s.db.Conn(ctx)
		if err != nil {
			return err
		}
		defer conn.Close()

		if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE;"); err != nil {
			return err
		}
		committed := false
		defer func() {
			if !committed {
				_, _ = conn.ExecContext(context.Background(), "ROLLBACK;")
			}
		}()

		if err := fn(conn); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, "COMMIT;"); err != nil {
			return err
		}
		committed = true
		return nil
	})
	if err != nil {
		return SanitizeError(err)
	}
	return nil
}

// withReadTx executes fn inside a consistent SQLite read transaction.
func (s *Store) withReadTx(ctx context.Context, fn func(conn *sql.Conn) error) error {
	err := retryOnBusy(ctx, func() error {
		conn, err := s.db.Conn(ctx)
		if err != nil {
			return err
		}
		defer conn.Close()

		if _, err := conn.ExecContext(ctx, "BEGIN;"); err != nil {
			return err
		}
		defer func() {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK;")
		}()

		return fn(conn)
	})
	if err != nil {
		return SanitizeError(err)
	}
	return nil
}

func isSQLiteBusy(err error) bool {
	if err == nil {
		return false
	}
	var se *sqlite.Error
	if errors.As(err, &se) {
		primary := se.Code() & 0xff
		if primary == sqliteBusyCode || primary == sqliteLockedCode {
			return true
		}
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "sqlite_busy") ||
		strings.Contains(msg, "sqlite_locked") ||
		strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "database table is locked")
}

func retryOnBusy(ctx context.Context, fn func() error) error {
	deadline := time.Now().Add(busyRetryBudget)
	backoff := 5 * time.Millisecond
	for {
		err := fn()
		if err == nil {
			return nil
		}
		var he *Error
		if errors.As(err, &he) {
			return he
		}
		if !isSQLiteBusy(err) || time.Now().After(deadline) {
			return err
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		if backoff < 100*time.Millisecond {
			backoff *= 2
		}
	}
}

type idempotencyRecord struct {
	RequestID    string
	Operation    string
	RunID        string
	RequestHash  string
	ResponseJSON string
}

func getIdempotencyRecord(ctx context.Context, conn *sql.Conn, requestID string) (*idempotencyRecord, error) {
	var rec idempotencyRecord
	err := conn.QueryRowContext(
		ctx,
		`SELECT request_id, operation, run_id, request_hash, response_json
		 FROM idempotency_keys WHERE request_id = ?`,
		requestID,
	).Scan(&rec.RequestID, &rec.Operation, &rec.RunID, &rec.RequestHash, &rec.ResponseJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

func insertIdempotencyRecord(ctx context.Context, conn *sql.Conn, rec idempotencyRecord, now string) error {
	_, err := conn.ExecContext(
		ctx,
		`INSERT INTO idempotency_keys(request_id, operation, run_id, request_hash, response_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		rec.RequestID, rec.Operation, rec.RunID, rec.RequestHash, rec.ResponseJSON, now,
	)
	return err
}

func migrateRunsPolicyColumns(ctx context.Context, conn *sql.Conn) error {
	rows, err := conn.QueryContext(ctx, "PRAGMA table_info(runs);")
	if err != nil {
		return err
	}
	cols := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			_ = rows.Close()
			return err
		}
		cols[name] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}

	if !cols["policy"] {
		if _, err := conn.ExecContext(ctx, `ALTER TABLE runs ADD COLUMN policy TEXT NOT NULL DEFAULT 'fixture';`); err != nil {
			return err
		}
	}
	if !cols["model_id"] {
		if _, err := conn.ExecContext(ctx, `ALTER TABLE runs ADD COLUMN model_id TEXT NOT NULL DEFAULT '';`); err != nil {
			return err
		}
	}
	return nil
}

func insertRun(ctx context.Context, conn *sql.Conn, run RunState, now string) error {
	goldKnown := 0
	var gold any
	if run.State.GoldKnown && run.State.Gold != nil {
		goldKnown = 1
		gold = *run.State.Gold
	}
	policy := run.Policy
	if policy == "" {
		policy = PolicyFixture
	}
	_, err := conn.ExecContext(
		ctx,
		`INSERT INTO runs(
			run_id, revision, status, character_id, objective, fixture, policy, model_id,
			decisions, max_decisions, commands, reason,
			gold_known, gold, bread, bread_price, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		run.RunID, run.Revision, run.Status, run.CharacterID, run.Objective, run.Fixture, policy, run.ModelID,
		run.Decisions, run.MaxDecisions, run.Commands, run.Reason,
		goldKnown, gold, run.State.Bread, run.State.BreadPrice, now, now,
	)
	return err
}

func updateRun(ctx context.Context, conn *sql.Conn, run RunState, expectedPrevRevision int, now string) error {
	goldKnown := 0
	var gold any
	if run.State.GoldKnown && run.State.Gold != nil {
		goldKnown = 1
		gold = *run.State.Gold
	}
	res, err := conn.ExecContext(
		ctx,
		`UPDATE runs SET
			revision = ?, status = ?, decisions = ?, commands = ?, reason = ?,
			gold_known = ?, gold = ?, bread = ?, updated_at = ?
		 WHERE run_id = ? AND revision = ?`,
		run.Revision, run.Status, run.Decisions, run.Commands, run.Reason,
		goldKnown, gold, run.State.Bread, now,
		run.RunID, expectedPrevRevision,
	)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ConflictError("stale expected_revision")
	}
	return nil
}

func getRun(ctx context.Context, conn *sql.Conn, runID string) (*RunState, error) {
	var run RunState
	var goldKnown int
	var gold sql.NullInt64
	err := conn.QueryRowContext(
		ctx,
		`SELECT run_id, revision, status, character_id, objective, fixture, policy, model_id,
		        decisions, max_decisions, commands, reason,
		        gold_known, gold, bread, bread_price
		 FROM runs WHERE run_id = ?`,
		runID,
	).Scan(
		&run.RunID, &run.Revision, &run.Status, &run.CharacterID, &run.Objective, &run.Fixture, &run.Policy, &run.ModelID,
		&run.Decisions, &run.MaxDecisions, &run.Commands, &run.Reason,
		&goldKnown, &gold, &run.State.Bread, &run.State.BreadPrice,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if run.Policy == "" {
		run.Policy = PolicyFixture
	}
	run.State.GoldKnown = goldKnown == 1
	if run.State.GoldKnown && gold.Valid {
		v := int(gold.Int64)
		run.State.Gold = &v
	}
	return &run, nil
}

func getLastEventSeq(ctx context.Context, conn *sql.Conn, runID string) (int64, error) {
	var seq int64
	err := conn.QueryRowContext(
		ctx,
		`SELECT COALESCE(MAX(seq), 0) FROM events WHERE run_id = ?`,
		runID,
	).Scan(&seq)
	return seq, err
}

func insertEvents(ctx context.Context, conn *sql.Conn, runID string, revision int, startSeq int64, pending []PendingEvent, now string) error {
	for i, pe := range pending {
		seq := startSeq + int64(i) + 1
		data := pe.Data
		if data == nil {
			data = map[string]any{}
		}
		dataBytes, err := json.Marshal(data)
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(
			ctx,
			`INSERT INTO events(run_id, seq, revision, type, actor, summary, data_json, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			runID, seq, revision, pe.Type, pe.Actor, pe.Summary, string(dataBytes), now,
		); err != nil {
			return err
		}
	}
	return nil
}

func queryEvents(ctx context.Context, conn *sql.Conn, runID string, after int64, limit int) ([]TraceEvent, error) {
	var rows *sql.Rows
	var err error
	if limit > 0 {
		rows, err = conn.QueryContext(
			ctx,
			`SELECT seq, run_id, revision, type, actor, summary, data_json, created_at
			 FROM events WHERE run_id = ? AND seq > ? ORDER BY seq ASC LIMIT ?`,
			runID, after, limit,
		)
	} else {
		rows, err = conn.QueryContext(
			ctx,
			`SELECT seq, run_id, revision, type, actor, summary, data_json, created_at
			 FROM events WHERE run_id = ? AND seq > ? ORDER BY seq ASC`,
			runID, after,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	events := make([]TraceEvent, 0)
	for rows.Next() {
		var ev TraceEvent
		var dataJSON string
		if err := rows.Scan(&ev.Seq, &ev.RunID, &ev.Revision, &ev.Type, &ev.Actor, &ev.Summary, &dataJSON, &ev.CreatedAt); err != nil {
			return nil, err
		}
		ev.Data = map[string]any{}
		if dataJSON != "" {
			if err := json.Unmarshal([]byte(dataJSON), &ev.Data); err != nil {
				return nil, err
			}
		}
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return events, nil
}
