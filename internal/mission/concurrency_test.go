package mission

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Competing workers on separate store handles (the same code path as
// separate processes) never dispatch twice: each step has exactly one winner
// and losers receive ErrBusy with the current status.
func TestConcurrentWorkersSingleDispatcher(t *testing.T) {
	path := t.TempDir() + "/mission.db"
	s1, clock := newTestStore(t, path)
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	s2.now = clock.Now
	st := mustStart(t, s1, testSpec(GoalWaterBread, 30, 40, clock))
	w := newFakeWorld()
	p := newScript("move north", "move west", "fill skin fountain", "move east", "move east", "list", "buy bread", "move west", "move south", "finish")

	const workers = 4
	var busy, done atomic.Int64
	var wg sync.WaitGroup
	ctx := context.Background()
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			store := s1
			if i%2 == 1 {
				store = s2
			}
			for n := 0; n < 200; n++ {
				got, err := store.Step(ctx, st.ID, w, p)
				if errors.Is(err, ErrBusy) {
					if got.ID != st.ID {
						t.Errorf("busy without status: %+v", got)
						return
					}
					busy.Add(1)
					continue
				}
				if err != nil {
					t.Errorf("worker %d: %v", i, err)
					return
				}
				if got.State != StateActive {
					done.Add(1)
					return
				}
			}
		}(i)
	}
	wg.Wait()
	final := mustGet(t, s1, st.ID)
	evs := events(t, s2, st.ID)
	if final.State != StateCompleted || final.Steps != 10 || final.Spent != 28 {
		t.Fatalf("final = %s %d %d; events:\n%s", final.State, final.Steps, final.Spent, strings.Join(eventTrail(evs), "\n"))
	}
	if countKind(evs, KindDispatch) != 9 || countDispatch(evs, OptBuy) != 1 || p.Calls() != 10 {
		t.Fatalf("dispatches %d buys %d policy calls %d", countKind(evs, KindDispatch), countDispatch(evs, OptBuy), p.Calls())
	}
	if got := w.actLogCopy(); len(got) != 9 {
		t.Fatalf("world acted %v", got)
	}
	if done.Load() < 1 {
		t.Fatalf("no worker observed completion")
	}
	t.Logf("busy results: %d, workers that saw the terminal state: %d", busy.Load(), done.Load())
}

// A stop that lands while a purchase is in flight keeps the evidence (the
// world may have changed) but never resumes play.
func TestStopDuringInFlightPurchase(t *testing.T) {
	s, clock := newTestStore(t, t.TempDir()+"/mission.db")
	st := mustStart(t, s, testSpec(GoalBreadWater, 30, 40, clock))
	w := newFakeWorld()
	entered := make(chan struct{})
	release := make(chan struct{})
	w.onAct = func(cmd string) {
		if cmd == OptBuy {
			close(entered)
			<-release
		}
	}
	p := newScript("move north", "move east", "list", "buy bread", "move west", "move west", "fill skin fountain", "move east", "move south", "finish")
	for i := 0; i < 3; i++ {
		if _, err := s.Step(context.Background(), st.ID, w, p); err != nil {
			t.Fatal(err)
		}
	}
	type result struct {
		st  Status
		err error
	}
	res := make(chan result, 1)
	go func() {
		got, err := s.Step(context.Background(), st.ID, w, p)
		res <- result{got, err}
	}()
	<-entered
	stopped, err := s.Control(context.Background(), st.ID, VerbStop)
	if err != nil || stopped.State != StateStopped {
		t.Fatalf("stop = %v %s", err, stopped.State)
	}
	close(release)
	r := <-res
	if r.err != nil || r.st.State != StateStopped {
		t.Fatalf("step after stop = %v %s", r.err, r.st.State)
	}
	evs := events(t, s, st.ID)
	trail := strings.Join(eventTrail(evs), "\n")
	if !strings.Contains(trail, "observed buy bread [purchase verified]") {
		t.Fatalf("in-flight purchase evidence lost:\n%s", trail)
	}
	if row := loadRow(t, s, st.ID); !row.Progress.Bought || row.Spent != 28 {
		t.Fatalf("ledger after stop: bought=%v spent=%d", row.Progress.Bought, row.Spent)
	}
	// No further play.
	w.onAct = nil
	for i := 0; i < 3; i++ {
		if got, err := s.Step(context.Background(), st.ID, w, p); err != nil || got.State != StateStopped {
			t.Fatalf("step on stopped = %v %s", err, got.State)
		}
	}
	if p.Calls() != 4 || len(w.actLogCopy()) != 4 {
		t.Fatalf("stopped mission kept working: calls %d acts %v", p.Calls(), w.actLogCopy())
	}
	if countKind(evs, KindDispatch) != 4 {
		t.Fatalf("dispatches = %d", countKind(evs, KindDispatch))
	}
}

