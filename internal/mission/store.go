package mission

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	sqlite "modernc.org/sqlite"
)

// Mission states.
const (
	StateActive    = "active"
	StatePaused    = "paused"
	StateCompleted = "completed"
	StateStopped   = "stopped"
	StateTakeover  = "takeover"
	StateExhausted = "exhausted"
	StateEscalated = "escalated"
	StateUnknown   = "unknown"
)

// Control verbs.
const (
	VerbPause    = "pause"
	VerbResume   = "resume"
	VerbStop     = "stop"
	VerbTakeover = "takeover"
)

// Goal values. The phases must be achieved in the listed order.
const (
	GoalWaterBread = "water-bread"
	GoalBreadWater = "bread-water"
)

// Skin values. Any other observation value is invalid.
const (
	SkinEmpty = "empty"
	SkinFull  = "full"
)

// Stable option strings. Every visible exit adds "move <direction>".
const (
	MovePrefix  = "move "
	OptList     = "list"
	OptBuy      = "buy bread"
	OptFill     = "fill skin fountain"
	OptHelpFill = "help fill"
	OptHelpBuy  = "help buy"
	OptLook     = "look"
	OptWait     = "wait"
	OptRecall   = "recall"
	OptAsk      = "ask for help"
	OptEscalate = "escalate"
	OptFinish   = "finish"
)

// Asking for help pauses the mission with ReasonHelp until Answer or a control
// verb moves it on.
const (
	ReasonHelp     = "asked for help"
	MaxAsks        = 3
	MaxAnswerRunes = 400

	// He may ask on his third decision in one room, or his sixteenth overall,
	// since the last question or finished task.
	askAfterHere  = 2
	askAfterTries = 15

	// A character with a goal in its supervisor's own words cannot finish by
	// itself. Choosing finish pauses the mission with ReasonDone until Confirm,
	// Answer or a control verb. It may say so again after a few more decisions.
	ReasonDone      = "says it is done"
	claimAfterTries = 3

	ActionAnswer     = "answer"
	ActionConfirm    = "confirm"
	maxQuestionRunes = 600
	helpRecentCount  = 3
	helpReplyRunes   = 160
	noMovement       = "(no movement)"
)

// Event kinds.
const (
	KindProposed = "proposed"
	KindBlocked  = "blocked"
	KindDispatch = "dispatch"
	KindObserved = "observed"
	KindControl  = "control"
	KindTerminal = "terminal"
)

const (
	missionSchemaVersion = 2
	sqliteBusyCode       = 5
	sqliteLockedCode     = 6
	busyRetryBudget      = 5 * time.Second
	defaultLeaseTTL      = 2 * time.Minute
	eventsPageSize       = 1000
	historyKept          = 64
	historyInView        = 12
	maxScopePart         = 128
	maxIDLength          = 64
	maxStepsLimit        = 1_000_000
	maxSpendLimit        = 1_000_000_000
	maxMoney             = 1_000_000_000
	maxRoomName          = 200
	maxDirection         = 32
	maxExits             = 64
	maxChoiceRunes       = 80
)

const missionTableColumns = `
	id TEXT PRIMARY KEY,
	revision INTEGER NOT NULL CHECK (revision >= 1),
	state TEXT NOT NULL CHECK (state IN ('active','paused','completed','stopped','takeover','exhausted','escalated','unknown')),
	reason TEXT NOT NULL DEFAULT '',
	world TEXT NOT NULL,
	character TEXT NOT NULL,
	goal TEXT NOT NULL CHECK (goal <> ''),
	max_steps INTEGER NOT NULL CHECK (max_steps >= 1),
	max_spend INTEGER NOT NULL CHECK (max_spend >= 0),
	deadline TEXT NOT NULL,
	steps INTEGER NOT NULL CHECK (steps >= 0 AND steps <= max_steps),
	spent INTEGER NOT NULL CHECK (spent >= 0 AND spent <= max_spend),
	start_json TEXT NOT NULL DEFAULT '',
	current_json TEXT NOT NULL DEFAULT '',
	progress_json TEXT NOT NULL DEFAULT '',
	pending_json TEXT NOT NULL DEFAULT '',
	history_json TEXT NOT NULL DEFAULT '[]',
	lease_token TEXT NOT NULL DEFAULT '',
	lease_expires TEXT NOT NULL DEFAULT '',
	cursor INTEGER NOT NULL DEFAULT 0 CHECK (cursor >= 0),
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
`

