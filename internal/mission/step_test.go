package mission

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

var homeKeys = []string{"key-home", "key-square", "key-bakery", "key-fountain"}

// Both goal orders complete from a fresh start with exactly one verified
// purchase, one dispatch per command and an explicit finish at home.
func TestStepCompletesWaterBread(t *testing.T) {
	s, clock := newTestStore(t, t.TempDir()+"/mission.db")
	st := mustStart(t, s, testSpec(GoalWaterBread, 30, 40, clock))
	w := newFakeWorld()
	p := newScript("move north", "move west", "fill skin fountain", "move east", "move east",
		"list", "buy bread", "move west", "move south", "finish")

	final := runSteps(t, s, st.ID, w, p, 20)
	last := final[len(final)-1]
	if last.State != StateCompleted || last.Reason != StateCompleted {
		t.Fatalf("state %s (%s); events:\n%s", last.State, last.Reason, strings.Join(eventTrail(events(t, s, st.ID)), "\n"))
	}
	if last.Steps != 10 || last.Spent != 28 {
		t.Fatalf("steps=%d spent=%d, want 10/28", last.Steps, last.Spent)
	}
	if last.Current.Bread != 1 || last.Current.Skin != SkinFull || last.Current.Gold != 12 || last.Current.Room != "Temple Altar" {
		t.Fatalf("final observation %+v", last.Current)
	}
	evs := events(t, s, st.ID)
	if n := countKind(evs, KindDispatch); n != 9 {
		t.Fatalf("dispatch events = %d, want 9: %v", n, eventTrail(evs))
	}
	if n := countDispatch(evs, OptBuy); n != 1 {
		t.Fatalf("buy dispatches = %d, want 1", n)
	}
	if got := w.actLogCopy(); len(got) != 9 || got[len(got)-1] != "move south" {
		t.Fatalf("world acted %v", got)
	}
	if p.Calls() != 10 {
		t.Fatalf("policy calls = %d, want 10", p.Calls())
	}
	assertNoRoomKey(t, last, homeKeys...)
	assertNoRoomKey(t, evs, homeKeys...)
	assertNoRoomKey(t, p.Requests(), homeKeys...)
	for _, r := range p.Requests() {
		if r.Current.RoomKey != "" || r.Start.RoomKey != "" {
			t.Fatalf("request carries a room key: %+v", r.Current)
		}
		if !strings.Contains(strings.Join(r.Options, "|"), "wait") || !strings.Contains(strings.Join(r.Options, "|"), OptFinish) {
			t.Fatalf("menu lost fixed options: %v", r.Options)
		}
	}
	// Every visible exit is offered, in observation order, before the fixed menu.
	first := p.Requests()[0]
	want := []string{"move north", OptList, OptBuy, OptFill, OptHelpFill, OptHelpBuy, OptLook, OptWait, OptAsk, OptEscalate, OptFinish}
	if strings.Join(first.Options, ",") != strings.Join(want, ",") {
		t.Fatalf("options = %v", first.Options)
	}
	if strings.Join(p.Requests()[1].Options, ",") != "move south,move east,move west,"+strings.Join(want[1:], ",") {
		t.Fatalf("square options = %v", p.Requests()[1].Options)
	}
	// A passive observation preserves the quote in the same room; moving drops it.
	listed := p.Requests()[5].Current
	if listed.Price != 0 || listed.Room != "Bakery" {
		t.Fatalf("request before list: %+v", listed)
	}
	quoted := p.Requests()[6].Current
	if quoted.Price != 28 {
		t.Fatalf("request after list: price %d", quoted.Price)
	}
	// The finish decision saw the home room by name only.
	fin := p.Requests()[9]
	if fin.Current.Room != "Temple Altar" || fin.Steps != 9 || fin.Spent != 28 {
		t.Fatalf("finish request: %+v", fin)
	}
	if tail := fin.History; len(tail) != 9 || tail[0] != "move north" || tail[6] != "buy bread (bought for 28)" {
		t.Fatalf("history = %v", tail)
	}
	term := lastEvent(evs, KindTerminal)
	if term == nil || term.Action != OptFinish || term.Reason != StateCompleted {
		t.Fatalf("terminal event = %+v", term)
	}
}

func TestStepCompletesBreadWater(t *testing.T) {
	s, clock := newTestStore(t, t.TempDir()+"/mission.db")
	st := mustStart(t, s, testSpec(GoalBreadWater, 30, 40, clock))
	w := newFakeWorld()
	// The fill at the bakery is refused by the order guard before anything else.
	p := newScript("move north", "move east", "fill skin fountain", "list", "buy bread",
		"move west", "move west", "fill skin fountain", "move east", "move south", "finish")

	final := runSteps(t, s, st.ID, w, p, 20)
	last := final[len(final)-1]
	if last.State != StateCompleted || last.Steps != 11 || last.Spent != 28 {
		t.Fatalf("state %s steps %d spent %d; events:\n%s", last.State, last.Steps, last.Spent, strings.Join(eventTrail(events(t, s, st.ID)), "\n"))
	}
	evs := events(t, s, st.ID)
	trail := strings.Join(eventTrail(evs), "\n")
	if !strings.Contains(trail, "blocked "+OptFill+" [order: buy bread first]") {
		t.Fatalf("expected order block: %s", trail)
	}
	if countDispatch(evs, OptFill) != 1 || countDispatch(evs, OptBuy) != 1 {
		t.Fatalf("dispatches: %v", eventTrail(evs))
	}
	if got := w.actLogCopy(); strings.Contains(strings.Join(got, ","), "fill skin fountain,fill") || len(got) != 9 {
		t.Fatalf("world acted %v", got)
	}
}