// A takeover or a pause/resume cycle during the policy call voids the
// decision: it is recorded, uncharged, and nothing is dispatched.
func TestControlDuringDecisionWithholdsProposal(t *testing.T) {
	for _, verbs := range [][]string{{VerbTakeover}, {VerbPause, VerbResume}, {VerbStop}} {
		t.Run(strings.Join(verbs, "+"), func(t *testing.T) {
			s, clock := newTestStore(t, t.TempDir()+"/mission.db")
			st := mustStart(t, s, testSpec(GoalWaterBread, 30, 40, clock))
			w := newFakeWorld()
			entered := make(chan struct{})
			release := make(chan struct{})
			p := newScript("move north")
			p.onChoose = func() {
				close(entered)
				<-release
			}
			res := make(chan Status, 1)
			errs := make(chan error, 1)
			go func() {
				got, err := s.Step(context.Background(), st.ID, w, p)
				res <- got
				errs <- err
			}()
			<-entered
			for _, v := range verbs {
				if _, err := s.Control(context.Background(), st.ID, v); err != nil {
					t.Fatal(err)
				}
			}
			close(release)
			got, err := <-res, <-errs
			if err != nil {
				t.Fatalf("step: %v", err)
			}
			want := map[string]string{VerbTakeover: StateTakeover, VerbPause: StateActive, VerbStop: StateStopped}[verbs[0]]
			if got.State != want || got.Steps != 0 {
				t.Fatalf("state %s steps %d", got.State, got.Steps)
			}
			evs := events(t, s, st.ID)
			prop := lastEvent(evs, KindProposed)
			if prop == nil || prop.Action != "move north" || !strings.HasPrefix(prop.Reason, "withheld:") {
				t.Fatalf("proposal = %+v; events %v", prop, eventTrail(evs))
			}
			if countKind(evs, KindDispatch) != 0 || len(w.actLogCopy()) != 0 {
				t.Fatalf("withheld proposal dispatched: %v", eventTrail(evs))
			}
			if p.Calls() != 1 {
				t.Fatalf("policy calls %d", p.Calls())
			}
		})
	}
}

type simCrash struct{ point string }

func (simCrash) Error() string { return "simulated worker crash" }

