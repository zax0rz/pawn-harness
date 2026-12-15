package harness

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"
	"time"
)

// Service implements all Pawn Harness operations shared by CLI and MCP transports.
type Service struct {
	dbPath  string
	mu      sync.Mutex
	store   *Store
	policy  Policy
	guard   Guard
	fixture ShopFixture
}

// NewService creates a Service backed by the SQLite file at dbPath.
// If dbPath is empty, DefaultDBPath() is resolved when storage is first accessed.
func NewService(dbPath string) *Service {
	return &Service{
		dbPath: strings.TrimSpace(dbPath),
	}
}

// Close closes any opened database handle.
func (s *Service) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.store == nil {
		return nil
	}
	err := s.store.Close()
	s.store = nil
	return err
}

func (s *Service) ensureStore(ctx context.Context) (*Store, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.store != nil {
		return s.store, nil
	}
	path := s.dbPath
	if path == "" {
		var err error
		path, err = DefaultDBPath()
		if err != nil {
			return nil, SanitizeError(err)
		}
	}
	st, err := OpenStore(ctx, path)
	if err != nil {
		return nil, SanitizeError(err)
	}
	s.store = st
	return s.store, nil
}

// Capabilities reports static offline capabilities, fixture name, and operational limits.
func (s *Service) Capabilities(_ context.Context, _ CapabilitiesRequest) (CapabilitiesResult, error) {
	return CapabilitiesResult{
		SchemaVersion:       SchemaVersion,
		Fixture:             FixtureName,
		Mode:                FixtureMode,
		Deterministic:       true,
		OfflineOnly:         true,
		Operations:          []string{"capabilities", "assign", "observe", "intervene", "review", "events"},
		SupportedObjectives: []string{ObjectiveBuyBread},
		Limits: Limits{
			DefaultMaxDecisions:  DefaultMaxDecisions,
			MinMaxDecisions:      MinMaxDecisions,
			MaxMaxDecisions:      MaxMaxDecisions,
			MaxEventsPerRead:     MaxEventsPerRead,
			MaxRequestIDLength:   MaxRequestIDLength,
			MaxCharacterIDLength: MaxCharacterIDLength,
		},
	}, nil
}

// Assign starts a new deterministic offline synthetic shop run, steps automatically,
// withholds via guard when gold is unknown, and commits run+events+idempotency atomically.
func (s *Service) Assign(ctx context.Context, req AssignRequest) (RunState, error) {
	reqID := strings.TrimSpace(req.RequestID)
	if reqID == "" || len(reqID) > MaxRequestIDLength {
		return RunState{}, InvalidError("request_id is required and must be within length limits")
	}
	charID := strings.TrimSpace(req.CharacterID)
	if charID == "" || len(charID) > MaxCharacterIDLength {
		return RunState{}, InvalidError("character_id is required and must be within length limits")
	}
	objective := strings.TrimSpace(req.Objective)
	if objective == "" || len(objective) > MaxObjectiveLength {
		return RunState{}, InvalidError("objective is required and must be within length limits")
	}
	if objective != ObjectiveBuyBread {
		return RunState{}, DeniedError("objective not permitted by fixture")
	}

	maxDecisions := DefaultMaxDecisions
	if req.MaxDecisions != nil {
		if *req.MaxDecisions < MinMaxDecisions || *req.MaxDecisions > MaxMaxDecisions {
			return RunState{}, InvalidError("max_decisions must be between 1 and 10")
		}
		maxDecisions = *req.MaxDecisions
	}

	store, err := s.ensureStore(ctx)
	if err != nil {
		return RunState{}, err
	}

	reqHash := hashCanonical(struct {
		Operation    string `json:"operation"`
		CharacterID  string `json:"character_id"`
		Objective    string `json:"objective"`
		MaxDecisions int    `json:"max_decisions"`
	}{
		Operation:    "assign",
		CharacterID:  charID,
		Objective:    objective,
		MaxDecisions: maxDecisions,
	})

	var result RunState
	err = store.withWriteTx(ctx, func(conn *sql.Conn) error {
		existing, err := getIdempotencyRecord(ctx, conn, reqID)
		if err != nil {
			return err
		}
		if existing != nil {
			if existing.Operation == "assign" && existing.RequestHash == reqHash {
				if uErr := json.Unmarshal([]byte(existing.ResponseJSON), &result); uErr != nil {
					return UnavailableError("storage unavailable")
				}
				return nil
			}
			return ConflictError("conflicting reuse of request_id")
		}

		runID, err := newRunID()
		if err != nil {
			return UnavailableError("storage unavailable")
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)

		run := RunState{
			RunID:        runID,
			Revision:     1,
			Status:       StatusBlocked,
			CharacterID:  charID,
			Objective:    objective,
			Fixture:      FixtureName,
			Decisions:    0,
			MaxDecisions: maxDecisions,
			Commands:     0,
			State:        NewInitialShopState(),
		}

		pending := []PendingEvent{
			{
				Type:    EventRunAssigned,
				Actor:   ActorSupervisor,
				Summary: "assigned objective to character",
				Data: map[string]any{
					"character_id":  charID,
					"objective":     objective,
					"fixture":       FixtureName,
					"max_decisions": maxDecisions,
				},
			},
		}

		step := stepFixture(s.policy, s.guard, s.fixture, &run)
		pending = append(pending, step.Events...)

		if err := insertRun(ctx, conn, run, now); err != nil {
			return err
		}
		if err := insertEvents(ctx, conn, run.RunID, run.Revision, 0, pending, now); err != nil {
			return err
		}

		respBytes, err := json.Marshal(run)
		if err != nil {
			return UnavailableError("storage unavailable")
		}
		if err := insertIdempotencyRecord(ctx, conn, idempotencyRecord{
			RequestID:    reqID,
			Operation:    "assign",
			RunID:        run.RunID,
			RequestHash:  reqHash,
			ResponseJSON: string(respBytes),
		}, now); err != nil {
			return err
		}

		result = run
		return nil
	})
	if err != nil {
		return RunState{}, SanitizeError(err)
	}
	return result, nil
}

