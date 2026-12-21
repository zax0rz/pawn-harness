package harness

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"slices"
	"strings"
	"time"
)

// DefaultObjectiveLeaseTTL bounds how long a crashed driver blocks others. It
// must exceed the longest observe, policy and send I/O in one step.
const DefaultObjectiveLeaseTTL = 2 * time.Minute

// StepBusy means another live driver holds the objective's step lease.
const StepBusy = "busy"

// ObjectiveStepOptions configures what the supervisor supplies to the policy.
type ObjectiveStepOptions struct {
	Memento bool
	// Wayfinding enables Memento 2.1, including the base map.
	Wayfinding bool
	// LocalIdentity opts in to populating opaque character-local room aliases
	// (MementoView.LocalRoom and ExitMemory.LocalDestination) by observation order.
	LocalIdentity bool
	// ViewMode is ViewModeCurrentLeg (default) or ViewModeItinerary.
	ViewMode string
	// LeaseTTL is the driver lease duration (default DefaultObjectiveLeaseTTL).
	LeaseTTL time.Duration
	// PolicyKind labels who chose, e.g. "mock_seeker", "scripted", "local_model".
	// It is recorded on every decision so mock results are never mistaken for
	// model results. Empty records "unspecified".
	PolicyKind string
}

// ObjectiveStepResult reports one driver step. Snapshot is the state after the step.
type ObjectiveStepResult struct {
	Outcome  string            `json:"outcome"`
	Choice   string            `json:"choice,omitempty"`
	Command  string            `json:"command,omitempty"`
	View     *NavPolicyView    `json:"view,omitempty"`
	Snapshot ObjectiveSnapshot `json:"snapshot"`
}

// ObjectiveRunOptions bounds RunObjective.
type ObjectiveRunOptions struct {
	ObjectiveStepOptions
	// MaxDriverSteps stops the loop after this many driver steps (0 = until the objective stops making progress).
	MaxDriverSteps int
	// MaxConsecutiveStale returns after this many stale observations in a row (default 3).
	MaxConsecutiveStale int
}