const missionSchemaSQL = `
CREATE TABLE IF NOT EXISTS mission_meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS missions (` + missionTableColumns + `);

CREATE UNIQUE INDEX IF NOT EXISTS idx_missions_open_scope
	ON missions(world, character)
	WHERE state IN ('active','paused','takeover','unknown');

CREATE TABLE IF NOT EXISTS mission_events (
	mission_id TEXT NOT NULL REFERENCES missions(id),
	seq INTEGER NOT NULL CHECK (seq >= 1),
	revision INTEGER NOT NULL,
	kind TEXT NOT NULL CHECK (kind IN ('proposed','blocked','dispatch','observed','control','terminal')),
	action TEXT NOT NULL DEFAULT '',
	reason TEXT NOT NULL DEFAULT '',
	step INTEGER NOT NULL DEFAULT 0,
	at TEXT NOT NULL,
	observation_json TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (mission_id, seq)
);

CREATE TABLE IF NOT EXISTS mission_choices (
	mission_id TEXT NOT NULL,
	seq INTEGER NOT NULL,
	choice_json TEXT NOT NULL,
	PRIMARY KEY (mission_id, seq),
	FOREIGN KEY (mission_id, seq) REFERENCES mission_events(mission_id, seq)
);
`

func isTerminal(state string) bool {
	switch state {
	case StateCompleted, StateStopped, StateExhausted, StateEscalated:
		return true
	}
	return false
}

// Store is a durable SQLite-backed mission ledger. It is safe for concurrent
// use and for competing processes on the same database file. It never plays on
// its own: world access happens only inside Step.
type Store struct {
	db       *sql.DB
	now      func() time.Time
	leaseTTL time.Duration
	// testHook, when set by in-package tests, runs at named points so a worker
	// can be "lost" between durable transitions.
	testHook func(point string)
}

// Open opens (creating if needed) the mission tables in the SQLite database at
// the explicit local path. The path is required; the parent directory is
// created with 0700. Only mission_* tables are touched, so the file may be
// shared with the harness store.
func Open(path string) (*Store, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, Invalid("an explicit local database path is required")
	}
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		return nil, Unavailable("storage unavailable", errors.New("path is a directory"))
	}
	if parent := filepath.Dir(path); parent != "" && parent != "." {
		if err := os.MkdirAll(parent, 0o700); err != nil {
			return nil, Unavailable("storage unavailable", err)
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, Unavailable("storage unavailable", err)
	}
	// One connection serializes in-process writers; WAL + busy_timeout +
	// BEGIN IMMEDIATE serialize competing processes.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	s := &Store{db: db, now: time.Now, leaseTTL: defaultLeaseTTL}
	if err := s.init(); err != nil {
		_ = db.Close()
		return nil, err
	}
	if path != ":memory:" {
		_ = os.Chmod(path, 0o600)
	}
	return s, nil
}

// Close releases the database handle.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) init() error {
	ctx := context.Background()
	return sanitizeStoreError(retryOnBusy(ctx, func() error {
		conn, err := s.db.Conn(ctx)
		if err != nil {
			return err
		}
		defer conn.Close()
		for _, p := range []string{
			"PRAGMA busy_timeout = 10000;",
			"PRAGMA journal_mode = WAL;",
			"PRAGMA synchronous = FULL;",
			"PRAGMA foreign_keys = ON;",
		} {
			if _, err := conn.ExecContext(ctx, p); err != nil {
				return err
			}
		}
		if err := migrateGoals(ctx, conn); err != nil {
			return err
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
		// CREATE IF NOT EXISTS never alters existing tables, so it is safe
		// before the version check; a newer schema is then rejected.
		if _, err := conn.ExecContext(ctx, missionSchemaSQL); err != nil {
			return err
		}
		var version string
		err = conn.QueryRowContext(ctx, `SELECT value FROM mission_meta WHERE key = 'schema_version';`).Scan(&version)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			if n, perr := strconv.Atoi(version); perr != nil || n > missionSchemaVersion {
				return Unavailable("unsupported mission storage schema version", nil)
			}
		}
		if version != strconv.Itoa(missionSchemaVersion) {
			if _, err := conn.ExecContext(ctx,
				`INSERT OR REPLACE INTO mission_meta(key, value) VALUES ('schema_version', ?);`,
				strconv.Itoa(missionSchemaVersion)); err != nil {
				return err
			}
		}
		if _, err := conn.ExecContext(ctx, "COMMIT;"); err != nil {
			return err
		}
		committed = true
		return nil
	}))
}