// A worker lost between reservation and send, or between send and record,
// leaves an intent that the next worker reconciles from observation only.
func TestLostWorkerIntentIsReconciledNotRepeated(t *testing.T) {
	cases := []struct {
		name       string
		point      string
		cmd        string
		goal       string
		firstState string
		firstEvent string
	}{
		{"crash before send (move)", hookReserved, "move north", GoalBreadWater, StateUnknown, "movement unverified"},
		{"crash after send (move)", hookActed, "move north", GoalBreadWater, StateActive, "moved"},
		{"crash before send (buy)", hookReserved, "buy bread", GoalBreadWater, StateUnknown, "purchase unverified"},
		{"crash after send (buy)", hookActed, "buy bread", GoalBreadWater, StateActive, "purchase verified"},
		{"crash after send (fill)", hookActed, "fill skin fountain", GoalWaterBread, StateActive, "skin full"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, clock := newTestStore(t, t.TempDir()+"/mission.db")
			st := mustStart(t, s, testSpec(tc.goal, 30, 40, clock))
			w := newFakeWorld()
			var script []string
			if tc.cmd == OptBuy {
				script = []string{"move north", "move east", "list", OptBuy}
			} else if tc.cmd == OptFill {
				script = []string{"move north", "move west", OptFill}
			} else {
				script = []string{"move north"}
			}
			p := newScript(append(script, "wait", "wait", "wait", "wait", "wait", "wait", "wait", "wait")...)
			hits := 0
			s.testHook = func(point string) {
				// The crash lands on the target command only.
				if point == tc.point {
					hits++
					if hits == len(script) {
						panic(simCrash{point})
					}
				}
			}
			func() {
				defer func() {
					if r := recover(); r == nil {
						t.Fatalf("hook did not fire")
					}
				}()
				for i := 0; i < len(script); i++ {
					if _, err := s.Step(context.Background(), st.ID, w, p); err != nil {
						t.Fatal(err)
					}
				}
				t.Fatalf("script completed without crashing")
			}()
			row := loadRow(t, s, st.ID)
			if row.Pending == nil || row.Pending.Status != statusReserved {
				t.Fatalf("reserved intent must survive the crash: %+v", row.Pending)
			}
			if row.LeaseToken != "" {
				t.Fatalf("lease must be released by the crashing worker's exit path here")
			}
			acted := len(w.actLogCopy())
			if tc.point == hookActed && acted != len(script) {
				t.Fatalf("command should have reached the world: %v", w.actLogCopy())
			}
			if tc.point == hookReserved && acted != len(script)-1 {
				t.Fatalf("command must not have reached the world: %v", w.actLogCopy())
			}
			s.testHook = nil
			calls := p.Calls()
			// The next worker only observes and reconciles.
			got, err := s.Step(context.Background(), st.ID, w, p)
			if err != nil {
				t.Fatal(err)
			}
			if got.State != tc.firstState || p.Calls() != calls || len(w.actLogCopy()) != acted {
				t.Fatalf("after reconcile: state %s calls %d->%d acts %d->%d; events:\n%s", got.State, calls, p.Calls(), acted, len(w.actLogCopy()), strings.Join(eventTrail(events(t, s, st.ID)), "\n"))
			}
			evs := events(t, s, st.ID)
			found := false
			for _, e := range evs {
				if e.Kind == KindObserved && e.Action == tc.cmd && strings.Contains(e.Reason, tc.firstEvent) {
					found = true
				}
			}
			if !found {
				t.Fatalf("missing %q for %s: %v", tc.firstEvent, tc.cmd, eventTrail(evs))
			}
			if tc.cmd == OptBuy {
				if got.Spent != 28 {
					t.Fatalf("charge must be kept while the purchase is unresolved: %d", got.Spent)
				}
				if countDispatch(evs, OptBuy) != 1 {
					t.Fatalf("purchase repeated after crash")
				}
			}
			// An unresolved move resolves on the second observation.
			if tc.firstState == StateUnknown && tc.cmd == "move north" {
				got2, err := s.Step(context.Background(), st.ID, w, p)
				if err != nil || got2.State != StateActive || p.Calls() != calls {
					t.Fatalf("second observation = %v %s calls %d", err, got2.State, p.Calls())
				}
			}
		})
	}
}

