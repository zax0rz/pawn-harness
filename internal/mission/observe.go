package mission

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Intent kinds and statuses.
const (
	intentBuy   = "buy"
	intentMove  = "move"
	intentFill  = "fill"
	intentOther = "other"

	statusReserved = "reserved"
	statusSent     = "sent"
	statusUnknown  = "unknown"
	// statusHandback marks a purchase an operator kept when handing the
	// mission back: the next observation settles it one way or another.
	statusHandback = "handback"
)

// Observation origins for the Step-start and verification observations (the
// post-action origin is spelled "after <command>").
const (
	originStep  = "fresh"
	originProbe = "re-observed"
)

// validateObservation rejects observations with missing or contradictory
// data. Zero gold, zero bread and zero price are known values; a missing room
// key or room name, an unknown skin state and negative or absurd numbers are
// errors. World adapters report unknown values by returning an error instead.
func validateObservation(o Observation) error {
	if o.RoomKey == "" {
		return errors.New("room key is missing")
	}
	if o.RoomKey != strings.TrimSpace(o.RoomKey) || len(o.RoomKey) > 256 || !isPrintableText(o.RoomKey) {
		return errors.New("room key is malformed")
	}
	name := strings.TrimSpace(o.Room)
	if name == "" || utf8.RuneCountInString(name) > maxRoomName || !isPrintableText(o.Room) {
		return errors.New("room name is missing or malformed")
	}
	if o.Skin != SkinEmpty && o.Skin != SkinFull {
		return errors.New("skin must be empty or full")
	}
	if o.Gold < 0 || o.Gold > maxMoney {
		return errors.New("gold is out of range")
	}
	if o.Bread < 0 || o.Bread > 10000 {
		return errors.New("bread is out of range")
	}
	if o.Price < 0 || o.Price > maxMoney {
		return errors.New("price is out of range")
	}
	if len(o.Exits) > maxExits {
		return errors.New("too many exits")
	}
	seen := make(map[string]bool, len(o.Exits))
	for _, e := range o.Exits {
		if e.Direction == "" || e.Direction != strings.TrimSpace(e.Direction) ||
			utf8.RuneCountInString(e.Direction) > maxDirection || !isPrintableText(e.Direction) {
			return errors.New("exit direction is malformed")
		}
		if seen[e.Direction] {
			return errors.New("duplicate exit direction")
		}
		seen[e.Direction] = true
	}
	return nil
}