// Observe returns the persisted current state of a run.
func (s *Service) Observe(ctx context.Context, req ObserveRequest) (RunState, error) {
	runID := strings.TrimSpace(req.RunID)
	if runID == "" || len(runID) > MaxRunIDLength {
		return RunState{}, InvalidError("run_id is required")
	}

	store, err := s.ensureStore(ctx)
	if err != nil {
		return RunState{}, err
	}

	var result RunState
	err = store.withReadTx(ctx, func(conn *sql.Conn) error {
		run, err := getRun(ctx, conn, runID)
		if err != nil {
			return err
		}
		if run == nil {
			return InvalidError("run not found")
		}
		result = *run
		return nil
	})
	if err != nil {
		return RunState{}, SanitizeError(err)
	}
	return result, nil
}

// Intervene records a supervisor gold observation, steps the deterministic fixture,
// and commits transition+events+idempotency in one atomic transaction.
func (s *Service) Intervene(ctx context.Context, req InterveneRequest) (RunState, error) {
	runID := strings.TrimSpace(req.RunID)
	if runID == "" || len(runID) > MaxRunIDLength {
		return RunState{}, InvalidError("run_id is required")
	}
	reqID := strings.TrimSpace(req.RequestID)
	if reqID == "" || len(reqID) > MaxRequestIDLength {
		return RunState{}, InvalidError("request_id is required and must be within length limits")
	}
	if req.ExpectedRevision == nil || *req.ExpectedRevision < 1 {
		return RunState{}, InvalidError("expected_revision must be >= 1")
	}
	if req.Gold == nil {
		return RunState{}, InvalidError("gold is required")
	}
	if *req.Gold < 0 {
		return RunState{}, InvalidError("gold must be non-negative")
	}

	expectedRev := *req.ExpectedRevision
	goldVal := *req.Gold

	store, err := s.ensureStore(ctx)
	if err != nil {
		return RunState{}, err
	}

	reqHash := hashCanonical(struct {
		Operation        string `json:"operation"`
		RunID            string `json:"run_id"`
		ExpectedRevision int    `json:"expected_revision"`
		Gold             int    `json:"gold"`
	}{
		Operation:        "intervene",
		RunID:            runID,
		ExpectedRevision: expectedRev,
		Gold:             goldVal,
	})

	var result RunState
	err = store.withWriteTx(ctx, func(conn *sql.Conn) error {
		existing, err := getIdempotencyRecord(ctx, conn, reqID)
		if err != nil {
			return err
		}
		if existing != nil {
			if existing.Operation == "intervene" && existing.RunID == runID && existing.RequestHash == reqHash {
				if uErr := json.Unmarshal([]byte(existing.ResponseJSON), &result); uErr != nil {
					return UnavailableError("storage unavailable")
				}
				return nil
			}
			return ConflictError("conflicting reuse of request_id")
		}

		run, err := getRun(ctx, conn, runID)
		if err != nil {
			return err
		}
		if run == nil {
			return InvalidError("run not found")
		}
		if run.Status == StatusSucceeded || run.Status == StatusExhausted {
			return ConflictError("run is already completed")
		}
		if run.Revision != expectedRev {
			return ConflictError("stale expected_revision")
		}
		if run.Decisions >= run.MaxDecisions {
			return ConflictError("decision budget exhausted")
		}

		lastSeq, err := getLastEventSeq(ctx, conn, runID)
		if err != nil {
			return err
		}

		prevRev := run.Revision
		run.Revision = prevRev + 1
		g := goldVal
		run.State.GoldKnown = true
		run.State.Gold = &g

		pending := []PendingEvent{
			{
				Type:    EventSupervisorObserved,
				Actor:   ActorSupervisor,
				Summary: "supervisor recorded observed gold",
				Data: map[string]any{
					"gold":              goldVal,
					"expected_revision": expectedRev,
				},
			},
		}

		step := stepFixture(s.policy, s.guard, s.fixture, run)
		pending = append(pending, step.Events...)

		now := time.Now().UTC().Format(time.RFC3339Nano)
		if err := updateRun(ctx, conn, *run, prevRev, now); err != nil {
			return err
		}
		if err := insertEvents(ctx, conn, run.RunID, run.Revision, lastSeq, pending, now); err != nil {
			return err
		}

		respBytes, err := json.Marshal(*run)
		if err != nil {
			return UnavailableError("storage unavailable")
		}
		if err := insertIdempotencyRecord(ctx, conn, idempotencyRecord{
			RequestID:    reqID,
			Operation:    "intervene",
			RunID:        run.RunID,
			RequestHash:  reqHash,
			ResponseJSON: string(respBytes),
		}, now); err != nil {
			return err
		}

		result = *run
		return nil
	})
	if err != nil {
		return RunState{}, SanitizeError(err)
	}
	return result, nil
}