// migrateGoals rebuilds a version 1 missions table, whose goal column allows
// only the two errands. SQLite cannot alter a CHECK. Foreign keys are off while
// the table is replaced and are checked before the change is kept.
func migrateGoals(ctx context.Context, conn *sql.Conn) (err error) {
	old := func() (bool, error) {
		var version string
		err := conn.QueryRowContext(ctx, `SELECT value FROM mission_meta WHERE key = 'schema_version';`).Scan(&version)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return version == "1", err
	}
	var tables int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(1) FROM sqlite_master WHERE type = 'table' AND name IN ('mission_meta','missions');`).Scan(&tables); err != nil || tables < 2 {
		return err
	}
	if v1, err := old(); err != nil || !v1 {
		return err
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF;"); err != nil {
		return err
	}
	defer func() {
		if _, e := conn.ExecContext(context.WithoutCancel(ctx), "PRAGMA foreign_keys = ON;"); err == nil {
			err = e
		}
	}()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE;"); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.Background(), "ROLLBACK;")
		}
	}()
	// Another process may have done it while this one waited.
	if v1, err := old(); err != nil || !v1 {
		return err
	}
	for _, q := range []string{
		`CREATE TABLE missions_v2 (` + missionTableColumns + `);`,
		`INSERT INTO missions_v2(rowid, ` + missionColumns + `) SELECT rowid, ` + missionColumns + ` FROM missions;`,
		`DROP TABLE missions;`,
		`ALTER TABLE missions_v2 RENAME TO missions;`,
		`UPDATE mission_meta SET value = '2' WHERE key = 'schema_version';`,
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	var broken int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(1) FROM pragma_foreign_key_check;`).Scan(&broken); err != nil {
		return err
	}
	if broken != 0 {
		return errors.New("mission storage upgrade would lose references")
	}
	if _, err := conn.ExecContext(ctx, "COMMIT;"); err != nil {
		return err
	}
	committed = true
	return nil
}

// write runs fn inside one BEGIN IMMEDIATE transaction, retrying transient
// SQLite locks. Errors leaving write are sanitized.
func (s *Store) write(ctx context.Context, fn func(conn *sql.Conn) error) error {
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
	return sanitizeStoreError(err)
}

// read runs fn on a single pooled connection without a transaction. Every
// statement is atomic in SQLite, which is enough for single-select readers.
func (s *Store) read(ctx context.Context, fn func(conn *sql.Conn) error) error {
	err := retryOnBusy(ctx, func() error {
		conn, err := s.db.Conn(ctx)
		if err != nil {
			return err
		}
		defer conn.Close()
		return fn(conn)
	})
	return sanitizeStoreError(err)
}

