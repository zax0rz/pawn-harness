package mission

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Test hook points.
const (
	hookReserved = "reserved" // reservation committed, World.Act not yet called
	hookActed    = "acted"    // World.Act returned, result not yet recorded
)

type leaseOutcome int

const (
	leaseAcquired leaseOutcome = iota
	leaseInactive
	leaseBusy
	leaseDone
)

func leaseHeldByOther(row *missionRow, token string, now time.Time) bool {
	return row.LeaseToken != "" && row.LeaseToken != token && now.Before(row.LeaseExpires)
}

func holds(row *missionRow, token string) bool {
	return row.LeaseToken == token && token != ""
}

func busyError() error {
	return newError(CodeConflict, ErrBusy.Message, ErrBusy)
}

func exhaust(row *missionRow, reason string) []Event {
	if row.State == StateUnknown && row.Pending != nil {
		reason += "; outcome of " + row.Pending.Command + " unknown"
	}
	row.State = StateExhausted
	row.Reason = reason
	row.LeaseToken = ""
	row.LeaseExpires = time.Time{}
	return []Event{{Kind: KindTerminal, Reason: reason, Step: row.Steps}}
}

// Step performs one bounded unit of work on an active mission: reconcile or
// verify from a fresh observation, then at most one policy decision and at
// most one dispatched command. No SQLite transaction is held across world or
// policy I/O. Terminal, paused and taken-over missions are returned untouched;
// an unresolved mission only re-observes; another live worker yields ErrBusy
// together with the current Status.
func (s *Store) step(ctx context.Context, id string, w World, p Policy, pauseOnFailure bool) (Status, error) {
	if w == nil || p == nil {
		return Status{}, Invalid("world and policy are required")
	}
	if err := validateID(id); err != nil {
		return Status{}, err
	}
	if err := ctx.Err(); err != nil {
		return Status{}, wrapContext(err)
	}
	token, err := newOpaqueID("drv")
	if err != nil {
		return Status{}, Unavailable("storage unavailable", err)
	}

	// 1. Take the step lease, or leave without touching the world.
	var row *missionRow
	outcome := leaseAcquired
	err = s.write(ctx, func(conn *sql.Conn) error {
		r, err := loadMission(ctx, conn, id)
		if err != nil {
			return err
		}
		if r == nil {
			return ErrNotFound
		}
		row = r
		if isTerminal(r.State) || r.State == StatePaused || r.State == StateTakeover {
			outcome = leaseInactive
			return nil
		}
		now := s.now()
		if leaseHeldByOther(r, token, now) {
			outcome = leaseBusy
			return nil
		}
		if now.After(r.Spec.Deadline) {
			outcome = leaseDone
			events := exhaust(r, "deadline")
			r.Revision++
			if err := saveMission(ctx, conn, r, now); err != nil {
				return err
			}
			return appendEvents(ctx, conn, r, events, now)
		}
		if r.State == StateActive && r.Pending == nil && r.Steps >= r.Spec.MaxSteps {
			outcome = leaseDone
			events := exhaust(r, "steps")
			r.Revision++
			if err := saveMission(ctx, conn, r, now); err != nil {
				return err
			}
			return appendEvents(ctx, conn, r, events, now)
		}
		if r.State == StateActive && r.Pending == nil && spendImpossible(r) {
			outcome = leaseDone
			events := exhaust(r, "spend")
			r.Revision++
			if err := saveMission(ctx, conn, r, now); err != nil {
				return err
			}
			return appendEvents(ctx, conn, r, events, now)
		}
		r.LeaseToken = token
		r.LeaseExpires = now.Add(s.leaseTTL)
		r.Revision++
		return saveMission(ctx, conn, r, now)
	})
	if err != nil {
		return Status{}, err
	}
	switch outcome {
	case leaseInactive:
		return row.status(), nil
	case leaseBusy:
		return row.status(), busyError()
	case leaseDone:
		return row.status(), nil
	}
	defer func() { s.releaseLease(context.WithoutCancel(ctx), id, token) }()

	// 2. Fresh observation, then reconcile any intent a lost worker left behind.
	obs, oerr := w.Observe(ctx)
	if oerr == nil {
		oerr = validateObservation(obs)
	}
	if oerr != nil {
		if pauseOnFailure && ctx.Err() == nil && row.State == StateActive && row.Pending == nil {
			// Pause under the original step lease. Never override a concurrent
			// supervisor, another worker, or a pending command's reconciliation.
			recordCtx := context.WithoutCancel(ctx)
			err = s.write(recordCtx, func(conn *sql.Conn) error {
				cur, e := loadMission(recordCtx, conn, id)
				if e != nil {
					return e
				}
				if cur == nil {
					return ErrNotFound
				}
				if !holds(cur, token) || cur.Revision != row.Revision || cur.State != StateActive || cur.Pending != nil {
					return nil
				}
				cur.State = StatePaused
				cur.Reason = "observation unavailable"
				cur.Revision++
				now := s.now()
				cur.UpdatedAt = now
				if e = saveMission(recordCtx, conn, cur, now); e != nil {
					return e
				}
				row = cur
				return appendEvents(recordCtx, conn, cur, []Event{{Kind: KindControl, Action: VerbPause, Reason: cur.Reason, Step: cur.Steps}}, now)
			})
			if err != nil {
				return Status{}, err
			}
		}
		return row.status(), Unavailable("observation unavailable", oerr)
	}
	obsRes, err := s.observeTx(ctx, id, token, obs, originStep, "")
	if err != nil {
		return Status{}, err
	}
	row = obsRes.row
	if obsRes.lost {
		return row.status(), busyError()
	}
	if obsRes.done || obsRes.inactive {
		return row.status(), nil
	}

	// 3. One decision, outside any transaction.
	req := row.request()
	viewRevision := row.Revision
	// I/O bounds use real time; ledger times use the injected clock.
	pctx, cancelPolicy := context.WithDeadline(ctx, time.Now().Add(s.leaseTTL*2/3))
	offered := &Choice{Options: req.Options}
	choice, perr := p.Choose(context.WithValue(pctx, choiceKey{}, offered), req)
	cancelPolicy()
	choice = strings.TrimSpace(choice)

	// The recording transaction must complete even when the caller cancelled
	// during the policy call; the cancellation itself withholds the decision.
	dec, err := s.decideTx(context.WithoutCancel(ctx), id, token, viewRevision, req, offered, choice, perr, ctx.Err() != nil)
	if err != nil {
		return Status{}, err
	}
	row = dec.row
	if dec.lost {
		return row.status(), busyError()
	}
	if dec.policyError {
		return row.status(), Unavailable("policy unavailable", perr)
	}
	if !dec.dispatch {
		return row.status(), nil
	}

	// 4. Send exactly once, bounded well inside the lease.
	if s.testHook != nil {
		s.testHook(hookReserved)
	}
	actCtx, cancelAct := context.WithDeadline(ctx, dec.sendDeadline)
	obs0, aerr := w.Act(actCtx, dec.command)
	cancelAct()
	if s.testHook != nil {
		s.testHook(hookActed)
	}

	// 5. Record what is known even if the caller cancelled or the mission
	// changed: the world may have changed too.
	rec, err := s.recordActTx(context.WithoutCancel(ctx), id, token, dec, obs0, aerr)
	if err != nil {
		return Status{}, err
	}
	row = rec.row
	if rec.lost || rec.late {
		return row.status(), busyError()
	}
	if rec.done {
		return row.status(), nil
	}

	// 6. The reply alone did not settle the outcome: verify from a fresh
	// observation. On failure the intent stays pending and the next Step
	// reconciles it before any decision.
	obs1, oerr := w.Observe(ctx)
	if oerr != nil {
		return row.status(), Unavailable("observation unavailable", oerr)
	}
	if verr := validateObservation(obs1); verr != nil {
		return row.status(), Unavailable("observation unavailable: "+verr.Error(), nil)
	}
	probeRes, err := s.observeTx(ctx, id, token, obs1, originProbe, dec.command)
	if err != nil {
		return Status{}, err
	}
	row = probeRes.row
	if probeRes.lost {
		return row.status(), busyError()
	}
	return row.status(), nil
}