// Review returns the current run state together with its complete ordered trace.
func (s *Service) Review(ctx context.Context, req ReviewRequest) (ReviewResult, error) {
	runID := strings.TrimSpace(req.RunID)
	if runID == "" || len(runID) > MaxRunIDLength {
		return ReviewResult{}, InvalidError("run_id is required")
	}

	store, err := s.ensureStore(ctx)
	if err != nil {
		return ReviewResult{}, err
	}

	var result ReviewResult
	err = store.withReadTx(ctx, func(conn *sql.Conn) error {
		run, err := getRun(ctx, conn, runID)
		if err != nil {
			return err
		}
		if run == nil {
			return InvalidError("run not found")
		}
		events, err := queryEvents(ctx, conn, runID, 0, 0)
		if err != nil {
			return err
		}
		result = ReviewResult{
			Run:    *run,
			Events: events,
		}
		return nil
	})
	if err != nil {
		return ReviewResult{}, SanitizeError(err)
	}
	return result, nil
}

// Events performs a durable cursor read returning events with seq strictly greater than after.
func (s *Service) Events(ctx context.Context, req EventsRequest) (EventsResult, error) {
	runID := strings.TrimSpace(req.RunID)
	if runID == "" || len(runID) > MaxRunIDLength {
		return EventsResult{}, InvalidError("run_id is required")
	}
	var after int64
	if req.After != nil {
		if *req.After < 0 {
			return EventsResult{}, InvalidError("after must be non-negative")
		}
		after = *req.After
	}
	limit := DefaultEventsLimit
	if req.Limit != nil {
		if *req.Limit < 1 || *req.Limit > MaxEventsPerRead {
			return EventsResult{}, InvalidError("limit must be between 1 and 100")
		}
		limit = *req.Limit
	}

	store, err := s.ensureStore(ctx)
	if err != nil {
		return EventsResult{}, err
	}

	var result EventsResult
	err = store.withReadTx(ctx, func(conn *sql.Conn) error {
		run, err := getRun(ctx, conn, runID)
		if err != nil {
			return err
		}
		if run == nil {
			return InvalidError("run not found")
		}
		rows, err := queryEvents(ctx, conn, runID, after, limit+1)
		if err != nil {
			return err
		}
		hasMore := false
		if len(rows) > limit {
			hasMore = true
			rows = rows[:limit]
		}
		nextCursor := after
		if len(rows) > 0 {
			nextCursor = rows[len(rows)-1].Seq
		}
		result = EventsResult{
			RunID:      runID,
			After:      after,
			NextCursor: nextCursor,
			HasMore:    hasMore,
			Events:     rows,
		}
		return nil
	})
	if err != nil {
		return EventsResult{}, SanitizeError(err)
	}
	return result, nil
}

func hashCanonical(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func newRunID() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "run_" + hex.EncodeToString(b[:]), nil
}