// Guards keep a water-bread mission in order: no purchase before the skin
// is verified full, even with a valid quote and enough gold.
func TestStepBuyBeforeWaterIsBlocked(t *testing.T) {
	s, clock := newTestStore(t, t.TempDir()+"/mission.db")
	st := mustStart(t, s, testSpec(GoalWaterBread, 20, 40, clock))
	w := newFakeWorld()
	p := newScript("move north", "move east", "list", "buy bread", "buy bread", "escalate")

	final := runSteps(t, s, st.ID, w, p, 10)
	last := final[len(final)-1]
	if last.State != StateEscalated || last.Reason != "voluntary escalation" {
		t.Fatalf("state %s %s", last.State, last.Reason)
	}
	evs := events(t, s, st.ID)
	if countDispatch(evs, OptBuy) != 0 {
		t.Fatalf("purchase dispatched: %v", eventTrail(evs))
	}
	if last.Spent != 0 || last.Steps != 6 {
		t.Fatalf("spent %d steps %d", last.Spent, last.Steps)
	}
	for i, e := range evs {
		if e.Kind == KindBlocked && (e.Reason != "order: fill skin first") {
			t.Fatalf("event %d blocked for %q", i, e.Reason)
		}
	}
	term := lastEvent(evs, KindTerminal)
	prop := evs[len(evs)-2]
	if term == nil || term.Action != OptEscalate || prop.Kind != KindProposed || prop.Action != OptEscalate || prop.Reason != "accepted" {
		t.Fatalf("voluntary escalation must be a proposal: %v", eventTrail(evs[len(evs)-2:]))
	}
}

// A quote is only valid in the room where it was listed and until a purchase
// is attempted. Stale quotes are blocked without a dispatch.
func TestStepStalePriceIsBlocked(t *testing.T) {
	s, clock := newTestStore(t, t.TempDir()+"/mission.db")
	st := mustStart(t, s, testSpec(GoalBreadWater, 30, 40, clock))
	w := newFakeWorld()
	// list at the bakery, leave, come back, try to buy on the old quote.
	p := newScript("move north", "move east", "list", "move west", "move east", "buy bread", "list", "buy bread", "escalate")

	final := runSteps(t, s, st.ID, w, p, 12)
	last := final[len(final)-1]
	evs := events(t, s, st.ID)
	if last.Spent != 28 {
		t.Fatalf("spent %d; events:\n%s", last.Spent, strings.Join(eventTrail(evs), "\n"))
	}
	blocks := 0
	for _, e := range evs {
		if e.Kind == KindBlocked && e.Action == OptBuy {
			blocks++
			if e.Reason != "no fresh price: list first" {
				t.Fatalf("block reason %q", e.Reason)
			}
		}
	}
	if blocks != 1 {
		t.Fatalf("expected one stale-quote block, got %d: %v", blocks, eventTrail(evs))
	}
	// The request after returning showed no quote even though the policy remembered one.
	if r := p.Requests()[5].Current; r.Price != 0 || r.Room != "Bakery" {
		t.Fatalf("stale quote visible to policy: %+v", r)
	}
	// After the verified purchase a second buy is blocked even with a fresh list.
	second := 0
	for _, e := range evs {
		if e.Kind == KindBlocked && e.Reason == "bread already carried" {
			second++
		}
	}
	if second != 0 {
		t.Fatalf("unexpected second-block: %v", eventTrail(evs))
	}
}

// The adapter reporting a different price than the stored quote invalidates it.
func TestStepChangedPriceInvalidatesQuote(t *testing.T) {
	s, clock := newTestStore(t, t.TempDir()+"/mission.db")
	st := mustStart(t, s, testSpec(GoalBreadWater, 30, 40, clock))
	w := newFakeWorld()
	p := newScript("move north", "move east", "list", "buy bread", "escalate")
	steps := runSteps(t, s, st.ID, w, p, 5)
	_ = steps
	evs := events(t, s, st.ID)
	if countDispatch(evs, OptBuy) != 1 {
		t.Fatalf("expected a purchase, got %v", eventTrail(evs))
	}
	// Re-run with the shop raising its price between list and buy.
	s2, clock2 := newTestStore(t, t.TempDir()+"/mission.db")
	st2 := mustStart(t, s2, testSpec(GoalBreadWater, 30, 40, clock2))
	w2 := newFakeWorld()
	var bump bool
	w2.mutate = func(o *Observation) {
		if bump && o.Price > 0 {
			o.Price = 30
		}
	}
	p2 := newScript("move north", "move east", "list", "buy bread", "escalate")
	p2.onChoose = func() {
		if p2.Calls() == 3 {
			bump = true
		}
	}
	runSteps(t, s2, st2.ID, w2, p2, 6)
	evs2 := events(t, s2, st2.ID)
	if countDispatch(evs2, OptBuy) != 0 {
		t.Fatalf("purchase dispatched on a changed price: %v", eventTrail(evs2))
	}
	if lastEvent(evs2, KindBlocked) == nil || lastEvent(evs2, KindBlocked).Reason != "no fresh price: list first" {
		t.Fatalf("events: %v", eventTrail(evs2))
	}
	for _, e := range evs2 {
		if e.Kind == KindObserved && strings.Contains(e.Reason, "quote dropped: price changed") {
			return
		}
	}
	t.Fatalf("quote drop not recorded: %v", eventTrail(evs2))
}