func sanitizeStoreError(err error) error {
	if err == nil {
		return nil
	}
	var me *Error
	if errors.As(err, &me) && me != nil {
		return me
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return wrapContext(err)
	}
	return Unavailable("storage unavailable", err)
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
		var me *Error
		if errors.As(err, &me) {
			return err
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

func isSQLiteUniqueViolation(err error) bool {
	var se *sqlite.Error
	if errors.As(err, &se) {
		return se.Code() == 2067 || strings.Contains(strings.ToLower(se.Error()), "unique constraint")
	}
	return strings.Contains(strings.ToLower(err.Error()), "unique constraint")
}

// Start validates spec and creates a mission in the active state. It returns
// ErrScopeOpen with the existing Status when the same world and character
// already have an open mission, unless the open mission has exactly the same
// normalized spec, which is treated as an idempotent retry.
func (s *Store) Start(ctx context.Context, spec Spec) (Status, error) {
	spec, err := normalizeSpec(spec, s.now())
	if err != nil {
		return Status{}, err
	}
	id, err := newOpaqueID("m")
	if err != nil {
		return Status{}, Unavailable("storage unavailable", err)
	}

	var status Status
	var openErr error
	err = s.write(ctx, func(conn *sql.Conn) error {
		existing, err := findOpenMissionByScope(ctx, conn, spec.Scope)
		if err != nil {
			return err
		}
		if existing == nil {
			row := &missionRow{
				ID:        id,
				Revision:  1,
				State:     StateActive,
				Spec:      spec,
				History:   []string{},
				Cursor:    0,
				CreatedAt: s.now(),
			}
			row.UpdatedAt = row.CreatedAt
			if err := insertMission(ctx, conn, row); err != nil {
				if isSQLiteUniqueViolation(err) {
					// Lost a race with another process: report the winner.
					existing, lerr := findOpenMissionByScope(ctx, conn, spec.Scope)
					if lerr != nil {
						return lerr
					}
					if existing == nil {
						return err
					}
				} else {
					return err
				}
			} else {
				if err := appendEvents(ctx, conn, row, []Event{{Kind: KindControl, Action: "start"}}, s.now()); err != nil {
					return err
				}
				status = row.status()
				return nil
			}
		}
		status = existing.status()
		if specsEqual(existing.Spec, spec) {
			return nil
		}
		openErr = newError(CodeConflict, "scope already has an open mission", ErrScopeOpen)
		return nil
	})
	if err != nil {
		return Status{}, err
	}
	if openErr != nil {
		return status, openErr
	}
	return status, nil
}

// Get returns the current sanitized status.
func (s *Store) Get(ctx context.Context, id string) (Status, error) {
	if err := validateID(id); err != nil {
		return Status{}, err
	}
	var row *missionRow
	err := s.read(ctx, func(conn *sql.Conn) error {
		var err error
		row, err = loadMission(ctx, conn, id)
		return err
	})
	if err != nil {
		return Status{}, err
	}
	if row == nil {
		return Status{}, ErrNotFound
	}
	return row.status(), nil
}

// AuditStatus is the internal view of the status for offline grading and for
// hosts that must derive facts from the private room identity (at_start)
// without exposing it. The room key is kept, the reply stays sanitized.
// Never serialize it to external clients or reports.
func (s *Store) AuditStatus(ctx context.Context, id string) (Status, error) {
	if err := validateID(id); err != nil {
		return Status{}, err
	}
	var row *missionRow
	err := s.read(ctx, func(conn *sql.Conn) error {
		var err error
		row, err = loadMission(ctx, conn, id)
		return err
	})
	if err != nil {
		return Status{}, err
	}
	if row == nil {
		return Status{}, ErrNotFound
	}
	return row.auditStatus(), nil
}

// Control applies pause, resume, stop or takeover. Idempotent repeats return
// the current status without new events.
func (s *Store) Control(ctx context.Context, id, verb string) (Status, error) {
	if err := validateID(id); err != nil {
		return Status{}, err
	}
	var status Status
	err := s.write(ctx, func(conn *sql.Conn) error {
		row, err := loadMission(ctx, conn, id)
		if err != nil {
			return err
		}
		if row == nil {
			return ErrNotFound
		}
		before := row.State
		var reason string
		switch verb {
		case VerbPause:
			switch row.State {
			case StatePaused:
				status = row.status()
				return nil
			case StateActive:
				row.State = StatePaused
				row.Reason = StatePaused
			case StateUnknown:
				return newError(CodeConflict, ErrUnresolved.Message, ErrUnresolved)
			default:
				return controlStateError(row.State)
			}
		case VerbResume:
			switch row.State {
			case StatePaused, StateTakeover:
				if s.now().After(row.Spec.Deadline) {
					reason = "deadline"
					row.State = StateExhausted
					row.Reason = reason
					break
				}
				row.State = StateActive
				row.Reason = ""
				notYet(row)
				if pi := row.Pending; pi != nil && pi.Kind == intentBuy {
					// A reserved purchase is never closed on handback. Closing it
					// kept the charge for a purchase the world never made (ledger
					// 2x the debit, and a tight budget then blocks the real buy) or,
					// refunded blind, under-reported one that had happened. The next
					// Step verifies it from a fresh observation before any decision:
					// exact deltas keep the charge, no effect refunds it, a loaf at
					// another price takes the observed debit, and any other
					// ambiguity is closed with the charge kept (never re-sent).
					pi.Status = statusHandback
					reason = before + " (pending " + pi.Command + " kept for verification)"
				} else if row.Pending != nil {
					reason = before + " (closed pending " + row.Pending.Command + ")"
					row.Pending = nil
				} else {
					reason = before
				}
			case StateUnknown:
				return newError(CodeConflict, ErrUnresolved.Message, ErrUnresolved)
			default:
				return controlStateError(row.State)
			}
		case VerbStop:
			switch row.State {
			case StateStopped:
				status = row.status()
				return nil
			case StateActive, StatePaused, StateTakeover, StateUnknown:
				// The pending intent and the lease are kept so an in-flight
				// worker can still record its result against the stopped mission.
				row.State = StateStopped
				row.Reason = StateStopped
			default:
				return controlStateError(row.State)
			}
		case VerbTakeover:
			switch row.State {
			case StateTakeover:
				status = row.status()
				return nil
			case StateActive, StatePaused, StateUnknown:
				row.State = StateTakeover
				row.Reason = StateTakeover
			default:
				return controlStateError(row.State)
			}
		default:
			return Invalid("verb must be pause, resume, stop or takeover")
		}
		if reason == "" {
			reason = before
		}
		now := s.now()
		events := []Event{{Kind: KindControl, Action: verb, Reason: reason}}
		if isTerminal(row.State) {
			events = append(events, Event{Kind: KindTerminal, Reason: row.Reason})
		}
		row.Revision++
		row.UpdatedAt = now
		if err := saveMission(ctx, conn, row, now); err != nil {
			return err
		}
		if err := appendEvents(ctx, conn, row, events, now); err != nil {
			return err
		}
		status = row.status()
		return nil
	})
	if err != nil {
		return Status{}, err
	}
	return status, nil
}

func controlStateError(state string) error {
	if isTerminal(state) {
		return newError(CodeConflict, ErrTerminal.Message+" ("+state+")", ErrTerminal)
	}
	return newError(CodeConflict, ErrNotActive.Message+" ("+state+")", ErrNotActive)
}

// Events returns the events with Seq greater than after, in order, at most
// eventsPageSize of them. Page with the Seq of the last returned event. This
// is the external view: the private room key is blank in every observation.
func (s *Store) Events(ctx context.Context, id string, after int64) ([]Event, error) {
	return s.queryEvents(ctx, id, after, true)
}

// AuditEvents is the internal view of the same events for offline grading
// and review: observations keep their private room key (replies stay
// sanitized). Never serialize it to external clients or reports.
func (s *Store) AuditEvents(ctx context.Context, id string, after int64) ([]Event, error) {
	return s.queryEvents(ctx, id, after, false)
}

func (s *Store) queryEvents(ctx context.Context, id string, after int64, external bool) ([]Event, error) {
	if err := validateID(id); err != nil {
		return nil, err
	}
	if after < 0 {
		return nil, Invalid("after must not be negative")
	}
	events := []Event{}
	err := s.read(ctx, func(conn *sql.Conn) error {
		var exists int
		if err := conn.QueryRowContext(ctx, `SELECT COUNT(1) FROM missions WHERE id = ?;`, id).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			return ErrNotFound
		}
		rows, err := conn.QueryContext(ctx,
			`SELECT seq, kind, action, reason, step, at, observation_json
			 FROM mission_events WHERE mission_id = ? AND seq > ? ORDER BY seq ASC LIMIT ?;`,
			id, after, eventsPageSize)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ev Event
			var at, obsJSON string
			if err := rows.Scan(&ev.Seq, &ev.Kind, &ev.Action, &ev.Reason, &ev.Step, &at, &obsJSON); err != nil {
				return err
			}
			ev.ID = id
			if ev.At, err = time.Parse(time.RFC3339Nano, at); err != nil {
				return err
			}
			if obsJSON != "" {
				obs := Observation{}
				if err := json.Unmarshal([]byte(obsJSON), &obs); err != nil {
					return err
				}
				if external {
					obs.RoomKey = ""
				}
				ev.Observation = &obs
			}
			events = append(events, ev)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return events, nil
}

// Step performs one bounded unit of work; see step.go.
func (s *Store) Step(ctx context.Context, id string, w World, p Policy) (Status, error) {
	return s.step(ctx, id, w, p, false)
}

// WorkerStep pauses on a failed pre-decision observation. Unlike callers of
// Step, a detached worker exits on error and cannot supply the next probe.
func (s *Store) WorkerStep(ctx context.Context, id string, w World, p Policy) (Status, error) {
	return s.step(ctx, id, w, p, true)
}

// ---- row model ----

type quote struct {
	Price   int    `json:"price"`
	RoomKey string `json:"room_key"`
	Step    int    `json:"step"`
}

type progress struct {
	WaterAt       int    `json:"water_at"` // Steps when a full skin was first observed; 0 = never
	BreadAt       int    `json:"bread_at"` // Steps when bread was first observed; 0 = never
	Bought        bool   `json:"bought"`   // a Store-dispatched purchase was verified
	Quote         *quote `json:"quote,omitempty"`
	ExternalBread int    `json:"external_bread"`
	Help          []Help `json:"help,omitempty"`
	// Tries counts decisions by room key since the last question or finished task.
	Tries map[string]int `json:"tries,omitempty"`
}

type intent struct {
	Kind       string      `json:"kind"` // buy | move | fill
	Command    string      `json:"command"`
	Step       int         `json:"step"`
	Status     string      `json:"status"` // reserved | sent | unknown
	Price      int         `json:"price,omitempty"`
	From       Observation `json:"from"`
	Unresolved int         `json:"unresolved,omitempty"`
}

type missionRow struct {
	ID           string
	Revision     int64
	State        string
	Reason       string
	Spec         Spec
	Steps        int
	Spent        int
	Start        *Observation
	Current      *Observation
	Progress     progress
	Pending      *intent
	History      []string
	LeaseToken   string
	LeaseExpires time.Time
	Cursor       int64
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

func validateID(id string) error {
	if strings.TrimSpace(id) == "" {
		return Invalid("mission id is required")
	}
	if len(id) > maxIDLength || sanitizeText(id, 0) != id {
		return Invalid("mission id is malformed")
	}
	return nil
}

func normalizeSpec(spec Spec, now time.Time) (Spec, error) {
	spec.Scope.World = strings.TrimSpace(spec.Scope.World)
	spec.Scope.Character = strings.TrimSpace(spec.Scope.Character)
	if err := validateScopePart(spec.Scope.World, "world"); err != nil {
		return Spec{}, err
	}
	if err := validateScopePart(spec.Scope.Character, "character"); err != nil {
		return Spec{}, err
	}
	goal, err := CleanGoal(spec.Goal)
	if err != nil {
		return Spec{}, err
	}
	spec.Goal = goal
	if spec.MaxSteps < 1 || spec.MaxSteps > maxStepsLimit {
		return Spec{}, Invalid("max_steps must be between 1 and 1000000")
	}
	if spec.MaxSpend < 0 || spec.MaxSpend > maxSpendLimit {
		return Spec{}, Invalid("max_spend must be between 0 and 1000000000")
	}
	if spec.Deadline.IsZero() {
		return Spec{}, Invalid("deadline is required")
	}
	spec.Deadline = spec.Deadline.UTC()
	if !spec.Deadline.After(now) {
		return Spec{}, Invalid("deadline must be in the future")
	}
	return spec, nil
}

func validateScopePart(v, name string) error {
	if v == "" || len(v) > maxScopePart {
		return Invalid("scope " + name + " is required and must be at most 128 bytes")
	}
	for _, r := range v {
		if !unicode.IsPrint(r) || unicode.IsSpace(r) {
			return Invalid("scope " + name + " must be printable without whitespace")
		}
	}
	return nil
}

func specsEqual(a, b Spec) bool {
	return a.Scope == b.Scope && a.Goal == b.Goal && a.MaxSteps == b.MaxSteps &&
		a.MaxSpend == b.MaxSpend && a.Deadline.Equal(b.Deadline)
}

func newOpaqueID(prefix string) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return prefix + "_" + hex.EncodeToString(b[:]), nil
}

func (r *missionRow) status() Status {
	st := Status{
		ID: r.ID, State: r.State, Reason: r.Reason, Spec: r.Spec,
		Steps: r.Steps, Spent: r.Spent, Cursor: r.Cursor, Help: slices.Clone(r.Progress.Help),
	}
	if r.Start != nil {
		st.Start = externalObservation(*r.Start, 0)
	}
	if r.Current != nil {
		st.Current = externalObservation(*r.Current, r.effectivePrice())
	}
	return st
}

// auditStatus keeps the private room key in both observations.
func (r *missionRow) auditStatus() Status {
	st := r.status()
	if r.Start != nil {
		s := *r.Start
		s.Reply = sanitizeReply(s.Reply, s.RoomKey)
		st.Start = s
	}
	if r.Current != nil {
		c := *r.Current
		c.Reply = sanitizeReply(c.Reply, c.RoomKey)
		st.Current = c
	}
	return st
}

// effectivePrice is the Store's valid quote for the current room, else 0.
func (r *missionRow) effectivePrice() int {
	if r.Progress.Quote == nil || r.Current == nil || r.Progress.Quote.RoomKey != r.Current.RoomKey {
		return 0
	}
	return r.Progress.Quote.Price
}

// externalObservation strips the private room key, sanitizes the reply and
// substitutes the effective price.
func externalObservation(o Observation, price int) Observation {
	out := o
	out.RoomKey = ""
	out.Reply = sanitizeReply(o.Reply, o.RoomKey)
	out.Price = price
	out.Exits = cloneExits(o.Exits)
	return out
}

// internalObservation keeps the private room key (the event ledger is
// private storage) with a sanitized reply and the raw observed price.
func internalObservation(o Observation) Observation {
	out := o
	out.Reply = sanitizeReply(o.Reply, o.RoomKey)
	out.Exits = cloneExits(o.Exits)
	return out
}

func cloneExits(exits []Exit) []Exit {
	if exits == nil {
		return nil
	}
	return append([]Exit(nil), exits...)
}

func (r *missionRow) request() Request {
	req := Request{
		ID:      r.ID,
		Spec:    r.Spec,
		Steps:   r.Steps,
		Spent:   r.Spent,
		Options: r.options(),
		History: tail(r.History, historyInView),
		Help:    slices.Clone(r.Progress.Help),
	}
	if r.Start != nil {
		req.Start = externalObservation(*r.Start, 0)
	}
	if r.Current != nil {
		req.Current = externalObservation(*r.Current, r.effectivePrice())
	}
	return req
}

func tail(h []string, n int) []string {
	if len(h) <= n {
		return append([]string{}, h...)
	}
	return append([]string{}, h[len(h)-n:]...)
}

// mayAsk limits questions, keeps a step in hand to use the answer, and holds
// the option back until the character has tried and got nowhere. Seeing no way
// out needs no trying.
func (r *missionRow) mayAsk() bool {
	if r.Current == nil || r.asked() >= MaxAsks || r.Steps+1 >= r.Spec.MaxSteps {
		return false
	}
	return len(r.Current.Exits) == 0 || r.Progress.Tries[r.Current.RoomKey] >= askAfterHere || r.tries() >= askAfterTries
}

func (r *missionRow) tries() int {
	total := 0
	for _, n := range r.Progress.Tries {
		total += n
	}
	return total
}

// asked counts the questions, leaving out claims to be done.
func (r *missionRow) asked() int {
	n := 0
	for _, h := range r.Progress.Help {
		if !h.Done {
			n++
		}
	}
	return n
}

// options is the menu. A goal in the supervisor's own words need not be about
// bread, so its menu holds a purchase or a fill only where one can be made, and
// finish only when the character has done something since it last said so.
func (r *missionRow) options() []string {
	opts := optionsFor(r.Current, r.mayAsk())
	if !OwnWords(r.Spec.Goal) {
		return opts
	}
	n := len(r.Progress.Help)
	claimed := n > 0 && r.Progress.Help[n-1].Done
	return slices.DeleteFunc(opts, func(o string) bool {
		switch o {
		case OptHelpFill, OptHelpBuy:
			return true
		case OptBuy, OptFill:
			return guardReason(r, o) != ""
		case OptFinish:
			return r.Steps == 0 || claimed && r.tries() < claimAfterTries
		}
		return false
	})
}

func (r *missionRow) countTry() {
	if r.Progress.Tries == nil {
		r.Progress.Tries = map[string]int{}
	}
	r.Progress.Tries[r.Current.RoomKey]++
}

// optionsFor lists every visible exit first, then the fixed menu.
func optionsFor(o *Observation, mayAsk bool) []string {
	opts := make([]string, 0, 12)
	seen := map[string]bool{}
	if o != nil {
		for _, e := range o.Exits {
			if seen[e.Direction] {
				continue
			}
			seen[e.Direction] = true
			opts = append(opts, MovePrefix+e.Direction)
		}
	}
	opts = append(opts, OptList, OptBuy, OptFill, OptHelpFill, OptHelpBuy, OptLook, OptWait)
	if o != nil && o.Recall {
		opts = append(opts, OptRecall)
	}
	if mayAsk {
		opts = append(opts, OptAsk)
	}
	return append(opts, OptEscalate, OptFinish)
}

// ---- persistence ----

func formatTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func parseTime(v string) (time.Time, error) {
	if v == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339Nano, v)
}

func marshalJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func insertMission(ctx context.Context, conn *sql.Conn, row *missionRow) error {
	start, err := marshalJSON(row.Start)
	if err != nil {
		return err
	}
	current, err := marshalJSON(row.Current)
	if err != nil {
		return err
	}
	progress, err := marshalJSON(row.Progress)
	if err != nil {
		return err
	}
	pending, err := marshalJSON(row.Pending)
	if err != nil {
		return err
	}
	history, err := marshalJSON(nonNilHistory(row.History))
	if err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx,
		`INSERT INTO missions(
			id, revision, state, reason, world, character, goal, max_steps, max_spend, deadline,
			steps, spent, start_json, current_json, progress_json, pending_json, history_json,
			lease_token, lease_expires, cursor, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`,
		row.ID, row.Revision, row.State, row.Reason, row.Spec.Scope.World, row.Spec.Scope.Character,
		row.Spec.Goal, row.Spec.MaxSteps, row.Spec.MaxSpend, formatTime(row.Spec.Deadline),
		row.Steps, row.Spent, start, current, progress, pending, history,
		row.LeaseToken, formatTime(row.LeaseExpires), row.Cursor, formatTime(row.CreatedAt), formatTime(row.UpdatedAt),
	)
	return err
}

func saveMission(ctx context.Context, conn *sql.Conn, row *missionRow, now time.Time) error {
	start, err := marshalJSON(row.Start)
	if err != nil {
		return err
	}
	current, err := marshalJSON(row.Current)
	if err != nil {
		return err
	}
	progress, err := marshalJSON(row.Progress)
	if err != nil {
		return err
	}
	pending, err := marshalJSON(row.Pending)
	if err != nil {
		return err
	}
	history, err := marshalJSON(nonNilHistory(row.History))
	if err != nil {
		return err
	}
	row.UpdatedAt = now
	res, err := conn.ExecContext(ctx,
		`UPDATE missions SET
			revision = ?, state = ?, reason = ?, steps = ?, spent = ?,
			start_json = ?, current_json = ?, progress_json = ?, pending_json = ?, history_json = ?,
			lease_token = ?, lease_expires = ?, cursor = ?, updated_at = ?
		 WHERE id = ? AND revision = ?;`,
		row.Revision, row.State, row.Reason, row.Steps, row.Spent,
		start, current, progress, pending, history,
		row.LeaseToken, formatTime(row.LeaseExpires), row.Cursor, formatTime(now),
		row.ID, row.Revision-1,
	)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return Conflict("mission changed concurrently")
	}
	return nil
}