// ObjectiveStep performs one bounded step: reconcile or verify from a fresh
// observation, then at most one policy decision and at most one send. No SQLite
// transaction is held across adapter or policy I/O.
func (s *Service) ObjectiveStep(ctx context.Context, objectiveID string, adapter NavAdapter, policy NavPolicy, opts ObjectiveStepOptions) (stepResult ObjectiveStepResult, stepErr error) {
	viewMode := opts.ViewMode
	if viewMode == "" {
		viewMode = ViewModeCurrentLeg
	}
	if viewMode != ViewModeCurrentLeg && viewMode != ViewModeItinerary {
		return ObjectiveStepResult{}, InvalidError("unknown view mode")
	}

	snap, err := s.ObjectiveAttach(ctx, ObjectiveAttachRequest{ObjectiveID: objectiveID})
	if err != nil {
		return ObjectiveStepResult{}, err
	}
	if !isObjectiveOpen(snap.Status) {
		return ObjectiveStepResult{Outcome: StepTerminal, Snapshot: snap}, nil
	}
	if snap.Status != ObjectiveStatusActive || snap.SessionStatus != SessionStatusActive {
		return ObjectiveStepResult{Outcome: StepPaused, Snapshot: snap}, nil
	}

	// 0. Take the step lease. Only one driver may observe, decide and send at a
	// time, so an observation can never be taken before another driver's send
	// and recorded after it.
	ttl := opts.LeaseTTL
	if ttl <= 0 {
		ttl = DefaultObjectiveLeaseTTL
	}
	token, err := newDriverToken()
	if err != nil {
		return ObjectiveStepResult{}, UnavailableError("storage unavailable")
	}
	busy, paused := false, false
	snap, err = s.objectiveTx(ctx, "objective.lease", objectiveID, "", "", nil,
		func(conn *sql.Conn, row *objectiveRow, sess *sessionRecord, now string) ([]pendingSessionEvent, error) {
			if !isObjectiveOpen(row.Status) {
				return nil, nil
			}
			if row.Status != ObjectiveStatusActive || sess.Status != SessionStatusActive {
				paused = true
				return nil, nil
			}
			t := time.Now().UTC()
			if leaseHeldByOther(row.State.Lease, token, t) {
				busy = true
				return nil, nil
			}
			row.State.Lease = &objectiveLease{Token: token, Expires: t.Add(ttl).Format(time.RFC3339Nano)}
			return nil, nil
		})
	if err != nil {
		return ObjectiveStepResult{}, err
	}
	if busy {
		return ObjectiveStepResult{Outcome: StepBusy, Snapshot: snap}, nil
	}
	if !isObjectiveOpen(snap.Status) {
		return ObjectiveStepResult{Outcome: StepTerminal, Snapshot: snap}, nil
	}
	if paused {
		return ObjectiveStepResult{Outcome: StepPaused, Snapshot: snap}, nil
	}
	defer func() {
		// Release the lease and report the state after release, so the caller's
		// expected_revision is current.
		if after, ok := s.releaseObjectiveLease(context.WithoutCancel(ctx), objectiveID, token); ok && stepErr == nil {
			stepResult.Snapshot = after
		}
	}()
	holds := func(row *objectiveRow) bool { return row.State.Lease != nil && row.State.Lease.Token == token }

	// 1–3. Observe, then reconcile any pending intent and verify the current leg.
	obs, err := adapter.Observe(ctx)
	if err != nil {
		return ObjectiveStepResult{Outcome: StepStale, Snapshot: snap}, UnavailableError("observation unavailable")
	}
	obs = cloneObservation(obs)
	var memory *MementoView
	stale, lost := false, false
	snap, err = s.objectiveTx(ctx, "objective.observe", objectiveID, "", "", nil,
		func(conn *sql.Conn, row *objectiveRow, sess *sessionRecord, now string) ([]pendingSessionEvent, error) {
			if !holds(row) {
				lost = true
				return nil, nil
			}
			if row.Status != ObjectiveStatusActive || sess.Status != SessionStatusActive {
				// Paused or stopped while observing: record nothing.
				return nil, nil
			}
			var pending *ObjectiveIntent
			if row.State.Pending != nil {
				p := *row.State.Pending
				pending = &p
			}
			ev, isStale := applyObservation(row, obs, now)
			if !isStale {
				if opts.Memento || opts.Wayfinding || opts.LocalIdentity {
					if row.State.Map == nil {
						row.State.Map = &travelMap{}
					}
					memory = row.State.Map.observeWithIdentity(obs, pending, opts.LocalIdentity)
					if opts.Wayfinding && memory != nil {
						memory.Minor = 1
						if row.State.CurrentLeg < len(row.State.Legs) {
							goal := row.State.Legs[row.State.CurrentLeg].Label
							memory.Route = row.State.Map.route(obs.RoomID, goal)
							memory.Backtrack = row.State.Map.backtrack(obs, goal)
						}
					}
				} else {
					row.State.Map = nil
				}
			}
			stale = isStale
			return ev, nil
		})
	if err != nil {
		return ObjectiveStepResult{}, err
	}
	if lost {
		return ObjectiveStepResult{Outcome: StepBusy, Snapshot: snap}, nil
	}
	if stale {
		return ObjectiveStepResult{Outcome: StepStale, Snapshot: snap}, nil
	}
	if !isObjectiveOpen(snap.Status) {
		return ObjectiveStepResult{Outcome: StepTerminal, Snapshot: snap}, nil
	}
	if snap.Status != ObjectiveStatusActive || snap.SessionStatus != SessionStatusActive {
		return ObjectiveStepResult{Outcome: StepPaused, Snapshot: snap}, nil
	}

	// Budget gate before a new decision cycle.
	if snap.Used.Steps >= snap.Budget.MaxSteps {
		outcome := StepPaused
		snap, err = s.objectiveTx(ctx, "objective.exhaust", objectiveID, "", "", nil,
			func(conn *sql.Conn, row *objectiveRow, sess *sessionRecord, now string) ([]pendingSessionEvent, error) {
				if !isObjectiveOpen(row.Status) {
					outcome = StepTerminal
					return nil, nil
				}
				if !holds(row) {
					outcome = StepBusy
					return nil, nil
				}
				if row.Status != ObjectiveStatusActive || sess.Status != SessionStatusActive {
					return nil, nil
				}
				outcome = StepExhausted
				row.State.Lease = nil // terminal and nothing sent: free immediately
				return exhaustObjective(row, ReasonStepsExhausted), nil
			})
		if err != nil {
			return ObjectiveStepResult{}, err
		}
		return ObjectiveStepResult{Outcome: outcome, Snapshot: snap}, nil
	}

	// 4. Decide. The view is built only from persisted, player-visible state.
	view := buildPolicyView(snap, viewMode)
	view.Memento = cloneMementoView(memory)
	policyView := view
	policyView.Memento = cloneMementoView(memory)
	var viewObsSeq uint64
	if snap.LastObservation != nil {
		viewObsSeq = snap.LastObservation.Seq
	}
	choice, perr := policy.Choose(ctx, policyView)
	choice = strings.TrimSpace(choice)
	viewRevision := snap.Revision
	policyKind := opts.PolicyKind
	if policyKind == "" {
		policyKind = "unspecified"
	}
	viewSessionRevision := snap.SessionRevision

	var outcome, command string
	var intentID string
	var sendDeadline time.Time
	snap, err = s.objectiveTx(ctx, "objective.decide", objectiveID, "", "", nil,
		func(conn *sql.Conn, row *objectiveRow, sess *sessionRecord, now string) ([]pendingSessionEvent, error) {
			st := &row.State
			if !isObjectiveOpen(row.Status) {
				outcome = StepTerminal
				return nil, nil
			}
			if !holds(row) {
				// This driver's lease expired and another driver took over. Keep
				// the proposal on record, uncharged and unsent.
				outcome = StepBusy
				return []pendingSessionEvent{{Type: EventObjectiveWithheld, Actor: ActorGuard, Summary: "decision from fenced driver withheld",
					Data: map[string]any{"origin": OriginGuard, "reason": ReasonLeaseLost, "choice": choice, "view_revision": viewRevision}}}, nil
			}
			// Fence every choice, not only moves: a supervisor pause, stop or other
			// change since the view was built voids the decision. It is recorded,
			// uncharged, and has no effect.
			if row.Status != ObjectiveStatusActive || sess.Status != SessionStatusActive || row.Revision != viewRevision || sess.Revision != viewSessionRevision {
				outcome = StepWithheld
				return []pendingSessionEvent{{Type: EventObjectiveWithheld, Actor: ActorGuard, Summary: "decision withheld: objective changed during decision",
					Data: map[string]any{"origin": OriginGuard, "reason": ReasonNotActive, "choice": choice, "view_revision": viewRevision,
						"revision": row.Revision, "objective_status": row.Status, "session_status": sess.Status}}}, nil
			}
			if st.Used.Steps >= st.Budget.MaxSteps {
				outcome = StepExhausted
				st.Lease = nil
				return exhaustObjective(row, ReasonStepsExhausted), nil
			}
			st.Used.Steps++
			step := st.Used.Steps
			data := map[string]any{
				"origin":         OriginPolicy,
				"policy_kind":    policyKind,
				"step":           step,
				"view_mode":      view.ViewMode,
				"current_leg":    view.CurrentLeg,
				"options":        slices.Clone(view.Options),
				"history_len":    len(view.History),
				"observation":    viewObsSeq,
				"room_name":      view.Observation.RoomName,
				"view_revision":  viewRevision,
				"legs_supplied":  legsSupplied(view),
				"choice":         choice,
				"legs_reached":   st.CurrentLeg,
				"pending_before": pendingStatus(st.Pending),
			}
			events := []pendingSessionEvent{}
			if memory != nil {
				data["memento"] = memory
			}
			addDecision := func(result string) {
				data["result"] = result
				events = append([]pendingSessionEvent{{Type: EventObjectiveDecision, Actor: ActorPolicy, Summary: "policy decision", Data: data}}, events...)
			}
			switch {
			case perr != nil:
				outcome = StepPolicyError
				data["choice"] = ""
				addDecision(ReasonPolicyError)
				return events, nil
			case !slices.Contains(view.Options, choice):
				outcome = StepInvalidChoice
				addDecision(ReasonInvalidChoice)
				return events, nil
			case choice == NavOptionHold:
				outcome = StepHold
				addDecision(NavOptionHold)
				return events, nil
			case choice == NavOptionFinish:
				addDecision(NavOptionFinish)
				events = append(events, finishObjective(row, OriginPolicy)...)
				if row.Status == ObjectiveStatusCompleted {
					st.Lease = nil
					outcome = StepFinishCompleted
				} else {
					outcome = StepFinishRejected
				}
				return events, nil
			}
			// A move. Nothing may be pending (the observation above reconciles it).
			if st.Pending != nil {
				outcome = StepWithheld
				addDecision(ReasonUnreconciledIntent)
				events = append(events, pendingSessionEvent{Type: EventObjectiveWithheld, Actor: ActorGuard, Summary: "move withheld: intent unreconciled",
					Data: map[string]any{"origin": OriginGuard, "reason": ReasonUnreconciledIntent, "choice": choice}})
				return events, nil
			}
			if st.Used.Commands >= st.Budget.MaxCommands {
				addDecision(ReasonCommandsExhausted)
				events = append(events, exhaustObjective(row, ReasonCommandsExhausted)...)
				st.Lease = nil
				outcome = StepExhausted
				return events, nil
			}
			id, err := newIntentID()
			if err != nil {
				return nil, UnavailableError("storage unavailable")
			}
			st.Used.Commands++
			from := st.LastObservation
			st.Pending = &ObjectiveIntent{
				IntentID: id, Step: step, Command: choice,
				FromRoomID: from.RoomID, FromRoomName: from.RoomName, ObsSeqBefore: from.Seq,
				Status: IntentReserved,
			}
			// Renew the lease for the send and bound Send well inside it, so no
			// other driver can take over while this command may still be in flight.
			t := time.Now().UTC()
			st.Lease.Expires = t.Add(ttl).Format(time.RFC3339Nano)
			sendDeadline = t.Add(ttl * 3 / 4)
			intentID = id
			command = choice
			outcome = StepSent
			addDecision("move")
			events = append(events, pendingSessionEvent{Type: EventObjectiveCommandReserved, Actor: ActorHarness, Summary: "command reserved before send",
				Data: map[string]any{"origin": OriginPolicy, "policy_kind": policyKind, "intent_id": id, "command": choice, "step": step, "commands": st.Used.Commands}})
			return events, nil
		})
	if err != nil {
		return ObjectiveStepResult{}, err
	}
	result := ObjectiveStepResult{Outcome: outcome, Choice: choice, View: &view, Snapshot: snap}
	if outcome != StepSent {
		return result, nil
	}

	// 5. Send exactly once, then record what is known. Arrival is not inferred.
	sendCtx, cancelSend := context.WithDeadline(ctx, sendDeadline)
	sendErr := adapter.Send(sendCtx, command)
	cancelSend()
	result.Command = command
	late := false
	// Record the send result even if ctx was cancelled during Send, and even if
	// the objective was stopped meanwhile: the world may have changed.
	snap, err = s.objectiveTx(context.WithoutCancel(ctx), "objective.sent", objectiveID, "", "", nil,
		func(conn *sql.Conn, row *objectiveRow, sess *sessionRecord, now string) ([]pendingSessionEvent, error) {
			p := row.State.Pending
			if p == nil || p.IntentID != intentID || p.Status != IntentReserved {
				// Another driver already reconciled this intent (only possible if
				// Send ignored its deadline). Keep the late result on record.
				late = true
				return []pendingSessionEvent{{Type: EventObjectiveCommandLate, Actor: ActorHarness, Summary: "send result arrived after the intent was reconciled",
					Data: map[string]any{"intent_id": intentID, "command": command, "send_error": sendErr != nil}}}, nil
			}
			if sendErr != nil {
				p.Status = IntentUnknown
				return []pendingSessionEvent{{Type: EventObjectiveCommandUnknown, Actor: ActorHarness, Summary: "send outcome unknown; observe before deciding",
					Data: map[string]any{"intent_id": intentID, "command": command}}}, nil
			}
			p.Status = IntentSent
			return []pendingSessionEvent{{Type: EventObjectiveCommandSent, Actor: ActorHarness, Summary: "command handed to world",
				Data: map[string]any{"intent_id": intentID, "command": command}}}, nil
		})
	if err != nil {
		return ObjectiveStepResult{}, err
	}
	result.Snapshot = snap
	if late {
		result.Outcome = StepBusy
	} else if sendErr != nil {
		result.Outcome = StepSendUnknown
	}
	return result, nil
}

