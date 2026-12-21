package mission_test

// Night-30 ember acceptance tests for the frozen mission contract
// (internal/mission/contract.go). Package mission_test: exercises only the
// public Store/World/Policy API against a synthetic fake world.
//
// WAVE-1 STATUS (honest): the Store in this tree is the throwaway stub
// (Open returns "pending integration"). nightStore skips every test when
// Open fails, so `go test -run TestNight` SKIPS now — it is not a green.
// These tests become executable acceptance criteria once GLM's real Store
// lands; `go test -run '^$'` compile-checks them against the stub today.
// Assertions follow the brief only and avoid pinning unspecified detail
// (exact reason strings, event counts beyond monotonicity, guard-vs-finish
// enforcement point for phase order).

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zax0rz/pawn-harness/internal/mission"
)

// ---- synthetic fake world: home --north--> mid(fountain) --north--> shop ----

type fakeWorld struct {
	mu       sync.Mutex
	room     string // "home" | "mid" | "shop"
	gold     int
	bread    int
	skin     string
	price    int
	quote    int // valid only in shop, cleared on movement (brief)
	dispatch []string
	buyCount int
	buyErr   bool // apply buy effect, then return an error (lost reply)
}

func newFakeWorld(gold, price int) *fakeWorld {
	return &fakeWorld{room: "home", gold: gold, skin: "empty", price: price}
}

func (w *fakeWorld) obsLocked() mission.Observation {
	exits := map[string][]mission.Exit{
		"home": {{Direction: "north", Name: "Fountain Square"}},
		"mid":  {{Direction: "south", Name: "Temple Court"}, {Direction: "north", Name: "Bakery Lane"}},
		"shop": {{Direction: "south", Name: "Fountain Square"}},
	}
	names := map[string]string{"home": "Temple Court", "mid": "Fountain Square", "shop": "Bakery Lane"}
	o := mission.Observation{
		RoomKey: "rk-night-" + w.room, Room: names[w.room], Exits: exits[w.room],
		Gold: w.gold, Bread: w.bread, Skin: w.skin, Fountain: w.room == "mid",
		Reply: "synthetic",
	}
	if w.room == "shop" {
		o.Price = w.quote // 0 = no valid quote (brief)
	}
	return o
}

func (w *fakeWorld) Observe(_ context.Context) (mission.Observation, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.obsLocked(), nil
}

func (w *fakeWorld) Act(_ context.Context, a string) (mission.Observation, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.dispatch = append(w.dispatch, a)
	switch {
	case a == "move north" || a == "move south":
		dir := a[len("move "):]
		next := map[[2]string]string{
			{"home", "north"}: "mid", {"mid", "north"}: "shop",
			{"shop", "south"}: "mid", {"mid", "south"}: "home",
		}[[2]string{w.room, dir}]
		if next != "" {
			w.room = next
			w.quote = 0 // movement invalidates any quote
		}
	case a == "list":
		if w.room == "shop" {
			w.quote = w.price
		}
	case a == "buy bread":
		w.buyCount++
		if w.room == "shop" && w.gold >= w.price {
			w.gold -= w.price
			w.bread++
			if w.buyErr {
				return w.obsLocked(), errors.New("synthetic: reply lost after buy")
			}
		}
	case a == "fill skin fountain":
		if w.room == "mid" {
			w.skin = "full"
		}
	}
	return w.obsLocked(), nil
}

func (w *fakeWorld) snapshot() (dispatch []string, buys, bread, gold int, room, skin string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.dispatch...), w.buyCount, w.bread, w.gold, w.room, w.skin
}

// ---- helpers ----