func isPrintableText(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// applyObservation folds a validated observation into the row and returns the
// events to persist. It reconciles a pending intent first, then establishes
// the start snapshot, quote validity, verified progress and the current
// observation. Callers must have the step lease and persist atomically.
func applyObservation(row *missionRow, obs Observation, origin, action string) []Event {
	reason := origin
	boughtBefore := row.Progress.Bought
	if pi := row.Pending; pi != nil {
		action = pi.Command
		reason = reconcile(row, obs, pi)
	}
	justBought := !boughtBefore && row.Progress.Bought
	if q := row.Progress.Quote; q != nil {
		switch {
		case q.RoomKey != obs.RoomKey:
			row.Progress.Quote = nil
			reason += "; quote dropped: room changed"
		case q.Price != obs.Price:
			row.Progress.Quote = nil
			reason += "; quote dropped: price changed"
		}
	}
	events := []Event{{
		Kind:        KindObserved,
		Action:      action,
		Reason:      reason,
		Step:        row.Steps,
		Observation: ptr(internalObservation(obs)),
	}}
	if row.Start == nil {
		start := obs
		row.Start = &start
		if !OwnWords(row.Spec.Goal) && (obs.Bread != 0 || obs.Skin != SkinEmpty) {
			row.State = StateEscalated
			row.Reason = "precondition: fresh start requires zero bread and empty skin"
			return append(events, Event{Kind: KindTerminal, Reason: row.Reason, Step: row.Steps})
		}
	}
	events = append(events, trackProgress(row, obs, justBought)...)
	cur := obs
	row.Current = &cur
	return events
}

func ptr(o Observation) *Observation { return &o }

// reconcile resolves a pending intent from an observation. A purchase is only
// ever resolved positively by exact deltas; a lost move needs two observations
// of the same room; a fill resolves either way because it is idempotent.
func reconcile(row *missionRow, obs Observation, pi *intent) string {
	cmd := pi.Command
	switch pi.Kind {
	case intentBuy:
		from := pi.From
		switch {
		case obs.Gold == from.Gold-pi.Price && obs.Bread == from.Bread+1:
			row.Pending = nil
			row.Progress.Bought = true
			settleHistory(row, cmd, fmt.Sprintf("%s (bought for %d)", cmd, pi.Price))
			restoreActive(row)
			return "purchase verified"
		case obs.Gold == from.Gold && obs.Bread == from.Bread:
			if pi.Status == statusSent || pi.Status == statusHandback {
				row.Pending = nil
				row.Spent -= pi.Price
				settleHistory(row, cmd, cmd+" (denied)")
				restoreActive(row)
				return "purchase denied"
			}
			pi.Status = statusUnknown
			markUnknown(row, cmd)
			return "purchase unverified"
		case pi.Status == statusHandback && obs.Bread == from.Bread+1 && obs.Gold < from.Gold:
			// The operator handed the mission back after an ambiguous outcome
			// and the world shows the loaf: coins left, but not the listed
			// price. The ledger takes the observed debit; nothing is retried.
			paid := from.Gold - obs.Gold
			row.Spent += paid - pi.Price
			row.Pending = nil
			row.Progress.Bought = true
			settleHistory(row, cmd, fmt.Sprintf("%s (bought for %d, listed %d)", cmd, paid, pi.Price))
			restoreActive(row)
			return fmt.Sprintf("purchase verified after handback: paid %d, listed %d", paid, pi.Price)
		case pi.Status == statusHandback:
			// Still ambiguous after the operator's decision to continue: the
			// reservation stays charged and the policy decides again from
			// fresh facts. Nothing is re-sent on the store's own account.
			row.Pending = nil
			settleHistory(row, cmd, cmd+" (closed by handback; outcome ambiguous)")
			restoreActive(row)
			return "purchase closed by handback: outcome ambiguous"
		default:
			pi.Status = statusUnknown
			markUnknown(row, cmd)
			return "purchase outcome ambiguous"
		}
	case intentMove:
		if obs.RoomKey != pi.From.RoomKey {
			row.Pending = nil
			restoreActive(row)
			return "moved"
		}
		if pi.Status == statusSent {
			row.Pending = nil
			settleHistory(row, cmd, cmd+" (no movement)")
			restoreActive(row)
			return "no movement"
		}
		pi.Unresolved++
		if pi.Unresolved >= 2 {
			row.Pending = nil
			settleHistory(row, cmd, cmd+" (no movement)")
			restoreActive(row)
			return "no movement"
		}
		pi.Status = statusUnknown
		markUnknown(row, cmd)
		return "movement unverified"
	case intentFill:
		row.Pending = nil
		if obs.Skin == SkinFull {
			restoreActive(row)
			return "skin full"
		}
		settleHistory(row, cmd, cmd+" (skin still empty)")
		restoreActive(row)
		return "skin still empty"
	case intentOther:
		if pi.Command == OptList && pi.Status == statusSent {
			// The reply carried no price; the verification observation may.
			if obs.Price > 0 {
				row.Progress.Quote = &quote{Price: obs.Price, RoomKey: obs.RoomKey, Step: row.Steps}
				settleHistory(row, cmd, fmt.Sprintf("%s (price %d)", cmd, obs.Price))
				row.Pending = nil
				return fmt.Sprintf("listed price %d", obs.Price)
			}
			settleHistory(row, cmd, cmd+" (no price)")
			row.Pending = nil
			return "no price listed"
		}
		row.Pending = nil
		restoreActive(row)
		return "reply lost; nothing to verify"
	}
	row.Pending = nil
	restoreActive(row)
	return "intent closed"
}

func markUnknown(row *missionRow, cmd string) {
	row.State = StateUnknown
	row.Reason = "outcome unknown: " + cmd
}

func restoreActive(row *missionRow) {
	if row.State == StateUnknown {
		row.State = StateActive
		row.Reason = ""
	}
}

// settleHistory replaces the trailing entry for cmd with its outcome.
func settleHistory(row *missionRow, cmd, text string) {
	if n := len(row.History); n > 0 && row.History[n-1] == cmd {
		row.History[n-1] = text
		return
	}
	appendHistory(row, text)
}

func appendHistory(row *missionRow, text string) {
	row.History = append(row.History, sanitizeText(text, 120))
	if len(row.History) > historyKept {
		row.History = row.History[len(row.History)-historyKept:]
	}
}

// trackProgress records verified phases and detects goal-order violations
// that only external changes can cause (the guards keep Store-dispatched
// commands in order).
func trackProgress(row *missionRow, obs Observation, justBought bool) []Event {
	if isTerminal(row.State) {
		return nil
	}
	p := &row.Progress
	var events []Event
	if p.WaterAt == 0 && obs.Skin == SkinFull {
		p.WaterAt, p.Tries = row.Steps, nil
		events = append(events, Event{Kind: KindObserved, Reason: "water verified: skin full", Step: row.Steps})
	}
	if p.BreadAt == 0 && obs.Bread > 0 {
		p.BreadAt, p.Tries = row.Steps, nil
		reason := "bread verified"
		if !justBought {
			p.ExternalBread++
			reason = "bread observed without a Store purchase"
		}
		events = append(events, Event{Kind: KindObserved, Reason: reason, Step: row.Steps})
	}
	if row.Spec.Goal == GoalWaterBread && p.BreadAt != 0 && p.WaterAt == 0 {
		row.State = StateEscalated
		row.Reason = "order violated: bread observed before water"
		events = append(events, Event{Kind: KindTerminal, Reason: row.Reason, Step: row.Steps})
	}
	if row.Spec.Goal == GoalBreadWater && p.WaterAt != 0 && p.BreadAt == 0 {
		row.State = StateEscalated
		row.Reason = "order violated: water observed before bread"
		events = append(events, Event{Kind: KindTerminal, Reason: row.Reason, Step: row.Steps})
	}
	return events
}

// guardReason returns why a dispatchable proposal must be withheld, or "".
func guardReason(row *missionRow, choice string) string {
	cur := row.Current
	if cur == nil {
		return "no observation"
	}
	switch {
	case strings.HasPrefix(choice, MovePrefix):
		dir := strings.TrimPrefix(choice, MovePrefix)
		if !slices.ContainsFunc(cur.Exits, func(e Exit) bool { return e.Direction == dir }) {
			return "no such exit"
		}
	case choice == OptRecall:
		if !cur.Recall {
			return "recall is not available"
		}
	case choice == OptBuy:
		if row.Progress.Bought {
			return "already purchased"
		}
		if cur.Bread != 0 {
			return "bread already carried"
		}
		if row.Spec.Goal == GoalWaterBread && row.Progress.WaterAt == 0 {
			return "order: fill skin first"
		}
		q := row.Progress.Quote
		if q == nil || q.RoomKey != cur.RoomKey || q.Price <= 0 || q.Price != cur.Price {
			return "no fresh price: list first"
		}
		if cur.Gold < q.Price {
			return "insufficient gold"
		}
		if row.Spent+q.Price > row.Spec.MaxSpend {
			return "spend budget"
		}
	case choice == OptFill:
		if row.Spec.Goal == GoalBreadWater && row.Progress.BreadAt == 0 {
			return "order: buy bread first"
		}
		if !cur.Fountain {
			return "no fountain here"
		}
		if cur.Skin != SkinEmpty {
			return "skin already full"
		}
	}
	return ""
}

// completionReason returns why finish must be rejected, or "" when the goal is
// verified from the current observation.
func completionReason(row *missionRow) string {
	cur := row.Current
	if row.Start == nil || cur == nil {
		return "no observation"
	}
	if cur.Skin != SkinFull {
		return "skin not full"
	}
	if cur.Bread == 0 {
		return "no bread"
	}
	if cur.Bread != 1 {
		return "unexpected bread count"
	}
	if row.Spec.Goal == GoalWaterBread && (row.Progress.WaterAt == 0 || row.Progress.BreadAt == 0) {
		return "order violated"
	}
	if row.Spec.Goal == GoalBreadWater && (row.Progress.BreadAt == 0 || row.Progress.WaterAt == 0) {
		return "order violated"
	}
	if cur.RoomKey != row.Start.RoomKey {
		return "not home"
	}
	return ""
}

// spendImpossible reports that the bread phase still needs a purchase while no
// budget remains.
func spendImpossible(row *missionRow) bool {
	return !OwnWords(row.Spec.Goal) && row.Progress.BreadAt == 0 && row.Spent >= row.Spec.MaxSpend
}

// intentKind classifies a dispatchable option. Commands without a
// verifiable effect are "other".
func intentKind(choice string) string {
	switch {
	case choice == OptBuy:
		return intentBuy
	case strings.HasPrefix(choice, MovePrefix), choice == OptRecall:
		return intentMove
	case choice == OptFill:
		return intentFill
	}
	return intentOther
}

// quotePrice is the price the Store would charge for a purchase right now.
func quotePrice(row *missionRow) int {
	if row.Progress.Quote == nil || row.Current == nil || row.Progress.Quote.RoomKey != row.Current.RoomKey {
		return 0
	}
	return row.Progress.Quote.Price
}