func nonNilHistory(h []string) []string {
	if h == nil {
		return []string{}
	}
	return h
}

const missionColumns = `id, revision, state, reason, world, character, goal, max_steps, max_spend, deadline,
	steps, spent, start_json, current_json, progress_json, pending_json, history_json,
	lease_token, lease_expires, cursor, created_at, updated_at`

func loadMission(ctx context.Context, conn *sql.Conn, id string) (*missionRow, error) {
	return queryMission(ctx, conn, `SELECT `+missionColumns+` FROM missions WHERE id = ?;`, id)
}

func findOpenMissionByScope(ctx context.Context, conn *sql.Conn, scope Scope) (*missionRow, error) {
	return queryMission(ctx, conn, `SELECT `+missionColumns+` FROM missions
		WHERE world = ? AND character = ? AND state IN ('active','paused','takeover','unknown');`,
		scope.World, scope.Character)
}

func queryMission(ctx context.Context, conn *sql.Conn, query string, args ...any) (*missionRow, error) {
	var row missionRow
	var startJSON, currentJSON, progressJSON, pendingJSON, historyJSON, deadline, leaseExpires, createdAt, updatedAt string
	err := conn.QueryRowContext(ctx, query, args...).Scan(
		&row.ID, &row.Revision, &row.State, &row.Reason, &row.Spec.Scope.World, &row.Spec.Scope.Character,
		&row.Spec.Goal, &row.Spec.MaxSteps, &row.Spec.MaxSpend, &deadline,
		&row.Steps, &row.Spent, &startJSON, &currentJSON, &progressJSON, &pendingJSON, &historyJSON,
		&row.LeaseToken, &leaseExpires, &row.Cursor, &createdAt, &updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if row.Spec.Deadline, err = parseTime(deadline); err != nil {
		return nil, err
	}
	if row.LeaseExpires, err = parseTime(leaseExpires); err != nil {
		return nil, err
	}
	if row.CreatedAt, err = parseTime(createdAt); err != nil {
		return nil, err
	}
	if row.UpdatedAt, err = parseTime(updatedAt); err != nil {
		return nil, err
	}
	if startJSON != "" && startJSON != "null" {
		if err := json.Unmarshal([]byte(startJSON), &row.Start); err != nil {
			return nil, err
		}
	}
	if currentJSON != "" && currentJSON != "null" {
		if err := json.Unmarshal([]byte(currentJSON), &row.Current); err != nil {
			return nil, err
		}
	}
	if err := json.Unmarshal([]byte(progressJSON), &row.Progress); err != nil {
		return nil, err
	}
	if pendingJSON != "" && pendingJSON != "null" {
		if err := json.Unmarshal([]byte(pendingJSON), &row.Pending); err != nil {
			return nil, err
		}
	}
	if err := json.Unmarshal([]byte(historyJSON), &row.History); err != nil {
		return nil, err
	}
	if row.History == nil {
		row.History = []string{}
	}
	return &row, nil
}

// appendEvents assigns sequence numbers and persists events atomically with
// the caller's transaction. Observations must already be sanitized.
func appendEvents(ctx context.Context, conn *sql.Conn, row *missionRow, events []Event, now time.Time) error {
	for i := range events {
		ev := &events[i]
		row.Cursor++
		ev.Seq = row.Cursor
		ev.ID = row.ID
		if ev.At.IsZero() {
			ev.At = now
		}
		obs := ""
		if ev.Observation != nil {
			var err error
			if obs, err = marshalJSON(ev.Observation); err != nil {
				return err
			}
		}
		if _, err := conn.ExecContext(ctx,
			`INSERT INTO mission_events(mission_id, seq, revision, kind, action, reason, step, at, observation_json)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);`,
			row.ID, ev.Seq, row.Revision, ev.Kind, ev.Action, ev.Reason, ev.Step, formatTime(ev.At), obs,
		); err != nil {
			return err
		}
	}
	if _, err := conn.ExecContext(ctx, `UPDATE missions SET cursor = ? WHERE id = ?;`, row.Cursor, row.ID); err != nil {
		return err
	}
	return nil
}
