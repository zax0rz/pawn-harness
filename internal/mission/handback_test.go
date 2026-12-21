package mission

import (
	"context"
	"strings"
	"testing"
)

// An operator handback after an ambiguous purchase settles the ledger from
// the next fresh observation instead of closing the intent blind. Three
// outcomes are covered: a loaf at another price (observed debit), a lost
// purchase (charge kept, the policy decides again from fresh facts), and the
// pause/resume variant with no effect (refund). Nothing is re-sent on the
// store's own account and the ledger always equals what the world debited.
func TestStepHandbackSettlesAmbiguousPurchase(t *testing.T) {
	script := []string{"move north", "move east", OptList, OptBuy, "move west", "move west",
		OptFill, "move east", "move south", OptFinish}
	t.Run("loaf at an unlisted price takes the observed debit", func(t *testing.T) {
		s, clock := newTestStore(t, t.TempDir()+"/mission.db")
		st := mustStart(t, s, testSpec(GoalBreadWater, 30, 60, clock))
		w := newFakeWorld()
		p := newScript(script...)
		for i := 0; i < 3; i++ { // to the bakery and list at 28
			if _, err := s.Step(context.Background(), st.ID, w, p); err != nil {
				t.Fatal(err)
			}
		}
		w.mu.Lock()
		r := w.rooms["key-bakery"]
		r.price = 30 // the shop now charges two more than it listed
		w.rooms["key-bakery"] = r
		w.mu.Unlock()
		got, err := s.Step(context.Background(), st.ID, w, p)
		if err != nil || got.State != StateUnknown || !strings.Contains(got.Reason, OptBuy) || got.Spent != 28 {
			t.Fatalf("ambiguous purchase must park the mission: %v %+v", err, got)
		}
		if !strings.Contains(strings.Join(eventTrail(events(t, s, st.ID)), "|"), "observed buy bread [purchase outcome ambiguous]") {
			t.Fatalf("events:\n%s", strings.Join(eventTrail(events(t, s, st.ID)), "\n"))
		}
		for _, verb := range []string{VerbTakeover, VerbResume} {
			if _, err := s.Control(context.Background(), st.ID, verb); err != nil {
				t.Fatal(err)
			}
		}
		if row := loadRow(t, s, st.ID); row.Pending == nil || row.Pending.Status != statusHandback || row.Spent != 28 {
			t.Fatalf("handback must keep the reservation until verified: %+v spent %d", row.Pending, row.Spent)
		}
		calls := p.Calls()
		verified, err := s.Step(context.Background(), st.ID, w, p)
		if err != nil || p.Calls() != calls {
			t.Fatalf("verification step consulted the policy: %v (%d->%d)", err, calls, p.Calls())
		}
		last := lastEvent(events(t, s, st.ID), KindObserved)
		if last == nil || last.Reason != "purchase verified after handback: paid 30, listed 28" {
			t.Fatalf("verification = %+v", last)
		}
		if verified.State != StateActive || verified.Spent != 30 || verified.Current.Bread != 1 {
			t.Fatalf("ledger after handback: %+v", verified)
		}
		final := runSteps(t, s, st.ID, w, p, 10)
		evs := events(t, s, st.ID)
		if end := final[len(final)-1]; end.State != StateCompleted || end.Spent != 30 {
			t.Fatalf("final %+v; events:\n%s", end, strings.Join(eventTrail(evs), "\n"))
		}
		if countDispatch(evs, OptBuy) != 1 || countDispatch(evs, OptList) != 1 {
			t.Fatalf("a verified loaf must not be listed or bought again: %v", eventTrail(evs))
		}
		if obs, _ := w.Observe(context.Background()); obs.Gold != 10 || obs.Bread != 1 {
			t.Fatalf("world: %+v", obs)
		}
	})
	t.Run("lost purchase is closed with the charge kept and never re-sent blindly", func(t *testing.T) {
		s, clock := newTestStore(t, t.TempDir()+"/mission.db")
		st := mustStart(t, s, testSpec(GoalBreadWater, 30, 60, clock))
		w := newFakeWorld()
		w.mu.Lock()
		r := w.rooms["key-bakery"]
		r.price = 10
		w.rooms["key-bakery"] = r
		w.mu.Unlock()
		// The shop takes the coins but the loaf never arrives: a lost purchase
		// the store cannot resolve on its own.
		lw := &lostLoafWorld{fakeWorld: w}
		p := newScript("move north", "move east", OptList, OptBuy, OptList, OptBuy, "move west", "move west",
			OptFill, "move east", "move south", OptFinish)
		for i := 0; i < 4; i++ {
			if _, err := s.Step(context.Background(), st.ID, lw, p); err != nil {
				t.Fatal(err)
			}
		}
		if row := loadRow(t, s, st.ID); row.State != StateUnknown || row.Spent != 10 || row.Progress.Bought {
			t.Fatalf("lost purchase must park the mission: %s %s spent %d", row.State, row.Reason, row.Spent)
		}
		for _, verb := range []string{VerbTakeover, VerbResume} {
			if _, err := s.Control(context.Background(), st.ID, verb); err != nil {
				t.Fatal(err)
			}
		}
		calls := p.Calls()
		closed, err := s.Step(context.Background(), st.ID, lw, p)
		if err != nil || p.Calls() != calls {
			t.Fatalf("verification step consulted the policy: %v (%d->%d)", err, calls, p.Calls())
		}
		if last := lastEvent(events(t, s, st.ID), KindObserved); last == nil || last.Reason != "purchase closed by handback: outcome ambiguous" {
			t.Fatalf("verification = %+v", last)
		}
		if closed.State != StateActive || closed.Spent != 10 || closed.Current.Bread != 0 || loadRow(t, s, st.ID).Pending != nil {
			t.Fatalf("a closed lost purchase keeps its charge and leaves the mission active: %+v", closed)
		}
		// The operator chose to continue: the policy re-lists and buys once
		// more; the ledger shows both debits, the world made both.
		final := stepUntilQuiet(t, s, st.ID, lw, p, 10)
		evs := events(t, s, st.ID)
		if end := final; end.State != StateCompleted || end.Spent != 20 {
			t.Fatalf("final %+v; events:\n%s", end, strings.Join(eventTrail(evs), "\n"))
		}
		if countDispatch(evs, OptBuy) != 2 || countDispatch(evs, OptList) != 2 {
			t.Fatalf("the retry must follow a fresh list: %v", eventTrail(evs))
		}
		if obs, _ := lw.Observe(context.Background()); obs.Gold != 20 || obs.Bread != 1 {
			t.Fatalf("world: %+v", obs)
		}
	})
	t.Run("lost purchase under a tight budget ends exhausted, not guessed", func(t *testing.T) {
		s, clock := newTestStore(t, t.TempDir()+"/mission.db")
		st := mustStart(t, s, testSpec(GoalBreadWater, 30, 10, clock))
		w := newFakeWorld()
		w.mu.Lock()
		r := w.rooms["key-bakery"]
		r.price = 10
		w.rooms["key-bakery"] = r
		w.mu.Unlock()
		lw := &lostLoafWorld{fakeWorld: w}
		p := newScript("move north", "move east", OptList, OptBuy, OptList, OptBuy)
		for i := 0; i < 4; i++ {
			if _, err := s.Step(context.Background(), st.ID, lw, p); err != nil {
				t.Fatal(err)
			}
		}
		for _, verb := range []string{VerbTakeover, VerbResume} {
			if _, err := s.Control(context.Background(), st.ID, verb); err != nil {
				t.Fatal(err)
			}
		}
		end, err := s.Step(context.Background(), st.ID, lw, p)
		if err != nil || end.State != StateExhausted || end.Reason != "spend" || end.Spent != 10 {
			t.Fatalf("one lost purchase under max_spend 10: %v %+v", err, end)
		}
		if acts := w.actLogCopy(); strings.Count(strings.Join(acts, ","), OptBuy) != 1 {
			t.Fatalf("the store must not buy again on its own: %v", acts)
		}
	})
}

// lostLoafWorld takes the coins for its first purchase but never hands over
// the loaf; later purchases are honest.
type lostLoafWorld struct {
	*fakeWorld
	lost bool
}

func (l *lostLoafWorld) Act(ctx context.Context, cmd string) (Observation, error) {
	obs, err := l.fakeWorld.Act(ctx, cmd)
	if err == nil && cmd == OptBuy && obs.Bread == 1 && !l.lost {
		l.lost = true
		l.mu.Lock()
		l.bread--
		l.mu.Unlock()
		obs.Bread = 0
	}
	return obs, err
}

func stepUntilQuiet(t *testing.T, s *Store, id string, w World, p Policy, limit int) Status {
	t.Helper()
	var last Status
	for i := 0; i < limit; i++ {
		st, err := s.Step(context.Background(), id, w, p)
		if err != nil {
			t.Fatal(err)
		}
		last = st
		if isTerminal(st.State) {
			return st
		}
	}
	return last
}
