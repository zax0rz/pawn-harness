package harness

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
)

const (
	defaultShopConnectTimeout  = 30 * time.Second
	defaultShopExecuteTimeout  = 90 * time.Second
	defaultShopFinalizeTimeout = 10 * time.Second
)

// DarkPawnsShopResult is the sanitized, transport-independent outcome of one
// bounded Dark Pawns bread-purchase attempt. Raw game text and raw model output
// are intentionally excluded so persistent state never stores them.
type DarkPawnsShopResult struct {
	Status           string
	Reason           string
	Price            int
	PriceKnown       bool
	GoldBefore       int
	GoldBeforeKnown  bool
	GoldAfter        int
	GoldAfterKnown   bool
	BreadBefore      int
	BreadBeforeKnown bool
	BreadAfter       int
	BreadAfterKnown  bool
	RoomBefore       int
	RoomBeforeKnown  bool
	RoomAfter        int
	RoomAfterKnown   bool
	BuySent          bool
	// ModelInvoked is explicit evidence that a model decision request was dispatched.
	// Decision accounting uses this field rather than command count, model ID, or status.
	ModelInvoked bool
	ModelID      string
	ParsedKey    string
	PromptDigest string
	ModelError   string
	Commands     []string
}

// DarkPawnsShopDecisionEvidence carries explicit, sanitized model invocation evidence
// observed before the pre-spend fence commits purchase_pending. Raw model output is
// intentionally excluded.
type DarkPawnsShopDecisionEvidence struct {
	ModelInvoked bool
	ModelID      string
	PromptDigest string
	ParsedKey    string
}

type darkPawnsPreBuyEvidenceProvider interface {
	PreBuyDecisionEvidence() DarkPawnsShopDecisionEvidence
}

// DarkPawnsSession abstracts a connected local Dark Pawns MCP player session.
type DarkPawnsSession interface {
	SetBeforeBuy(fn func() error)
	Shop(ctx context.Context) (DarkPawnsShopResult, error)
	Close() error
}

// DarkPawnsAdapter connects the persistent worker to the real internal/darkpawns
// adapter via injection at the composition root (avoiding import cycles).
type DarkPawnsAdapter interface {
	CharacterName() string
	Connect(ctx context.Context) (DarkPawnsSession, error)
}

// SetDarkPawnsAdapter configures the opt-in Dark Pawns worker adapter.
// Passing nil disables Dark Pawns shop execution.
func (s *Service) SetDarkPawnsAdapter(adapter DarkPawnsAdapter) {
	s.mu.Lock()
	s.shopAdapter = adapter
	s.mu.Unlock()
}

func (s *Service) getDarkPawnsAdapter() DarkPawnsAdapter {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.shopAdapter
}

