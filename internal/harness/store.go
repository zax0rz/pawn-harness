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
	dbSchemaVersion  = 6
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

const schemaV3SessionsSQL = `
CREATE TABLE IF NOT EXISTS sessions (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	session_id TEXT NOT NULL UNIQUE,
	character_id TEXT NOT NULL,
	status TEXT NOT NULL CHECK (status IN ('idle', 'active', 'paused', 'stopped')),
	revision INTEGER NOT NULL CHECK (revision >= 1),
	current_run_id TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_sessions_open_character
	ON sessions(character_id)
	WHERE status != 'stopped';

CREATE TABLE IF NOT EXISTS session_events (
	session_id TEXT NOT NULL,
	seq INTEGER NOT NULL CHECK (seq >= 1),
	session_revision INTEGER NOT NULL CHECK (session_revision >= 1),
	run_id TEXT NOT NULL DEFAULT '',
	run_seq INTEGER,
	run_revision INTEGER,
	type TEXT NOT NULL,
	actor TEXT NOT NULL,
	summary TEXT NOT NULL,
	data_json TEXT NOT NULL,
	created_at TEXT NOT NULL,
	PRIMARY KEY (session_id, seq),
	FOREIGN KEY (session_id) REFERENCES sessions(session_id)
);
`

const schemaV4BackgroundSQL = `
CREATE TABLE IF NOT EXISTS background_observations (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	run_id TEXT NOT NULL UNIQUE,
	session_id TEXT NOT NULL,
	expected_run_revision INTEGER NOT NULL CHECK (expected_run_revision >= 1),
	fixture_gold INTEGER NOT NULL CHECK (fixture_gold >= 0 AND fixture_gold <= 1000000),
	status TEXT NOT NULL CHECK (status IN ('pending', 'consumed', 'suppressed')),
	suppressed_reason TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	FOREIGN KEY (run_id) REFERENCES runs(run_id),
	FOREIGN KEY (session_id) REFERENCES sessions(session_id)
);

CREATE INDEX IF NOT EXISTS idx_background_observations_pending_id
	ON background_observations(id)
	WHERE status = 'pending';

CREATE INDEX IF NOT EXISTS idx_background_observations_session_pending
	ON background_observations(session_id)
	WHERE status = 'pending';
`

