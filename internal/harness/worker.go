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

// WorkerOptions configures the local SQLite background observation worker.
type WorkerOptions struct {
	Once            bool
	MinPollInterval time.Duration
	MaxPollInterval time.Duration
}

// WorkerDrainStats summarizes work completed during one drain pass.
type WorkerDrainStats struct {
	Consumed   int
	Suppressed int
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
func (s *Service) DrainBackground(ctx context.Context) (WorkerDrainStats, error) {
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
			return stats, nil
		case workerStepConsumed:
			stats.Consumed++
		case workerStepSuppressed:
			stats.Suppressed++
		}
	}
}

// RunWorker executes the local background worker loop.
// When opts.Once is true, it drains currently eligible observations and returns immediately.
// Otherwise it runs continuously until ctx is cancelled, using bounded idle waits with no hot polling.
func (s *Service) RunWorker(ctx context.Context, opts WorkerOptions) error {
	if _, err := s.ensureStore(ctx); err != nil {
		return err
	}
	if opts.Once {
		_, err := s.DrainBackground(ctx)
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
		stats, err := s.DrainBackground(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
		} else if stats.Consumed > 0 || stats.Suppressed > 0 {
			wait = minWait
		}

		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		if stats.Consumed == 0 && stats.Suppressed == 0 && wait < maxWait {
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
