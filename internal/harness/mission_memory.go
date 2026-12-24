package harness

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zax0rz/pawn-harness/internal/mission"
)

// Mission memory schema version for the private mission_memory_* tables.
const MissionMemoryVersion = "mission-memory.v1"

// MissionFactKind classifies durable, character-scoped local facts.
type MissionFactKind string

const (
	MissionFactFountain    MissionFactKind = "fountain"
	MissionFactBreadSource MissionFactKind = "bread_source"
	MissionFactShopQuote   MissionFactKind = "shop_quote"
	MissionFactPurchase    MissionFactKind = "purchase"
	MissionFactRefusal     MissionFactKind = "refusal"
	MissionFactGoal        MissionFactKind = "goal"
	MissionFactDreamLesson MissionFactKind = "dream_lesson"

	MissionProvenanceObservation = "observation"
	MissionProvenancePurchase    = "purchase_receipt"
	MissionProvenanceCorrection  = "user_correction"
	MissionProvenanceWarmSeed    = "warm_seed"
	MissionProvenanceDream       = "dream_approved"

	DefaultMissionQuoteTTL = 10 * time.Minute
	DefaultMissionMapTTL   = 30 * 24 * time.Hour
	maxMissionRefusals     = 8
	maxMissionReplaySteps  = 256
)

const schemaMissionMemorySQL = `
CREATE TABLE IF NOT EXISTS mission_memory_scopes (
	world TEXT NOT NULL,
	character TEXT NOT NULL,
	revision INTEGER NOT NULL CHECK (revision >= 1),
	state_json TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	PRIMARY KEY (world, character)
);

CREATE TABLE IF NOT EXISTS mission_memory_facts (
	id TEXT PRIMARY KEY,
	world TEXT NOT NULL,
	character TEXT NOT NULL,
	kind TEXT NOT NULL,
	room_key TEXT NOT NULL DEFAULT '',
	room_name TEXT NOT NULL DEFAULT '',
	subject TEXT NOT NULL,
	value TEXT NOT NULL,
	provenance TEXT NOT NULL,
	source_ref TEXT NOT NULL DEFAULT '',
	observed_at TEXT NOT NULL,
	expires_at TEXT NOT NULL DEFAULT '',
	confidence TEXT NOT NULL,
	superseded_by TEXT NOT NULL DEFAULT '',
	forgotten_at TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_mission_memory_facts_scope
	ON mission_memory_facts(world, character, kind);

CREATE TABLE IF NOT EXISTS mission_memory_dreams (
	id TEXT PRIMARY KEY,
	world TEXT NOT NULL,
	character TEXT NOT NULL,
	source_run_id TEXT NOT NULL,
	payload_json TEXT NOT NULL,
	status TEXT NOT NULL CHECK (status IN ('proposed', 'approved', 'rejected')),
	created_at TEXT NOT NULL,
	reviewed_at TEXT NOT NULL DEFAULT '',
	UNIQUE (world, character, source_run_id)
);
`

// MissionFact is one durable character-scoped memory with provenance and lifecycle metadata.
// RoomKey is private verification data and is never serialized to external clients.
type MissionFact struct {
	ID           string          `json:"id"`
	Scope        mission.Scope   `json:"scope"`
	Kind         MissionFactKind `json:"kind"`
	RoomKey      string          `json:"-"`
	RoomName     string          `json:"room_name,omitempty"`
	Subject      string          `json:"subject"`
	Value        string          `json:"value"`
	Provenance   string          `json:"provenance"`
	SourceRef    string          `json:"source_ref,omitempty"`
	ObservedAt   time.Time       `json:"observed_at"`
	ExpiresAt    *time.Time      `json:"expires_at,omitempty"`
	Confidence   string          `json:"confidence"`
	SupersededBy string          `json:"superseded_by,omitempty"`
	Forgotten    bool            `json:"forgotten"`
	CreatedAt    time.Time       `json:"created_at"`
	UpdatedAt    time.Time       `json:"updated_at"`
}

// MissionForgetFilter selects facts to forget. Forgetting tombstones the facts and
// removes matching cached topology from future routing and dream proposals.
type MissionForgetFilter struct {
	FactID  string
	RoomKey string
	Kind    MissionFactKind
	All     bool
}