// Insufficient gold and the spend budget block without a dispatch.
func TestStepFundsAndBudgetGuards(t *testing.T) {
	cases := []struct {
		name     string
		gold     int
		maxSpend int
		want     string
	}{
		{"insufficient gold", 20, 40, "insufficient gold"},
		{"spend budget", 40, 20, "spend budget"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, clock := newTestStore(t, t.TempDir()+"/mission.db")
			st := mustStart(t, s, testSpec(GoalBreadWater, 20, tc.maxSpend, clock))
			w := newFakeWorld()
			w.gold = tc.gold
			p := newScript("move north", "move east", "list", "buy bread", "escalate")
			final := runSteps(t, s, st.ID, w, p, 8)
			last := final[len(final)-1]
			evs := events(t, s, st.ID)
			if countDispatch(evs, OptBuy) != 0 || last.Spent != 0 {
				t.Fatalf("purchase dispatched or charged: spent %d %v", last.Spent, eventTrail(evs))
			}
			found := false
			for _, e := range evs {
				if e.Kind == KindBlocked && e.Action == OptBuy && e.Reason == tc.want {
					found = true
				}
			}
			if !found {
				t.Fatalf("missing %q block: %v", tc.want, eventTrail(evs))
			}
			if last.State != StateEscalated {
				t.Fatalf("state %s", last.State)
			}
		})
	}
}

// A missing or contradictory observation is an error, never a zero: no step
// is charged and the policy is not consulted.
func TestStepMissingObservationIsError(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(o *Observation)
	}{
		{"skin unknown", func(o *Observation) { o.Skin = "half" }},
		{"skin missing", func(o *Observation) { o.Skin = "" }},
		{"no room key", func(o *Observation) { o.RoomKey = "" }},
		{"no room name", func(o *Observation) { o.Room = "" }},
		{"negative gold", func(o *Observation) { o.Gold = -1 }},
		{"negative price", func(o *Observation) { o.Price = -5 }},
		{"duplicate exit", func(o *Observation) { o.Exits = append(o.Exits, o.Exits[0]) }},
		{"empty exit", func(o *Observation) { o.Exits = []Exit{{Direction: ""}} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, clock := newTestStore(t, t.TempDir()+"/mission.db")
			st := mustStart(t, s, testSpec(GoalWaterBread, 10, 40, clock))
			w := newFakeWorld()
			w.mutate = tc.mutate
			p := newScript("wait")
			got, err := s.Step(context.Background(), st.ID, w, p)
			if err == nil || CodeOf(err) != CodeUnavailable || !strings.Contains(err.Error(), "observation unavailable") {
				t.Fatalf("err = %v", err)
			}
			if got.State != StateActive || got.Steps != 0 || p.Calls() != 0 {
				t.Fatalf("state %s steps %d policy calls %d", got.State, got.Steps, p.Calls())
			}
			// The mission resumes cleanly once observations are valid again.
			w.mutate = nil
			got, err = s.Step(context.Background(), st.ID, w, p)
			if err != nil || got.Steps != 1 || p.Calls() != 1 {
				t.Fatalf("recovery = %v steps %d calls %d", err, got.Steps, p.Calls())
			}
		})
	}
	t.Run("observe error", func(t *testing.T) {
		s, clock := newTestStore(t, t.TempDir()+"/mission.db")
		st := mustStart(t, s, testSpec(GoalWaterBread, 10, 40, clock))
		w := newFakeWorld()
		w.observeErr = errors.New("socket closed")
		p := newScript("wait")
		got, err := s.Step(context.Background(), st.ID, w, p)
		if err == nil || CodeOf(err) != CodeUnavailable || strings.Contains(err.Error(), "socket") {
			t.Fatalf("err = %v", err)
		}
		if got.State != StateActive || got.Steps != 0 || p.Calls() != 0 {
			t.Fatalf("state %s steps %d", got.State, got.Steps)
		}
	})
}

func mustGet(t *testing.T, s *Store, id string) Status {
	t.Helper()
	st, err := s.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	return st
}

// A lost purchase reply is never retried blindly: the mission records the
// uncertainty, keeps the charge and verifies only from an observation with
// the exact deltas.
func TestStepLostPurchaseReplyVerifiedByObservation(t *testing.T) {
	s, clock := newTestStore(t, t.TempDir()+"/mission.db")
	st := mustStart(t, s, testSpec(GoalBreadWater, 30, 40, clock))
	w := newFakeWorld()
	// Act call 4 is "buy bread" (north, east, list, buy): deliver, lose the reply.
	w.setActFailure(4, actFailure{deliver: true})
	p := newScript("move north", "move east", "list", "buy bread", "move west", "move west", "fill skin fountain", "move east", "move south", "finish")

	var after Status
	var err error
	for i := 0; i < 4; i++ {
		after, err = s.Step(context.Background(), st.ID, w, p)
		if err != nil {
			t.Fatalf("step %d: %v", i+1, err)
		}
	}
	// The verification observation inside the same step saw the exact deltas.
	if after.State != StateActive || after.Spent != 28 || after.Current.Bread != 1 {
		t.Fatalf("after lost reply: %s %s spent %d bread %d", after.State, after.Reason, after.Spent, after.Current.Bread)
	}
	trail := eventTrail(events(t, s, st.ID))
	joined := strings.Join(trail, "\n")
	if !strings.Contains(joined, "observed buy bread [send outcome unknown]\nobserved buy bread [purchase verified]") {
		t.Fatalf("missing unknown-then-verified sequence:\n%s", joined)
	}
	final := runSteps(t, s, st.ID, w, p, 10)
	last := final[len(final)-1]
	if last.State != StateCompleted || last.Spent != 28 || last.Steps != 10 {
		t.Fatalf("state %s spent %d steps %d; events:\n%s", last.State, last.Spent, last.Steps, joined)
	}
	evs := events(t, s, st.ID)
	if countDispatch(evs, OptBuy) != 1 {
		t.Fatalf("purchase repeated: %v", trail)
	}
	if got := w.actLogCopy(); strings.Count(strings.Join(got, ","), OptBuy) != 1 {
		t.Fatalf("world saw %v", got)
	}
	row := loadRow(t, s, st.ID)
	if row.State != StateActive && row.State != StateCompleted || row.Progress.Bought != true || row.Pending != nil {
		t.Fatalf("row after verification: %+v", row.Progress)
	}
}