// An expired lease is taken over by the next worker; the stale worker's late
// result is recorded as evidence only and it is told it lost the mission.
func TestExpiredLeaseFencesStaleWorker(t *testing.T) {
	path := t.TempDir() + "/mission.db"
	s1, clock := newTestStore(t, path)
	s1.leaseTTL = time.Hour
	spec := testSpec(GoalWaterBread, 30, 40, clock)
	spec.Deadline = clock.Now().Add(10 * time.Hour)
	st := mustStart(t, s1, spec)
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	s2.now = clock.Now
	s2.leaseTTL = time.Hour

	w := newFakeWorld()
	entered := make(chan struct{})
	release := make(chan struct{})
	w.onAct = func(cmd string) {
		close(entered)
		<-release
	}
	p := newScript("move north", "wait", "wait")

	type result struct {
		st  Status
		err error
	}
	stale := make(chan result, 1)
	go func() {
		got, err := s1.Step(context.Background(), st.ID, w, p)
		stale <- result{got, err}
	}()
	<-entered
	if got, err := s2.Step(context.Background(), st.ID, w, p); !errors.Is(err, ErrBusy) {
		t.Fatalf("live lease must block: %v %s", err, got.State)
	}
	clock.Advance(2 * time.Hour)
	got, err := s2.Step(context.Background(), st.ID, w, p)
	if err != nil || got.State != StateUnknown {
		t.Fatalf("takeover step = %v %s; events:\n%s", err, got.State, strings.Join(eventTrail(events(t, s2, st.ID)), "\n"))
	}
	if row := loadRow(t, s2, st.ID); row.Pending == nil || row.Pending.Status != statusUnknown {
		t.Fatalf("takeover did not persist the unresolved intent: pending %+v", row.Pending)
	}
	close(release)
	r := <-stale
	if !errors.Is(r.err, ErrBusy) {
		t.Fatalf("stale worker = %v %s", r.err, r.st.State)
	}
	if p.Calls() != 1 {
		t.Fatalf("policy calls %d", p.Calls())
	}
	// The fresh worker now sees the move that landed late.
	w.onAct = nil
	got, err = s2.Step(context.Background(), st.ID, w, p)
	if err != nil || got.State != StateActive {
		t.Fatalf("reconcile = %v %s; events:\n%s", err, got.State, strings.Join(eventTrail(events(t, s2, st.ID)), "\n"))
	}
	evs := events(t, s2, st.ID)
	trail := strings.Join(eventTrail(evs), "\n")
	if !strings.Contains(trail, "result from fenced worker recorded after unknown") || !strings.Contains(trail, "observed move north [moved]") {
		t.Fatalf("stale result not recorded as evidence:\n%s", trail)
	}
	if countDispatch(evs, "move north") != 1 || len(w.actLogCopy()) != 1 {
		t.Fatalf("move repeated: %v %v", eventTrail(evs), w.actLogCopy())
	}
}