// DreamProposal is an offline, review-only consolidation of permitted play history.
// It never sends commands, spends play budget, or mutates active facts until approved.
type DreamProposal struct {
	ID               string        `json:"id"`
	Scope            mission.Scope `json:"scope"`
	SourceRunID      string        `json:"source_run_id"`
	SupportedFacts   []MissionFact `json:"supported_facts"`
	TentativeLessons []string      `json:"tentative_lessons"`
	OpenQuestions    []string      `json:"open_questions"`
	Status           string        `json:"status"`
	CreatedAt        time.Time     `json:"created_at"`
	ReviewedAt       *time.Time    `json:"reviewed_at,omitempty"`
}

// MissionReplayStep is one prior public observation replayed during warm-seeding.
// Only fields actually observed by the character may be supplied; hidden map files,
// world IDs and answer keys are never read.
type MissionReplayStep struct {
	ObservedAt    time.Time
	RoomKey       string
	Room          string
	Exits         []mission.Exit
	MovedFromPrev string // canonical direction, "list", "buy", or "" for initial/passive observation
	Fountain      bool
	ListedPrice   int
	BreadBought   bool
	PricePaid     int
}

// MissionMemory persists scoped cross-login Memento state and local facts in
// separate mission_memory_* tables on the explicit local SQLite path.
type MissionMemory struct {
	db *sql.DB
}

// OpenMissionMemory opens (or initializes) mission memory at path. An empty path
// creates an ephemeral in-process memory store; no global config is consulted.
func OpenMissionMemory(path string) (*MissionMemory, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		path = ":memory:"
	} else {
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			return nil, errors.New("mission memory path is a directory")
		}
		parent := filepath.Dir(path)
		if parent != "" && parent != "." {
			if err := os.MkdirAll(parent, 0o700); err != nil {
				return nil, errors.New("mission memory storage unavailable")
			}
		}
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, errors.New("mission memory storage unavailable")
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	m := &MissionMemory{db: db}
	if err := m.init(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return m, nil
}

// Close releases the underlying SQLite handle.
func (m *MissionMemory) Close() error {
	if m == nil || m.db == nil {
		return nil
	}
	return m.db.Close()
}

func (m *MissionMemory) init() error {
	return m.retryBusy(context.Background(), func() error {
		conn, err := m.db.Conn(context.Background())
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
			if _, err := conn.ExecContext(context.Background(), p); err != nil {
				return err
			}
		}
		if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE;"); err != nil {
			return err
		}
		committed := false
		defer func() {
			if !committed {
				_, _ = conn.ExecContext(context.Background(), "ROLLBACK;")
			}
		}()
		if _, err := conn.ExecContext(context.Background(), schemaMissionMemorySQL); err != nil {
			return err
		}
		if _, err := conn.ExecContext(context.Background(), "COMMIT;"); err != nil {
			return err
		}
		committed = true
		return nil
	})
}