// A purchase that never happened cannot be told apart from one whose reply
// was lost: the mission stays unknown until a human takes over. The handback
// keeps the reserved charge only until the next fresh observation verifies
// that nothing was bought; the refund precedes any new decision, so the
// ledger never charges a purchase the world did not make (stress lane
// reproducer: spent 2x price after takeover+resume closed a failed buy).
func TestStepLostPurchaseUnresolvedNeedsTakeover(t *testing.T) {
	s, clock := newTestStore(t, t.TempDir()+"/mission.db")
	st := mustStart(t, s, testSpec(GoalBreadWater, 30, 60, clock))
	w := newFakeWorld()
	w.setActFailure(4, actFailure{deliver: false})
	p := newScript("move north", "move east", "list", "buy bread", "list", "buy bread", "move west", "move west",
		"fill skin fountain", "move east", "move south", "finish")

	for i := 0; i < 4; i++ {
		st2, err := s.Step(context.Background(), st.ID, w, p)
		if err != nil {
			t.Fatal(err)
		}
		if i == 3 && (st2.State != StateUnknown || !strings.HasPrefix(st2.Reason, "outcome unknown: buy bread")) {
			t.Fatalf("after lost purchase: %s %s", st2.State, st2.Reason)
		}
	}
	if row := loadRow(t, s, st.ID); row.Spent != 28 || row.Pending == nil || row.Pending.Status != statusUnknown {
		t.Fatalf("charge/intent must persist while unknown: spent %d pending %+v", row.Spent, row.Pending)
	}
	// Further steps only re-observe; they never consult the policy or dispatch.
	calls := p.Calls()
	acted := len(w.actLogCopy())
	observed, _ := w.counts()
	for i := 0; i < 3; i++ {
		st2, err := s.Step(context.Background(), st.ID, w, p)
		if err != nil {
			t.Fatal(err)
		}
		if st2.State != StateUnknown {
			t.Fatalf("state %s", st2.State)
		}
	}
	observed2, _ := w.counts()
	if p.Calls() != calls || len(w.actLogCopy()) != acted || observed2 <= observed {
		t.Fatalf("unknown mission must only re-observe: policy %d->%d acts %d->%d obs %d->%d", calls, p.Calls(), acted, len(w.actLogCopy()), observed, observed2)
	}
	if _, err := s.Control(context.Background(), st.ID, VerbResume); !errors.Is(err, ErrUnresolved) {
		t.Fatalf("resume on unknown = %v", err)
	}
	if _, err := s.Control(context.Background(), st.ID, VerbPause); !errors.Is(err, ErrUnresolved) {
		t.Fatalf("pause on unknown = %v", err)
	}
	if got := mustGet(t, s, st.ID); got.State != StateUnknown || got.Spent != 28 {
		t.Fatalf("status while unknown %+v", got)
	}
	// Human takeover, then handback: the pending purchase stays on record for
	// verification; its charge is kept until the next observation settles it.
	if _, err := s.Control(context.Background(), st.ID, VerbTakeover); err != nil {
		t.Fatal(err)
	}
	if got := mustGet(t, s, st.ID); got.State != StateTakeover || got.Spent != 28 {
		t.Fatalf("takeover status %+v", got)
	}
	// Stepping under takeover does nothing.
	if got, err := s.Step(context.Background(), st.ID, w, p); err != nil || got.State != StateTakeover || p.Calls() != calls {
		t.Fatalf("step under takeover = %v %s", err, got.State)
	}
	hand, err := s.Control(context.Background(), st.ID, VerbResume)
	if err != nil || hand.State != StateActive {
		t.Fatalf("handback = %v %s", err, hand.State)
	}
	evs := events(t, s, st.ID)
	ctrl := lastEvent(evs, KindControl)
	if ctrl == nil || ctrl.Reason != "takeover (pending buy bread kept for verification)" {
		t.Fatalf("handback event = %+v", ctrl)
	}
	if got := mustGet(t, s, st.ID); got.State != StateActive || got.Spent != 28 {
		t.Fatalf("status after handback %+v (charge kept until verified)", got)
	}
	// The first step after the handback only verifies: the world shows no
	// debit and no bread, so the reservation is refunded ("purchase denied")
	// before the policy is consulted again.
	first, err := s.Step(context.Background(), st.ID, w, p)
	if err != nil || p.Calls() != calls {
		t.Fatalf("verification step = %v policy calls %d->%d", err, calls, p.Calls())
	}
	if evs := events(t, s, st.ID); lastEvent(evs, KindObserved).Reason != "purchase denied" {
		t.Fatalf("handback verification = %+v", lastEvent(evs, KindObserved))
	}
	if first.Spent != 0 || loadRow(t, s, st.ID).Pending != nil {
		t.Fatalf("refund after verified no-effect purchase: spent %d", first.Spent)
	}
	// The policy re-lists (the quote was dropped) and buys once more within
	// the remaining budget; the ledger equals the one debit the world made.
	final := runSteps(t, s, st.ID, w, p, 12)
	last := final[len(final)-1]
	evs = events(t, s, st.ID)
	trail := eventTrail(evs)
	if last.State != StateCompleted || last.Steps != 12 || last.Spent != 28 {
		t.Fatalf("state %s steps %d spent %d (want the single world debit); events:\n%s", last.State, last.Steps, last.Spent, strings.Join(trail, "\n"))
	}
	// The world itself holds exactly one loaf: the ledger's single charge is
	// the single debit it made.
	if obs, err := w.Observe(context.Background()); err != nil || obs.Bread != 1 {
		t.Fatalf("world after handback: %+v err=%v", obs, err)
	}
	if countDispatch(evs, OptBuy) != 2 {
		t.Fatalf("buy dispatches = %d; %v", countDispatch(evs, OptBuy), trail)
	}
	second := -1
	for i, e := range evs {
		if e.Kind == KindDispatch && e.Action == OptBuy {
			second = i
		}
	}
	previous := ""
	for i := second - 1; i >= 0; i-- {
		if evs[i].Kind == KindDispatch {
			previous = evs[i].Action
			break
		}
	}
	if second < 1 || previous != OptList {
		t.Fatalf("retry must follow a fresh list: %v", trail[second-3:second+1])
	}
}

