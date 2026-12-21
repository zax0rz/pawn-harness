package harness

import (
	"context"
	"database/sql"
	"time"
)

const (
	DefaultWorkerMinPollInterval = 25 * time.Millisecond
	DefaultWorkerMaxPollInterval = 200 * time.Millisecond
)

// WorkerOptions configures the local SQLite background observation and opt-in shop worker.
type WorkerOptions struct {
	Once            bool
	MinPollInterval time.Duration
	MaxPollInterval time.Duration
	ShopAdapter     DarkPawnsAdapter
	// Objectives opts in to driving ordered objectives. Nil leaves the worker unchanged.
	Objectives *ObjectiveWorkerConfig
}

// ObjectiveWorkerConfig wires a navigation adapter and policy into the worker.
type ObjectiveWorkerConfig struct {
	Memento bool
	// Wayfinding enables Memento 2.1, including the base map.
	Wayfinding bool
	// LocalIdentity opts in to populating opaque character-local room aliases.
	LocalIdentity bool
	Adapter       NavAdapter
	Policy        NavPolicy
	// ViewMode is ViewModeCurrentLeg (default) or ViewModeItinerary.
	ViewMode string
	// PolicyKind is recorded on every decision (see ObjectiveStepOptions.PolicyKind).
	PolicyKind string
	// MaxStepsPerDrain, when positive, caps objective steps for the lifetime of the worker process.
	MaxStepsPerDrain int
	// CharacterID, when non-empty, restricts the worker to objectives whose
	// character_id equals it. Other objectives are skipped untouched.
	CharacterID string
}

// objectiveWorkerMaxStale ends a drain pass after this many consecutive stale steps.
const objectiveWorkerMaxStale = 3

// WorkerDrainStats summarizes work completed during one drain pass.
type WorkerDrainStats struct {
	Consumed       int
	Suppressed     int
	ShopSucceeded  int
	ShopBlocked    int
	ShopUnknown    int
	ShopSuppressed int
	ObjectiveSteps int
}

func (st WorkerDrainStats) anyWork() bool {
	return st.Consumed > 0 || st.Suppressed > 0 ||
		st.ShopSucceeded > 0 || st.ShopBlocked > 0 || st.ShopUnknown > 0 || st.ShopSuppressed > 0 ||
		st.ObjectiveSteps > 0
}

type workerStepOutcome int

const (
	workerStepIdle workerStepOutcome = iota
	workerStepConsumed
	workerStepSuppressed
)

// DrainBackground processes all currently eligible pending background observations
// in FIFO order (skipping paused sessions without mutating them) and suppresses
// permanently ineligible observations (stopped sessions, stale run revisions,
// manual intervention, exhausted budgets, or ownership mismatches).
// When an opt-in DarkPawnsAdapter is configured on the Service, it also drains
// eligible queued session.shop jobs.
func (s *Service) DrainBackground(ctx context.Context) (WorkerDrainStats, error) {
	return s.drainBackgroundWithAdapter(ctx, s.getDarkPawnsAdapter())
}

func (s *Service) drainBackgroundWithAdapter(ctx context.Context, adapter DarkPawnsAdapter) (WorkerDrainStats, error) {
	store, err := s.ensureStore(ctx)
	if err != nil {
		return WorkerDrainStats{}, err
	}

	var stats WorkerDrainStats
	for {
		if ctx.Err() != nil {
			return stats, SanitizeError(ctx.Err())
		}
		outcome, err := s.processNextBackground(ctx, store)
		if err != nil {
			return stats, SanitizeError(err)
		}
		switch outcome {
		case workerStepIdle:
			goto drainShop
		case workerStepConsumed:
			stats.Consumed++
		case workerStepSuppressed:
			stats.Suppressed++
		}
	}

drainShop:
	if adapter == nil {
		return stats, nil
	}
	for {
		if ctx.Err() != nil {
			return stats, SanitizeError(ctx.Err())
		}
		outcome, err := s.processNextShopJob(ctx, store, adapter)
		if err != nil {
			return stats, SanitizeError(err)
		}
		switch outcome {
		case shopStepIdle:
			return stats, nil
		case shopStepSucceeded:
			stats.ShopSucceeded++
		case shopStepBlocked:
			stats.ShopBlocked++
		case shopStepUnknown:
			stats.ShopUnknown++
		case shopStepSuppressed:
			stats.ShopSuppressed++
		}
	}
}