// SessionShop queues one bounded Dark Pawns bread-purchase job for an idle session.
// It performs no inline game or model I/O and commits the queued run, job, session
// transition, event, and idempotency record inside one SQLite transaction.
func (s *Service) SessionShop(ctx context.Context, req SessionShopRequest) (SessionSnapshot, error) {
	sessionID := strings.TrimSpace(req.SessionID)
	if sessionID == "" || len(sessionID) > MaxSessionIDLength {
		return SessionSnapshot{}, InvalidError("session_id is required")
	}
	reqID := strings.TrimSpace(req.RequestID)
	if reqID == "" || len(reqID) > MaxRequestIDLength {
		return SessionSnapshot{}, InvalidError("request_id is required and must be within length limits")
	}
	if req.ExpectedRevision == nil || *req.ExpectedRevision < 1 {
		return SessionSnapshot{}, InvalidError("expected_revision must be >= 1")
	}
	expectedRev := *req.ExpectedRevision

	store, err := s.ensureStore(ctx)
	if err != nil {
		return SessionSnapshot{}, err
	}

	reqHash := hashCanonical(struct {
		Operation        string `json:"operation"`
		SessionID        string `json:"session_id"`
		ExpectedRevision int    `json:"expected_revision"`
	}{
		Operation:        "session.shop",
		SessionID:        sessionID,
		ExpectedRevision: expectedRev,
	})

	var result SessionSnapshot
	err = store.withWriteTx(ctx, func(conn *sql.Conn) error {
		existing, err := getIdempotencyRecord(ctx, conn, reqID)
		if err != nil {
			return err
		}
		if existing != nil {
			if existing.Operation == "session.shop" && existing.RunID == sessionID && existing.RequestHash == reqHash {
				if uErr := json.Unmarshal([]byte(existing.ResponseJSON), &result); uErr != nil {
					return UnavailableError("storage unavailable")
				}
				return nil
			}
			return ConflictError("conflicting reuse of request_id")
		}

		sess, err := getSession(ctx, conn, sessionID)
		if err != nil {
			return err
		}
		if sess == nil {
			return InvalidError("session not found")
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
		if sess.Revision != expectedRev {
			return ConflictError("stale expected_revision")
		}

		hasActiveRun, err := hasNonterminalRunForSession(ctx, conn, sessionID)
		if err != nil {
			return err
		}
		if hasActiveRun {
			return ConflictError("session already has an active run")
		}

		hasUncertain, err := hasUnresolvedOrUnknownShopJob(ctx, conn)
		if err != nil {
			return err
		}
		if hasUncertain {
			return ConflictError("unresolved or unknown shop attempt blocks new automatic spending")
		}

		runID, err := newRunID()
		if err != nil {
			return UnavailableError("storage unavailable")
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)

		run := RunState{
			RunID:        runID,
			Revision:     1,
			Status:       StatusQueued,
			CharacterID:  sess.CharacterID,
			Objective:    ObjectiveBuyBread,
			Fixture:      FixtureDarkPawns,
			Policy:       PolicyModel,
			Decisions:    0,
			MaxDecisions: 1,
			Commands:     0,
			Reason:       ReasonShopQueued,
			State: ShopState{
				GoldKnown:  false,
				Gold:       nil,
				Bread:      0,
				BreadPrice: 0,
			},
		}

		queuedEvent := PendingEvent{
			Type:    EventShopQueued,
			Actor:   ActorSupervisor,
			Summary: "queued bounded bread purchase for background worker",
			Data: map[string]any{
				"origin":       OriginSupervisor,
				"session_id":   sessionID,
				"run_id":       runID,
				"character_id": sess.CharacterID,
				"objective":    ObjectiveBuyBread,
				"fixture":      FixtureDarkPawns,
			},
		}

		if err := insertRunWithSession(ctx, conn, run, sessionID, now); err != nil {
			return err
		}
		if err := insertEvents(ctx, conn, run.RunID, run.Revision, 0, []PendingEvent{queuedEvent}, now); err != nil {
			return err
		}
		if err := insertShopJob(ctx, conn, shopJob{
			RunID:       run.RunID,
			SessionID:   sessionID,
			CharacterID: sess.CharacterID,
			Status:      shopJobStatusQueued,
			CreatedAt:   now,
			UpdatedAt:   now,
		}); err != nil {
			return err
		}

		lastSessSeq, err := getLastSessionEventSeq(ctx, conn, sessionID)
		if err != nil {
			return err
		}
		newSessRev := sess.Revision + 1
		if err := updateSession(ctx, conn, sessionID, SessionStatusActive, newSessRev, run.RunID, sess.Revision, now); err != nil {
			return err
		}
		sessPending := mirrorRunEvents(run.RunID, run.Revision, 0, []PendingEvent{queuedEvent})
		if _, err := insertSessionEvents(ctx, conn, sessionID, newSessRev, lastSessSeq, sessPending, now); err != nil {
			return err
		}

		updatedSess := *sess
		updatedSess.Status = SessionStatusActive
		updatedSess.Revision = newSessRev
		updatedSess.CurrentRunID = run.RunID
		updatedSess.UpdatedAt = now

		snap, err := buildSessionSnapshot(ctx, conn, updatedSess)
		if err != nil {
			return err
		}
		respBytes, err := json.Marshal(snap)
		if err != nil {
			return UnavailableError("storage unavailable")
		}
		if err := insertIdempotencyRecord(ctx, conn, idempotencyRecord{
			RequestID:    reqID,
			Operation:    "session.shop",
			RunID:        sessionID,
			RequestHash:  reqHash,
			ResponseJSON: string(respBytes),
		}, now); err != nil {
			return err
		}

		result = snap
		return nil
	})
	if err != nil {
		return SessionSnapshot{}, SanitizeError(err)
	}
	return result, nil
}

type shopStepOutcome int

const (
	shopStepIdle shopStepOutcome = iota
	shopStepSucceeded
	shopStepBlocked
	shopStepUnknown
	shopStepSuppressed
)

func (s *Service) processNextShopJob(ctx context.Context, store *Store, adapter DarkPawnsAdapter) (shopStepOutcome, error) {
	if adapter == nil {
		return shopStepIdle, nil
	}

	// Read-only pre-check avoids taking SQLite write locks when idle, paused-only, or blocked by uncertainty.
	var hasCandidate bool
	if err := store.withReadTx(ctx, func(conn *sql.Conn) error {
		var err error
		hasCandidate, err = hasCandidateShopJob(ctx, conn)
		return err
	}); err != nil {
		return shopStepIdle, err
	}
	if !hasCandidate {
		return shopStepIdle, nil
	}

	// Phase 1 (TX 1): Atomically claim at most one queued shop job if no unresolved/unknown claim exists.
	var claimedJob *shopJob
	var claimID string
	var suppressed bool
	if err := store.withWriteTx(ctx, func(conn *sql.Conn) error {
		hasUncertain, err := hasUnresolvedOrUnknownShopJob(ctx, conn)
		if err != nil {
			return err
		}
		if hasUncertain {
			return nil
		}

		job, err := getNextCandidateShopJob(ctx, conn)
		if err != nil || job == nil {
			return err
		}

		sess, err := getSession(ctx, conn, job.SessionID)
		if err != nil {
			return err
		}
		run, runSessionID, err := getRunWithSession(ctx, conn, job.RunID)
		if err != nil {
			return err
		}

		// Honor pause before claim without mutating the queued job.
		if sess != nil && sess.Status == SessionStatusPaused {
			return nil
		}

		now := time.Now().UTC().Format(time.RFC3339Nano)
		if reason := shopJobSuppressionReason(job, sess, run, runSessionID); reason != "" {
			if _, err := resolveShopJob(ctx, conn, job.RunID, shopJobStatusQueued, "", shopJobStatusCancelled, reason, false, now); err != nil {
				return err
			}
			suppressed = true
			return nil
		}

		cid, err := newClaimID()
		if err != nil {
			return UnavailableError("storage unavailable")
		}
		if err := claimShopJob(ctx, conn, job.RunID, cid, now); err != nil {
			return err
		}

		prevRunRev := run.Revision
		run.Revision = prevRunRev + 1
		run.Status = StatusClaimed
		run.Reason = ReasonShopClaimed
		if err := updateShopRun(ctx, conn, *run, prevRunRev, now); err != nil {
			return err
		}

		lastRunSeq, err := getLastEventSeq(ctx, conn, run.RunID)
		if err != nil {
			return err
		}
		claimEvent := PendingEvent{
			Type:    EventShopClaimed,
			Actor:   ActorWorker,
			Summary: "worker durably claimed bounded shop job",
			Data: map[string]any{
				"origin":       OriginWorker,
				"session_id":   job.SessionID,
				"run_id":       job.RunID,
				"claim_id":     cid,
				"character_id": job.CharacterID,
			},
		}
		if err := insertEvents(ctx, conn, run.RunID, run.Revision, lastRunSeq, []PendingEvent{claimEvent}, now); err != nil {
			return err
		}

		lastSessSeq, err := getLastSessionEventSeq(ctx, conn, job.SessionID)
		if err != nil {
			return err
		}
		newSessRev := sess.Revision + 1
		if err := updateSession(ctx, conn, job.SessionID, sess.Status, newSessRev, job.RunID, sess.Revision, now); err != nil {
			return err
		}
		sessPending := mirrorRunEvents(run.RunID, run.Revision, lastRunSeq, []PendingEvent{claimEvent})
		if _, err := insertSessionEvents(ctx, conn, job.SessionID, newSessRev, lastSessSeq, sessPending, now); err != nil {
			return err
		}

		job.Status = shopJobStatusClaimed
		job.ClaimID = cid
		claimedJob = job
		claimID = cid
		return nil
	}); err != nil {
		return shopStepIdle, err
	}

	if suppressed {
		return shopStepSuppressed, nil
	}
	if claimedJob == nil {
		return shopStepIdle, nil
	}

	// Test hook right after durable claim commit (before any network/game I/O).
	if s.afterShopClaim != nil {
		if err := s.afterShopClaim(ctx, claimedJob.RunID, claimID); err != nil {
			// Deliberately leave claim unresolved to simulate worker crash after claim.
			return shopStepIdle, err
		}
	}

	// Phase 2 (Outside SQLite TX): Pre-login character match check.
	if claimedJob.CharacterID != adapter.CharacterName() {
		if err := s.finalizeShopBlocked(store, claimedJob.RunID, claimedJob.SessionID, claimID, DarkPawnsShopResult{
			Status: StatusBlocked,
			Reason: ReasonCharacterMismatch,
		}); err != nil {
			return shopStepIdle, err
		}
		return shopStepBlocked, nil
	}

	// Check cancellation before launching child process / logging in.
	if ctx.Err() != nil {
		if err := s.finalizeShopBlocked(store, claimedJob.RunID, claimedJob.SessionID, claimID, DarkPawnsShopResult{
			Status: StatusBlocked,
			Reason: ReasonContextCancelled,
		}); err != nil {
			return shopStepIdle, err
		}
		return shopStepBlocked, nil
	}

	// Connect over real adapter (stdio child + login) outside any SQLite transaction.
	connectCtx, cancelConnect := context.WithTimeout(ctx, defaultShopConnectTimeout)
	dpSess, connErr := adapter.Connect(connectCtx)
	cancelConnect()
	if connErr != nil {
		reason := ReasonConnectFailed
		if ctx.Err() != nil {
			reason = ReasonContextCancelled
		}
		if err := s.finalizeShopBlocked(store, claimedJob.RunID, claimedJob.SessionID, claimID, DarkPawnsShopResult{
			Status: StatusBlocked,
			Reason: reason,
		}); err != nil {
			return shopStepIdle, err
		}
		return shopStepBlocked, nil
	}

	closed := false
	closeSession := func() {
		if !closed {
			closed = true
			_ = dpSess.Close()
		}
	}
	defer closeSession()

	// Phase 3 (Before-buy durable fence hook): Re-fence session active state and commit
	// shop.purchase_pending inside BEGIN IMMEDIATE before any "buy bread" can leave the harness.
	var beforeBuyReason string
	var purchasePendingCommitted bool
	var simulatedCrashAfterPending error

	dpSess.SetBeforeBuy(func() error {
		if ctx.Err() != nil {
			beforeBuyReason = ReasonContextCancelled
			return UnavailableError("request cancelled")
		}
		if s.beforeShopPurchasePending != nil {
			if err := s.beforeShopPurchasePending(ctx, claimedJob.RunID, claimID); err != nil {
				beforeBuyReason = "before_buy_hook_failed"
				return err
			}
		}

		txCtx, cancelTx := context.WithTimeout(context.Background(), defaultShopFinalizeTimeout)
		defer cancelTx()

		err := store.withWriteTx(txCtx, func(conn *sql.Conn) error {
			job, err := getShopJobByRunID(txCtx, conn, claimedJob.RunID)
			if err != nil {
				return err
			}
			if job == nil || job.Status != shopJobStatusClaimed || job.ClaimID != claimID {
				beforeBuyReason = "claim_invalid"
				return ConflictError("shop claim no longer valid")
			}

			sess, err := getSession(txCtx, conn, claimedJob.SessionID)
			if err != nil {
				return err
			}
			if sess == nil {
				beforeBuyReason = "ownership_mismatch"
				return ConflictError("session not found")
			}
			switch sess.Status {
			case SessionStatusPaused:
				beforeBuyReason = ReasonSessionPaused
				return ConflictError("session is paused")
			case SessionStatusStopped:
				beforeBuyReason = ReasonSessionStopped
				return ConflictError("session is stopped")
			case SessionStatusActive:
			default:
				beforeBuyReason = "session_not_active"
				return ConflictError("session is not active")
			}
			if sess.CurrentRunID != claimedJob.RunID {
				beforeBuyReason = "ownership_mismatch"
				return ConflictError("session run ownership mismatch")
			}
			if ctx.Err() != nil {
				beforeBuyReason = ReasonContextCancelled
				return UnavailableError("request cancelled")
			}

			run, err := getRun(txCtx, conn, claimedJob.RunID)
			if err != nil {
				return err
			}
			if run == nil {
				beforeBuyReason = "ownership_mismatch"
				return ConflictError("run not found")
			}

			now := time.Now().UTC().Format(time.RFC3339Nano)
			if err := markShopJobPurchasePending(txCtx, conn, claimedJob.RunID, claimID, now); err != nil {
				beforeBuyReason = "claim_invalid"
				return err
			}

			var preBuyEv DarkPawnsShopDecisionEvidence
			if evProvider, ok := dpSess.(darkPawnsPreBuyEvidenceProvider); ok {
				preBuyEv = evProvider.PreBuyDecisionEvidence()
			}
			prevRunRev := run.Revision
			run.Revision = prevRunRev + 1
			run.Status = StatusPurchasePending
			run.Reason = ReasonPurchasePending
			if preBuyEv.ModelInvoked {
				run.Decisions = 1
			}
			if modelID := sanitizeModelID(preBuyEv.ModelID); modelID != "" {
				run.ModelID = modelID
			}
			if err := updateShopRun(txCtx, conn, *run, prevRunRev, now); err != nil {
				return err
			}

			lastRunSeq, err := getLastEventSeq(txCtx, conn, run.RunID)
			if err != nil {
				return err
			}
			pendingData := map[string]any{
				"origin":        OriginWorker,
				"session_id":    claimedJob.SessionID,
				"run_id":        claimedJob.RunID,
				"claim_id":      claimID,
				"model_invoked": preBuyEv.ModelInvoked,
			}
			if modelID := sanitizeModelID(preBuyEv.ModelID); modelID != "" {
				pendingData["model_id"] = modelID
			}
			if key := sanitizeParsedKey(preBuyEv.ParsedKey); key != "" {
				pendingData["parsed_key"] = key
			}
			if digest := sanitizePromptDigest(preBuyEv.PromptDigest); digest != "" {
				pendingData["prompt_digest"] = digest
			}
			pendingEvent := PendingEvent{
				Type:    EventShopPurchasePending,
				Actor:   ActorWorker,
				Summary: "fenced active session and recorded purchase_pending before buy",
				Data:    pendingData,
			}
			if err := insertEvents(txCtx, conn, run.RunID, run.Revision, lastRunSeq, []PendingEvent{pendingEvent}, now); err != nil {
				return err
			}

			lastSessSeq, err := getLastSessionEventSeq(txCtx, conn, claimedJob.SessionID)
			if err != nil {
				return err
			}
			newSessRev := sess.Revision + 1
			if err := updateSession(txCtx, conn, claimedJob.SessionID, sess.Status, newSessRev, claimedJob.RunID, sess.Revision, now); err != nil {
				return err
			}
			sessPending := mirrorRunEvents(run.RunID, run.Revision, lastRunSeq, []PendingEvent{pendingEvent})
			if _, err := insertSessionEvents(txCtx, conn, claimedJob.SessionID, newSessRev, lastSessSeq, sessPending, now); err != nil {
				return err
			}
			return nil
		})
		if err != nil {
			if beforeBuyReason == "" {
				beforeBuyReason = "before_buy_hook_failed"
			}
			return err
		}

		purchasePendingCommitted = true
		if s.afterShopPurchasePending != nil {
			if err := s.afterShopPurchasePending(ctx, claimedJob.RunID, claimID); err != nil {
				simulatedCrashAfterPending = err
				return err
			}
		}
		return nil
	})

	// Execute one bounded Shop attempt outside any SQLite transaction.
	shopCtx, cancelShop := context.WithTimeout(ctx, defaultShopExecuteTimeout)
	res, shopErr := dpSess.Shop(shopCtx)
	cancelShop()

	// Always shut down the child MCP process promptly before finalizing DB state
	// so callers observing terminal state never race with child teardown.
	closeSession()

	// If a test hook simulated a crash right after purchase_pending committed,
	// leave the job in purchase_pending without finalizing so crash recovery can be verified.
	if simulatedCrashAfterPending != nil {
		return shopStepIdle, simulatedCrashAfterPending
	}

	// Phase 4 (TX 3): Durably record definitive no-spend, verified receipt, or uncertain outcome.
	if !purchasePendingCommitted && !res.BuySent {
		if beforeBuyReason != "" {
			res.Reason = beforeBuyReason
		} else if res.Reason == "" && ctx.Err() != nil {
			res.Reason = ReasonContextCancelled
		}
		if err := s.finalizeShopBlocked(store, claimedJob.RunID, claimedJob.SessionID, claimID, res); err != nil {
			return shopStepIdle, err
		}
		return shopStepBlocked, nil
	}

	if purchasePendingCommitted && shopErr == nil && res.Status == StatusSucceeded && res.BuySent && isVerifiedShopReceipt(res) {
		applied, err := s.finalizeShopSucceeded(store, claimedJob.RunID, claimedJob.SessionID, claimID, res)
		if err != nil {
			return shopStepIdle, err
		}
		if !applied {
			return shopStepUnknown, nil
		}
		return shopStepSucceeded, nil
	}

	if err := s.finalizeShopUnknown(store, claimedJob.RunID, claimedJob.SessionID, claimID, res, purchasePendingCommitted); err != nil {
		return shopStepIdle, err
	}
	return shopStepUnknown, nil
}

func (s *Service) finalizeShopBlocked(store *Store, runID, sessionID, claimID string, res DarkPawnsShopResult) error {
	txCtx, cancel := context.WithTimeout(context.Background(), defaultShopFinalizeTimeout)
	defer cancel()

	reason := sanitizeShopReason(res.Reason, "protocol_error")
	return store.withWriteTx(txCtx, func(conn *sql.Conn) error {
		job, err := getShopJobByRunID(txCtx, conn, runID)
		if err != nil || job == nil {
			return err
		}
		if job.Status != shopJobStatusClaimed || job.ClaimID != claimID {
			return nil
		}
		sess, err := getSession(txCtx, conn, sessionID)
		if err != nil || sess == nil {
			return err
		}
		run, err := getRun(txCtx, conn, runID)
		if err != nil || run == nil {
			return err
		}

		now := time.Now().UTC().Format(time.RFC3339Nano)
		ok, err := resolveShopJob(txCtx, conn, runID, shopJobStatusClaimed, claimID, shopJobStatusBlocked, reason, false, now)
		if err != nil || !ok {
			return err
		}

		prevRunRev := run.Revision
		run.Revision = prevRunRev + 1
		run.Status = StatusBlocked
		run.Reason = reason
		run.Commands = 0
		run.Decisions = shopDecisionCount(res.ModelInvoked)
		if modelID := sanitizeModelID(res.ModelID); modelID != "" {
			run.ModelID = modelID
		}
		if res.PriceKnown && res.Price >= 0 {
			run.State.BreadPrice = res.Price
		}
		if res.GoldBeforeKnown && res.GoldBefore >= 0 {
			g := res.GoldBefore
			run.State.GoldKnown = true
			run.State.Gold = &g
		}
		if res.BreadBeforeKnown && res.BreadBefore >= 0 {
			if res.BreadBefore > 1 {
				run.State.Bread = 1
			} else {
				run.State.Bread = res.BreadBefore
			}
		}

		if err := updateShopRun(txCtx, conn, *run, prevRunRev, now); err != nil {
			return err
		}

		evData := buildSanitizedShopEventData(sessionID, runID, claimID, StatusBlocked, reason, false, res)
		ev := PendingEvent{
			Type:    EventShopBlocked,
			Actor:   ActorWorker,
			Summary: "bounded shop blocked without spend: " + reason,
			Data:    evData,
		}
		lastRunSeq, err := getLastEventSeq(txCtx, conn, runID)
		if err != nil {
			return err
		}
		if err := insertEvents(txCtx, conn, runID, run.Revision, lastRunSeq, []PendingEvent{ev}, now); err != nil {
			return err
		}

		lastSessSeq, err := getLastSessionEventSeq(txCtx, conn, sessionID)
		if err != nil {
			return err
		}
		newSessRev := sess.Revision + 1
		newSessStatus := sess.Status
		sessPending := mirrorRunEvents(runID, run.Revision, lastRunSeq, []PendingEvent{ev})
		if sess.Status == SessionStatusActive || sess.Status == SessionStatusPaused {
			newSessStatus = SessionStatusIdle
			sessPending = append(sessPending, pendingSessionEvent{
				RunID:   runID,
				Type:    EventSessionIdle,
				Actor:   ActorHarness,
				Summary: "session returned to idle",
				Data: map[string]any{
					"previous_status": sess.Status,
					"status":          SessionStatusIdle,
					"run_id":          runID,
					"run_status":      StatusBlocked,
				},
			})
		}
		if err := updateSession(txCtx, conn, sessionID, newSessStatus, newSessRev, runID, sess.Revision, now); err != nil {
			return err
		}
		if _, err := insertSessionEvents(txCtx, conn, sessionID, newSessRev, lastSessSeq, sessPending, now); err != nil {
			return err
		}
		return nil
	})
}

func (s *Service) finalizeShopSucceeded(store *Store, runID, sessionID, claimID string, res DarkPawnsShopResult) (bool, error) {
	txCtx, cancel := context.WithTimeout(context.Background(), defaultShopFinalizeTimeout)
	defer cancel()

	applied := false
	err := store.withWriteTx(txCtx, func(conn *sql.Conn) error {
		job, err := getShopJobByRunID(txCtx, conn, runID)
		if err != nil || job == nil {
			return err
		}
		// If manual stop already finalized this purchase_pending job as unknown, preserve uncertainty.
		if job.Status != shopJobStatusPurchasePending || job.ClaimID != claimID {
			return nil
		}
		sess, err := getSession(txCtx, conn, sessionID)
		if err != nil || sess == nil {
			return err
		}
		run, err := getRun(txCtx, conn, runID)
		if err != nil || run == nil {
			return err
		}

		now := time.Now().UTC().Format(time.RFC3339Nano)
		ok, err := resolveShopJob(txCtx, conn, runID, shopJobStatusPurchasePending, claimID, shopJobStatusSucceeded, ReasonObjectiveCompleted, true, now)
		if err != nil || !ok {
			return err
		}

		prevRunRev := run.Revision
		goldAfter := res.GoldAfter
		modelInvoked := res.ModelInvoked || run.Decisions > 0
		run.Revision = prevRunRev + 1
		run.Status = StatusSucceeded
		run.Reason = ReasonObjectiveCompleted
		run.Decisions = shopDecisionCount(modelInvoked)
		run.Commands = 1
		if modelID := sanitizeModelID(res.ModelID); modelID != "" {
			run.ModelID = modelID
		}
		run.State = ShopState{
			GoldKnown:  true,
			Gold:       &goldAfter,
			Bread:      1,
			BreadPrice: res.Price,
		}
		if err := updateShopRun(txCtx, conn, *run, prevRunRev, now); err != nil {
			return err
		}

		evRes := res
		evRes.ModelInvoked = modelInvoked
		evData := buildSanitizedShopEventData(sessionID, runID, claimID, StatusSucceeded, ReasonObjectiveCompleted, true, evRes)
		evData["purchases"] = 1
		ev := PendingEvent{
			Type:    EventShopSucceeded,
			Actor:   ActorWorker,
			Summary: "verified one bread purchase receipt",
			Data:    evData,
		}
		lastRunSeq, err := getLastEventSeq(txCtx, conn, runID)
		if err != nil {
			return err
		}
		if err := insertEvents(txCtx, conn, runID, run.Revision, lastRunSeq, []PendingEvent{ev}, now); err != nil {
			return err
		}

		lastSessSeq, err := getLastSessionEventSeq(txCtx, conn, sessionID)
		if err != nil {
			return err
		}
		newSessRev := sess.Revision + 1
		newSessStatus := sess.Status
		sessPending := mirrorRunEvents(runID, run.Revision, lastRunSeq, []PendingEvent{ev})
		if sess.Status != SessionStatusStopped {
			newSessStatus = SessionStatusIdle
			sessPending = append(sessPending, pendingSessionEvent{
				RunID:   runID,
				Type:    EventSessionIdle,
				Actor:   ActorHarness,
				Summary: "session returned to idle",
				Data: map[string]any{
					"previous_status": sess.Status,
					"status":          SessionStatusIdle,
					"run_id":          runID,
					"run_status":      StatusSucceeded,
				},
			})
		}
		if err := updateSession(txCtx, conn, sessionID, newSessStatus, newSessRev, runID, sess.Revision, now); err != nil {
			return err
		}
		if _, err := insertSessionEvents(txCtx, conn, sessionID, newSessRev, lastSessSeq, sessPending, now); err != nil {
			return err
		}
		applied = true
		return nil
	})
	return applied, err
}

func (s *Service) finalizeShopUnknown(store *Store, runID, sessionID, claimID string, res DarkPawnsShopResult, purchasePendingCommitted bool) error {
	txCtx, cancel := context.WithTimeout(context.Background(), defaultShopFinalizeTimeout)
	defer cancel()

	reason := sanitizeShopReason(res.Reason, ReasonBuyOutcomeUnknown)
	return store.withWriteTx(txCtx, func(conn *sql.Conn) error {
		job, err := getShopJobByRunID(txCtx, conn, runID)
		if err != nil || job == nil {
			return err
		}
		if (job.Status != shopJobStatusPurchasePending && job.Status != shopJobStatusClaimed) || job.ClaimID != claimID {
			return nil
		}
		sess, err := getSession(txCtx, conn, sessionID)
		if err != nil || sess == nil {
			return err
		}
		run, err := getRun(txCtx, conn, runID)
		if err != nil || run == nil {
			return err
		}

		now := time.Now().UTC().Format(time.RFC3339Nano)
		buySent := res.BuySent || purchasePendingCommitted
		ok, err := resolveShopJob(txCtx, conn, runID, job.Status, claimID, shopJobStatusUnknown, reason, buySent, now)
		if err != nil || !ok {
			return err
		}

		prevRunRev := run.Revision
		modelInvoked := res.ModelInvoked || run.Decisions > 0
		run.Revision = prevRunRev + 1
		run.Status = StatusUnknown
		run.Reason = reason
		run.Decisions = shopDecisionCount(modelInvoked)
		if res.BuySent {
			run.Commands = 1
		}
		if modelID := sanitizeModelID(res.ModelID); modelID != "" {
			run.ModelID = modelID
		}
		if res.PriceKnown && res.Price >= 0 {
			run.State.BreadPrice = res.Price
		}
		if res.GoldBeforeKnown && res.GoldBefore >= 0 {
			g := res.GoldBefore
			run.State.GoldKnown = true
			run.State.Gold = &g
		}
		// Never fabricate a confirmed bread purchase on an uncertain outcome.
		run.State.Bread = 0

		if err := updateShopRun(txCtx, conn, *run, prevRunRev, now); err != nil {
			return err
		}

		evRes := res
		evRes.ModelInvoked = modelInvoked
		evData := buildSanitizedShopEventData(sessionID, runID, claimID, StatusUnknown, reason, buySent, evRes)
		evData["purchase_pending"] = purchasePendingCommitted
		ev := PendingEvent{
			Type:    EventShopUnknown,
			Actor:   ActorWorker,
			Summary: "shop outcome uncertain after purchase reservation: " + reason,
			Data:    evData,
		}
		lastRunSeq, err := getLastEventSeq(txCtx, conn, runID)
		if err != nil {
			return err
		}
		if err := insertEvents(txCtx, conn, runID, run.Revision, lastRunSeq, []PendingEvent{ev}, now); err != nil {
			return err
		}

		lastSessSeq, err := getLastSessionEventSeq(txCtx, conn, sessionID)
		if err != nil {
			return err
		}
		newSessRev := sess.Revision + 1
		sessPending := mirrorRunEvents(runID, run.Revision, lastRunSeq, []PendingEvent{ev})
		// Uncertainty must NOT return the session to idle.
		if err := updateSession(txCtx, conn, sessionID, sess.Status, newSessRev, runID, sess.Revision, now); err != nil {
			return err
		}
		if _, err := insertSessionEvents(txCtx, conn, sessionID, newSessRev, lastSessSeq, sessPending, now); err != nil {
			return err
		}
		return nil
	})
}

func shopJobSuppressionReason(job *shopJob, sess *sessionRecord, run *RunState, runSessionID string) string {
	if sess == nil {
		return "session_not_found"
	}
	if sess.Status == SessionStatusStopped {
		return ReasonSessionStopped
	}
	if sess.Status != SessionStatusActive {
		return "session_not_active"
	}
	if run == nil {
		return "run_not_found"
	}
	if runSessionID != job.SessionID || sess.CurrentRunID != job.RunID || run.CharacterID != sess.CharacterID || job.CharacterID != sess.CharacterID {
		return "ownership_mismatch"
	}
	if run.Fixture != FixtureDarkPawns {
		return "unsupported_fixture"
	}
	if run.Status != StatusQueued {
		return "run_not_queued"
	}
	return ""
}

func isVerifiedShopReceipt(res DarkPawnsShopResult) bool {
	if !res.PriceKnown || res.Price < 0 {
		return false
	}
	if !res.GoldBeforeKnown || !res.GoldAfterKnown || res.GoldBefore < 0 || res.GoldAfter < 0 {
		return false
	}
	if !res.BreadBeforeKnown || !res.BreadAfterKnown {
		return false
	}
	if res.BreadBefore != 0 || res.BreadAfter != 1 {
		return false
	}
	if res.GoldAfter != res.GoldBefore-res.Price {
		return false
	}
	return true
}

func shopDecisionCount(modelInvoked bool) int {
	if modelInvoked {
		return 1
	}
	return 0
}

func buildSanitizedShopEventData(sessionID, runID, claimID, status, reason string, buySent bool, res DarkPawnsShopResult) map[string]any {
	data := map[string]any{
		"origin":        OriginWorker,
		"session_id":    sessionID,
		"run_id":        runID,
		"claim_id":      claimID,
		"status":        status,
		"reason":        reason,
		"buy_sent":      buySent,
		"model_invoked": res.ModelInvoked,
	}
	if res.PriceKnown && res.Price >= 0 {
		data["price"] = res.Price
	}
	if res.GoldBeforeKnown && res.GoldBefore >= 0 {
		data["gold_before"] = res.GoldBefore
	}
	if res.GoldAfterKnown && res.GoldAfter >= 0 {
		data["gold_after"] = res.GoldAfter
	}
	if res.BreadBeforeKnown && res.BreadBefore >= 0 {
		data["bread_before"] = res.BreadBefore
	}
	if res.BreadAfterKnown && res.BreadAfter >= 0 {
		data["bread_after"] = res.BreadAfter
	}
	if res.RoomBeforeKnown {
		data["room_before"] = res.RoomBefore
	}
	if res.RoomAfterKnown {
		data["room_after"] = res.RoomAfter
	}
	if modelID := sanitizeModelID(res.ModelID); modelID != "" {
		data["model_id"] = modelID
	}
	if key := sanitizeParsedKey(res.ParsedKey); key != "" {
		data["parsed_key"] = key
	}
	if digest := sanitizePromptDigest(res.PromptDigest); digest != "" {
		data["prompt_digest"] = digest
	}
	if modelErr := sanitizeModelError(res.ModelError); modelErr != "" {
		data["model_error"] = modelErr
	}
	if cmds := sanitizeShopCommands(res.Commands); len(cmds) > 0 {
		data["commands"] = cmds
	}
	return data
}

var allowedShopReasons = map[string]bool{
	ReasonObjectiveCompleted:         true,
	ReasonUnknownGold:                true,
	ReasonInsufficientGold:           true,
	ReasonDuplicateBuyPrevented:      true,
	ReasonModelNonBuyAction:          true,
	ReasonModelInvalidOutput:         true,
	ReasonModelProviderError:         true,
	ReasonShopQueued:                 true,
	ReasonShopClaimed:                true,
	ReasonPurchasePending:            true,
	ReasonCharacterMismatch:          true,
	ReasonConnectFailed:              true,
	ReasonSessionPaused:              true,
	ReasonSessionStopped:             true,
	ReasonSessionStoppedInFlight:     true,
	ReasonSessionStoppedAfterPending: true,
	ReasonBuyOutcomeUnknown:          true,
	ReasonContextCancelled:           true,
	"session_closed":                 true,
	"duplicate_shop_invocation":      true,
	"before_buy_hook_missing":        true,
	"before_buy_hook_failed":         true,
	"model_config_unavailable":       true,
	"protocol_error":                 true,
	"disconnected":                   true,
	"missing_prompt":                 true,
	"non_increasing_seq":             true,
	"gmcp_disabled":                  true,
	"incomplete_gmcp_state":          true,
	"stale_gmcp_state":               true,
	"room_changed":                   true,
	"shop_item_not_found":            true,
	"shop_list_ambiguous":            true,
	"shop_list_malformed":            true,
	"receipt_unconfirmed":            true,
	"missing_receipt_text":           true,
	"claim_invalid":                  true,
	"ownership_mismatch":             true,
	"session_not_active":             true,
}

func sanitizeShopReason(reason, fallback string) string {
	if allowedShopReasons[reason] {
		return reason
	}
	return fallback
}

var allowedShopCommands = map[string]bool{
	"look":      true,
	"list":      true,
	"buy bread": true,
	"inventory": true,
	"score":     true,
}

func sanitizeShopCommands(cmds []string) []string {
	if len(cmds) == 0 {
		return nil
	}
	out := make([]string, 0, len(cmds))
	for _, c := range cmds {
		if allowedShopCommands[c] {
			out = append(out, c)
		}
	}
	return out
}

func sanitizeParsedKey(key string) string {
	switch key {
	case ModelActionBuyBread, ModelActionInventory, ModelActionLook, ModelActionWait:
		return key
	default:
		return ""
	}
}

func sanitizeModelError(code string) string {
	switch code {
	case ModelErrInvalidOutput,
		ModelErrProviderTimeout,
		ModelErrProviderRedirect,
		ModelErrProviderUnreachable,
		ModelErrProviderHTTPError,
		ModelErrProviderTooLarge,
		ModelErrProviderInvalidReply,
		ModelErrProviderModelMismatch,
		ModelErrProviderIncomplete:
		return code
	default:
		return ""
	}
}

func sanitizeModelID(id string) string {
	if isValidModelID(id) {
		return id
	}
	return ""
}

func sanitizePromptDigest(digest string) string {
	hexPart := strings.TrimPrefix(digest, "sha256:")
	if len(hexPart) != 64 {
		return ""
	}
	for i := 0; i < len(hexPart); i++ {
		c := hexPart[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return ""
		}
	}
	return digest
}

func newClaimID() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "clm_" + hex.EncodeToString(b[:]), nil
}