// A pre-send refusal from the world is a block, not an unknown outcome.
func TestStepNotSentRefusalKeepsMissionActive(t *testing.T) {
	s, clock := newTestStore(t, t.TempDir()+"/mission.db")
	st := mustStart(t, s, testSpec(GoalBreadWater, 30, 40, clock))
	w := newFakeWorld()
	w.setActFailure(1, actFailure{notSent: true, reason: "room changed since list"})
	p := newScript("move north", "move north", "move east", "list", "buy bread", "move west", "move west",
		"fill skin fountain", "move east", "move south", "finish")
	final := runSteps(t, s, st.ID, w, p, 14)
	last := final[len(final)-1]
	if last.State != StateCompleted {
		t.Fatalf("state %s; events:\n%s", last.State, strings.Join(eventTrail(events(t, s, st.ID)), "\n"))
	}
	evs := events(t, s, st.ID)
	blocks := 0
	for _, e := range evs {
		if e.Kind == KindBlocked && e.Action == "move north" && strings.Contains(e.Reason, "world did not send") {
			blocks++
		}
	}
	if blocks != 1 {
		t.Fatalf("not-sent blocks = %d: %v", blocks, eventTrail(evs))
	}
	if !strings.Contains(strings.Join(p.Requests()[2].History, "|"), "move north (not sent)") {
		t.Fatalf("history = %v", p.Requests()[2].History)
	}
}

// A refusal by the game is verified: no charge, quote dropped, no unknown.
func TestStepDeniedPurchaseReleasesCharge(t *testing.T) {
	s, clock := newTestStore(t, t.TempDir()+"/mission.db")
	st := mustStart(t, s, testSpec(GoalBreadWater, 30, 40, clock))
	w := newFakeWorld()
	w.denyBuy = true
	p := newScript("move north", "move east", "list", "buy bread", "buy bread", "escalate")
	final := runSteps(t, s, st.ID, w, p, 8)
	last := final[len(final)-1]
	if last.State != StateEscalated || last.Spent != 0 {
		t.Fatalf("state %s spent %d", last.State, last.Spent)
	}
	evs := events(t, s, st.ID)
	if countDispatch(evs, OptBuy) != 1 {
		t.Fatalf("denied purchase must be dispatched exactly once: %v", eventTrail(evs))
	}
	if lastEvent(evs, KindBlocked).Reason != "no fresh price: list first" {
		t.Fatalf("quote must be dropped after an attempt: %v", eventTrail(evs))
	}
	denied := false
	for _, e := range evs {
		if e.Kind == KindObserved && e.Reason == "purchase denied" {
			denied = true
		}
	}
	if !denied {
		t.Fatalf("no denial event: %v", eventTrail(evs))
	}
	if !strings.Contains(strings.Join(p.Requests()[4].History, "|"), "buy bread (denied)") {
		t.Fatalf("history = %v", p.Requests()[4].History)
	}
}

// An adapter that returns a pre-action snapshot from Act is corrected by the
// verification observation.
func TestStepStaleActSnapshotIsProbed(t *testing.T) {
	s, clock := newTestStore(t, t.TempDir()+"/mission.db")
	st := mustStart(t, s, testSpec(GoalBreadWater, 30, 40, clock))
	w := newFakeWorld()
	w.staleActSnap = true
	p := newScript("move north", "move east", "list", "buy bread", "move west", "move west", "fill skin fountain", "move east", "move south", "finish")
	final := runSteps(t, s, st.ID, w, p, 14)
	last := final[len(final)-1]
	if last.State != StateCompleted || last.Spent != 28 {
		t.Fatalf("state %s spent %d; events:\n%s", last.State, last.Spent, strings.Join(eventTrail(events(t, s, st.ID)), "\n"))
	}
	evs := events(t, s, st.ID)
	observed, acted := w.counts()
	if observed <= acted {
		t.Fatalf("expected a verification observation per stale command, got %d observations for %d acts", observed, acted)
	}
	for _, e := range evs {
		if strings.Contains(e.Reason, "denied") || strings.Contains(e.Reason, "no movement") || strings.Contains(e.Reason, "still empty") {
			t.Fatalf("stale snapshot misread: %v", eventTrail(evs))
		}
	}
}