// RunWorker executes the local background worker loop.
// When opts.Once is true, it drains currently eligible observations (and shop jobs when opted in)
// and returns immediately. Otherwise it runs continuously until ctx is cancelled, using bounded
// idle waits with no hot polling.
func (s *Service) RunWorker(ctx context.Context, opts WorkerOptions) error {
	if _, err := s.ensureStore(ctx); err != nil {
		// A continuous worker told to stop (SIGTERM) while still opening storage
		// is a graceful shutdown, not a storage failure.
		if !opts.Once && ctx.Err() == context.Canceled {
			return nil
		}
		return err
	}
	adapter := opts.ShopAdapter
	if adapter == nil {
		adapter = s.getDarkPawnsAdapter()
	}
	var obj *objectiveDrainer
	if opts.Objectives != nil {
		obj = &objectiveDrainer{cfg: *opts.Objectives}
	}
	drain := func() (WorkerDrainStats, error) {
		stats, err := s.drainBackgroundWithAdapter(ctx, adapter)
		if err != nil || obj == nil {
			return stats, err
		}
		n, oerr := s.drainObjectives(ctx, obj)
		stats.ObjectiveSteps = n
		return stats, oerr
	}
	if opts.Once {
		_, err := drain()
		return err
	}

	minWait := opts.MinPollInterval
	if minWait <= 0 {
		minWait = DefaultWorkerMinPollInterval
	}
	maxWait := opts.MaxPollInterval
	if maxWait <= 0 {
		maxWait = DefaultWorkerMaxPollInterval
	}
	if maxWait < minWait {
		maxWait = minWait
	}

	wait := minWait
	for {
		if ctx.Err() != nil {
			return nil
		}
		stats, err := drain()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
		} else if stats.anyWork() {
			wait = minWait
		}

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		if !stats.anyWork() && wait < maxWait {
			wait *= 2
			if wait > maxWait {
				wait = maxWait
			}
		}
	}
}

func (s *Service) processNextBackground(ctx context.Context, store *Store) (workerStepOutcome, error) {
	// Read-only pre-check avoids taking SQLite write locks while idle or paused-only.
	var hasCandidate bool
	if err := store.withReadTx(ctx, func(conn *sql.Conn) error {
		var err error
		hasCandidate, err = hasCandidateBackgroundObservation(ctx, conn)
		return err
	}); err != nil {
		return workerStepIdle, err
	}
	if !hasCandidate {
		return workerStepIdle, nil
	}

	outcome := workerStepIdle
	err := store.withWriteTx(ctx, func(conn *sql.Conn) error {
		job, err := getNextCandidateBackgroundObservation(ctx, conn)
		if err != nil {
			return err
		}
		if job == nil {
			outcome = workerStepIdle
			return nil
		}

		sess, err := getSession(ctx, conn, job.SessionID)
		if err != nil {
			return err
		}
		run, runSessionID, err := getRunWithSession(ctx, conn, job.RunID)
		if err != nil {
			return err
		}

		now := time.Now().UTC().Format(time.RFC3339Nano)

		// Skip paused sessions without mutating the pending job; resume makes it eligible again.
		if sess != nil && sess.Status == SessionStatusPaused {
			outcome = workerStepIdle
			return nil
		}

		// Recheck active session, ownership, policy, run state, revision, gold-unknown, and budget.
		if reason := backgroundSuppressionReason(job, sess, run, runSessionID); reason != "" {
			if err := markBackgroundObservationSuppressed(ctx, conn, job.RunID, reason, now); err != nil {
				return err
			}
			outcome = workerStepSuppressed
			return nil
		}

		if err := markBackgroundObservationConsumed(ctx, conn, job.RunID, now); err != nil {
			return err
		}

		obsEvent := PendingEvent{
			Type:    EventWorkerObservation,
			Actor:   ActorWorker,
			Summary: "worker recorded synthetic fixture gold observation",
			Data: map[string]any{
				"origin":            OriginWorker,
				"run_id":            run.RunID,
				"session_id":        job.SessionID,
				"gold":              job.FixtureGold,
				"expected_revision": run.Revision,
			},
		}

		if err := s.applyFixtureObservationTx(ctx, conn, run, job.SessionID, sess, job.FixtureGold, obsEvent, now); err != nil {
			return err
		}

		if s.beforeWorkerCommit != nil {
			if err := s.beforeWorkerCommit(ctx, conn); err != nil {
				return err
			}
		}

		outcome = workerStepConsumed
		return nil
	})
	if err != nil {
		return workerStepIdle, err
	}
	return outcome, nil
}