// applyObservation records a fresh observation, reconciles a pending intent,
// and verifies the current leg. A stale observation changes nothing but a counter.
func applyObservation(row *objectiveRow, obs NavObservation, now string) ([]pendingSessionEvent, bool) {
	st := &row.State
	if !isObjectiveOpen(row.Status) {
		return nil, false
	}
	var lastSeq uint64
	if st.LastObservation != nil {
		lastSeq = st.LastObservation.Seq
	}
	// A new connection can have no usable room yet, even on its first probe.
	if obs.Seq <= lastSeq {
		st.StaleObservations++
		return []pendingSessionEvent{{Type: EventObjectiveStaleObservation, Actor: ActorHarness, Summary: "stale observation ignored",
			Data: map[string]any{"reason": ReasonStaleObservation, "seq": obs.Seq, "last_seq": lastSeq, "pending": pendingStatus(st.Pending)}}}, true
	}
	exits := make([]string, 0, len(obs.Exits))
	for _, e := range obs.Exits {
		exits = append(exits, e.Direction)
	}
	events := []pendingSessionEvent{{Type: EventObjectiveObservation, Actor: ActorHarness, Summary: "observation accepted",
		Data: map[string]any{"seq": obs.Seq, "room_id": obs.RoomID, "room_name": obs.RoomName, "exits": exits}}}
	arrivedByMove := false
	if p := st.Pending; p != nil {
		prevStatus := p.Status
		p.Status = IntentReconciled
		moved := obs.RoomID != p.FromRoomID
		arrivedByMove = moved
		outcome := MoveOutcomeUnconfirmed
		if prevStatus == IntentSent && p.FromRoomID != "" && obs.RoomID != "" {
			outcome = MoveOutcomeStayed
			if moved {
				outcome = MoveOutcomeMoved
			}
		}
		events = append(events, pendingSessionEvent{Type: EventObjectiveIntentReconciled, Actor: ActorHarness, Summary: "intent reconciled from observation",
			Data: map[string]any{"intent_id": p.IntentID, "command": p.Command, "previous_status": prevStatus, "outcome": outcome, "moved": moved, "seq": obs.Seq}})
		st.History = append(st.History, NavMove{Outcome: outcome, FromName: p.FromRoomName, Direction: strings.TrimPrefix(p.Command, NavMovePrefix), ToName: obs.RoomName})
		st.Pending = nil
		if len(st.History) > MaxObjectiveHistory {
			st.History = st.History[len(st.History)-MaxObjectiveHistory:]
		}
	}
	o := obs
	st.LastObservation = &o
	if st.CurrentLeg < len(st.Legs) {
		leg := &st.Legs[st.CurrentLeg]
		if targetMatches(leg.Target, obs) {
			leg.Evidence = &LegEvidence{ObservationSeq: obs.Seq, RoomID: obs.RoomID, RoomName: obs.RoomName, ObservedAt: now, Step: st.Used.Steps}
			events = append(events, pendingSessionEvent{Type: EventObjectiveLegReached, Actor: ActorHarness, Summary: "leg verified from observation",
				Data: map[string]any{"leg": st.CurrentLeg, "label": leg.Label, "seq": obs.Seq, "room_id": obs.RoomID}})
			st.CurrentLeg++
		} else if arrivedByMove {
			// Only a move into a later leg's room counts as out of order; standing
			// in the start room that is also the final leg does not.
			for i := st.CurrentLeg + 1; i < len(st.Legs); i++ {
				if targetMatches(st.Legs[i].Target, obs) {
					st.OutOfOrder++
					events = append(events, pendingSessionEvent{Type: EventObjectiveOutOfOrder, Actor: ActorHarness, Summary: "later leg observed out of order; no credit",
						Data: map[string]any{"leg": i, "current_leg": st.CurrentLeg, "seq": obs.Seq}})
					break
				}
			}
		}
	}
	return events, false
}