// Finish is deliberate: it is rejected away from home, before the skin is
// full and before the bread is bought, and a final wait never completes.
func TestStepFinishRequiresVerifiedGoalAtHome(t *testing.T) {
	cases := []struct {
		name   string
		goal   string
		script []string
		want   string
	}{
		{"early at home", GoalWaterBread, []string{"finish", "escalate"}, "skin not full"},
		{"wrong room with everything", GoalWaterBread, []string{"move north", "move west", "fill skin fountain", "move east", "move east", "list", "buy bread", "finish", "escalate"}, "not home"},
		{"home without bread", GoalWaterBread, []string{"move north", "move west", "fill skin fountain", "move east", "move south", "finish", "escalate"}, "no bread"},
		{"home without water", GoalBreadWater, []string{"move north", "move east", "list", "buy bread", "move west", "move south", "finish", "escalate"}, "skin not full"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, clock := newTestStore(t, t.TempDir()+"/mission.db")
			st := mustStart(t, s, testSpec(tc.goal, 30, 40, clock))
			w := newFakeWorld()
			p := newScript(tc.script...)
			final := runSteps(t, s, st.ID, w, p, 20)
			last := final[len(final)-1]
			evs := events(t, s, st.ID)
			if last.State != StateEscalated {
				t.Fatalf("state %s; events:\n%s", last.State, strings.Join(eventTrail(evs), "\n"))
			}
			found := false
			for _, e := range evs {
				if e.Kind == KindBlocked && e.Action == OptFinish && e.Reason == tc.want {
					found = true
				}
			}
			if !found {
				t.Fatalf("missing finish block %q: %v", tc.want, eventTrail(evs))
			}
			for _, e := range evs {
				if e.Kind == KindDispatch && (e.Action == OptFinish || e.Action == OptEscalate) {
					t.Fatalf("controller action dispatched: %+v", e)
				}
			}
			if strings.Contains(strings.Join(w.actLogCopy(), ","), OptFinish) {
				t.Fatalf("world saw finish")
			}
		})
	}
}

func TestStepFinalWaitIsNotFinish(t *testing.T) {
	s, clock := newTestStore(t, t.TempDir()+"/mission.db")
	st := mustStart(t, s, testSpec(GoalWaterBread, 30, 40, clock))
	w := newFakeWorld()
	p := newScript("move north", "move west", "fill skin fountain", "move east", "move east", "list", "buy bread", "move west", "move south",
		"wait", "wait", "wait", "finish")
	final := runSteps(t, s, st.ID, w, p, 20)
	afterWaits := final[11]
	if afterWaits.State != StateActive {
		t.Fatalf("waiting at home completed the mission: %s", afterWaits.State)
	}
	last := final[len(final)-1]
	if last.State != StateCompleted || last.Steps != 13 {
		t.Fatalf("state %s steps %d", last.State, last.Steps)
	}
	if got := w.actLogCopy(); len(got) != 9 {
		t.Fatalf("wait must not reach the world: %v", got)
	}
	evs := events(t, s, st.ID)
	waits := 0
	for _, e := range evs {
		if e.Kind == KindProposed && e.Action == OptWait {
			waits++
		}
	}
	if waits != 3 || countKind(evs, KindDispatch) != 9 {
		t.Fatalf("waits %d dispatches %d: %v", waits, countKind(evs, KindDispatch), eventTrail(evs))
	}
	h := p.Requests()[12].History
	if h[len(h)-2] != "wait" || h[len(h)-1] != "wait" {
		t.Fatalf("history = %v", h)
	}
}

// An invalid proposal and a policy error are charged but never dispatched.
func TestStepInvalidProposalAndPolicyError(t *testing.T) {
	s, clock := newTestStore(t, t.TempDir()+"/mission.db")
	st := mustStart(t, s, testSpec(GoalWaterBread, 5, 40, clock))
	w := newFakeWorld()
	p := newScript("jump\n\x1b[31m", "move up", "finish", "wait", "wait")
	st1, err := s.Step(context.Background(), st.ID, w, p)
	if err != nil || st1.Steps != 1 || st1.State != StateActive {
		t.Fatalf("step1 = %v %d %s", err, st1.Steps, st1.State)
	}
	evs := events(t, s, st.ID)
	prop := lastEvent(evs, KindProposed)
	if prop == nil || prop.Reason != "invalid option" || prop.Action != "jump [31m" {
		t.Fatalf("proposal event = %+v", prop)
	}
	if countKind(evs, KindDispatch) != 0 || len(w.actLogCopy()) != 0 {
		t.Fatalf("invalid proposal dispatched: %v", eventTrail(evs))
	}
	p.failAt[2] = errors.New("provider 503")
	st2, err := s.Step(context.Background(), st.ID, w, p)
	if err == nil || CodeOf(err) != CodeUnavailable || strings.Contains(err.Error(), "503") {
		t.Fatalf("policy error = %v", err)
	}
	if st2.State != StateActive || st2.Steps != 2 {
		t.Fatalf("after policy error: %s %d", st2.State, st2.Steps)
	}
	// Budget: five decisions at most, then exhausted without a policy call.
	var last Status
	for i := 0; i < 5; i++ {
		last, err = s.Step(context.Background(), st.ID, w, p)
		if err != nil {
			t.Fatalf("step %d: %v", i+3, err)
		}
		if last.State != StateActive {
			break
		}
	}
	if last.State != StateExhausted || last.Reason != "steps" || last.Steps != 5 || p.Calls() != 5 {
		t.Fatalf("last = %s %s steps %d calls %d", last.State, last.Reason, last.Steps, p.Calls())
	}
	again, err := s.Step(context.Background(), st.ID, w, p)
	if err != nil || again.State != StateExhausted || p.Calls() != 5 {
		t.Fatalf("terminal mission stepped: %v %d", err, p.Calls())
	}
	term := lastEvent(events(t, s, st.ID), KindTerminal)
	if term == nil || term.Reason != "steps" {
		t.Fatalf("terminal = %+v", term)
	}
}