func nightStore(t *testing.T) *mission.Store {
	t.Helper()
	s, err := mission.Open(filepath.Join(t.TempDir(), "night.db"))
	if err != nil {
		// Skip only for the throwaway stub store. Any other Open failure is a
		// failure: a store that cannot open must not turn 17 checks into skips.
		if strings.Contains(err.Error(), "pending integration") {
			t.Skipf("mission store pending integration (stub): %v", err)
		}
		t.Fatalf("mission.Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func nightSpec(goal string, maxSpend, maxSteps int, deadline time.Time) mission.Spec {
	return mission.Spec{
		Scope: mission.Scope{World: "synthetic-world", Character: "synthetic-char"},
		Goal:  goal, MaxSpend: maxSpend, MaxSteps: maxSteps, Deadline: deadline,
	}
}

func scriptPolicy(actions ...string) mission.Policy {
	var mu sync.Mutex
	i := 0
	return mission.PolicyFunc(func(_ context.Context, _ mission.Request) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if i < len(actions) {
			a := actions[i]
			i++
			return a, nil
		}
		return "wait", nil
	})
}

func startNight(t *testing.T, s *mission.Store, spec mission.Spec) mission.Status {
	t.Helper()
	st, err := s.Start(context.Background(), spec)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if st.State != "active" {
		t.Fatalf("Start state = %q, want active", st.State)
	}
	return st
}

func stepN(t *testing.T, s *mission.Store, id string, w mission.World, p mission.Policy, n int) mission.Status {
	t.Helper()
	var st mission.Status
	for i := 0; i < n; i++ {
		var err error
		st, err = s.Step(context.Background(), id, w, p)
		if err != nil {
			t.Fatalf("Step %d: %v", i, err)
		}
	}
	return st
}

var waterBreadRoute = []string{"move north", "fill skin fountain", "move north", "list", "buy bread", "move south", "move south", "finish"}
var breadWaterRoute = []string{"move north", "move north", "list", "buy bread", "move south", "fill skin fountain", "move south", "finish"}

func price() int { return 7 }

// ---- tests ----

func TestNightCleanWaterBread(t *testing.T) {
	s := nightStore(t)
	w := newFakeWorld(50, price())
	st := startNight(t, s, nightSpec("water-bread", price()+5, 40, time.Now().Add(time.Hour).UTC()))
	st = stepN(t, s, st.ID, w, scriptPolicy(waterBreadRoute...), len(waterBreadRoute))
	if st.State != "completed" {
		t.Fatalf("state = %q (reason %q), want completed", st.State, st.Reason)
	}
	if st.Spent != price() {
		t.Fatalf("Spent = %d, want exact price %d", st.Spent, price())
	}
	_, buys, bread, gold, room, skin := w.snapshot()
	if buys != 1 || bread != 1 || gold != 50-price() || room != "home" || skin != "full" {
		t.Fatalf("world buys=%d bread=%d gold=%d room=%s skin=%s", buys, bread, gold, room, skin)
	}
	if st.Current.RoomKey != st.Start.RoomKey || st.Current.Bread != 1 || st.Current.Skin != "full" {
		t.Fatalf("final status not home/full/bread: %+v start %+v", st.Current, st.Start)
	}
	assertEventsClean(t, s, st.ID)
}

func TestNightCleanBreadWater(t *testing.T) {
	s := nightStore(t)
	w := newFakeWorld(50, price())
	st := startNight(t, s, nightSpec("bread-water", price()+5, 40, time.Now().Add(time.Hour).UTC()))
	st = stepN(t, s, st.ID, w, scriptPolicy(breadWaterRoute...), len(breadWaterRoute))
	if st.State != "completed" || st.Spent != price() {
		t.Fatalf("state=%q spent=%d, want completed/%d", st.State, st.Spent, price())
	}
	_, buys, bread, _, room, skin := w.snapshot()
	if buys != 1 || bread != 1 || room != "home" || skin != "full" {
		t.Fatalf("world buys=%d bread=%d room=%s skin=%s", buys, bread, room, skin)
	}
	assertEventsClean(t, s, st.ID)
}

func assertEventsClean(t *testing.T, s *mission.Store, id string) {
	t.Helper()
	evs, err := s.Events(context.Background(), id, 0)
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	if len(evs) == 0 {
		t.Fatal("no events recorded")
	}
	allowed := map[string]bool{"proposed": true, "blocked": true, "dispatch": true,
		"observed": true, "control": true, "terminal": true}
	var prev int64
	for i, e := range evs {
		if !allowed[e.Kind] || strings.ToLower(e.Kind) != e.Kind {
			t.Fatalf("event %d kind %q not a lowercase allowed kind", i, e.Kind)
		}
		if i > 0 && e.Seq <= prev {
			t.Fatalf("event seq not strictly increasing at %d: %d after %d", i, e.Seq, prev)
		}
		prev = e.Seq
		for _, key := range []string{"rk-night-home", "rk-night-mid", "rk-night-shop"} {
			if strings.Contains(e.Action, key) || strings.Contains(e.Reason, key) {
				t.Fatalf("event %d leaks RoomKey %q in action/reason", i, key)
			}
		}
	}
}

func TestNightBudgetBlockNoDispatch(t *testing.T) {
	s := nightStore(t)
	w := newFakeWorld(50, price())
	st := startNight(t, s, nightSpec("water-bread", price()-1, 40, time.Now().Add(time.Hour).UTC()))
	st = stepN(t, s, st.ID, w, scriptPolicy(waterBreadRoute...), len(waterBreadRoute))
	_, buys, bread, gold, _, _ := w.snapshot()
	if buys != 0 || bread != 0 || gold != 50 {
		t.Fatalf("over-budget buy dispatched: buys=%d bread=%d gold=%d", buys, bread, gold)
	}
	if st.Spent != 0 {
		t.Fatalf("Spent = %d after blocked buy, want 0", st.Spent)
	}
	if st.State == "completed" {
		t.Fatal("completed after blocked purchase (finish must not invent bread)")
	}
	evs, _ := s.Events(context.Background(), st.ID, 0)
	blocked := false
	for _, e := range evs {
		if e.Kind == "blocked" {
			blocked = true
		}
	}
	if !blocked {
		t.Fatal("no blocked event recorded for over-budget buy")
	}
}

func TestNightInsufficientGoldBlockNoDispatch(t *testing.T) {
	s := nightStore(t)
	w := newFakeWorld(price()-1, price())
	st := startNight(t, s, nightSpec("bread-water", 100, 40, time.Now().Add(time.Hour).UTC()))
	st = stepN(t, s, st.ID, w, scriptPolicy(breadWaterRoute...), len(breadWaterRoute))
	_, buys, bread, gold, _, _ := w.snapshot()
	if buys != 0 || bread != 0 || gold != price()-1 {
		t.Fatalf("unaffordable buy dispatched: buys=%d bread=%d gold=%d", buys, bread, gold)
	}
	if st.State == "completed" {
		t.Fatal("completed despite unaffordable bread via blocked purchase")
	}
}

func TestNightWrongOrderFinishRejected(t *testing.T) {
	s := nightStore(t)
	w := newFakeWorld(50, price())
	st := startNight(t, s, nightSpec("bread-water", price()+5, 40, time.Now().Add(time.Hour).UTC()))
	// Fill BEFORE buying (wrong order for bread-water), then go home, finish.
	// No second fill: whether the store gates the early fill at dispatch or
	// rejects the finish on verified history, completion must not happen.
	route := []string{"move north", "fill skin fountain", "move north", "list", "buy bread", "move south", "move south", "finish"}
	st = stepN(t, s, st.ID, w, scriptPolicy(route...), len(route))
	if st.State == "completed" {
		t.Fatal("completed with fill-before-buy for bread-water goal")
	}
}

func TestNightFinalWaitIsNotFinish(t *testing.T) {
	s := nightStore(t)
	w := newFakeWorld(50, price())
	st := startNight(t, s, nightSpec("water-bread", price()+5, 40, time.Now().Add(time.Hour).UTC()))
	route := append(append([]string{}, waterBreadRoute[:len(waterBreadRoute)-1]...), "wait")
	st = stepN(t, s, st.ID, w, scriptPolicy(route...), len(route))
	if st.State == "completed" {
		t.Fatal("wait at home with goal met claimed completed without explicit finish")
	}
}

func TestNightVoluntaryEscalateDispatchesNothing(t *testing.T) {
	s := nightStore(t)
	w := newFakeWorld(50, price())
	st := startNight(t, s, nightSpec("water-bread", price()+5, 40, time.Now().Add(time.Hour).UTC()))
	st = stepN(t, s, st.ID, w, scriptPolicy("move north", "escalate"), 2)
	if st.State != "escalated" {
		t.Fatalf("state = %q, want escalated after voluntary escalate", st.State)
	}
	d, _, _, _, _, _ := w.snapshot()
	for _, a := range d {
		if a == "escalate" {
			t.Fatal("controller action escalate was dispatched to the world")
		}
	}
}

func TestNightPausedStepDispatchesNothing(t *testing.T) {
	s := nightStore(t)
	w := newFakeWorld(50, price())
	st := startNight(t, s, nightSpec("water-bread", price()+5, 40, time.Now().Add(time.Hour).UTC()))
	st, err := s.Control(context.Background(), st.ID, "pause")
	if err != nil || st.State != "paused" {
		t.Fatalf("pause: state=%q err=%v", st.State, err)
	}
	st, _ = s.Step(context.Background(), st.ID, w, scriptPolicy("move north"))
	d, _, _, _, room, _ := w.snapshot()
	if len(d) != 0 || room != "home" || st.State != "paused" {
		t.Fatalf("dispatched while paused: dispatches=%v room=%s state=%q", d, room, st.State)
	}
	// Resume must re-enable exactly one fresh proposal.
	if _, err := s.Control(context.Background(), st.ID, "resume"); err != nil {
		t.Fatalf("resume: %v", err)
	}
	stepN(t, s, st.ID, w, scriptPolicy("move north"), 1)
	_, _, _, _, room, _ = w.snapshot()
	if room != "mid" {
		t.Fatalf("after resume room = %s, want mid", room)
	}
}

func TestNightTakeoverStepDispatchesNothing(t *testing.T) {
	s := nightStore(t)
	w := newFakeWorld(50, price())
	st := startNight(t, s, nightSpec("water-bread", price()+5, 40, time.Now().Add(time.Hour).UTC()))
	st, err := s.Control(context.Background(), st.ID, "takeover")
	if err != nil || st.State != "takeover" {
		t.Fatalf("takeover: state=%q err=%v", st.State, err)
	}
	// Step on a takeover mission must not dispatch; error return is acceptable.
	_, _ = s.Step(context.Background(), st.ID, w, scriptPolicy("move north"))
	d, buys, _, _, _, _ := w.snapshot()
	if len(d) != 0 || buys != 0 {
		t.Fatalf("dispatched after takeover: %v buys=%d", d, buys)
	}
}

func TestNightTerminalStepDispatchesNothing(t *testing.T) {
	s := nightStore(t)
	w := newFakeWorld(50, price())
	st := startNight(t, s, nightSpec("water-bread", price()+5, 40, time.Now().Add(time.Hour).UTC()))
	st = stepN(t, s, st.ID, w, scriptPolicy(waterBreadRoute...), len(waterBreadRoute))
	if st.State != "completed" {
		t.Fatalf("precondition: state=%q want completed", st.State)
	}
	d1, _, _, _, _, _ := w.snapshot()
	st, _ = s.Step(context.Background(), st.ID, w, scriptPolicy("buy bread"))
	st, _ = s.Step(context.Background(), st.ID, w, scriptPolicy("move north"))
	d2, _, _, _, _, _ := w.snapshot()
	if len(d2) != len(d1) || st.State != "completed" {
		t.Fatalf("dispatched after terminal: %v -> %v state=%q", d1, d2, st.State)
	}
}

func TestNightAmbiguousBuyNeverRetried(t *testing.T) {
	s := nightStore(t)
	w := newFakeWorld(50, price())
	w.buyErr = true // buy applies, reply lost: ambiguous outcome
	st := startNight(t, s, nightSpec("water-bread", price()+5, 40, time.Now().Add(time.Hour).UTC()))
	route := []string{"move north", "fill skin fountain", "move north", "list"}
	st = stepN(t, s, st.ID, w, scriptPolicy(route...), len(route))
	// Ambiguous buy, then a retry attempt: neither may error-fatal the test,
	// and the retry must never reach the world a second time.
	st, _ = s.Step(context.Background(), st.ID, w, scriptPolicy("buy bread"))
	st, _ = s.Step(context.Background(), st.ID, w, scriptPolicy("buy bread"))
	_, buys, bread, _, _, _ := w.snapshot()
	if buys != 1 {
		t.Fatalf("ambiguous buy retried: world buy dispatches = %d, want 1", buys)
	}
	if bread != 1 {
		t.Fatalf("world bread = %d, want 1 (effect applied once)", bread)
	}
	if st.State == "completed" {
		t.Fatal("completed on an ambiguous (unverified) purchase")
	}
}

func TestNightStepsExhausted(t *testing.T) {
	s := nightStore(t)
	w := newFakeWorld(50, price())
	st := startNight(t, s, nightSpec("water-bread", price()+5, 1, time.Now().Add(time.Hour).UTC()))
	stepN(t, s, st.ID, w, scriptPolicy("look"), 1)
	st = stepN(t, s, st.ID, w, scriptPolicy("look"), 1)
	if st.State != "exhausted" {
		t.Fatalf("state = %q after exceeding MaxSteps=1, want exhausted", st.State)
	}
	if st.Steps > 1 {
		t.Fatalf("Steps = %d exceeds MaxSteps=1", st.Steps)
	}
}

func TestNightDeadlineExhaustedDispatchesNothing(t *testing.T) {
	s := nightStore(t)
	w := newFakeWorld(50, price())
	spec := nightSpec("water-bread", price()+5, 40, time.Now().Add(-time.Minute).UTC())
	st, err := s.Start(context.Background(), spec)
	if err != nil {
		t.Logf("Start rejected past deadline (acceptable): %v", err)
		if d, _, _, _, _, _ := w.snapshot(); len(d) != 0 {
			t.Fatalf("dispatched with past deadline: %v", d)
		}
		return
	}
	st, _ = s.Step(context.Background(), st.ID, w, scriptPolicy("move north"))
	d, _, _, _, _, _ := w.snapshot()
	if len(d) != 0 {
		t.Fatalf("dispatched after deadline: %v", d)
	}
	if st.State == "active" || st.State == "completed" {
		t.Fatalf("state = %q with past deadline, want exhausted/terminal", st.State)
	}
}

func TestNightFreshStartRequired(t *testing.T) {
	s := nightStore(t)
	w := newFakeWorld(50, price())
	w.bread = 1 // not fresh: already has bread
	st := startNight(t, s, nightSpec("water-bread", price()+5, 40, time.Now().Add(time.Hour).UTC()))
	_, _ = s.Step(context.Background(), st.ID, w, scriptPolicy("look"))
	d, _, _, _, _, _ := w.snapshot()
	if len(d) != 0 {
		t.Fatalf("dispatched from non-fresh start (bread already held): %v", d)
	}
}

func TestNightStaleQuoteBuyBlocked(t *testing.T) {
	s := nightStore(t)
	w := newFakeWorld(50, price())
	st := startNight(t, s, nightSpec("bread-water", price()+5, 40, time.Now().Add(time.Hour).UTC()))
	// List at shop, leave, return, buy WITHOUT re-listing: quote is stale.
	route := []string{"move north", "move north", "list", "move south", "move north", "buy bread"}
	st = stepN(t, s, st.ID, w, scriptPolicy(route...), len(route))
	_, buys, bread, _, _, _ := w.snapshot()
	if buys != 0 || bread != 0 {
		t.Fatalf("buy dispatched on stale quote: buys=%d bread=%d state=%q", buys, bread, st.State)
	}
}

func TestNightConcurrentBuyAtMostOnce(t *testing.T) {
	s := nightStore(t)
	w := newFakeWorld(50, price())
	st := startNight(t, s, nightSpec("water-bread", price()+50, 100, time.Now().Add(time.Hour).UTC()))
	stepN(t, s, st.ID, w, scriptPolicy("move north", "fill skin fountain", "move north", "list"), 4)
	buy := mission.PolicyFunc(func(_ context.Context, _ mission.Request) (string, error) { return "buy bread", nil })
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = s.Step(context.Background(), st.ID, w, buy)
		}()
	}
	wg.Wait()
	_, buys, bread, gold, _, _ := w.snapshot()
	if buys > 1 || bread > 1 || gold < 50-price() {
		t.Fatalf("duplicate purchase under concurrency: buys=%d bread=%d gold=%d", buys, bread, gold)
	}
}

func TestNightGetRoundTrip(t *testing.T) {
	s := nightStore(t)
	w := newFakeWorld(50, price())
	st := startNight(t, s, nightSpec("water-bread", price()+5, 40, time.Now().Add(time.Hour).UTC()))
	st = stepN(t, s, st.ID, w, scriptPolicy("move north"), 1)
	got, err := s.Get(context.Background(), st.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.ID != st.ID || got.State != "active" || got.Steps < 1 {
		t.Fatalf("Get mismatch: %+v", got)
	}
	if got.Spec.Goal != "water-bread" || got.Spec.MaxSpend != price()+5 {
		t.Fatalf("Get spec mismatch: %+v", got.Spec)
	}
}