func targetMatches(t LegTarget, obs NavObservation) bool {
	if t.RoomID == "" || t.RoomID != obs.RoomID {
		return false
	}
	return t.RoomName == "" || t.RoomName == obs.RoomName
}

func exhaustObjective(row *objectiveRow, reason string) []pendingSessionEvent {
	row.Status = ObjectiveStatusExhausted
	row.State.Reason = reason
	data := map[string]any{"reason": reason, "steps": row.State.Used.Steps, "commands": row.State.Used.Commands, "legs_reached": row.State.CurrentLeg}
	if p := row.State.Pending; p != nil && p.Status != IntentReconciled {
		row.State.Uncertain = true
		data["uncertain"] = true
	}
	return []pendingSessionEvent{{Type: EventObjectiveExhausted, Actor: ActorHarness, Summary: "objective budget exhausted", Data: data}}
}

func buildPolicyView(snap ObjectiveSnapshot, mode string) NavPolicyView {
	obs := NavPolicyObservation{}
	if snap.LastObservation != nil {
		obs = PolicyObservation(*snap.LastObservation)
	}
	view := NavPolicyView{ViewMode: mode, Step: snap.Used.Steps + 1, Observation: obs}
	if snap.CurrentLeg < len(snap.Legs) {
		view.CurrentLeg = snap.Legs[snap.CurrentLeg].Label
	}
	if mode == ViewModeItinerary {
		for _, l := range snap.Legs {
			view.Itinerary = append(view.Itinerary, NavLegView{Label: l.Label, Reached: l.Evidence != nil})
		}
	}
	hist := snap.History
	if len(hist) > ObjectiveHistoryInView {
		hist = hist[len(hist)-ObjectiveHistoryInView:]
	}
	view.History = slices.Clone(hist)
	if view.History == nil {
		view.History = []NavMove{}
	}
	for _, e := range obs.Exits {
		view.Options = append(view.Options, NavMovePrefix+e.Direction)
	}
	view.Options = append(view.Options, NavOptionFinish, NavOptionHold)
	return view
}