type observeResult struct {
	row        *missionRow
	lost       bool
	inactive   bool
	reconciled bool
	done       bool
}

// observeTx folds an accepted observation. Lost leases and missions paused or
// taken over meanwhile record nothing; terminal missions keep the evidence
// without changing state.
func (s *Store) observeTx(ctx context.Context, id, token string, obs Observation, origin, action string) (observeResult, error) {
	out := observeResult{}
	err := s.write(ctx, func(conn *sql.Conn) error {
		row, err := loadMission(ctx, conn, id)
		if err != nil {
			return err
		}
		if row == nil {
			return ErrNotFound
		}
		out.row = row
		now := s.now()
		if isTerminal(row.State) {
			events := []Event{{
				Kind: KindObserved, Action: action, Reason: "recorded after " + row.State, Step: row.Steps,
				Observation: ptr(internalObservation(obs)),
			}}
			cur := obs
			row.Current = &cur
			row.Revision++
			if err := saveMission(ctx, conn, row, now); err != nil {
				return err
			}
			out.done = true
			return appendEvents(ctx, conn, row, events, now)
		}
		if !holds(row, token) {
			out.lost = true
			return nil
		}
		if row.State != StateActive && row.State != StateUnknown {
			out.inactive = true
			return nil
		}
		hadPending := row.Pending != nil
		events := applyObservation(row, obs, origin, action)
		out.reconciled = hadPending && row.Pending == nil
		if row.State == StateActive {
			switch {
			case now.After(row.Spec.Deadline):
				events = append(events, exhaust(row, "deadline")...)
			case row.Steps >= row.Spec.MaxSteps:
				events = append(events, exhaust(row, "steps")...)
			case spendImpossible(row):
				events = append(events, exhaust(row, "spend")...)
			}
		}
		row.Revision++
		if err := saveMission(ctx, conn, row, now); err != nil {
			return err
		}
		if err := appendEvents(ctx, conn, row, events, now); err != nil {
			return err
		}
		out.done = isTerminal(row.State) || row.State == StateUnknown || out.reconciled
		return nil
	})
	return out, err
}