func (m *MissionMemory) retryBusy(ctx context.Context, fn func() error) error {
	deadline := time.Now().Add(5 * time.Second)
	backoff := 5 * time.Millisecond
	for {
		err := fn()
		if err == nil {
			return nil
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

func (m *MissionMemory) writeTx(ctx context.Context, fn func(conn *sql.Conn) error) error {
	if m == nil || m.db == nil {
		return errors.New("mission memory is closed")
	}
	return m.retryBusy(ctx, func() error {
		conn, err := m.db.Conn(ctx)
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
}

func (m *MissionMemory) readTx(ctx context.Context, fn func(conn *sql.Conn) error) error {
	if m == nil || m.db == nil {
		return errors.New("mission memory is closed")
	}
	return m.retryBusy(ctx, func() error {
		conn, err := m.db.Conn(ctx)
		if err != nil {
			return err
		}
		defer conn.Close()
		if _, err := conn.ExecContext(ctx, "BEGIN;"); err != nil {
			return err
		}
		defer func() { _, _ = conn.ExecContext(context.Background(), "ROLLBACK;") }()
		return fn(conn)
	})
}

func validMissionScope(scope mission.Scope) bool {
	return validMissionToken(scope.World) && validMissionToken(scope.Character)
}

func validMissionToken(s string) bool {
	if s == "" || len(s) > 128 || strings.TrimSpace(s) != s || !utf8ValidPrintable(s) {
		return false
	}
	return true
}

func newMissionID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}

type missionPendingMove struct {
	RunID       string `json:"run_id"`
	Step        int    `json:"step"`
	Command     string `json:"command"`
	FromRoomKey string `json:"from_room_key"`
}

type missionRefusal struct {
	RoomKey   string    `json:"room_key"`
	RoomName  string    `json:"room_name"`
	Direction string    `json:"direction"`
	Reply     string    `json:"reply,omitempty"`
	At        time.Time `json:"at"`
}

type missionGoalProgress struct {
	RunID        string    `json:"run_id"`
	Goal         string    `json:"goal"`
	StartRoomKey string    `json:"start_room_key"`
	StartRoom    string    `json:"start_room"`
	StartGold    int       `json:"start_gold"`
	StartBread   int       `json:"start_bread"`
	StartedAt    time.Time `json:"started_at"`
	WaterStep    int       `json:"water_step,omitempty"`
	BreadStep    int       `json:"bread_step,omitempty"`
}

type missionScopeState struct {
	Map                  *travelMap           `json:"map,omitempty"`
	PublicSigs           map[string]string    `json:"public_sigs,omitempty"`
	RoomLastSeen         map[string]time.Time `json:"room_last_seen,omitempty"`
	LastRoomKey          string               `json:"last_room_key,omitempty"`
	LastRoomName         string               `json:"last_room_name,omitempty"`
	LastObservedAt       time.Time            `json:"last_observed_at,omitempty"`
	LastIngestKey        string               `json:"last_ingest_key,omitempty"`
	PendingMove          *missionPendingMove  `json:"pending_move,omitempty"`
	ActiveGoal           *missionGoalProgress `json:"active_goal,omitempty"`
	ConsecutiveUnchanged int                  `json:"consecutive_unchanged,omitempty"`
	LastFingerprint      string               `json:"last_fingerprint,omitempty"`
	SameActionStreak     int                  `json:"same_action_streak,omitempty"`
	LastAction           string               `json:"last_action,omitempty"`
	Refusals             []missionRefusal     `json:"refusals,omitempty"`
	Log                  []missionLogEntry    `json:"log,omitempty"`
	Way                  *missionWay          `json:"way,omitempty"`
}

func (s *missionScopeState) ensure() {
	if s.RoomLastSeen == nil {
		s.RoomLastSeen = make(map[string]time.Time)
	}
	if s.PublicSigs == nil {
		s.PublicSigs = make(map[string]string)
	}
	if s.Map == nil {
		s.Map = &travelMap{}
	}
}

func loadMissionScopeTx(ctx context.Context, conn *sql.Conn, scope mission.Scope) (*missionScopeState, error) {
	var raw string
	err := conn.QueryRowContext(ctx,
		`SELECT state_json FROM mission_memory_scopes WHERE world = ? AND character = ?`,
		scope.World, scope.Character,
	).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		st := &missionScopeState{}
		st.ensure()
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	var st missionScopeState
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return nil, err
	}
	st.ensure()
	return &st, nil
}

func saveMissionScopeTx(ctx context.Context, conn *sql.Conn, scope mission.Scope, st *missionScopeState, now time.Time) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, `
		INSERT INTO mission_memory_scopes (world, character, revision, state_json, updated_at)
		VALUES (?, ?, 1, ?, ?)
		ON CONFLICT(world, character) DO UPDATE SET
			revision = mission_memory_scopes.revision + 1,
			state_json = excluded.state_json,
			updated_at = excluded.updated_at`,
		scope.World, scope.Character, string(raw), now.UTC().Format(time.RFC3339Nano),
	)
	return err
}

func insertMissionFactTx(ctx context.Context, conn *sql.Conn, f *MissionFact) error {
	if f.ID == "" {
		f.ID = newMissionID("mf")
	}
	var expires string
	if f.ExpiresAt != nil {
		expires = f.ExpiresAt.UTC().Format(time.RFC3339Nano)
	}
	_, err := conn.ExecContext(ctx, `
		INSERT INTO mission_memory_facts (
			id, world, character, kind, room_key, room_name, subject, value,
			provenance, source_ref, observed_at, expires_at, confidence,
			superseded_by, forgotten_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		f.ID, f.Scope.World, f.Scope.Character, string(f.Kind), f.RoomKey, f.RoomName,
		f.Subject, f.Value, f.Provenance, f.SourceRef,
		f.ObservedAt.UTC().Format(time.RFC3339Nano), expires, f.Confidence,
		f.SupersededBy, "", f.CreatedAt.UTC().Format(time.RFC3339Nano), f.UpdatedAt.UTC().Format(time.RFC3339Nano),
	)
	return err
}

// recordMissionFactTx inserts a fact and supersedes any prior active fact for the
// same (scope, kind, room_key, subject). Identical re-observations update the
// verified observation time without duplicating rows.
func recordMissionFactTx(ctx context.Context, conn *sql.Conn, f *MissionFact) (*MissionFact, error) {
	var existingID, existingValue, existingObserved string
	var existingExpires sql.NullString
	err := conn.QueryRowContext(ctx, `
		SELECT id, value, observed_at, expires_at FROM mission_memory_facts
		WHERE world = ? AND character = ? AND kind = ? AND room_key = ? AND subject = ?
		  AND superseded_by = '' AND forgotten_at = ''
		ORDER BY created_at DESC LIMIT 1`,
		f.Scope.World, f.Scope.Character, string(f.Kind), f.RoomKey, f.Subject,
	).Scan(&existingID, &existingValue, &existingObserved, &existingExpires)
	if err == nil && existingValue == f.Value {
		_, err = conn.ExecContext(ctx,
			`UPDATE mission_memory_facts SET observed_at = ?, expires_at = ?, updated_at = ? WHERE id = ?`,
			f.ObservedAt.UTC().Format(time.RFC3339Nano), expiresString(f.ExpiresAt), f.UpdatedAt.UTC().Format(time.RFC3339Nano), existingID,
		)
		if err != nil {
			return nil, err
		}
		f.ID = existingID
		return f, nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err := insertMissionFactTx(ctx, conn, f); err != nil {
		return nil, err
	}
	if existingID != "" {
		if _, err := conn.ExecContext(ctx,
			`UPDATE mission_memory_facts SET superseded_by = ?, updated_at = ? WHERE id = ?`,
			f.ID, f.UpdatedAt.UTC().Format(time.RFC3339Nano), existingID,
		); err != nil {
			return nil, err
		}
	}
	return f, nil
}

func expiresString(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

type missionRowScanner interface {
	Scan(dest ...any) error
}

func scanMissionFact(rows missionRowScanner) (MissionFact, error) {
	var f MissionFact
	var kind, observed, expires, created, updated, forgotten string
	err := rows.Scan(
		&f.ID, &f.Scope.World, &f.Scope.Character, &kind, &f.RoomKey, &f.RoomName,
		&f.Subject, &f.Value, &f.Provenance, &f.SourceRef, &observed, &expires,
		&f.Confidence, &f.SupersededBy, &forgotten, &created, &updated,
	)
	if err != nil {
		return f, err
	}
	f.Kind = MissionFactKind(kind)
	f.ObservedAt, _ = time.Parse(time.RFC3339Nano, observed)
	if expires != "" {
		if t, pErr := time.Parse(time.RFC3339Nano, expires); pErr == nil {
			f.ExpiresAt = &t
		}
	}
	f.Forgotten = forgotten != ""
	f.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	f.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
	return f, nil
}

const missionFactColumns = `id, world, character, kind, room_key, room_name, subject, value,
	provenance, source_ref, observed_at, expires_at, confidence, superseded_by, forgotten_at, created_at, updated_at`

// Facts returns facts for the exact scope. Inactive facts (superseded or forgotten)
// are omitted unless includeInactive is true.
func (m *MissionMemory) Facts(ctx context.Context, scope mission.Scope, includeInactive bool) ([]MissionFact, error) {
	if !validMissionScope(scope) {
		return nil, errors.New("valid world and character scope required")
	}
	var out []MissionFact
	err := m.readTx(ctx, func(conn *sql.Conn) error {
		q := `SELECT ` + missionFactColumns + ` FROM mission_memory_facts WHERE world = ? AND character = ?`
		if !includeInactive {
			q += ` AND superseded_by = '' AND forgotten_at = ''`
		}
		q += ` ORDER BY created_at ASC, id ASC`
		rows, err := conn.QueryContext(ctx, q, scope.World, scope.Character)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			f, err := scanMissionFact(rows)
			if err != nil {
				return err
			}
			out = append(out, f)
		}
		return rows.Err()
	})
	return out, err
}

// Correct supersedes an existing active fact with an explicit user correction.
// The original record is preserved for audit and never silently rewritten.
func (m *MissionMemory) Correct(ctx context.Context, scope mission.Scope, factID, newValue, note string) (MissionFact, error) {
	if !validMissionScope(scope) || strings.TrimSpace(factID) == "" || strings.TrimSpace(newValue) == "" {
		return MissionFact{}, errors.New("scope, fact id and new value required")
	}
	if !utf8ValidPrintable(newValue) || !utf8ValidPrintable(note) {
		return MissionFact{}, errors.New("invalid correction text")
	}
	var created MissionFact
	err := m.writeTx(ctx, func(conn *sql.Conn) error {
		row := conn.QueryRowContext(ctx, `SELECT `+missionFactColumns+` FROM mission_memory_facts WHERE id = ? AND world = ? AND character = ?`, factID, scope.World, scope.Character)
		old, err := scanMissionFact(row)
		if err != nil {
			return err
		}
		if old.Forgotten {
			return errors.New("cannot correct a forgotten fact")
		}
		now := time.Now().UTC()
		old.SupersededBy = newMissionID("mf")
		correctionNote := "correction of " + old.ID
		if strings.TrimSpace(note) != "" {
			correctionNote += ": " + strings.TrimSpace(note)
		}
		nf := &MissionFact{
			ID:         old.SupersededBy,
			Scope:      scope,
			Kind:       old.Kind,
			RoomKey:    old.RoomKey,
			RoomName:   old.RoomName,
			Subject:    old.Subject,
			Value:      strings.TrimSpace(newValue),
			Provenance: MissionProvenanceCorrection,
			SourceRef:  correctionNote,
			ObservedAt: now,
			ExpiresAt:  old.ExpiresAt,
			Confidence: "user_corrected",
			CreatedAt:  now,
			UpdatedAt:  now,
		}
		if err := insertMissionFactTx(ctx, conn, nf); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx,
			`UPDATE mission_memory_facts SET superseded_by = ?, updated_at = ? WHERE id = ?`,
			nf.ID, now.Format(time.RFC3339Nano), old.ID,
		); err != nil {
			return err
		}
		created = *nf
		return nil
	})
	return created, err
}

// Forget tombstones matching facts and purges matching cached topology from the
// character's map in the same transaction. Forgotten facts stay excluded from
// retrieval, cached summaries, and dream proposals across restarts.
func (m *MissionMemory) Forget(ctx context.Context, scope mission.Scope, filter MissionForgetFilter) error {
	if !validMissionScope(scope) {
		return errors.New("valid world and character scope required")
	}
	if filter.FactID == "" && filter.RoomKey == "" && filter.Kind == "" && !filter.All {
		return errors.New("empty forget filter")
	}
	return m.writeTx(ctx, func(conn *sql.Conn) error {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		var roomKeys []string
		if filter.RoomKey != "" {
			roomKeys = append(roomKeys, filter.RoomKey)
		}
		if filter.FactID != "" {
			var rk string
			err := conn.QueryRowContext(ctx,
				`SELECT room_key FROM mission_memory_facts WHERE id = ? AND world = ? AND character = ?`,
				filter.FactID, scope.World, scope.Character,
			).Scan(&rk)
			if errors.Is(err, sql.ErrNoRows) {
				return errors.New("fact not found in scope")
			}
			if err != nil {
				return err
			}
			if rk != "" {
				roomKeys = append(roomKeys, rk)
			}
		}

		q := `UPDATE mission_memory_facts SET forgotten_at = ?, value = '', superseded_by = '', updated_at = ?
			WHERE world = ? AND character = ? AND forgotten_at = ''`
		args := []any{now, now, scope.World, scope.Character}
		if !filter.All {
			var clauses []string
			if filter.FactID != "" {
				clauses = append(clauses, `id = ?`)
				args = append(args, filter.FactID)
			}
			if filter.RoomKey != "" {
				clauses = append(clauses, `room_key = ?`)
				args = append(args, filter.RoomKey)
			}
			if filter.Kind != "" {
				clauses = append(clauses, `kind = ?`)
				args = append(args, string(filter.Kind))
			}
			q += ` AND (` + strings.Join(clauses, ` OR `) + `)`
		}
		if _, err := conn.ExecContext(ctx, q, args...); err != nil {
			return err
		}
		if filter.All || len(roomKeys) > 0 {
			st, err := loadMissionScopeTx(ctx, conn, scope)
			if err != nil {
				return err
			}
			if filter.All {
				st.Map = &travelMap{}
				st.RoomLastSeen = make(map[string]time.Time)
				st.LastRoomKey = ""
			} else {
				for _, rk := range roomKeys {
					delete(st.RoomLastSeen, rk)
					deleteRoomFromMap(st.Map, rk)
				}
			}
			if err := saveMissionScopeTx(ctx, conn, scope, st, time.Now().UTC()); err != nil {
				return err
			}
		}
		return nil
	})
}

func deleteRoomFromMap(tm *travelMap, roomKey string) {
	if tm == nil || tm.Rooms == nil {
		return
	}
	delete(tm.Rooms, roomKey)
	for _, r := range tm.Rooms {
		if r == nil {
			continue
		}
		for dir, e := range r.Edges {
			if e.To == roomKey {
				e.To = ""
				r.Edges[dir] = e
			}
		}
	}
	for i, id := range tm.Trail {
		if id == roomKey {
			tm.Trail = slices.Delete(tm.Trail, i, i+1)
			break
		}
	}
	if tm.Walk != nil {
		if tm.Walk.OriginID == roomKey {
			tm.Walk = nil
		} else {
			for i, st := range tm.Walk.Steps {
				if st.FromID == roomKey || st.ToID == roomKey {
					tm.Walk.Steps = tm.Walk.Steps[:i]
					tm.Walk.Lost = true
					break
				}
			}
		}
	}
}

// ProposeDream consolidates active facts for one completed run into a review-only
// proposal. Re-running for the same source run deduplicates and never auto-promotes.
func (m *MissionMemory) ProposeDream(ctx context.Context, scope mission.Scope, sourceRunID string) (DreamProposal, error) {
	if !validMissionScope(scope) || !validMissionToken(sourceRunID) {
		return DreamProposal{}, errors.New("valid scope and source run id required")
	}
	var prop DreamProposal
	err := m.writeTx(ctx, func(conn *sql.Conn) error {
		var existingID, raw, existingStatus string
		err := conn.QueryRowContext(ctx,
			`SELECT id, payload_json, status FROM mission_memory_dreams WHERE world = ? AND character = ? AND source_run_id = ?`,
			scope.World, scope.Character, sourceRunID,
		).Scan(&existingID, &raw, &existingStatus)
		rows, qErr := conn.QueryContext(ctx, `SELECT `+missionFactColumns+` FROM mission_memory_facts
			WHERE world = ? AND character = ? AND superseded_by = '' AND forgotten_at = ''
			ORDER BY created_at ASC`, scope.World, scope.Character)
		if qErr != nil {
			return qErr
		}
		var facts []MissionFact
		for rows.Next() {
			f, sErr := scanMissionFact(rows)
			if sErr != nil {
				rows.Close()
				return sErr
			}
			facts = append(facts, f)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(facts) == 0 {
			return errors.New("no active facts to consolidate")
		}
		if err == nil {
			if uErr := json.Unmarshal([]byte(raw), &prop); uErr != nil {
				return uErr
			}
			// Filter out any facts forgotten since the proposal was created.
			var kept []MissionFact
			for _, f := range prop.SupportedFacts {
				var forgotten string
				if qErr := conn.QueryRowContext(ctx, `SELECT forgotten_at FROM mission_memory_facts WHERE id = ?`, f.ID).Scan(&forgotten); qErr == nil && forgotten == "" {
					kept = append(kept, f)
				}
			}
			prop.SupportedFacts = kept
			if existingStatus == "rejected" {
				// A rejected proposal can be regenerated only when the permitted
				// source set changed (e.g. a source was forgotten).
				newID := newMissionID("dream")
				prop.ID = newID
				prop.Status = "proposed"
				prop.CreatedAt = time.Now().UTC()
				prop.ReviewedAt = nil
				rawBytes, _ := json.Marshal(prop)
				_, err = conn.ExecContext(ctx,
					`UPDATE mission_memory_dreams SET id = ?, payload_json = ?, status = 'proposed', created_at = ?, reviewed_at = '' WHERE id = ?`,
					newID, string(rawBytes), prop.CreatedAt.Format(time.RFC3339Nano), existingID,
				)
				return err
			}
			rawBytes, _ := json.Marshal(prop)
			_, err = conn.ExecContext(ctx, `UPDATE mission_memory_dreams SET payload_json = ? WHERE id = ?`, string(rawBytes), prop.ID)
			return err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		now := time.Now().UTC()
		prop = DreamProposal{
			ID:             newMissionID("dream"),
			Scope:          scope,
			SourceRunID:    sourceRunID,
			SupportedFacts: facts,
			CreatedAt:      now,
			Status:         "proposed",
		}
		for _, f := range facts {
			switch f.Kind {
			case MissionFactFountain:
				prop.TentativeLessons = append(prop.TentativeLessons,
					fmt.Sprintf("A fountain was observed at %s (place alias in map); recheck before relying on it after a long absence.", displayRoom(f)))
			case MissionFactBreadSource:
				prop.TentativeLessons = append(prop.TentativeLessons,
					fmt.Sprintf("Bread was verified purchasable at %s; always run list there for a fresh quote before buying.", displayRoom(f)))
			case MissionFactShopQuote:
				prop.OpenQuestions = append(prop.OpenQuestions,
					fmt.Sprintf("Is the bread price at %s still %s gold, or has it changed?", displayRoom(f), f.Value))
			}
		}
		if len(prop.OpenQuestions) == 0 {
			prop.OpenQuestions = append(prop.OpenQuestions, "Are all remembered shop quotes and exits still current on the next visit?")
		}
		rawBytes, err := json.Marshal(prop)
		if err != nil {
			return err
		}
		_, err = conn.ExecContext(ctx, `
			INSERT INTO mission_memory_dreams (id, world, character, source_run_id, payload_json, status, created_at)
			VALUES (?, ?, ?, ?, ?, 'proposed', ?)`,
			prop.ID, scope.World, scope.Character, sourceRunID, string(rawBytes), now.Format(time.RFC3339Nano),
		)
		return err
	})
	return prop, err
}

func displayRoom(f MissionFact) string {
	if f.RoomName != "" {
		return f.RoomName
	}
	return "the observed room"
}

// Dreams lists offline dream proposals for the exact scope.
func (m *MissionMemory) Dreams(ctx context.Context, scope mission.Scope) ([]DreamProposal, error) {
	if !validMissionScope(scope) {
		return nil, errors.New("valid world and character scope required")
	}
	var out []DreamProposal
	err := m.readTx(ctx, func(conn *sql.Conn) error {
		rows, err := conn.QueryContext(ctx,
			`SELECT payload_json FROM mission_memory_dreams WHERE world = ? AND character = ? ORDER BY created_at ASC`,
			scope.World, scope.Character,
		)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var p DreamProposal
			if err := json.Unmarshal([]byte(raw), &p); err != nil {
				return err
			}
			out = append(out, p)
		}
		return rows.Err()
	})
	return out, err
}

// ReviewDream approves or rejects a proposal. Only explicit approval writes
// dream_lesson facts; rejection leaves active memory untouched.
func (m *MissionMemory) ReviewDream(ctx context.Context, scope mission.Scope, proposalID string, approve bool) error {
	if !validMissionScope(scope) || strings.TrimSpace(proposalID) == "" {
		return errors.New("valid scope and proposal id required")
	}
	return m.writeTx(ctx, func(conn *sql.Conn) error {
		var raw, status string
		err := conn.QueryRowContext(ctx,
			`SELECT payload_json, status FROM mission_memory_dreams WHERE id = ? AND world = ? AND character = ?`,
			proposalID, scope.World, scope.Character,
		).Scan(&raw, &status)
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("dream proposal not found in scope")
		}
		if err != nil {
			return err
		}
		var prop DreamProposal
		if err := json.Unmarshal([]byte(raw), &prop); err != nil {
			return err
		}
		now := time.Now().UTC()
		if status == "approved" && approve {
			return nil
		}
		if status == "rejected" && !approve {
			return nil
		}
		if status != "proposed" {
			return errors.New("dream proposal already reviewed")
		}
		if !approve {
			_, err = conn.ExecContext(ctx,
				`UPDATE mission_memory_dreams SET status = 'rejected', reviewed_at = ? WHERE id = ?`,
				now.Format(time.RFC3339Nano), proposalID,
			)
			return err
		}
		for _, lesson := range prop.TentativeLessons {
			f := &MissionFact{
				ID:         newMissionID("mf"),
				Scope:      scope,
				Kind:       MissionFactDreamLesson,
				Subject:    prop.SourceRunID,
				Value:      lesson,
				Provenance: MissionProvenanceDream,
				SourceRef:  prop.ID,
				ObservedAt: now,
				Confidence: "reviewed_lesson",
				CreatedAt:  now,
				UpdatedAt:  now,
			}
			if err := insertMissionFactTx(ctx, conn, f); err != nil {
				return err
			}
		}
		_, err = conn.ExecContext(ctx,
			`UPDATE mission_memory_dreams SET status = 'approved', reviewed_at = ? WHERE id = ?`,
			now.Format(time.RFC3339Nano), proposalID,
		)
		return err
	})
}

// WarmSeed replays prior public observations through the same ingestion path as
// live play. It never reads world files, maps, hidden IDs or held-out logs.
func (m *MissionMemory) WarmSeed(ctx context.Context, scope mission.Scope, steps []MissionReplayStep) error {
	if !validMissionScope(scope) {
		return errors.New("valid world and character scope required")
	}
	if len(steps) == 0 || len(steps) > maxMissionReplaySteps {
		return fmt.Errorf("replay requires 1-%d steps", maxMissionReplaySteps)
	}
	return m.writeTx(ctx, func(conn *sql.Conn) error {
		st, err := loadMissionScopeTx(ctx, conn, scope)
		if err != nil {
			return err
		}
		prevKey := ""
		for i, step := range steps {
			if step.RoomKey == "" || step.Room == "" || step.ObservedAt.IsZero() {
				return errors.New("replay step missing room or timestamp")
			}
			if i == 0 && step.MovedFromPrev != "" {
				return errors.New("first replay step cannot have a predecessor action")
			}
			if step.MovedFromPrev != "" && step.MovedFromPrev != "list" && step.MovedFromPrev != "buy" && !isCanonicalDirection(step.MovedFromPrev) {
				return errors.New("invalid replay predecessor action")
			}
			if step.ListedPrice < 0 || step.PricePaid < 0 {
				return errors.New("negative replay price")
			}
			intent := (*ObjectiveIntent)(nil)
			if step.MovedFromPrev != "" && step.MovedFromPrev != "list" && step.MovedFromPrev != "buy" {
				intent = &ObjectiveIntent{
					Status:     IntentSent,
					Command:    NavMovePrefix + step.MovedFromPrev,
					FromRoomID: prevKey,
				}
			}
			obs := mission.Observation{
				RoomKey:  step.RoomKey,
				Room:     step.Room,
				Exits:    slices.Clone(step.Exits),
				Skin:     "empty",
				Fountain: step.Fountain,
				Price:    step.ListedPrice,
			}
			if step.BreadBought {
				obs.Bread = 1
				obs.Price = 0
			}
			_, err := st.ingestObservation(obs, step.ObservedAt, intent, true, MissionPolicyOptions{})
			if err != nil {
				return err
			}
			if step.Fountain {
				if _, err := recordMissionFactTx(ctx, conn, &MissionFact{
					Scope:      scope,
					Kind:       MissionFactFountain,
					RoomKey:    step.RoomKey,
					RoomName:   cleanMissionLabel(step.Room),
					Subject:    "fountain",
					Value:      "observed",
					Provenance: MissionProvenanceWarmSeed,
					SourceRef:  fmt.Sprintf("replay-step-%d", i+1),
					ObservedAt: step.ObservedAt,
					Confidence: "observed",
					CreatedAt:  step.ObservedAt,
					UpdatedAt:  step.ObservedAt,
				}); err != nil {
					return err
				}
			}
			if step.ListedPrice > 0 {
				exp := step.ObservedAt.Add(DefaultMissionQuoteTTL)
				if _, err := recordMissionFactTx(ctx, conn, &MissionFact{
					Scope:      scope,
					Kind:       MissionFactShopQuote,
					RoomKey:    step.RoomKey,
					RoomName:   cleanMissionLabel(step.Room),
					Subject:    "bread",
					Value:      fmt.Sprintf("%d", step.ListedPrice),
					Provenance: MissionProvenanceWarmSeed,
					SourceRef:  fmt.Sprintf("replay-step-%d", i+1),
					ObservedAt: step.ObservedAt,
					ExpiresAt:  &exp,
					Confidence: "historical_quote",
					CreatedAt:  step.ObservedAt,
					UpdatedAt:  step.ObservedAt,
				}); err != nil {
					return err
				}
				if _, err := recordMissionFactTx(ctx, conn, &MissionFact{
					Scope:      scope,
					Kind:       MissionFactBreadSource,
					RoomKey:    step.RoomKey,
					RoomName:   cleanMissionLabel(step.Room),
					Subject:    "bread",
					Value:      "observed_listing",
					Provenance: MissionProvenanceWarmSeed,
					SourceRef:  fmt.Sprintf("replay-step-%d", i+1),
					ObservedAt: step.ObservedAt,
					Confidence: "observed",
					CreatedAt:  step.ObservedAt,
					UpdatedAt:  step.ObservedAt,
				}); err != nil {
					return err
				}
			}
			if step.BreadBought {
				if _, err := recordMissionFactTx(ctx, conn, &MissionFact{
					Scope:      scope,
					Kind:       MissionFactPurchase,
					RoomKey:    step.RoomKey,
					RoomName:   cleanMissionLabel(step.Room),
					Subject:    "bread",
					Value:      fmt.Sprintf("price=%d", step.PricePaid),
					Provenance: MissionProvenanceWarmSeed,
					SourceRef:  fmt.Sprintf("replay-step-%d", i+1),
					ObservedAt: step.ObservedAt,
					Confidence: "verified_receipt",
					CreatedAt:  step.ObservedAt,
					UpdatedAt:  step.ObservedAt,
				}); err != nil {
					return err
				}
			}
			prevKey = step.RoomKey
		}
		return saveMissionScopeTx(ctx, conn, scope, st, steps[len(steps)-1].ObservedAt)
	})
}

func utf8ValidPrintable(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r == '\n' || r == '\t' {
			continue
		}
		if unicode.IsControl(r) || !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}