// A spend budget of zero can never buy: the mission exhausts on the first
// step without consulting the policy.
func TestStepSpendBudgetZeroExhausts(t *testing.T) {
	s, clock := newTestStore(t, t.TempDir()+"/mission.db")
	st := mustStart(t, s, testSpec(GoalBreadWater, 10, 0, clock))
	w := newFakeWorld()
	p := newScript("wait")
	got, err := s.Step(context.Background(), st.ID, w, p)
	if err != nil || got.State != StateExhausted || got.Reason != "spend" {
		t.Fatalf("got %s %s %v", got.State, got.Reason, err)
	}
	if p.Calls() != 0 {
		t.Fatalf("policy consulted %d times", p.Calls())
	}
}

// The absolute deadline ends the mission without touching the world.
func TestStepDeadlineExhaustsWithoutWorldAccess(t *testing.T) {
	s, clock := newTestStore(t, t.TempDir()+"/mission.db")
	st := mustStart(t, s, testSpec(GoalWaterBread, 30, 40, clock))
	w := newFakeWorld()
	p := newScript("wait", "wait")
	if _, err := s.Step(context.Background(), st.ID, w, p); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Hour + time.Second)
	before, _ := w.counts()
	got, err := s.Step(context.Background(), st.ID, w, p)
	if err != nil || got.State != StateExhausted || got.Reason != "deadline" {
		t.Fatalf("got %s %s %v", got.State, got.Reason, err)
	}
	after, _ := w.counts()
	if after != before {
		t.Fatalf("world accessed after deadline: %d -> %d", before, after)
	}
	term := lastEvent(events(t, s, st.ID), KindTerminal)
	if term == nil || term.Reason != "deadline" {
		t.Fatalf("terminal = %+v", term)
	}
}

// Bread appearing before the skin is filled (an external change) makes a
// water-bread mission impossible; the harness ends it without a proposal.
func TestStepOrderViolationByExternalChange(t *testing.T) {
	s, clock := newTestStore(t, t.TempDir()+"/mission.db")
	st := mustStart(t, s, testSpec(GoalWaterBread, 30, 40, clock))
	w := newFakeWorld()
	p := newScript("wait", "wait")
	if _, err := s.Step(context.Background(), st.ID, w, p); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	w.bread = 1
	w.mu.Unlock()
	got, err := s.Step(context.Background(), st.ID, w, p)
	if err != nil || got.State != StateEscalated || !strings.HasPrefix(got.Reason, "order violated: bread observed before water") {
		t.Fatalf("got %s %s %v", got.State, got.Reason, err)
	}
	evs := events(t, s, st.ID)
	if p.Calls() != 1 {
		t.Fatalf("policy consulted after violation: %d", p.Calls())
	}
	for _, e := range evs {
		if e.Kind == KindProposed && e.Action == OptEscalate {
			t.Fatalf("harness escalation recorded as voluntary: %v", eventTrail(evs))
		}
	}
	term := lastEvent(evs, KindTerminal)
	if term == nil || !strings.HasPrefix(term.Reason, "order violated") {
		t.Fatalf("terminal = %+v", term)
	}
}

// The first observation must be a fresh start; otherwise the mission ends
// before any decision.
func TestStepPreconditionFreshStart(t *testing.T) {
	for name, setup := range map[string]func(w *fakeWorld){
		"bread carried": func(w *fakeWorld) { w.bread = 1 },
		"skin full":     func(w *fakeWorld) { w.skin = SkinFull },
	} {
		t.Run(name, func(t *testing.T) {
			s, clock := newTestStore(t, t.TempDir()+"/mission.db")
			st := mustStart(t, s, testSpec(GoalWaterBread, 30, 40, clock))
			w := newFakeWorld()
			setup(w)
			p := newScript("wait")
			got, err := s.Step(context.Background(), st.ID, w, p)
			if err != nil || got.State != StateEscalated || !strings.HasPrefix(got.Reason, "precondition: fresh start requires zero bread and empty skin") {
				t.Fatalf("got %s %s %v", got.State, got.Reason, err)
			}
			if p.Calls() != 0 || got.Steps != 0 {
				t.Fatalf("policy calls %d steps %d", p.Calls(), got.Steps)
			}
		})
	}
}