type decideResult struct {
	row          *missionRow
	dispatch     bool
	lost         bool
	policyError  bool
	command      string
	step         int
	sendDeadline time.Time
}

// decideTx records the proposal, charges the step and reserves the command.
// The decision is fenced by lease token and by the revision the policy saw.
func (s *Store) decideTx(ctx context.Context, id, token string, viewRevision int64, req Request, offered *Choice, choice string, perr error, cancelled bool) (decideResult, error) {
	out := decideResult{}
	err := s.write(ctx, func(conn *sql.Conn) error {
		row, err := loadMission(ctx, conn, id)
		if err != nil {
			return err
		}
		if row == nil {
			return ErrNotFound
		}
		out.row = row
		now := s.now()
		proposed := Event{Kind: KindProposed, Action: sanitizeText(choice, maxChoiceRunes), Step: row.Steps + 1}
		// A proposal is only charged and acted on when this worker still holds
		// the lease and nothing changed the mission since the policy saw it.
		withheld := ""
		switch {
		case !holds(row, token):
			withheld = "withheld: lease lost"
		case isTerminal(row.State):
			withheld = "withheld: mission is " + row.State
		case row.State != StateActive || row.Revision != viewRevision:
			withheld = "withheld: mission changed during decision (" + row.State + ")"
		case cancelled:
			withheld = "withheld: cancelled"
		}
		if withheld != "" {
			if withheld == "withheld: lease lost" {
				out.lost = true
			}
			proposed.Reason = withheld
			row.Revision++
			if err := saveMission(ctx, conn, row, now); err != nil {
				return err
			}
			return appendEvents(ctx, conn, row, []Event{proposed}, now)
		}
		var events []Event
		if now.After(row.Spec.Deadline) {
			proposed.Reason = "withheld: deadline"
			events = exhaust(row, "deadline")
		} else if row.Steps >= row.Spec.MaxSteps {
			proposed.Reason = "withheld: step budget"
			events = exhaust(row, "steps")
		} else {
			row.Steps++
			proposed.Step = row.Steps
			if perr == nil && row.Current != nil {
				row.countTry()
			}
			switch {
			case perr != nil:
				proposed.Reason = "policy error"
				out.policyError = true
			case !slices.Contains(req.Options, choice):
				proposed.Reason = "invalid option"
				appendHistory(row, "invalid option")
			case choice == OptFinish && OwnWords(row.Spec.Goal):
				proposed.Reason = "accepted"
				q := doneQuestion(row)
				row.Progress.Help = append(row.Progress.Help, Help{Step: row.Steps, Question: q, AskedAt: now, Done: true})
				row.Progress.Tries = nil
				row.State = StatePaused
				row.Reason = ReasonDone
				appendHistory(row, choice)
				events = append(events, Event{Kind: KindControl, Action: choice, Reason: q, Step: row.Steps})
			case choice == OptFinish:
				if why := completionReason(row); why != "" {
					proposed.Reason = "rejected: " + why
					events = append(events, Event{Kind: KindBlocked, Action: choice, Reason: why, Step: row.Steps})
					appendHistory(row, choice+" (blocked: "+why+")")
				} else {
					proposed.Reason = "accepted"
					row.State = StateCompleted
					row.Reason = StateCompleted
					appendHistory(row, choice)
					events = append(events, Event{Kind: KindTerminal, Action: choice, Reason: StateCompleted, Step: row.Steps})
				}
			case choice == OptEscalate:
				proposed.Reason = "accepted"
				row.State = StateEscalated
				row.Reason = "voluntary escalation"
				appendHistory(row, choice)
				events = append(events, Event{Kind: KindTerminal, Action: choice, Reason: row.Reason, Step: row.Steps})
			case choice == OptAsk:
				proposed.Reason = "accepted"
				q := helpQuestion(row)
				row.Progress.Help = append(row.Progress.Help, Help{Step: row.Steps, Question: q, AskedAt: now})
				row.Progress.Tries = nil
				row.State = StatePaused
				row.Reason = ReasonHelp
				appendHistory(row, choice)
				events = append(events, Event{Kind: KindControl, Action: choice, Reason: q, Step: row.Steps})
			case choice == OptWait:
				proposed.Reason = "accepted"
				appendHistory(row, choice)
			default:
				why := guardReason(row, choice)
				if why != "" {
					proposed.Reason = "blocked: " + why
					events = append(events, Event{Kind: KindBlocked, Action: choice, Reason: why, Step: row.Steps})
					appendHistory(row, choice+" (blocked: "+why+")")
				} else {
					proposed.Reason = "accepted"
					price := 0
					if choice == OptBuy {
						price = quotePrice(row)
						row.Spent += price
						row.Progress.Quote = nil
					}
					row.Pending = &intent{
						Kind: intentKind(choice), Command: choice, Step: row.Steps, Status: statusReserved,
						From: *row.Current, Price: price,
					}
					appendHistory(row, choice)
					events = append(events, Event{Kind: KindDispatch, Action: choice, Reason: fmt.Sprintf("reserved (step %d)", row.Steps), Step: row.Steps})
					row.LeaseExpires = now.Add(s.leaseTTL)
					out.dispatch = true
					out.command = choice
					out.step = row.Steps
					out.sendDeadline = time.Now().Add(s.leaseTTL * 3 / 4)
				}
			}
		}
		events = append([]Event{proposed}, events...)
		row.Revision++
		if err := saveMission(ctx, conn, row, now); err != nil {
			return err
		}
		if err := appendEvents(ctx, conn, row, events, now); err != nil {
			return err
		}
		return saveChoice(ctx, conn, id, events[0].Seq, offered)
	})
	return out, err
}