func legsSupplied(v NavPolicyView) []string {
	if v.ViewMode == ViewModeItinerary {
		out := make([]string, 0, len(v.Itinerary))
		for _, l := range v.Itinerary {
			out = append(out, l.Label)
		}
		return out
	}
	if v.CurrentLeg == "" {
		return []string{}
	}
	return []string{v.CurrentLeg}
}

func cloneObservation(o NavObservation) NavObservation {
	o.Exits = slices.Clone(o.Exits)
	return o
}

func cloneMementoView(m *MementoView) *MementoView {
	if m == nil {
		return nil
	}
	cp := *m
	cp.Route = slices.Clone(m.Route)
	if m.Backtrack != nil {
		bt := *m.Backtrack
		cp.Backtrack = &bt
	}
	cp.Exits = slices.Clone(m.Exits)
	cp.Frontier = slices.Clone(m.Frontier)
	return &cp
}

// RunObjective loops ObjectiveStep until the objective ends, pauses, exhausts,
// keeps receiving stale observations, or MaxDriverSteps is reached.
func (s *Service) RunObjective(ctx context.Context, objectiveID string, adapter NavAdapter, policy NavPolicy, opts ObjectiveRunOptions) ([]ObjectiveStepResult, error) {
	maxStale := opts.MaxConsecutiveStale
	if maxStale <= 0 {
		maxStale = 3
	}
	var steps []ObjectiveStepResult
	stale := 0
	for i := 0; opts.MaxDriverSteps == 0 || i < opts.MaxDriverSteps; i++ {
		if err := ctx.Err(); err != nil {
			return steps, err
		}
		res, err := s.ObjectiveStep(ctx, objectiveID, adapter, policy, opts.ObjectiveStepOptions)
		if err != nil {
			return steps, err
		}
		steps = append(steps, res)
		switch res.Outcome {
		case StepTerminal, StepPaused, StepExhausted, StepFinishCompleted, StepBusy:
			return steps, nil
		case StepStale:
			stale++
			if err := waitForFreshObservation(ctx, stale, maxStale, nil); err != nil {
				return steps, err
			}
			continue
		}
		stale = 0
		if !isObjectiveOpen(res.Snapshot.Status) {
			return steps, nil
		}
	}
	return steps, nil
}

func newDriverToken() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "drv_" + hex.EncodeToString(b[:]), nil
}

// releaseObjectiveLease clears the step lease if this driver still holds it.
func (s *Service) releaseObjectiveLease(ctx context.Context, objectiveID, token string) (ObjectiveSnapshot, bool) {
	snap, err := s.objectiveTx(ctx, "objective.release", objectiveID, "", "", nil,
		func(conn *sql.Conn, row *objectiveRow, sess *sessionRecord, now string) ([]pendingSessionEvent, error) {
			if row.State.Lease != nil && row.State.Lease.Token == token {
				row.State.Lease = nil
			}
			return nil, nil
		})
	return snap, err == nil
}