const schemaV5ShopJobsSQL = `
CREATE TABLE IF NOT EXISTS shop_jobs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	run_id TEXT NOT NULL UNIQUE,
	session_id TEXT NOT NULL,
	character_id TEXT NOT NULL,
	status TEXT NOT NULL CHECK (status IN ('queued', 'claimed', 'purchase_pending', 'succeeded', 'blocked', 'unknown', 'cancelled')),
	claim_id TEXT NOT NULL DEFAULT '',
	resolved_reason TEXT NOT NULL DEFAULT '',
	buy_sent INTEGER NOT NULL DEFAULT 0 CHECK (buy_sent IN (0, 1)),
	created_at TEXT NOT NULL,
	claimed_at TEXT NOT NULL DEFAULT '',
	purchase_pending_at TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL,
	FOREIGN KEY (run_id) REFERENCES runs(run_id),
	FOREIGN KEY (session_id) REFERENCES sessions(session_id)
);

CREATE INDEX IF NOT EXISTS idx_shop_jobs_queued_id
	ON shop_jobs(id)
	WHERE status = 'queued';

CREATE INDEX IF NOT EXISTS idx_shop_jobs_unresolved
	ON shop_jobs(id)
	WHERE status IN ('claimed', 'purchase_pending', 'unknown');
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
		if err := migrateSessionSchema(ctx, conn); err != nil {
			return err
		}
		if err := migrateBackgroundSchema(ctx, conn); err != nil {
			return err
		}
		if err := migrateShopSchema(ctx, conn, userVersion); err != nil {
			return err
		}
		if err := migrateObjectiveSchema(ctx, conn); err != nil {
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
	if !cols["session_id"] {
		if _, err := conn.ExecContext(ctx, `ALTER TABLE runs ADD COLUMN session_id TEXT NOT NULL DEFAULT '';`); err != nil {
			return err
		}
	}
	return nil
}

func migrateSessionSchema(ctx context.Context, conn *sql.Conn) error {
	if _, err := conn.ExecContext(ctx, schemaV3SessionsSQL); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `
		CREATE UNIQUE INDEX IF NOT EXISTS idx_runs_one_nonterminal_per_session
			ON runs(session_id)
			WHERE session_id != '' AND status NOT IN ('succeeded', 'exhausted', 'cancelled');
	`); err != nil {
		return err
	}
	return nil
}

func migrateBackgroundSchema(ctx context.Context, conn *sql.Conn) error {
	if _, err := conn.ExecContext(ctx, schemaV4BackgroundSQL); err != nil {
		return err
	}
	return nil
}

func migrateShopSchema(ctx context.Context, conn *sql.Conn, prevVersion int) error {
	if _, err := conn.ExecContext(ctx, schemaV5ShopJobsSQL); err != nil {
		return err
	}
	if prevVersion < 5 {
		if _, err := conn.ExecContext(ctx, `DROP INDEX IF EXISTS idx_runs_one_nonterminal_per_session;`); err != nil {
			return err
		}
	}
	if _, err := conn.ExecContext(ctx, `
		CREATE UNIQUE INDEX IF NOT EXISTS idx_runs_one_nonterminal_per_session
			ON runs(session_id)
			WHERE session_id != ''
			  AND status NOT IN ('succeeded', 'exhausted', 'cancelled')
			  AND NOT (fixture = 'darkpawns_mcp' AND status = 'blocked');
	`); err != nil {
		return err
	}
	return nil
}

func insertRun(ctx context.Context, conn *sql.Conn, run RunState, now string) error {
	return insertRunWithSession(ctx, conn, run, "", now)
}

func insertRunWithSession(ctx context.Context, conn *sql.Conn, run RunState, sessionID, now string) error {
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
			run_id, revision, status, character_id, objective, fixture, policy, model_id, session_id,
			decisions, max_decisions, commands, reason,
			gold_known, gold, bread, bread_price, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		run.RunID, run.Revision, run.Status, run.CharacterID, run.Objective, run.Fixture, policy, run.ModelID, sessionID,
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

func updateShopRun(ctx context.Context, conn *sql.Conn, run RunState, expectedPrevRevision int, now string) error {
	goldKnown := 0
	var gold any
	if run.State.GoldKnown && run.State.Gold != nil {
		goldKnown = 1
		gold = *run.State.Gold
	}
	bread := run.State.Bread
	if bread < 0 {
		bread = 0
	}
	if bread > 1 {
		bread = 1
	}
	breadPrice := run.State.BreadPrice
	if breadPrice < 0 {
		breadPrice = 0
	}
	res, err := conn.ExecContext(
		ctx,
		`UPDATE runs SET
			revision = ?, status = ?, model_id = ?, decisions = ?, commands = ?, reason = ?,
			gold_known = ?, gold = ?, bread = ?, bread_price = ?, updated_at = ?
		 WHERE run_id = ? AND revision = ?`,
		run.Revision, run.Status, run.ModelID, run.Decisions, run.Commands, run.Reason,
		goldKnown, gold, bread, breadPrice, now,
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
	run, _, err := getRunWithSession(ctx, conn, runID)
	return run, err
}

func getRunWithSession(ctx context.Context, conn *sql.Conn, runID string) (*RunState, string, error) {
	var run RunState
	var sessionID string
	var goldKnown int
	var gold sql.NullInt64
	err := conn.QueryRowContext(
		ctx,
		`SELECT run_id, revision, status, character_id, objective, fixture, policy, model_id, session_id,
		        decisions, max_decisions, commands, reason,
		        gold_known, gold, bread, bread_price
		 FROM runs WHERE run_id = ?`,
		runID,
	).Scan(
		&run.RunID, &run.Revision, &run.Status, &run.CharacterID, &run.Objective, &run.Fixture, &run.Policy, &run.ModelID, &sessionID,
		&run.Decisions, &run.MaxDecisions, &run.Commands, &run.Reason,
		&goldKnown, &gold, &run.State.Bread, &run.State.BreadPrice,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	if run.Policy == "" {
		run.Policy = PolicyFixture
	}
	run.State.GoldKnown = goldKnown == 1
	if run.State.GoldKnown && gold.Valid {
		v := int(gold.Int64)
		run.State.Gold = &v
	}
	return &run, sessionID, nil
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

type sessionRecord struct {
	ID           int64
	SessionID    string
	CharacterID  string
	Status       string
	Revision     int
	CurrentRunID string
	CreatedAt    string
	UpdatedAt    string
}

type pendingSessionEvent struct {
	RunID       string
	RunSeq      *int64
	RunRevision *int
	Type        string
	Actor       string
	Summary     string
	Data        map[string]any
}

func hasOpenSessionForCharacter(ctx context.Context, conn *sql.Conn, characterID string) (bool, error) {
	var count int
	err := conn.QueryRowContext(
		ctx,
		`SELECT COUNT(1) FROM sessions WHERE character_id = ? AND status != ?`,
		characterID, SessionStatusStopped,
	).Scan(&count)
	return count > 0, err
}

func hasNonterminalRunForSession(ctx context.Context, conn *sql.Conn, sessionID string) (bool, error) {
	var count int
	err := conn.QueryRowContext(
		ctx,
		`SELECT COUNT(1) FROM runs
		 WHERE session_id = ?
		   AND status NOT IN (?, ?, ?)
		   AND NOT (fixture = ? AND status = ?)`,
		sessionID, StatusSucceeded, StatusExhausted, StatusCancelled, FixtureDarkPawns, StatusBlocked,
	).Scan(&count)
	return count > 0, err
}

func insertSession(ctx context.Context, conn *sql.Conn, rec sessionRecord) error {
	_, err := conn.ExecContext(
		ctx,
		`INSERT INTO sessions(session_id, character_id, status, revision, current_run_id, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		rec.SessionID, rec.CharacterID, rec.Status, rec.Revision, rec.CurrentRunID, rec.CreatedAt, rec.UpdatedAt,
	)
	return err
}