type actRecord struct {
	row  *missionRow
	lost bool
	late bool
	done bool
}

// conclusive reports that obs settles the intent positively, so no follow-up
// observation is needed. Negative evidence always needs a fresh observation
// because an adapter may return a pre-action snapshot.
func conclusive(pi *intent, obs Observation) bool {
	switch pi.Kind {
	case intentBuy:
		return obs.Gold == pi.From.Gold-pi.Price && obs.Bread == pi.From.Bread+1
	case intentMove:
		return obs.RoomKey != pi.From.RoomKey
	case intentFill:
		return obs.Skin == SkinFull
	case intentOther:
		return pi.Command != OptList || obs.Price > 0
	}
	return true
}

// recordActTx persists the Act result: refused without delivery, uncertain,
// settled by the returned observation, or awaiting verification.
func (s *Store) recordActTx(ctx context.Context, id, token string, dec decideResult, obs0 Observation, aerr error) (actRecord, error) {
	out := actRecord{}
	err := s.write(ctx, func(conn *sql.Conn) error {
		row, err := loadMission(ctx, conn, id)
		if err != nil {
			return err
		}
		if row == nil {
			return ErrNotFound
		}
		out.row = row
		now := s.now()
		pi := row.Pending
		if !holds(row, token) || pi == nil || pi.Command != dec.command || pi.Step != dec.step || pi.Status != statusReserved {
			// This worker was fenced (lease expired, mission stopped or taken
			// over) or another worker already reconciled the intent. The world
			// may have changed, so keep the result as evidence only.
			out.lost = !holds(row, token)
			out.late = !out.lost
			events := []Event{{Kind: KindObserved, Action: dec.command, Reason: "result from fenced worker recorded after " + row.State, Step: row.Steps}}
			if aerr == nil && validateObservation(obs0) == nil {
				events[0].Observation = ptr(internalObservation(obs0))
				cur := obs0
				row.Current = &cur
			}
			row.Revision++
			if err := saveMission(ctx, conn, row, now); err != nil {
				return err
			}
			return appendEvents(ctx, conn, row, events, now)
		}
		var events []Event
		origin := "after " + pi.Command
		switch {
		case aerr != nil && notSent(aerr):
			if pi.Kind == intentBuy {
				row.Spent -= pi.Price
			}
			row.Pending = nil
			settleHistory(row, pi.Command, pi.Command+" (not sent)")
			events = append(events, Event{
				Kind: KindBlocked, Action: pi.Command,
				Reason: "world did not send: " + refusalReason(aerr), Step: row.Steps,
			})
			out.done = true
		case aerr != nil:
			if pi.Kind == intentBuy || pi.Kind == intentMove {
				pi.Status = statusUnknown
				markUnknown(row, pi.Command)
			} else {
				row.Pending = nil
			}
			events = append(events, Event{Kind: KindObserved, Action: pi.Command, Reason: "send outcome unknown", Step: row.Steps})
			out.done = pi.Kind == intentOther || pi.Kind == intentFill
		default:
			obs0valid := validateObservation(obs0) == nil
			switch {
			case obs0valid && conclusive(pi, obs0):
				if pi.Kind == intentOther && pi.Command == OptList {
					row.Progress.Quote = &quote{Price: obs0.Price, RoomKey: obs0.RoomKey, Step: row.Steps}
					settleHistory(row, pi.Command, fmt.Sprintf("%s (price %d)", pi.Command, obs0.Price))
				}
				if pi.Kind == intentOther {
					row.Pending = nil
				}
				events = append(events, applyObservation(row, obs0, origin, pi.Command)...)
				out.done = true
			case pi.Kind == intentOther && !obs0valid:
				row.Pending = nil
				settleHistory(row, pi.Command, pi.Command+" (no usable reply)")
				events = append(events, Event{Kind: KindObserved, Action: pi.Command, Reason: "reply without usable observation", Step: row.Steps})
				out.done = true
			default:
				// Not settled by the reply alone: verify from a fresh observation.
				pi.Status = statusSent
				if !obs0valid {
					events = append(events, Event{Kind: KindObserved, Action: pi.Command, Reason: "reply without usable observation; verifying", Step: row.Steps})
				}
			}
		}
		row.Revision++
		if err := saveMission(ctx, conn, row, now); err != nil {
			return err
		}
		return appendEvents(ctx, conn, row, events, now)
	})
	return out, err
}

// releaseLease clears the step lease if this worker still holds it.
func (s *Store) releaseLease(ctx context.Context, id, token string) error {
	return s.write(ctx, func(conn *sql.Conn) error {
		row, err := loadMission(ctx, conn, id)
		if err != nil {
			return err
		}
		if row == nil || !holds(row, token) {
			return nil
		}
		row.LeaseToken = ""
		row.LeaseExpires = time.Time{}
		row.Revision++
		return saveMission(ctx, conn, row, s.now())
	})
}