// Once a purchase is verified the mission never buys again, even if the
// bread later disappears: that would be a duplicate consequential command.
func TestStepNoRepurchaseAfterVerifiedPurchase(t *testing.T) {
	s, clock := newTestStore(t, t.TempDir()+"/mission.db")
	st := mustStart(t, s, testSpec(GoalBreadWater, 30, 60, clock))
	w := newFakeWorld()
	p := newScript("move north", "move east", "list", "buy bread", "list", "buy bread", "finish", "escalate")
	for i := 0; i < 4; i++ {
		if _, err := s.Step(context.Background(), st.ID, w, p); err != nil {
			t.Fatal(err)
		}
	}
	// The loaf vanishes (eaten, dropped, taken).
	w.mu.Lock()
	w.bread = 0
	w.mu.Unlock()
	final := runSteps(t, s, st.ID, w, p, 6)
	last := final[len(final)-1]
	evs := events(t, s, st.ID)
	trail := eventTrail(evs)
	if last.State != StateEscalated || countDispatch(evs, OptBuy) != 1 {
		t.Fatalf("state %s buys %d; events:\n%s", last.State, countDispatch(evs, OptBuy), strings.Join(trail, "\n"))
	}
	if !strings.Contains(strings.Join(trail, "|"), "blocked "+OptBuy+" [already purchased]") {
		t.Fatalf("second purchase must be blocked as already purchased:\n%s", strings.Join(trail, "\n"))
	}
	if !strings.Contains(strings.Join(trail, "|"), "blocked "+OptFinish+" [skin not full]") {
		t.Fatalf("finish with an unmet phase must be rejected:\n%s", strings.Join(trail, "\n"))
	}
	if !strings.Contains(strings.Join(p.Requests()[6].History, "|"), "buy bread (blocked: already purchased)") {
		t.Fatalf("history = %v", p.Requests()[5].History)
	}
}

// An adapter that refuses before sending with a harness-coded error (the
// "denied: ..." shape used by the Dark Pawns world) is a block, not an
// unknown outcome.
func TestStepCodedRefusalBeforeSendIsBlocked(t *testing.T) {
	s, clock := newTestStore(t, t.TempDir()+"/mission.db")
	st := mustStart(t, s, testSpec(GoalBreadWater, 30, 40, clock))
	w := newFakeWorld()
	w.setActFailure(4, actFailure{rawErr: codedError{"denied", "bread quote expired before purchase\x1b[0m"}})
	p := newScript("move north", "move east", "list", "buy bread", "list", "buy bread", "move west", "move west",
		"fill skin fountain", "move east", "move south", "finish")
	steps := runSteps(t, s, st.ID, w, p, 14)
	last := steps[len(steps)-1]
	if last.State != StateCompleted || last.Spent != 28 {
		t.Fatalf("state %s spent %d; events:\n%s", last.State, last.Spent, strings.Join(eventTrail(events(t, s, st.ID)), "\n"))
	}
	evs := events(t, s, st.ID)
	trail := eventTrail(evs)
	for _, e := range evs {
		if e.Kind == KindObserved && strings.Contains(e.Reason, "unknown") {
			t.Fatalf("refusal recorded as uncertainty: %v", trail)
		}
	}
	if !strings.Contains(strings.Join(trail, "|"), "blocked buy bread [world did not send: bread quote expired before purchase[0m]") {
		t.Fatalf("events: %v", trail)
	}
	if steps[3].Spent != 0 || steps[3].State != StateActive {
		t.Fatalf("charge must be released on refusal: %+v", steps[3])
	}
}

// When the verification observation fails after a delivered purchase, the
// intent stays pending and the next step settles it from its own observation
// before any decision.
func TestStepProbeFailureDefersVerificationToNextStep(t *testing.T) {
	s, clock := newTestStore(t, t.TempDir()+"/mission.db")
	st := mustStart(t, s, testSpec(GoalBreadWater, 30, 40, clock))
	w := newFakeWorld()
	w.staleActSnap = true
	w.onAct = func(cmd string) {
		if cmd == OptBuy {
			w.observeErrOnce = errors.New("probe timed out")
		}
	}
	p := newScript("move north", "move east", "list", "buy bread", "move west", "move west", "fill skin fountain", "move east", "move south", "finish")
	for i := 0; i < 3; i++ {
		if _, err := s.Step(context.Background(), st.ID, w, p); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Step(context.Background(), st.ID, w, p)
	if err == nil || !strings.Contains(err.Error(), "observation unavailable") {
		t.Fatalf("probe failure = %v", err)
	}
	if got.State != StateActive || got.Spent != 28 || got.Current.Bread != 0 {
		t.Fatalf("after probe failure: %s spent %d bread %d", got.State, got.Spent, got.Current.Bread)
	}
	if row := loadRow(t, s, st.ID); row.Pending == nil || row.Pending.Status != statusSent {
		t.Fatalf("intent must stay pending (sent): %+v", row.Pending)
	}
	calls := p.Calls()
	final := runSteps(t, s, st.ID, w, p, 10)
	if p.Calls() != calls+6 || len(final) != 6+1 {
		t.Fatalf("reconciliation step must not consult the policy: calls %d->%d steps %d", calls, p.Calls(), len(final))
	}
	last := final[len(final)-1]
	trail := strings.Join(eventTrail(events(t, s, st.ID)), "|")
	if last.State != StateCompleted || last.Spent != 28 || !strings.Contains(trail, "observed buy bread [purchase verified]") {
		t.Fatalf("state %s spent %d; events:\n%s", last.State, last.Spent, strings.Join(eventTrail(events(t, s, st.ID)), "\n"))
	}
}
