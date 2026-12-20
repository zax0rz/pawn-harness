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

// SessionStart creates a new local durable session for a character in the idle state.
// Only one open (non-stopped) session per character is permitted.
func (s *Service) SessionStart(ctx context.Context, req SessionStartRequest) (SessionSnapshot, error) {
	reqID := strings.TrimSpace(req.RequestID)
	if reqID == "" || len(reqID) > MaxRequestIDLength {
		return SessionSnapshot{}, InvalidError("request_id is required and must be within length limits")
	}
	charID := strings.TrimSpace(req.CharacterID)
	if charID == "" || len(charID) > MaxCharacterIDLength {
		return SessionSnapshot{}, InvalidError("character_id is required and must be within length limits")
	}

	store, err := s.ensureStore(ctx)
	if err != nil {
		return SessionSnapshot{}, err
	}

	reqHash := hashCanonical(struct {
		Operation   string `json:"operation"`
		CharacterID string `json:"character_id"`
	}{
		Operation:   "session.start",
		CharacterID: charID,
	})

	var result SessionSnapshot
	err = store.withWriteTx(ctx, func(conn *sql.Conn) error {
		existing, err := getIdempotencyRecord(ctx, conn, reqID)
		if err != nil {
			return err
		}
		if existing != nil {
			if existing.Operation == "session.start" && existing.RequestHash == reqHash {
				if uErr := json.Unmarshal([]byte(existing.ResponseJSON), &result); uErr != nil {
					return UnavailableError("storage unavailable")
				}
				return nil
			}
			return ConflictError("conflicting reuse of request_id")
		}

		hasOpen, err := hasOpenSessionForCharacter(ctx, conn, charID)
		if err != nil {
			return err
		}
		if hasOpen {
			return ConflictError("character already has an open session")
		}

		sessionID, err := newSessionID()
		if err != nil {
			return UnavailableError("storage unavailable")
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)

		rec := sessionRecord{
			SessionID:    sessionID,
			CharacterID:  charID,
			Status:       SessionStatusIdle,
			Revision:     1,
			CurrentRunID: "",
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		if err := insertSession(ctx, conn, rec); err != nil {
			return err
		}

		cursor, err := insertSessionEvents(ctx, conn, sessionID, rec.Revision, 0, []pendingSessionEvent{
			{
				Type:    EventSessionStarted,
				Actor:   ActorSupervisor,
				Summary: "session started",
				Data: map[string]any{
					"origin":       OriginSupervisor,
					"character_id": charID,
					"status":       SessionStatusIdle,
					"profile":      FixtureName,
				},
			},
		}, now)
		if err != nil {
			return err
		}

		snap := SessionSnapshot{
			SessionID:   sessionID,
			CharacterID: charID,
			Status:      SessionStatusIdle,
			Revision:    1,
			Cursor:      cursor,
		}

		respBytes, err := json.Marshal(snap)
		if err != nil {
			return UnavailableError("storage unavailable")
		}
		if err := insertIdempotencyRecord(ctx, conn, idempotencyRecord{
			RequestID:    reqID,
			Operation:    "session.start",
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

// SessionList returns persisted sessions (including stopped) with bounded cursor pagination.
func (s *Service) SessionList(ctx context.Context, req SessionListRequest) (SessionListResult, error) {
	var after int64
	if req.After != nil {
		if *req.After < 0 {
			return SessionListResult{}, InvalidError("after must be non-negative")
		}
		after = *req.After
	}
	limit := DefaultSessionsLimit
	if req.Limit != nil {
		if *req.Limit < 1 || *req.Limit > MaxSessionsPerRead {
			return SessionListResult{}, InvalidError("limit must be between 1 and 100")
		}
		limit = *req.Limit
	}

	store, err := s.ensureStore(ctx)
	if err != nil {
		return SessionListResult{}, err
	}

	var result SessionListResult
	err = store.withReadTx(ctx, func(conn *sql.Conn) error {
		recs, err := listSessions(ctx, conn, after, limit+1)
		if err != nil {
			return err
		}
		hasMore := false
		if len(recs) > limit {
			hasMore = true
			recs = recs[:limit]
		}
		snapshots := make([]SessionSnapshot, 0, len(recs))
		nextCursor := after
		for _, rec := range recs {
			snap, err := buildSessionSnapshot(ctx, conn, rec)
			if err != nil {
				return err
			}
			snapshots = append(snapshots, snap)
			nextCursor = rec.ID
		}
		result = SessionListResult{
			After:      after,
			NextCursor: nextCursor,
			HasMore:    hasMore,
			Sessions:   snapshots,
		}
		return nil
	})
	if err != nil {
		return SessionListResult{}, SanitizeError(err)
	}
	return result, nil
}

// SessionAttach returns a consistent snapshot of an existing session (including stopped sessions).
func (s *Service) SessionAttach(ctx context.Context, req SessionAttachRequest) (SessionSnapshot, error) {
	sessionID := strings.TrimSpace(req.SessionID)
	if sessionID == "" || len(sessionID) > MaxSessionIDLength {
		return SessionSnapshot{}, InvalidError("session_id is required")
	}

	store, err := s.ensureStore(ctx)
	if err != nil {
		return SessionSnapshot{}, err
	}

	var result SessionSnapshot
	err = store.withReadTx(ctx, func(conn *sql.Conn) error {
		rec, err := getSession(ctx, conn, sessionID)
		if err != nil {
			return err
		}
		if rec == nil {
			return InvalidError("session not found")
		}
		snap, err := buildSessionSnapshot(ctx, conn, *rec)
		if err != nil {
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

// SessionEvents returns strictly ascending per-session events with seq > after across all runs.
// Rejects negative or impossible future cursor positions.
func (s *Service) SessionEvents(ctx context.Context, req SessionEventsRequest) (SessionEventsResult, error) {
	sessionID := strings.TrimSpace(req.SessionID)
	if sessionID == "" || len(sessionID) > MaxSessionIDLength {
		return SessionEventsResult{}, InvalidError("session_id is required")
	}
	var after int64
	if req.After != nil {
		if *req.After < 0 {
			return SessionEventsResult{}, InvalidError("after must be non-negative")
		}
		after = *req.After
	}
	limit := DefaultEventsLimit
	if req.Limit != nil {
		if *req.Limit < 1 || *req.Limit > MaxEventsPerRead {
			return SessionEventsResult{}, InvalidError("limit must be between 1 and 100")
		}
		limit = *req.Limit
	}

	store, err := s.ensureStore(ctx)
	if err != nil {
		return SessionEventsResult{}, err
	}

	var result SessionEventsResult
	err = store.withReadTx(ctx, func(conn *sql.Conn) error {
		rec, err := getSession(ctx, conn, sessionID)
		if err != nil {
			return err
		}
		if rec == nil {
			return InvalidError("session not found")
		}
		latestSeq, err := getLastSessionEventSeq(ctx, conn, sessionID)
		if err != nil {
			return err
		}
		if after > latestSeq {
			return InvalidError("after exceeds latest session event sequence")
		}

		rows, err := querySessionEvents(ctx, conn, sessionID, after, limit+1)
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
		result = SessionEventsResult{
			SessionID:  sessionID,
			After:      after,
			NextCursor: nextCursor,
			HasMore:    hasMore,
			Events:     rows,
		}
		return nil
	})
	if err != nil {
		return SessionEventsResult{}, SanitizeError(err)
	}
	return result, nil
}

// SessionPause pauses an active session, blocking mutations on its active run until resumed.
func (s *Service) SessionPause(ctx context.Context, req SessionControlRequest) (SessionSnapshot, error) {
	return s.sessionControl(ctx, "session.pause", req)
}

// SessionResume resumes a paused session without issuing any new fixture commands.
func (s *Service) SessionResume(ctx context.Context, req SessionControlRequest) (SessionSnapshot, error) {
	return s.sessionControl(ctx, "session.resume", req)
}

// SessionStop stops an idle, active, or paused session and cancels any pending work.
// Stopped sessions are terminal and fail closed on further control mutations.
func (s *Service) SessionStop(ctx context.Context, req SessionControlRequest) (SessionSnapshot, error) {
	return s.sessionControl(ctx, "session.stop", req)
}

func (s *Service) sessionControl(ctx context.Context, op string, req SessionControlRequest) (SessionSnapshot, error) {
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
		Operation:        op,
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
			if existing.Operation == op && existing.RunID == sessionID && existing.RequestHash == reqHash {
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
			return ConflictError("session is already stopped")
		}
		switch op {
		case "session.pause":
			if sess.Status != SessionStatusActive {
				return ConflictError("only active sessions can be paused")
			}
		case "session.resume":
			if sess.Status != SessionStatusPaused {
				return ConflictError("only paused sessions can be resumed")
			}
		case "session.stop":
			// Allowed from idle, active, or paused.
		default:
			return InvalidError("unknown operation")
		}
		if sess.Revision != expectedRev {
			return ConflictError("stale expected_revision")
		}

		now := time.Now().UTC().Format(time.RFC3339Nano)
		lastSessSeq, err := getLastSessionEventSeq(ctx, conn, sessionID)
		if err != nil {
			return err
		}

		prevRev := sess.Revision
		newRev := prevRev + 1
		var newStatus string
		var sessPending []pendingSessionEvent

		switch op {
		case "session.pause":
			newStatus = SessionStatusPaused
			pauseData := map[string]any{
				"origin":          OriginSupervisor,
				"previous_status": sess.Status,
				"status":          SessionStatusPaused,
			}
			if sess.CurrentRunID != "" {
				pauseData["run_id"] = sess.CurrentRunID
			}
			sessPending = append(sessPending, pendingSessionEvent{
				RunID:   sess.CurrentRunID,
				Type:    EventSessionPaused,
				Actor:   ActorSupervisor,
				Summary: "session paused",
				Data:    pauseData,
			})

		case "session.resume":
			newStatus = SessionStatusActive
			resumeData := map[string]any{
				"origin":          OriginSupervisor,
				"previous_status": sess.Status,
				"status":          SessionStatusActive,
			}
			if sess.CurrentRunID != "" {
				resumeData["run_id"] = sess.CurrentRunID
			}
			sessPending = append(sessPending, pendingSessionEvent{
				RunID:   sess.CurrentRunID,
				Type:    EventSessionResumed,
				Actor:   ActorSupervisor,
				Summary: "session resumed",
				Data:    resumeData,
			})

		case "session.stop":
			newStatus = SessionStatusStopped
			cancelledPending := false
			preservedUncertainty := false
			unresolvedClaim := false
			if sess.CurrentRunID != "" {
				run, err := getRun(ctx, conn, sess.CurrentRunID)
				if err != nil {
					return err
				}
				if run != nil && run.Fixture == FixtureDarkPawns {
					job, err := getShopJobByRunID(ctx, conn, run.RunID)
					if err != nil {
						return err
					}
					if job != nil {
						switch job.Status {
						case shopJobStatusQueued:
							if _, err := resolveShopJob(ctx, conn, run.RunID, shopJobStatusQueued, "", shopJobStatusCancelled, ReasonSessionStopped, false, now); err != nil {
								return err
							}
							cancelledPending = true
							prevRunRev := run.Revision
							run.Revision = prevRunRev + 1
							run.Status = StatusCancelled
							run.Reason = ReasonSessionStopped
							if err := updateShopRun(ctx, conn, *run, prevRunRev, now); err != nil {
								return err
							}
							lastRunSeq, err := getLastEventSeq(ctx, conn, run.RunID)
							if err != nil {
								return err
							}
							cancelEvent := PendingEvent{
								Type:    EventRunCancelled,
								Actor:   ActorHarness,
								Summary: "run cancelled: session stopped",
								Data: map[string]any{
									"reason":        ReasonSessionStopped,
									"session_id":    sessionID,
									"decisions":     run.Decisions,
									"max_decisions": run.MaxDecisions,
									"commands":      run.Commands,
								},
							}
							if err := insertEvents(ctx, conn, run.RunID, run.Revision, lastRunSeq, []PendingEvent{cancelEvent}, now); err != nil {
								return err
							}
							sessPending = append(sessPending, mirrorRunEvents(run.RunID, run.Revision, lastRunSeq, []PendingEvent{cancelEvent})...)

						case shopJobStatusClaimed:
							// Keep claim unresolved until a live worker proves no-spend at beforeBuy fence,
							// or indefinitely if the worker crashed, preserving uncertainty.
							preservedUncertainty = true
							unresolvedClaim = true
							prevRunRev := run.Revision
							run.Revision = prevRunRev + 1
							run.Status = StatusUnknown
							run.Reason = ReasonSessionStoppedInFlight
							if err := updateShopRun(ctx, conn, *run, prevRunRev, now); err != nil {
								return err
							}

						case shopJobStatusPurchasePending:
							// Manual stop after purchase_pending reservation MUST preserve uncertainty.
							preservedUncertainty = true
							if _, err := resolveShopJob(ctx, conn, run.RunID, shopJobStatusPurchasePending, job.ClaimID, shopJobStatusUnknown, ReasonSessionStoppedAfterPending, true, now); err != nil {
								return err
							}
							prevRunRev := run.Revision
							run.Revision = prevRunRev + 1
							run.Status = StatusUnknown
							run.Reason = ReasonSessionStoppedAfterPending
							run.State.Bread = 0
							if err := updateShopRun(ctx, conn, *run, prevRunRev, now); err != nil {
								return err
							}
							lastRunSeq, err := getLastEventSeq(ctx, conn, run.RunID)
							if err != nil {
								return err
							}
							unknownEvent := PendingEvent{
								Type:    EventShopUnknown,
								Actor:   ActorHarness,
								Summary: "session stopped after purchase_pending; outcome uncertain",
								Data: map[string]any{
									"origin":           OriginSupervisor,
									"session_id":       sessionID,
									"run_id":           run.RunID,
									"claim_id":         job.ClaimID,
									"status":           StatusUnknown,
									"reason":           ReasonSessionStoppedAfterPending,
									"purchase_pending": true,
									"buy_sent":         true,
									"model_invoked":    run.Decisions > 0,
								},
							}
							if err := insertEvents(ctx, conn, run.RunID, run.Revision, lastRunSeq, []PendingEvent{unknownEvent}, now); err != nil {
								return err
							}
							sessPending = append(sessPending, mirrorRunEvents(run.RunID, run.Revision, lastRunSeq, []PendingEvent{unknownEvent})...)

						case shopJobStatusUnknown:
							preservedUncertainty = true
						}
					}
				} else if run != nil && !isRunTerminal(run.Status) {
					cancelledPending = true
					prevRunRev := run.Revision
					run.Revision = prevRunRev + 1
					run.Status = StatusCancelled
					run.Reason = ReasonSessionStopped
					if err := updateRun(ctx, conn, *run, prevRunRev, now); err != nil {
						return err
					}
					lastRunSeq, err := getLastEventSeq(ctx, conn, run.RunID)
					if err != nil {
						return err
					}
					cancelEvent := PendingEvent{
						Type:    EventRunCancelled,
						Actor:   ActorHarness,
						Summary: "run cancelled: session stopped",
						Data: map[string]any{
							"reason":        ReasonSessionStopped,
							"session_id":    sessionID,
							"decisions":     run.Decisions,
							"max_decisions": run.MaxDecisions,
							"commands":      run.Commands,
						},
					}
					if err := insertEvents(ctx, conn, run.RunID, run.Revision, lastRunSeq, []PendingEvent{cancelEvent}, now); err != nil {
						return err
					}
					sessPending = append(sessPending, mirrorRunEvents(run.RunID, run.Revision, lastRunSeq, []PendingEvent{cancelEvent})...)
				}
			}
			if err := suppressPendingBackgroundObservationsForSession(ctx, conn, sessionID, ReasonSessionStopped, now); err != nil {
				return err
			}
			objEvents, err := stopOpenObjectiveForSession(ctx, conn, sessionID, now)
			if err != nil {
				return err
			}
			sessPending = append(sessPending, objEvents...)
			stopData := map[string]any{
				"origin":                OriginSupervisor,
				"previous_status":       sess.Status,
				"status":                SessionStatusStopped,
				"cancelled_pending_run": cancelledPending,
			}
			if preservedUncertainty {
				stopData["preserved_uncertainty"] = true
			}
			if unresolvedClaim {
				stopData["unresolved_claim"] = true
			}
			if sess.CurrentRunID != "" {
				stopData["run_id"] = sess.CurrentRunID
			}
			sessPending = append(sessPending, pendingSessionEvent{
				RunID:   sess.CurrentRunID,
				Type:    EventSessionStopped,
				Actor:   ActorSupervisor,
				Summary: "session stopped",
				Data:    stopData,
			})
		}

		if err := updateSession(ctx, conn, sessionID, newStatus, newRev, sess.CurrentRunID, prevRev, now); err != nil {
			return err
		}
		if _, err := insertSessionEvents(ctx, conn, sessionID, newRev, lastSessSeq, sessPending, now); err != nil {
			return err
		}

		updatedRec := *sess
		updatedRec.Status = newStatus
		updatedRec.Revision = newRev
		updatedRec.UpdatedAt = now
		snap, err := buildSessionSnapshot(ctx, conn, updatedRec)
		if err != nil {
			return err
		}

		respBytes, err := json.Marshal(snap)
		if err != nil {
			return UnavailableError("storage unavailable")
		}
		if err := insertIdempotencyRecord(ctx, conn, idempotencyRecord{
			RequestID:    reqID,
			Operation:    op,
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

func validateSessionForIntervene(sess *sessionRecord, runID string) error {
	if sess == nil {
		return UnavailableError("storage unavailable")
	}
	switch sess.Status {
	case SessionStatusPaused:
		return ConflictError("session is paused")
	case SessionStatusStopped:
		return ConflictError("session is stopped")
	case SessionStatusActive:
	default:
		return ConflictError("session is not active")
	}
	if sess.CurrentRunID != runID {
		return ConflictError("run is not the active session assignment")
	}
	return nil
}

func isRunTerminal(status string) bool {
	return status == StatusSucceeded || status == StatusExhausted || status == StatusCancelled
}

func mirrorRunEvents(runID string, runRevision int, startRunSeq int64, pending []PendingEvent) []pendingSessionEvent {
	out := make([]pendingSessionEvent, 0, len(pending))
	for i, pe := range pending {
		seq := startRunSeq + int64(i) + 1
		rev := runRevision
		data := make(map[string]any, len(pe.Data))
		for k, v := range pe.Data {
			data[k] = v
		}
		out = append(out, pendingSessionEvent{
			RunID:       runID,
			RunSeq:      &seq,
			RunRevision: &rev,
			Type:        pe.Type,
			Actor:       pe.Actor,
			Summary:     pe.Summary,
			Data:        data,
		})
	}
	return out
}

func newSessionID() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "ses_" + hex.EncodeToString(b[:]), nil
}
