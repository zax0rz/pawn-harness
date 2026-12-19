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
	dbPath                    string
	mu                        sync.Mutex
	store                     *Store
	policy                    Policy
	guard                     Guard
	fixture                   ShopFixture
	modelTimeout              time.Duration
	shopAdapter               DarkPawnsAdapter
	beforeWorkerCommit        func(ctx context.Context, conn *sql.Conn) error
	afterShopClaim            func(ctx context.Context, runID, claimID string) error
	beforeShopPurchasePending func(ctx context.Context, runID, claimID string) error
	afterShopPurchasePending  func(ctx context.Context, runID, claimID string) error
	decide                    decideFunc
}

// NewService creates a Service backed by the SQLite file at dbPath.
// If dbPath is empty, DefaultDBPath() is resolved when storage is first accessed.
func NewService(dbPath string) *Service {
	return &Service{
		dbPath:       strings.TrimSpace(dbPath),
		modelTimeout: ModelDefaultTimeout,
	}
}

func (s *Service) effectiveModelTimeout() time.Duration {
	if s.modelTimeout > 0 {
		return s.modelTimeout
	}
	return ModelDefaultTimeout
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

// ObjectiveCapabilities is the additive objectives.v1 capability block.
type ObjectiveCapabilities struct {
	Version     string   `json:"version"`
	Operations  []string `json:"operations"`
	MaxLegs     int      `json:"max_legs"`
	MaxSteps    int      `json:"max_steps"`
	MaxCommands int      `json:"max_commands"`
	ViewModes   []string `json:"view_modes"`
}

// ObjectiveOperations lists the objective operations in registration order.
func ObjectiveOperations() []string {
	return []string{
		"objective.start", "objective.attach", "objective.pause",
		"objective.resume", "objective.stop", "objective.finish",
	}
}

// NewObjectiveCapabilities builds the objectives capability block.
func NewObjectiveCapabilities() ObjectiveCapabilities {
	return ObjectiveCapabilities{
		Version:     ObjectivesVersion,
		Operations:  ObjectiveOperations(),
		MaxLegs:     MaxObjectiveLegs,
		MaxSteps:    MaxObjectiveSteps,
		MaxCommands: MaxObjectiveCommands,
		ViewModes:   []string{ViewModeCurrentLeg, ViewModeItinerary},
	}
}

// Capabilities reports capabilities, fixture name, opt-in model policy availability, and operational limits.
func (s *Service) Capabilities(_ context.Context, _ CapabilitiesRequest) (CapabilitiesResult, error) {
	policies := []string{PolicyFixture, PolicyModel}
	if geminiKey() != "" {
		policies = append(policies, PolicyGemini)
	}
	sessionOps := []string{
		"session.start",
		"session.list",
		"session.attach",
		"session.events",
		"session.pause",
		"session.resume",
		"session.stop",
		"session.shop",
	}
	objectiveOps := ObjectiveOperations()
	return CapabilitiesResult{
		SchemaVersion:     SchemaVersion,
		Fixture:           FixtureName,
		Mode:              FixtureMode,
		Deterministic:     true,
		OfflineOnly:       geminiKey() == "",
		DefaultPolicy:     PolicyFixture,
		SupportedPolicies: policies,
		ModelPolicy:       modelCapabilitiesFromEnv(s.effectiveModelTimeout()),
		Sessions: SessionCapabilities{
			Version:            SessionVersion,
			Profile:            FixtureName,
			Operations:         sessionOps,
			AllowedPolicies:    []string{PolicyFixture},
			Statuses:           []string{SessionStatusIdle, SessionStatusActive, SessionStatusPaused, SessionStatusStopped},
			DefaultListLimit:   DefaultSessionsLimit,
			MaxListLimit:       MaxSessionsPerRead,
			MaxEventsPerRead:   MaxEventsPerRead,
			MaxSessionIDLength: MaxSessionIDLength,
		},
		Background: BackgroundCapabilities{
			Version:         BackgroundVersion,
			Profile:         FixtureName,
			OptInOnly:       true,
			SessionBound:    true,
			AllowedPolicies: []string{PolicyFixture},
			MinFixtureGold:  MinBackgroundGold,
			MaxFixtureGold:  MaxBackgroundGold,
		},
		Objectives: NewObjectiveCapabilities(),
		Operations: append(
			[]string{"capabilities", "assign", "observe", "intervene", "review", "events"},
			append(append([]string{}, sessionOps...), objectiveOps...)...,
		),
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

// Assign starts a new synthetic shop run (default deterministic fixture or opt-in model policy),
// steps automatically, withholds via guard when gold is unknown, and commits run+events+idempotency atomically.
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

	policy := strings.TrimSpace(req.Policy)
	switch policy {
	case "", PolicyFixture:
		policy = PolicyFixture
	case PolicyModel, PolicyGemini:
	default:
		return RunState{}, InvalidError("policy must be 'fixture', 'model' or 'gemini'")
	}

	maxDecisions := DefaultMaxDecisions
	if req.MaxDecisions != nil {
		if *req.MaxDecisions < MinMaxDecisions || *req.MaxDecisions > MaxMaxDecisions {
			return RunState{}, InvalidError("max_decisions must be between 1 and 10")
		}
		maxDecisions = *req.MaxDecisions
	}

	sessionID := strings.TrimSpace(req.SessionID)
	if sessionID != "" && req.ExpectedSessionRevision == nil {
		return RunState{}, InvalidError("expected_session_revision is required when session_id is set")
	}
	if sessionID == "" && req.ExpectedSessionRevision != nil {
		return RunState{}, InvalidError("session_id is required when expected_session_revision is set")
	}
	var expectedSessionRev int
	if sessionID != "" {
		if len(sessionID) > MaxSessionIDLength {
			return RunState{}, InvalidError("session_id exceeds length limit")
		}
		if *req.ExpectedSessionRevision < 1 {
			return RunState{}, InvalidError("expected_session_revision must be >= 1")
		}
		expectedSessionRev = *req.ExpectedSessionRevision
		if policy != PolicyFixture {
			return RunState{}, DeniedError("session assignments only allow the deterministic fixture policy")
		}
	}

	var hasBackground bool
	var backgroundGold int
	if req.Background != nil {
		if req.Background.FixtureGold == nil {
			return RunState{}, InvalidError("background.fixture_gold is required")
		}
		if *req.Background.FixtureGold < MinBackgroundGold || *req.Background.FixtureGold > MaxBackgroundGold {
			return RunState{}, InvalidError("background.fixture_gold must be between 0 and 1000000")
		}
		if policy != PolicyFixture {
			return RunState{}, DeniedError("background execution only allows the deterministic fixture policy")
		}
		if sessionID == "" {
			return RunState{}, InvalidError("background requires a session-bound assignment")
		}
		hasBackground = true
		backgroundGold = *req.Background.FixtureGold
	}

	store, err := s.ensureStore(ctx)
	if err != nil {
		return RunState{}, err
	}

	// Preserve exact v1/S1 canonical hash when background is omitted so upgraded DB retries match.
	hashPolicy := ""
	if policy != PolicyFixture {
		hashPolicy = policy
	}
	var hashExpectedSessionRev *int
	if sessionID != "" {
		v := expectedSessionRev
		hashExpectedSessionRev = &v
	}
	var hashBackground *BackgroundConfig
	if hasBackground {
		g := backgroundGold
		hashBackground = &BackgroundConfig{FixtureGold: &g}
	}
	reqHash := hashCanonical(struct {
		Operation               string            `json:"operation"`
		CharacterID             string            `json:"character_id"`
		Objective               string            `json:"objective"`
		MaxDecisions            int               `json:"max_decisions"`
		Policy                  string            `json:"policy,omitempty"`
		SessionID               string            `json:"session_id,omitempty"`
		ExpectedSessionRevision *int              `json:"expected_session_revision,omitempty"`
		Background              *BackgroundConfig `json:"background,omitempty"`
	}{
		Operation:               "assign",
		CharacterID:             charID,
		Objective:               objective,
		MaxDecisions:            maxDecisions,
		Policy:                  hashPolicy,
		SessionID:               sessionID,
		ExpectedSessionRevision: hashExpectedSessionRev,
		Background:              hashBackground,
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
				if result.Policy == "" {
					result.Policy = PolicyFixture
				}
				return nil
			}
			return ConflictError("conflicting reuse of request_id")
		}

		var sess *sessionRecord
		if sessionID != "" {
			sess, err = getSession(ctx, conn, sessionID)
			if err != nil {
				return err
			}
			if sess == nil {
				return InvalidError("session not found")
			}
			if sess.CharacterID != charID {
				return ConflictError("character_id does not match session")
			}
			if sess.Status == SessionStatusStopped {
				return ConflictError("session is stopped")
			}
			if sess.Status != SessionStatusIdle {
				return ConflictError("session is not idle")
			}
			if err := refuseWhileObjectiveDriverLive(ctx, conn, sess.SessionID); err != nil {
				return err
			}
			if sess.Revision != expectedSessionRev {
				return ConflictError("stale expected_session_revision")
			}
			hasActiveRun, err := hasNonterminalRunForSession(ctx, conn, sessionID)
			if err != nil {
				return err
			}
			if hasActiveRun {
				return ConflictError("session already has an active run")
			}
		}

		var modelID string
		if policy != PolicyFixture {
			cfg, cfgErr := LoadPolicyConfig(policy)
			if cfgErr != nil {
				return cfgErr
			}
			modelID = cfg.ModelID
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
			Policy:       policy,
			ModelID:      modelID,
			Decisions:    0,
			MaxDecisions: maxDecisions,
			Commands:     0,
			State:        NewInitialShopState(),
		}

		assignData := map[string]any{
			"origin":        OriginSupervisor,
			"character_id":  charID,
			"objective":     objective,
			"fixture":       FixtureName,
			"policy":        policy,
			"max_decisions": maxDecisions,
		}
		if modelID != "" {
			assignData["model_id"] = modelID
		}
		if sessionID != "" {
			assignData["session_id"] = sessionID
		}
		pending := []PendingEvent{
			{
				Type:    EventRunAssigned,
				Actor:   ActorSupervisor,
				Summary: "assigned objective to character",
				Data:    assignData,
			},
		}

		var step StepResult
		if policy != PolicyFixture {
			// Unknown gold on assignment MUST skip model generation entirely.
			step = stepModelUnknownGold(&run)
		} else {
			step = stepFixture(s.policy, s.guard, s.fixture, &run)
		}
		pending = append(pending, step.Events...)

		if err := insertRunWithSession(ctx, conn, run, sessionID, now); err != nil {
			return err
		}
		if err := insertEvents(ctx, conn, run.RunID, run.Revision, 0, pending, now); err != nil {
			return err
		}

		if sessionID != "" {
			lastSessSeq, err := getLastSessionEventSeq(ctx, conn, sessionID)
			if err != nil {
				return err
			}
			newSessRev := sess.Revision + 1
			newSessStatus := SessionStatusActive
			sessPending := mirrorRunEvents(run.RunID, run.Revision, 0, pending)
			if isRunTerminal(run.Status) {
				newSessStatus = SessionStatusIdle
				sessPending = append(sessPending, pendingSessionEvent{
					RunID:   run.RunID,
					Type:    EventSessionIdle,
					Actor:   ActorHarness,
					Summary: "session returned to idle",
					Data: map[string]any{
						"previous_status": SessionStatusActive,
						"status":          SessionStatusIdle,
						"run_id":          run.RunID,
						"run_status":      run.Status,
					},
				})
			}
			if err := updateSession(ctx, conn, sessionID, newSessStatus, newSessRev, run.RunID, sess.Revision, now); err != nil {
				return err
			}
			if _, err := insertSessionEvents(ctx, conn, sessionID, newSessRev, lastSessSeq, sessPending, now); err != nil {
				return err
			}
			if hasBackground && !isRunTerminal(run.Status) {
				if err := insertBackgroundObservation(ctx, conn, backgroundObservation{
					RunID:               run.RunID,
					SessionID:           sessionID,
					ExpectedRunRevision: run.Revision,
					FixtureGold:         backgroundGold,
					Status:              backgroundStatusPending,
					CreatedAt:           now,
					UpdatedAt:           now,
				}); err != nil {
					return err
				}
			}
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

// Intervene records a supervisor gold observation, steps the configured run policy
// (deterministic fixture or model), and commits transition+events+idempotency atomically.
// For model runs, local HTTP inference runs outside any SQLite transaction so storage
// locks are not held across network I/O; optimistic revision checks inside BEGIN IMMEDIATE
// still enforce single-writer state transitions.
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

	// Phase 1: Read-only preflight to serve committed idempotent retries immediately,
	// reject invalid/stale requests before any model call, and inspect the persisted policy.
	var replayed bool
	var replayedResult RunState
	var preRun RunState
	err = store.withReadTx(ctx, func(conn *sql.Conn) error {
		existing, err := getIdempotencyRecord(ctx, conn, reqID)
		if err != nil {
			return err
		}
		if existing != nil {
			if existing.Operation == "intervene" && existing.RunID == runID && existing.RequestHash == reqHash {
				if uErr := json.Unmarshal([]byte(existing.ResponseJSON), &replayedResult); uErr != nil {
					return UnavailableError("storage unavailable")
				}
				if replayedResult.Policy == "" {
					replayedResult.Policy = PolicyFixture
				}
				replayed = true
				return nil
			}
			return ConflictError("conflicting reuse of request_id")
		}

		run, sessionID, err := getRunWithSession(ctx, conn, runID)
		if err != nil {
			return err
		}
		if run == nil {
			return InvalidError("run not found")
		}
		if sessionID != "" {
			sess, err := getSession(ctx, conn, sessionID)
			if err != nil {
				return err
			}
			if err := validateSessionForIntervene(sess, run.RunID); err != nil {
				return err
			}
		}
		if err := validateInterveneRun(run, expectedRev); err != nil {
			return err
		}
		preRun = *run
		return nil
	})
	if err != nil {
		return RunState{}, SanitizeError(err)
	}
	if replayed {
		return replayedResult, nil
	}

	if preRun.Policy != PolicyModel && preRun.Policy != PolicyGemini {
		return s.interveneFixture(ctx, store, runID, reqID, reqHash, expectedRev, goldVal)
	}

	// Validate operator model config and ensure the loaded model matches the run's pinned model_id.
	cfg, cfgErr := LoadPolicyConfig(preRun.Policy)
	if cfgErr != nil {
		return RunState{}, SanitizeError(cfgErr)
	}
	if preRun.ModelID == "" || cfg.ModelID != preRun.ModelID {
		return RunState{}, UnavailableError("configured model_id does not match run pinned model_id")
	}

	// Phase 2: Execute bounded inference outside any SQLite transaction.
	g := goldVal
	evalState := preRun.State
	evalState.GoldKnown = true
	evalState.Gold = &g
	nextStep := preRun.Decisions + 1

	var attempt ModelAttemptResult
	if preRun.Policy == PolicyGemini {
		attempt, err = invokeChoice(ctx, cfg, nextStep, evalState, s.effectiveModelTimeout(), s.decide)
	} else {
		attempt, err = InvokeLocalModel(ctx, cfg, nextStep, evalState, s.effectiveModelTimeout())
	}
	if err != nil {
		return RunState{}, SanitizeError(err)
	}

	// Phase 3: Atomically re-check idempotency and revision under BEGIN IMMEDIATE, then commit.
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
				if result.Policy == "" {
					result.Policy = PolicyFixture
				}
				return nil
			}
			return ConflictError("conflicting reuse of request_id")
		}

		run, sessionID, err := getRunWithSession(ctx, conn, runID)
		if err != nil {
			return err
		}
		if run == nil {
			return InvalidError("run not found")
		}
		if sessionID != "" {
			sess, err := getSession(ctx, conn, sessionID)
			if err != nil {
				return err
			}
			if err := validateSessionForIntervene(sess, run.RunID); err != nil {
				return err
			}
		}
		if err := validateInterveneRun(run, expectedRev); err != nil {
			return err
		}
		if run.Policy != preRun.Policy || run.ModelID != preRun.ModelID {
			return ConflictError("run policy changed concurrently")
		}

		lastSeq, err := getLastEventSeq(ctx, conn, runID)
		if err != nil {
			return err
		}

		prevRev := run.Revision
		run.Revision = prevRev + 1
		goldCopy := goldVal
		run.State.GoldKnown = true
		run.State.Gold = &goldCopy

		pending := []PendingEvent{
			{
				Type:    EventSupervisorObserved,
				Actor:   ActorSupervisor,
				Summary: "supervisor recorded observed gold",
				Data: map[string]any{
					"origin":            OriginSupervisor,
					"gold":              goldVal,
					"expected_revision": expectedRev,
				},
			},
		}

		step := stepModelWithAttempt(s.guard, s.fixture, run, attempt)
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

func (s *Service) interveneFixture(ctx context.Context, store *Store, runID, reqID, reqHash string, expectedRev, goldVal int) (RunState, error) {
	var result RunState
	err := store.withWriteTx(ctx, func(conn *sql.Conn) error {
		existing, err := getIdempotencyRecord(ctx, conn, reqID)
		if err != nil {
			return err
		}
		if existing != nil {
			if existing.Operation == "intervene" && existing.RunID == runID && existing.RequestHash == reqHash {
				if uErr := json.Unmarshal([]byte(existing.ResponseJSON), &result); uErr != nil {
					return UnavailableError("storage unavailable")
				}
				if result.Policy == "" {
					result.Policy = PolicyFixture
				}
				return nil
			}
			return ConflictError("conflicting reuse of request_id")
		}

		run, sessionID, err := getRunWithSession(ctx, conn, runID)
		if err != nil {
			return err
		}
		if run == nil {
			return InvalidError("run not found")
		}
		var sess *sessionRecord
		if sessionID != "" {
			sess, err = getSession(ctx, conn, sessionID)
			if err != nil {
				return err
			}
			if err := validateSessionForIntervene(sess, run.RunID); err != nil {
				return err
			}
		}
		if err := validateInterveneRun(run, expectedRev); err != nil {
			return err
		}

		now := time.Now().UTC().Format(time.RFC3339Nano)
		obsEvent := PendingEvent{
			Type:    EventSupervisorObserved,
			Actor:   ActorSupervisor,
			Summary: "supervisor recorded observed gold",
			Data: map[string]any{
				"origin":            OriginSupervisor,
				"gold":              goldVal,
				"expected_revision": expectedRev,
			},
		}
		if err := s.applyFixtureObservationTx(ctx, conn, run, sessionID, sess, goldVal, obsEvent, now); err != nil {
			return err
		}
		if err := markBackgroundObservationSuppressed(ctx, conn, run.RunID, "manual_intervention", now); err != nil {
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

// applyFixtureObservationTx applies one observed gold value to a fixture run,
// steps the deterministic policy/guard/fixture cycle, persists updated run/events,
// and updates the owning session (returning it to idle when the run becomes terminal)
// inside the caller's active BEGIN IMMEDIATE SQLite transaction.
func (s *Service) applyFixtureObservationTx(
	ctx context.Context,
	conn *sql.Conn,
	run *RunState,
	sessionID string,
	sess *sessionRecord,
	goldVal int,
	obsEvent PendingEvent,
	now string,
) error {
	lastSeq, err := getLastEventSeq(ctx, conn, run.RunID)
	if err != nil {
		return err
	}

	prevRev := run.Revision
	run.Revision = prevRev + 1
	g := goldVal
	run.State.GoldKnown = true
	run.State.Gold = &g

	pending := []PendingEvent{obsEvent}
	step := stepFixture(s.policy, s.guard, s.fixture, run)
	pending = append(pending, step.Events...)

	if err := updateRun(ctx, conn, *run, prevRev, now); err != nil {
		return err
	}
	if err := insertEvents(ctx, conn, run.RunID, run.Revision, lastSeq, pending, now); err != nil {
		return err
	}

	if sessionID != "" {
		lastSessSeq, err := getLastSessionEventSeq(ctx, conn, sessionID)
		if err != nil {
			return err
		}
		newSessRev := sess.Revision + 1
		newSessStatus := sess.Status
		sessPending := mirrorRunEvents(run.RunID, run.Revision, lastSeq, pending)
		if isRunTerminal(run.Status) {
			newSessStatus = SessionStatusIdle
			sessPending = append(sessPending, pendingSessionEvent{
				RunID:   run.RunID,
				Type:    EventSessionIdle,
				Actor:   ActorHarness,
				Summary: "session returned to idle",
				Data: map[string]any{
					"previous_status": sess.Status,
					"status":          SessionStatusIdle,
					"run_id":          run.RunID,
					"run_status":      run.Status,
				},
			})
		}
		if err := updateSession(ctx, conn, sessionID, newSessStatus, newSessRev, run.RunID, sess.Revision, now); err != nil {
			return err
		}
		if _, err := insertSessionEvents(ctx, conn, sessionID, newSessRev, lastSessSeq, sessPending, now); err != nil {
			return err
		}
	}
	return nil
}

func validateInterveneRun(run *RunState, expectedRev int) error {
	if run == nil {
		return InvalidError("run not found")
	}
	if run.Fixture != FixtureName {
		return ConflictError("session-bound shop runs cannot be advanced via fixture intervene")
	}
	if run.Status == StatusCancelled {
		return ConflictError("run is cancelled")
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
	return nil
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