// A real process crash (os.Exit inside Act, after the command was delivered)
// leaves a reserved intent and a live lease. A new process observes, waits
// out the lease by the clock and reconciles without resending.
func TestCrashRecoveryAcrossProcesses(t *testing.T) {
	if os.Getenv("PAWN_MISSION_TEST_HELPER") == "1" {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Skip("no executable path")
	}
	for _, mode := range []string{"delivered", "not-delivered", "before-send"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			db := dir + "/mission.db"
			cmd := exec.Command(exe, "-test.run=^TestMissionCrashHelper$", "-test.timeout=2m")
			cmd.Env = append(os.Environ(), "PAWN_MISSION_TEST_HELPER=1", "PAWN_MISSION_HELPER_DB="+db, "PAWN_MISSION_HELPER_MODE="+mode)
			out, err := cmd.CombinedOutput()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 3 {
				t.Fatalf("helper must crash with exit 3: %v\n%s", err, out)
			}
			lines := strings.Fields(string(out))
			id := ""
			for _, l := range lines {
				if strings.HasPrefix(l, "m_") {
					id = l
				}
			}
			if id == "" {
				t.Fatalf("no mission id in helper output:\n%s", out)
			}

			s, err := Open(db)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			clock := &fakeClock{t: time.Now().Add(10 * time.Second)}
			s.now = clock.Now
			row := loadRow(t, s, id)
			if row.Pending == nil || row.Pending.Command != OptBuy || row.Spent != 28 || row.LeaseToken == "" {
				t.Fatalf("crash state: pending=%+v spent=%d lease=%q", row.Pending, row.Spent, row.LeaseToken)
			}
			// The world the crashed process left behind.
			w := newFakeWorld()
			w.here = "key-bakery"
			var p *scriptPolicy
			if mode == "delivered" {
				w.gold, w.bread = 12, 1
				p = newScript("move west", "move west", "fill skin fountain", "move east", "move south", OptFinish)
			} else {
				p = newScript("list", OptBuy, "move west", "move west", "fill skin fountain", "move east", "move south", OptFinish)
			}
			got, err := s.Step(context.Background(), id, w, p)
			if err != nil {
				t.Fatal(err)
			}
			evs := events(t, s, id)
			switch mode {
			case "delivered":
				if got.State != StateActive || !strings.Contains(strings.Join(eventTrail(evs), "|"), "observed buy bread [purchase verified]") {
					t.Fatalf("delivered: %s %s; events:\n%s", got.State, got.Reason, strings.Join(eventTrail(evs), "\n"))
				}
			case "not-delivered", "before-send":
				if got.State != StateUnknown {
					t.Fatalf("%s: state %s; events:\n%s", mode, got.State, strings.Join(eventTrail(evs), "\n"))
				}
				if _, err := s.Control(context.Background(), id, VerbTakeover); err != nil {
					t.Fatal(err)
				}
				if _, err := s.Control(context.Background(), id, VerbResume); err != nil {
					t.Fatal(err)
				}
			}
			// After the handback one step verifies the kept purchase (no
			// decision), then the script needs eight decisions.
			steps := 8
			if mode != "delivered" {
				steps = 9
			}
			final := runSteps(t, s, id, w, p, steps)
			last := final[len(final)-1]
			evs = events(t, s, id)
			if last.State != StateCompleted {
				t.Fatalf("final %s %s; events:\n%s", last.State, last.Reason, strings.Join(eventTrail(evs), "\n"))
			}
			// Two dispatches after an undelivered crash, but the world debited
			// once: the verification refund keeps the ledger at one price.
			wantBuys := 1
			wantSpent := 28
			if mode != "delivered" {
				wantBuys = 2
			}
			if countDispatch(evs, OptBuy) != wantBuys || last.Spent != wantSpent {
				t.Fatalf("buys %d spent %d (want %d/%d)", countDispatch(evs, OptBuy), last.Spent, wantBuys, wantSpent)
			}
			if strings.Count(strings.Join(w.actLogCopy(), ","), OptBuy) != wantBuys-1 {
				t.Fatalf("this process must not resend the crashed purchase blindly: %v", w.actLogCopy())
			}
		})
	}
}

// TestMissionCrashHelper is the body of the child process in
// TestCrashRecoveryAcrossProcesses. It never runs as a normal test.
func TestMissionCrashHelper(t *testing.T) {
	if os.Getenv("PAWN_MISSION_TEST_HELPER") != "1" {
		return
	}
	mode := os.Getenv("PAWN_MISSION_HELPER_MODE")
	s, err := Open(os.Getenv("PAWN_MISSION_HELPER_DB"))
	if err != nil {
		os.Exit(10)
	}
	s.leaseTTL = 2 * time.Second
	st, err := s.Start(context.Background(), Spec{
		Scope:    Scope{World: "world-alpha", Character: "pippin"},
		Goal:     GoalBreadWater,
		MaxSteps: 30,
		MaxSpend: 80,
		Deadline: time.Now().Add(time.Hour),
	})
	if err != nil {
		os.Exit(11)
	}
	w := newFakeWorld()
	crash := func() {
		os.Stdout.WriteString("MISSION " + st.ID + "\n")
		os.Exit(3)
	}
	reservations := 0
	switch mode {
	case "before-send":
		s.testHook = func(point string) {
			// The fourth reservation is "buy bread".
			if point == hookReserved {
				reservations++
				if reservations == 4 {
					crash()
				}
			}
		}
	default:
		w.onAct = func(cmd string) {
			if cmd != OptBuy {
				return
			}
			if mode == "delivered" {
				w.mu.Lock()
				w.apply(cmd) // delivered, reply never recorded
				w.mu.Unlock()
			}
			crash()
		}
	}
	p := newScript("move north", "move east", "list", OptBuy)
	for i := 0; i < 4; i++ {
		if _, err := s.Step(context.Background(), st.ID, w, p); err != nil {
			os.Exit(12)
		}
	}
	os.Exit(13)
}