func backgroundSuppressionReason(job *backgroundObservation, sess *sessionRecord, run *RunState, runSessionID string) string {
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
	if runSessionID != job.SessionID || sess.CurrentRunID != job.RunID || run.CharacterID != sess.CharacterID {
		return "ownership_mismatch"
	}
	if run.Policy != PolicyFixture {
		return "unsupported_policy"
	}
	if isRunTerminal(run.Status) || run.Status != StatusBlocked {
		return "run_not_blocked"
	}
	if run.Revision != job.ExpectedRunRevision {
		return "run_revision_changed"
	}
	if run.State.GoldKnown {
		return "gold_already_known"
	}
	if run.Decisions >= run.MaxDecisions {
		return ReasonBudgetExhausted
	}
	return ""
}

// objectiveDrainer carries the per-process objective step budget.
type objectiveDrainer struct {
	cfg  ObjectiveWorkerConfig
	used int
}

func (d *objectiveDrainer) exhausted() bool {
	return d.cfg.MaxStepsPerDrain > 0 && d.used >= d.cfg.MaxStepsPerDrain
}

// drainObjectives runs runnable objectives one step at a time. It stops when none
// is runnable, after three consecutive stale outcomes, or when the process step
// cap is reached. It returns the number of steps taken in this pass.
func (s *Service) drainObjectives(ctx context.Context, d *objectiveDrainer) (int, error) {
	if d.cfg.Adapter == nil || d.cfg.Policy == nil {
		return 0, nil
	}
	steps, stale := 0, 0
	for !d.exhausted() {
		if ctx.Err() != nil {
			return steps, SanitizeError(ctx.Err())
		}
		id, ok, err := s.nextRunnableObjectiveFor(ctx, d.cfg.CharacterID)
		if err != nil {
			return steps, err
		}
		if !ok {
			return steps, nil
		}
		res, err := s.ObjectiveStep(ctx, id, d.cfg.Adapter, d.cfg.Policy, ObjectiveStepOptions{Memento: d.cfg.Memento, Wayfinding: d.cfg.Wayfinding, LocalIdentity: d.cfg.LocalIdentity, ViewMode: d.cfg.ViewMode, PolicyKind: d.cfg.PolicyKind})
		if err != nil {
			if ctx.Err() != nil {
				return steps, SanitizeError(ctx.Err())
			}
			if res.Outcome != StepStale {
				return steps, err
			}
		}
		if res.Outcome == StepBusy || res.Outcome == StepPaused {
			// Another driver holds the step lease, or the objective was paused
			// mid-step. Not work: end this pass and let the poll backoff space the retry.
			return steps, nil
		}
		if res.Outcome == StepStale {
			// An observation that changed nothing is not a step against the cap.
			stale++
			if retryErr := waitForFreshObservation(ctx, stale, objectiveWorkerMaxStale, err); retryErr != nil {
				return steps, retryErr
			}
			continue
		}
		steps++
		d.used++
		stale = 0
	}
	return steps, nil
}

// nextRunnableObjectiveFor is NextRunnableObjective restricted to one character
// when characterID is non-empty. Non-matching objectives are never read for update.
func (s *Service) nextRunnableObjectiveFor(ctx context.Context, characterID string) (string, bool, error) {
	if characterID == "" {
		return s.NextRunnableObjective(ctx)
	}
	store, err := s.ensureStore(ctx)
	if err != nil {
		return "", false, err
	}
	var id string
	err = store.withReadTx(ctx, func(conn *sql.Conn) error {
		rows, qerr := conn.QueryContext(ctx,
			`SELECT o.objective_id FROM objectives o JOIN sessions s ON s.session_id = o.session_id
			 WHERE o.status = 'active' AND s.status = 'active' AND o.character_id = ? ORDER BY o.id ASC LIMIT 100`, characterID)
		if qerr != nil {
			return qerr
		}
		var ids []string
		for rows.Next() {
			var oid string
			if err := rows.Scan(&oid); err != nil {
				_ = rows.Close()
				return err
			}
			ids = append(ids, oid)
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		now := time.Now().UTC()
		for _, oid := range ids {
			row, err := getObjective(ctx, conn, oid)
			if err != nil {
				return err
			}
			if row != nil && !leaseHeldByOther(row.State.Lease, "", now) {
				id = oid
				return nil
			}
		}
		return nil
	})
	if err != nil {
		return "", false, SanitizeError(err)
	}
	return id, id != "", nil
}

// Wait outside the step lease. Only retry observation, never the last move.
func waitForFreshObservation(ctx context.Context, stale, limit int, cause error) error {
	if stale >= limit {
		if cause != nil {
			return cause
		}
		return UnavailableError("objective observations remained stale")
	}
	timer := time.NewTimer(time.Duration(min(stale, 4)) * 250 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return SanitizeError(ctx.Err())
	case <-timer.C:
		return nil
	}
}