func updateSession(ctx context.Context, conn *sql.Conn, sessionID, status string, revision int, currentRunID string, expectedPrevRevision int, now string) error {
	res, err := conn.ExecContext(
		ctx,
		`UPDATE sessions SET status = ?, revision = ?, current_run_id = ?, updated_at = ?
		 WHERE session_id = ? AND revision = ?`,
		status, revision, currentRunID, now, sessionID, expectedPrevRevision,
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

func getSession(ctx context.Context, conn *sql.Conn, sessionID string) (*sessionRecord, error) {
	var rec sessionRecord
	err := conn.QueryRowContext(
		ctx,
		`SELECT id, session_id, character_id, status, revision, current_run_id, created_at, updated_at
		 FROM sessions WHERE session_id = ?`,
		sessionID,
	).Scan(
		&rec.ID, &rec.SessionID, &rec.CharacterID, &rec.Status, &rec.Revision,
		&rec.CurrentRunID, &rec.CreatedAt, &rec.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

func listSessions(ctx context.Context, conn *sql.Conn, after int64, limit int) ([]sessionRecord, error) {
	rows, err := conn.QueryContext(
		ctx,
		`SELECT id, session_id, character_id, status, revision, current_run_id, created_at, updated_at
		 FROM sessions WHERE id > ? ORDER BY id ASC LIMIT ?`,
		after, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	recs := make([]sessionRecord, 0)
	for rows.Next() {
		var rec sessionRecord
		if err := rows.Scan(
			&rec.ID, &rec.SessionID, &rec.CharacterID, &rec.Status, &rec.Revision,
			&rec.CurrentRunID, &rec.CreatedAt, &rec.UpdatedAt,
		); err != nil {
			return nil, err
		}
		recs = append(recs, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return recs, nil
}

func getLastSessionEventSeq(ctx context.Context, conn *sql.Conn, sessionID string) (int64, error) {
	var seq int64
	err := conn.QueryRowContext(
		ctx,
		`SELECT COALESCE(MAX(seq), 0) FROM session_events WHERE session_id = ?`,
		sessionID,
	).Scan(&seq)
	return seq, err
}

func insertSessionEvents(ctx context.Context, conn *sql.Conn, sessionID string, sessionRevision int, startSeq int64, pending []pendingSessionEvent, now string) (int64, error) {
	lastSeq := startSeq
	for i, pe := range pending {
		seq := startSeq + int64(i) + 1
		data := pe.Data
		if data == nil {
			data = map[string]any{}
		}
		dataBytes, err := json.Marshal(data)
		if err != nil {
			return 0, err
		}
		var runSeq any
		if pe.RunSeq != nil {
			runSeq = *pe.RunSeq
		}
		var runRev any
		if pe.RunRevision != nil {
			runRev = *pe.RunRevision
		}
		if _, err := conn.ExecContext(
			ctx,
			`INSERT INTO session_events(
				session_id, seq, session_revision, run_id, run_seq, run_revision,
				type, actor, summary, data_json, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			sessionID, seq, sessionRevision, pe.RunID, runSeq, runRev,
			pe.Type, pe.Actor, pe.Summary, string(dataBytes), now,
		); err != nil {
			return 0, err
		}
		lastSeq = seq
	}
	return lastSeq, nil
}

func querySessionEvents(ctx context.Context, conn *sql.Conn, sessionID string, after int64, limit int) ([]SessionEvent, error) {
	var rows *sql.Rows
	var err error
	if limit > 0 {
		rows, err = conn.QueryContext(
			ctx,
			`SELECT seq, session_id, session_revision, run_id, run_seq, run_revision,
			        type, actor, summary, data_json, created_at
			 FROM session_events WHERE session_id = ? AND seq > ? ORDER BY seq ASC LIMIT ?`,
			sessionID, after, limit,
		)
	} else {
		rows, err = conn.QueryContext(
			ctx,
			`SELECT seq, session_id, session_revision, run_id, run_seq, run_revision,
			        type, actor, summary, data_json, created_at
			 FROM session_events WHERE session_id = ? AND seq > ? ORDER BY seq ASC`,
			sessionID, after,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	events := make([]SessionEvent, 0)
	for rows.Next() {
		var ev SessionEvent
		var runSeq sql.NullInt64
		var runRev sql.NullInt64
		var dataJSON string
		if err := rows.Scan(
			&ev.Seq, &ev.SessionID, &ev.SessionRevision, &ev.RunID, &runSeq, &runRev,
			&ev.Type, &ev.Actor, &ev.Summary, &dataJSON, &ev.CreatedAt,
		); err != nil {
			return nil, err
		}
		if runSeq.Valid {
			v := runSeq.Int64
			ev.RunSeq = &v
		}
		if runRev.Valid {
			v := int(runRev.Int64)
			ev.RunRevision = &v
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

func buildSessionSnapshot(ctx context.Context, conn *sql.Conn, rec sessionRecord) (SessionSnapshot, error) {
	cursor, err := getLastSessionEventSeq(ctx, conn, rec.SessionID)
	if err != nil {
		return SessionSnapshot{}, err
	}
	snap := SessionSnapshot{
		SessionID:   rec.SessionID,
		CharacterID: rec.CharacterID,
		Status:      rec.Status,
		Revision:    rec.Revision,
		Cursor:      cursor,
	}
	if rec.CurrentRunID != "" {
		run, err := getRun(ctx, conn, rec.CurrentRunID)
		if err != nil {
			return SessionSnapshot{}, err
		}
		if run != nil {
			snap.RunID = run.RunID
			snap.Run = run
		}
	}
	objID, err := latestObjectiveIDForSession(ctx, conn, rec.SessionID)
	if err != nil {
		return SessionSnapshot{}, err
	}
	snap.ObjectiveID = objID
	return snap, nil
}

const (
	backgroundStatusPending    = "pending"
	backgroundStatusConsumed   = "consumed"
	backgroundStatusSuppressed = "suppressed"
)

type backgroundObservation struct {
	ID                  int64
	RunID               string
	SessionID           string
	ExpectedRunRevision int
	FixtureGold         int
	Status              string
	SuppressedReason    string
	CreatedAt           string
	UpdatedAt           string
}

func insertBackgroundObservation(ctx context.Context, conn *sql.Conn, obs backgroundObservation) error {
	_, err := conn.ExecContext(
		ctx,
		`INSERT INTO background_observations(
			run_id, session_id, expected_run_revision, fixture_gold,
			status, suppressed_reason, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		obs.RunID, obs.SessionID, obs.ExpectedRunRevision, obs.FixtureGold,
		obs.Status, obs.SuppressedReason, obs.CreatedAt, obs.UpdatedAt,
	)
	return err
}

func hasCandidateBackgroundObservation(ctx context.Context, conn *sql.Conn) (bool, error) {
	var one int
	err := conn.QueryRowContext(
		ctx,
		`SELECT 1
		 FROM background_observations b
		 LEFT JOIN sessions s ON s.session_id = b.session_id
		 WHERE b.status = ? AND (s.status IS NULL OR s.status != ?)
		 LIMIT 1`,
		backgroundStatusPending, SessionStatusPaused,
	).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func getNextCandidateBackgroundObservation(ctx context.Context, conn *sql.Conn) (*backgroundObservation, error) {
	var obs backgroundObservation
	err := conn.QueryRowContext(
		ctx,
		`SELECT b.id, b.run_id, b.session_id, b.expected_run_revision, b.fixture_gold,
		        b.status, b.suppressed_reason, b.created_at, b.updated_at
		 FROM background_observations b
		 LEFT JOIN sessions s ON s.session_id = b.session_id
		 WHERE b.status = ? AND (s.status IS NULL OR s.status != ?)
		 ORDER BY b.id ASC
		 LIMIT 1`,
		backgroundStatusPending, SessionStatusPaused,
	).Scan(
		&obs.ID, &obs.RunID, &obs.SessionID, &obs.ExpectedRunRevision, &obs.FixtureGold,
		&obs.Status, &obs.SuppressedReason, &obs.CreatedAt, &obs.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &obs, nil
}

func markBackgroundObservationConsumed(ctx context.Context, conn *sql.Conn, runID, now string) error {
	res, err := conn.ExecContext(
		ctx,
		`UPDATE background_observations
		 SET status = ?, updated_at = ?
		 WHERE run_id = ? AND status = ?`,
		backgroundStatusConsumed, now, runID, backgroundStatusPending,
	)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ConflictError("background observation already processed")
	}
	return nil
}

func markBackgroundObservationSuppressed(ctx context.Context, conn *sql.Conn, runID, reason, now string) error {
	_, err := conn.ExecContext(
		ctx,
		`UPDATE background_observations
		 SET status = ?, suppressed_reason = ?, updated_at = ?
		 WHERE run_id = ? AND status = ?`,
		backgroundStatusSuppressed, reason, now, runID, backgroundStatusPending,
	)
	return err
}

func suppressPendingBackgroundObservationsForSession(ctx context.Context, conn *sql.Conn, sessionID, reason, now string) error {
	_, err := conn.ExecContext(
		ctx,
		`UPDATE background_observations
		 SET status = ?, suppressed_reason = ?, updated_at = ?
		 WHERE session_id = ? AND status = ?`,
		backgroundStatusSuppressed, reason, now, sessionID, backgroundStatusPending,
	)
	return err
}

const (
	shopJobStatusQueued          = "queued"
	shopJobStatusClaimed         = "claimed"
	shopJobStatusPurchasePending = "purchase_pending"
	shopJobStatusSucceeded       = "succeeded"
	shopJobStatusBlocked         = "blocked"
	shopJobStatusUnknown         = "unknown"
	shopJobStatusCancelled       = "cancelled"
)

type shopJob struct {
	ID                int64
	RunID             string
	SessionID         string
	CharacterID       string
	Status            string
	ClaimID           string
	ResolvedReason    string
	BuySent           bool
	CreatedAt         string
	ClaimedAt         string
	PurchasePendingAt string
	UpdatedAt         string
}

func insertShopJob(ctx context.Context, conn *sql.Conn, job shopJob) error {
	buySent := 0
	if job.BuySent {
		buySent = 1
	}
	_, err := conn.ExecContext(
		ctx,
		`INSERT INTO shop_jobs(
			run_id, session_id, character_id, status, claim_id, resolved_reason,
			buy_sent, created_at, claimed_at, purchase_pending_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		job.RunID, job.SessionID, job.CharacterID, job.Status, job.ClaimID, job.ResolvedReason,
		buySent, job.CreatedAt, job.ClaimedAt, job.PurchasePendingAt, job.UpdatedAt,
	)
	return err
}

func getShopJobByRunID(ctx context.Context, conn *sql.Conn, runID string) (*shopJob, error) {
	var job shopJob
	var buySent int
	err := conn.QueryRowContext(
		ctx,
		`SELECT id, run_id, session_id, character_id, status, claim_id, resolved_reason,
		        buy_sent, created_at, claimed_at, purchase_pending_at, updated_at
		 FROM shop_jobs WHERE run_id = ?`,
		runID,
	).Scan(
		&job.ID, &job.RunID, &job.SessionID, &job.CharacterID, &job.Status, &job.ClaimID,
		&job.ResolvedReason, &buySent, &job.CreatedAt, &job.ClaimedAt, &job.PurchasePendingAt, &job.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	job.BuySent = buySent == 1
	return &job, nil
}

func hasUnresolvedOrUnknownShopJob(ctx context.Context, conn *sql.Conn) (bool, error) {
	var one int
	err := conn.QueryRowContext(
		ctx,
		`SELECT 1 FROM shop_jobs WHERE status IN (?, ?, ?) LIMIT 1`,
		shopJobStatusClaimed, shopJobStatusPurchasePending, shopJobStatusUnknown,
	).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func hasCandidateShopJob(ctx context.Context, conn *sql.Conn) (bool, error) {
	blocked, err := hasUnresolvedOrUnknownShopJob(ctx, conn)
	if err != nil || blocked {
		return false, err
	}
	var one int
	err = conn.QueryRowContext(
		ctx,
		`SELECT 1
		 FROM shop_jobs j
		 LEFT JOIN sessions s ON s.session_id = j.session_id
		 WHERE j.status = ? AND (s.status IS NULL OR s.status != ?)
		 LIMIT 1`,
		shopJobStatusQueued, SessionStatusPaused,
	).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func getNextCandidateShopJob(ctx context.Context, conn *sql.Conn) (*shopJob, error) {
	var job shopJob
	var buySent int
	err := conn.QueryRowContext(
		ctx,
		`SELECT j.id, j.run_id, j.session_id, j.character_id, j.status, j.claim_id,
		        j.resolved_reason, j.buy_sent, j.created_at, j.claimed_at,
		        j.purchase_pending_at, j.updated_at
		 FROM shop_jobs j
		 LEFT JOIN sessions s ON s.session_id = j.session_id
		 WHERE j.status = ? AND (s.status IS NULL OR s.status != ?)
		 ORDER BY j.id ASC
		 LIMIT 1`,
		shopJobStatusQueued, SessionStatusPaused,
	).Scan(
		&job.ID, &job.RunID, &job.SessionID, &job.CharacterID, &job.Status, &job.ClaimID,
		&job.ResolvedReason, &buySent, &job.CreatedAt, &job.ClaimedAt,
		&job.PurchasePendingAt, &job.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	job.BuySent = buySent == 1
	return &job, nil
}

func claimShopJob(ctx context.Context, conn *sql.Conn, runID, claimID, now string) error {
	res, err := conn.ExecContext(
		ctx,
		`UPDATE shop_jobs
		 SET status = ?, claim_id = ?, claimed_at = ?, updated_at = ?
		 WHERE run_id = ? AND status = ?`,
		shopJobStatusClaimed, claimID, now, now, runID, shopJobStatusQueued,
	)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ConflictError("shop job already claimed")
	}
	return nil
}

func markShopJobPurchasePending(ctx context.Context, conn *sql.Conn, runID, claimID, now string) error {
	res, err := conn.ExecContext(
		ctx,
		`UPDATE shop_jobs
		 SET status = ?, buy_sent = 1, purchase_pending_at = ?, updated_at = ?
		 WHERE run_id = ? AND status = ? AND claim_id = ?`,
		shopJobStatusPurchasePending, now, now, runID, shopJobStatusClaimed, claimID,
	)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ConflictError("shop claim no longer valid")
	}
	return nil
}

func resolveShopJob(ctx context.Context, conn *sql.Conn, runID, expectedStatus, claimID, newStatus, reason string, buySent bool, now string) (bool, error) {
	buyInt := 0
	if buySent {
		buyInt = 1
	}
	var res sql.Result
	var err error
	if claimID != "" {
		res, err = conn.ExecContext(
			ctx,
			`UPDATE shop_jobs
			 SET status = ?, resolved_reason = ?, buy_sent = ?, updated_at = ?
			 WHERE run_id = ? AND status = ? AND claim_id = ?`,
			newStatus, reason, buyInt, now, runID, expectedStatus, claimID,
		)
	} else {
		res, err = conn.ExecContext(
			ctx,
			`UPDATE shop_jobs
			 SET status = ?, resolved_reason = ?, buy_sent = ?, updated_at = ?
			 WHERE run_id = ? AND status = ?`,
			newStatus, reason, buyInt, now, runID, expectedStatus,
		)
	}
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}
