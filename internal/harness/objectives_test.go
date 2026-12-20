package harness_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zax0rz/pawn-harness/internal/harness"
)

// lineWorld is a minimal in-test world: rooms A <-> B <-> C on an east/west line,
// plus a decoy room D also named "B" reachable north of A.
type lineWorld struct {
	mu       sync.Mutex
	pos      string
	seq      uint64
	last     harness.NavObservation
	sent     []string
	staleNxt bool
	failNext string // "after" (move, then error) or "before" (no move, error)
}

var lineRooms = map[string]string{"A": "Alpha", "B": "Beta", "C": "Gamma", "D": "Beta"}
var lineEdges = map[string][]harness.NavExit{
	"A": {{Direction: "east", Name: "Beta"}, {Direction: "north", Name: "Beta"}},
	"B": {{Direction: "west", Name: "Alpha"}, {Direction: "east", Name: "Gamma"}},
	"C": {{Direction: "west", Name: "Beta"}},
	"D": {{Direction: "south", Name: "Alpha"}},
}
var lineDest = map[string]map[string]string{
	"A": {"east": "B", "north": "D"},
	"B": {"west": "A", "east": "C"},
	"C": {"west": "B"},
	"D": {"south": "A"},
}

func (w *lineWorld) Observe(ctx context.Context) (harness.NavObservation, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.staleNxt && w.seq > 0 {
		w.staleNxt = false
		return w.last, nil
	}
	w.seq++
	w.last = harness.NavObservation{Seq: w.seq, RoomID: w.pos, RoomName: lineRooms[w.pos], Exits: append([]harness.NavExit(nil), lineEdges[w.pos]...)}
	return w.last, nil
}

func (w *lineWorld) Send(ctx context.Context, cmd string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.sent = append(w.sent, cmd)
	fail := w.failNext
	w.failNext = ""
	if fail == "before" {
		return fmt.Errorf("lost")
	}
	if to, ok := lineDest[w.pos][strings.TrimPrefix(cmd, "move ")]; ok {
		w.pos = to
	}
	if fail == "after" {
		return fmt.Errorf("lost reply")
	}
	return nil
}

type scripted struct {
	mu      sync.Mutex
	choices []string
	views   []harness.NavPolicyView
}

func (p *scripted) Choose(ctx context.Context, v harness.NavPolicyView) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.views = append(p.views, v)
	if len(p.choices) == 0 {
		return "hold", nil
	}
	c := p.choices[0]
	p.choices = p.choices[1:]
	return c, nil
}

func startLineObjective(t *testing.T, svc *harness.Service, legs []harness.ObjectiveLegSpec, steps, cmds int) harness.ObjectiveSnapshot {
	t.Helper()
	ctx := context.Background()
	sess, err := svc.SessionStart(ctx, harness.SessionStartRequest{RequestID: "s1", CharacterID: "walker"})
	if err != nil {
		t.Fatal(err)
	}
	obj, err := svc.ObjectiveStart(ctx, harness.ObjectiveStartRequest{
		SessionID: sess.SessionID, RequestID: "o1", ExpectedSessionRevision: intPtr(sess.Revision),
		Legs: legs, Budget: harness.ObjectiveBudgetRequest{MaxSteps: intPtr(steps), MaxCommands: intPtr(cmds)},
	})
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

func roundTripLegs() []harness.ObjectiveLegSpec {
	return []harness.ObjectiveLegSpec{
		{Label: "Beta", Target: harness.LegTarget{RoomID: "B", RoomName: "Beta"}},
		{Label: "Gamma", Target: harness.LegTarget{RoomID: "C"}},
		{Label: "Alpha", Target: harness.LegTarget{RoomID: "A"}},
	}
}

func TestObjectiveStartValidationAndIdempotency(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	sess, err := svc.SessionStart(ctx, harness.SessionStartRequest{RequestID: "s1", CharacterID: "walker"})
	if err != nil {
		t.Fatal(err)
	}
	good := harness.ObjectiveStartRequest{
		SessionID: sess.SessionID, RequestID: "o1", ExpectedSessionRevision: intPtr(1),
		Legs: roundTripLegs(), Budget: harness.ObjectiveBudgetRequest{MaxSteps: intPtr(10), MaxCommands: intPtr(10)},
	}
	bad := good
	bad.Legs = nil
	_, err = svc.ObjectiveStart(ctx, bad)
	assertErrorCode(t, err, harness.CodeInvalid, 2)
	bad = good
	bad.Budget.MaxSteps = nil
	_, err = svc.ObjectiveStart(ctx, bad)
	assertErrorCode(t, err, harness.CodeInvalid, 2)
	bad = good
	bad.Legs = []harness.ObjectiveLegSpec{{Label: "x", Target: harness.LegTarget{}}}
	_, err = svc.ObjectiveStart(ctx, bad)
	assertErrorCode(t, err, harness.CodeInvalid, 2)

	first, err := svc.ObjectiveStart(ctx, good)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(first.ObjectiveID, "obj_") || first.Status != "active" || first.SessionStatus != "active" || first.CurrentLeg != 0 {
		t.Fatalf("unexpected start snapshot %+v", first)
	}
	again, err := svc.ObjectiveStart(ctx, good)
	if err != nil || again.ObjectiveID != first.ObjectiveID {
		t.Fatalf("exact retry must return original: %v %+v", err, again)
	}
	changed := good
	changed.Budget.MaxSteps = intPtr(11)
	_, err = svc.ObjectiveStart(ctx, changed)
	assertErrorCode(t, err, harness.CodeConflict, 4)
	second := good
	second.RequestID = "o2"
	second.ExpectedSessionRevision = intPtr(2)
	_, err = svc.ObjectiveStart(ctx, second)
	assertErrorCode(t, err, harness.CodeConflict, 4) // session is active

	// assign and session.shop are refused while the objective is open.
	_, err = svc.Assign(ctx, harness.AssignRequest{RequestID: "a1", CharacterID: "walker", Objective: "buy bread", SessionID: sess.SessionID, ExpectedSessionRevision: intPtr(2)})
	if err == nil {
		t.Fatal("assign must be refused while an objective is open")
	}
	att, err := svc.SessionAttach(ctx, harness.SessionAttachRequest{SessionID: sess.SessionID})
	if err != nil || att.ObjectiveID != first.ObjectiveID {
		t.Fatalf("session.attach must expose objective_id: %v %+v", err, att)
	}
}

func TestObjectiveRoundTripVerifiedOnlyFromObservation(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	obj := startLineObjective(t, svc, roundTripLegs(), 20, 20)
	w := &lineWorld{pos: "A"}
	// The policy claims to be finished before moving; then walks the route.
	p := &scripted{choices: []string{"finish", "move east", "move east", "move west", "move west", "finish"}}

	res, err := svc.RunObjective(ctx, obj.ObjectiveID, w, p, harness.ObjectiveRunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	snap := res[len(res)-1].Snapshot
	if snap.Status != "completed" || snap.CurrentLeg != 3 {
		t.Fatalf("want completed with 3 legs, got %+v", snap)
	}
	if snap.Finish.Requests != 2 || snap.Finish.Rejected != 1 {
		t.Fatalf("premature finish must be recorded and rejected: %+v", snap.Finish)
	}
	if res[0].Outcome != harness.StepFinishRejected {
		t.Fatalf("first step outcome %q", res[0].Outcome)
	}
	if got := strings.Join(w.sent, ","); got != "move east,move east,move west,move west" {
		t.Fatalf("commands sent: %s", got)
	}
	if snap.Used.Commands != 4 || snap.Used.Steps != 6 {
		t.Fatalf("usage %+v", snap.Used)
	}
	for i, l := range snap.Legs {
		if l.Evidence == nil || l.Evidence.RoomID != l.Target.RoomID {
			t.Fatalf("leg %d lacks matching evidence: %+v", i, l)
		}
	}
	if snap.SessionStatus != "idle" {
		t.Fatalf("session must return to idle, got %s", snap.SessionStatus)
	}
	// Every view offered every visible exit plus finish and hold.
	for _, v := range p.views {
		if len(v.Options) != len(v.Observation.Exits)+2 {
			t.Fatalf("view dropped options: %+v", v)
		}
		if v.ViewMode != harness.ViewModeCurrentLeg || len(v.Itinerary) != 0 {
			t.Fatalf("current_leg view leaked itinerary: %+v", v)
		}
	}
}

func TestObjectiveDecoyAndOutOfOrderEarnNoCredit(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	obj := startLineObjective(t, svc, roundTripLegs(), 20, 20)
	w := &lineWorld{pos: "A"}
	// north reaches decoy D, also named "Beta"; then back, then the real route.
	p := &scripted{choices: []string{"move north", "finish", "move south", "move east", "move east", "move west", "move west", "finish"}}
	res, err := svc.RunObjective(ctx, obj.ObjectiveID, w, p, harness.ObjectiveRunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	snap := res[len(res)-1].Snapshot
	if snap.Status != "completed" || snap.Finish.Rejected != 1 {
		t.Fatalf("decoy must not satisfy the leg: %+v", snap)
	}
	if snap.Legs[0].Evidence.RoomID != "B" {
		t.Fatalf("leg 0 evidence from decoy: %+v", snap.Legs[0].Evidence)
	}

	// Out of order: legs Gamma then Beta; passing Beta first earns nothing.
	svc2, _ := newTestService(t)
	obj2 := startLineObjective(t, svc2, []harness.ObjectiveLegSpec{
		{Label: "Gamma", Target: harness.LegTarget{RoomID: "C"}},
		{Label: "Beta", Target: harness.LegTarget{RoomID: "B"}},
	}, 10, 10)
	w2 := &lineWorld{pos: "A"}
	p2 := &scripted{choices: []string{"move east", "move east", "move west", "finish"}}
	res2, err := svc2.RunObjective(ctx, obj2.ObjectiveID, w2, p2, harness.ObjectiveRunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s2 := res2[len(res2)-1].Snapshot
	if s2.Status != "completed" || s2.OutOfOrder != 1 || s2.Legs[1].Evidence.ObservationSeq <= s2.Legs[0].Evidence.ObservationSeq {
		t.Fatalf("out-of-order handling wrong: %+v", s2)
	}
}

func TestObjectiveStaleObservationNeverEstablishesArrival(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	obj := startLineObjective(t, svc, roundTripLegs()[:1], 10, 10)
	w := &lineWorld{pos: "A"}
	p := &scripted{choices: []string{"move east"}}
	r1, err := svc.ObjectiveStep(ctx, obj.ObjectiveID, w, p, harness.ObjectiveStepOptions{})
	if err != nil || r1.Outcome != harness.StepSent {
		t.Fatalf("step1 %v %+v", err, r1.Outcome)
	}
	// The character is now in B, but the next observation is the cached one from A.
	w.staleNxt = true
	r2, err := svc.ObjectiveStep(ctx, obj.ObjectiveID, w, p, harness.ObjectiveStepOptions{})
	if err != nil || r2.Outcome != harness.StepStale {
		t.Fatalf("step2 %v %+v", err, r2.Outcome)
	}
	if r2.Snapshot.CurrentLeg != 0 || r2.Snapshot.Pending == nil || r2.Snapshot.Pending.Status != harness.IntentSent || r2.Snapshot.StaleObservations != 1 {
		t.Fatalf("stale observation changed state: %+v", r2.Snapshot)
	}
	// A fresh observation reconciles and verifies. Nothing was resent.
	p.choices = []string{"finish"}
	r3, err := svc.ObjectiveStep(ctx, obj.ObjectiveID, w, p, harness.ObjectiveStepOptions{})
	if err != nil || r3.Outcome != harness.StepFinishCompleted {
		t.Fatalf("step3 %v %+v", err, r3)
	}
	if len(w.sent) != 1 {
		t.Fatalf("sent %v", w.sent)
	}
}

func TestObjectivePartialFailureObservesBeforeDeciding(t *testing.T) {
	for _, mode := range []string{"after", "before"} {
		t.Run(mode, func(t *testing.T) {
			svc, _ := newTestService(t)
			ctx := context.Background()
			obj := startLineObjective(t, svc, roundTripLegs()[:1], 10, 10)
			w := &lineWorld{pos: "A", failNext: mode}
			p := &scripted{choices: []string{"move east"}}
			r1, err := svc.ObjectiveStep(ctx, obj.ObjectiveID, w, p, harness.ObjectiveStepOptions{})
			if err != nil || r1.Outcome != harness.StepSendUnknown || r1.Snapshot.Pending.Status != harness.IntentUnknown {
				t.Fatalf("step1 %v %+v", err, r1)
			}
			// Supervisor finish while the intent is unreconciled is rejected even if legs were met.
			p.choices = []string{"move east", "finish"}
			if mode == "after" {
				p.choices = []string{"finish"}
			}
			res, err := svc.RunObjective(ctx, obj.ObjectiveID, w, p, harness.ObjectiveRunOptions{})
			if err != nil {
				t.Fatal(err)
			}
			snap := res[len(res)-1].Snapshot
			if snap.Status != "completed" {
				t.Fatalf("want completed, got %+v", snap)
			}
			want := 1
			if mode == "before" {
				want = 2 // the policy chose again after seeing it had not moved
			}
			if len(w.sent) != want {
				t.Fatalf("sent %v, want %d", w.sent, want)
			}
			if p.views[1].History[0].ToName == "" {
				t.Fatalf("reconciled move missing from history: %+v", p.views[1].History)
			}
		})
	}
}

func TestObjectivePauseStopAndSessionStop(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	obj := startLineObjective(t, svc, roundTripLegs(), 10, 10)
	w := &lineWorld{pos: "A"}
	p := &scripted{choices: []string{"move east", "move east"}}
	paused, err := svc.ObjectivePause(ctx, harness.ObjectiveControlRequest{ObjectiveID: obj.ObjectiveID, RequestID: "p1", ExpectedRevision: intPtr(obj.Revision)})
	if err != nil || paused.Status != "paused" {
		t.Fatalf("pause %v %+v", err, paused)
	}
	r, err := svc.ObjectiveStep(ctx, obj.ObjectiveID, w, p, harness.ObjectiveStepOptions{})
	if err != nil || r.Outcome != harness.StepPaused || len(w.sent) != 0 || w.seq != 0 {
		t.Fatalf("paused step must not observe or send: %v %+v %v", err, r.Outcome, w.sent)
	}
	_, err = svc.ObjectiveStop(ctx, harness.ObjectiveControlRequest{ObjectiveID: obj.ObjectiveID, RequestID: "x1", ExpectedRevision: intPtr(obj.Revision)})
	assertErrorCode(t, err, harness.CodeConflict, 4)
	resumed, err := svc.ObjectiveResume(ctx, harness.ObjectiveControlRequest{ObjectiveID: obj.ObjectiveID, RequestID: "r1", ExpectedRevision: intPtr(paused.Revision)})
	if err != nil || resumed.Status != "active" || len(w.sent) != 0 {
		t.Fatalf("resume %v %+v", err, resumed)
	}
	r, err = svc.ObjectiveStep(ctx, obj.ObjectiveID, w, p, harness.ObjectiveStepOptions{})
	if err != nil || r.Outcome != harness.StepSent {
		t.Fatalf("step after resume %v %+v", err, r.Outcome)
	}
	// Stop with the intent still unreconciled records uncertainty.
	sentRev := r.Snapshot.Revision
	stopped, err := svc.ObjectiveStop(ctx, harness.ObjectiveControlRequest{ObjectiveID: obj.ObjectiveID, RequestID: "x2", ExpectedRevision: intPtr(sentRev)})
	if err != nil || stopped.Status != "stopped" || !stopped.Uncertain || stopped.SessionStatus != "idle" {
		t.Fatalf("stop %v %+v", err, stopped)
	}
	r, err = svc.ObjectiveStep(ctx, obj.ObjectiveID, w, p, harness.ObjectiveStepOptions{})
	if err != nil || r.Outcome != harness.StepTerminal || len(w.sent) != 1 {
		t.Fatalf("stopped objective must not act: %v %+v %v", err, r.Outcome, w.sent)
	}
	retry, err := svc.ObjectiveStop(ctx, harness.ObjectiveControlRequest{ObjectiveID: obj.ObjectiveID, RequestID: "x2", ExpectedRevision: intPtr(sentRev)})
	if err != nil || retry.Revision != stopped.Revision {
		t.Fatalf("exact stop retry must replay: %v %+v", err, retry)
	}

	// session.stop also stops an open objective.
	sess2, _ := svc.SessionAttach(ctx, harness.SessionAttachRequest{SessionID: obj.SessionID})
	obj2, err := svc.ObjectiveStart(ctx, harness.ObjectiveStartRequest{SessionID: obj.SessionID, RequestID: "o2", ExpectedSessionRevision: intPtr(sess2.Revision),
		Legs: roundTripLegs(), Budget: harness.ObjectiveBudgetRequest{MaxSteps: intPtr(3), MaxCommands: intPtr(3)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SessionStop(ctx, harness.SessionControlRequest{SessionID: obj.SessionID, RequestID: "ss", ExpectedRevision: intPtr(obj2.SessionRevision)}); err != nil {
		t.Fatal(err)
	}
	after, err := svc.ObjectiveAttach(ctx, harness.ObjectiveAttachRequest{ObjectiveID: obj2.ObjectiveID})
	if err != nil || after.Status != "stopped" || after.SessionStatus != "stopped" || after.Reason != harness.ReasonSessionStopped {
		t.Fatalf("session.stop must stop objective: %v %+v", err, after)
	}
}

func TestObjectiveSessionPauseWithholdsAndBudgetsExhaust(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	obj := startLineObjective(t, svc, roundTripLegs(), 3, 1)
	w := &lineWorld{pos: "A"}
	p := &scripted{choices: []string{"move east", "move east"}}
	if _, err := svc.SessionPause(ctx, harness.SessionControlRequest{SessionID: obj.SessionID, RequestID: "sp", ExpectedRevision: intPtr(obj.SessionRevision)}); err != nil {
		t.Fatal(err)
	}
	r, _ := svc.ObjectiveStep(ctx, obj.ObjectiveID, w, p, harness.ObjectiveStepOptions{})
	if r.Outcome != harness.StepPaused || len(w.sent) != 0 {
		t.Fatalf("session pause must block steps: %+v", r.Outcome)
	}
	if _, err := svc.SessionResume(ctx, harness.SessionControlRequest{SessionID: obj.SessionID, RequestID: "sr", ExpectedRevision: intPtr(obj.SessionRevision + 1)}); err != nil {
		t.Fatal(err)
	}
	res, err := svc.RunObjective(ctx, obj.ObjectiveID, w, p, harness.ObjectiveRunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	snap := res[len(res)-1].Snapshot
	if snap.Status != "exhausted" || snap.Reason != harness.ReasonCommandsExhausted || len(w.sent) != 1 || snap.SessionStatus != "idle" {
		t.Fatalf("command budget: %+v sent=%v", snap, w.sent)
	}
}

func TestObjectiveItineraryViewShowsReachedMarksOnly(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	obj := startLineObjective(t, svc, roundTripLegs(), 10, 10)
	w := &lineWorld{pos: "A"}
	p := &scripted{choices: []string{"move east", "hold"}}
	if _, err := svc.RunObjective(ctx, obj.ObjectiveID, w, p, harness.ObjectiveRunOptions{ObjectiveStepOptions: harness.ObjectiveStepOptions{ViewMode: harness.ViewModeItinerary}, MaxDriverSteps: 2}); err != nil {
		t.Fatal(err)
	}
	v := p.views[1]
	if len(v.Itinerary) != 3 || !v.Itinerary[0].Reached || v.Itinerary[1].Reached || v.CurrentLeg != "Gamma" {
		t.Fatalf("itinerary view %+v", v)
	}
	if len(v.History) != 1 || v.History[0] != (harness.NavMove{Outcome: harness.MoveOutcomeMoved, FromName: "Alpha", Direction: "east", ToName: "Beta"}) {
		t.Fatalf("history %+v", v.History)
	}
}

// A second driver for the same objective (a restarted worker) must not resend a
// reserved intent; it observes and reconciles.
func TestObjectiveRestartAfterReserveDoesNotResend(t *testing.T) {
	svc, dbPath := newTestService(t)
	ctx := context.Background()
	obj := startLineObjective(t, svc, roundTripLegs()[:1], 10, 10)
	w := &lineWorld{pos: "A"}
	crash := &crashingWorld{lineWorld: w}
	p := &scripted{choices: []string{"move east"}}
	r, err := svc.ObjectiveStep(ctx, obj.ObjectiveID, crash, p, harness.ObjectiveStepOptions{})
	if err != nil || r.Outcome != harness.StepSendUnknown {
		t.Fatalf("simulated crash during send: %v %+v", err, r.Outcome)
	}
	_ = svc.Close()
	svc2 := harness.NewService(dbPath)
	defer svc2.Close()
	p2 := &scripted{choices: []string{"finish"}}
	res, err := svc2.RunObjective(ctx, obj.ObjectiveID, w, p2, harness.ObjectiveRunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	snap := res[len(res)-1].Snapshot
	if snap.Status != "completed" || len(w.sent) != 1 {
		t.Fatalf("restart: %+v sent=%v", snap, w.sent)
	}
}

type crashingWorld struct{ *lineWorld }

func (c *crashingWorld) Send(ctx context.Context, cmd string) error {
	_ = c.lineWorld.Send(ctx, cmd)
	return fmt.Errorf("process died before recording receipt")
}

type gatedPolicy struct {
	entered chan struct{}
	release chan struct{}
	choice  string
}

func (g *gatedPolicy) Choose(ctx context.Context, v harness.NavPolicyView) (string, error) {
	close(g.entered)
	<-g.release
	return g.choice, nil
}

// Two drivers on one objective: the second is refused while the first holds
// the step lease; after the first's lease expires the second may proceed, and
// the first, now fenced, cannot reserve or send.
func TestObjectiveDriverLeaseFencesConcurrentDrivers(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	obj := startLineObjective(t, svc, roundTripLegs(), 10, 10)
	w := &lineWorld{pos: "A"}
	g := &gatedPolicy{entered: make(chan struct{}), release: make(chan struct{}), choice: "move east"}
	done := make(chan harness.ObjectiveStepResult, 1)
	go func() {
		r, err := svc.ObjectiveStep(ctx, obj.ObjectiveID, w, g, harness.ObjectiveStepOptions{LeaseTTL: 200 * time.Millisecond})
		if err != nil {
			t.Error(err)
		}
		done <- r
	}()
	<-g.entered
	other := &scripted{choices: []string{"move east"}}
	r2, err := svc.ObjectiveStep(ctx, obj.ObjectiveID, w, other, harness.ObjectiveStepOptions{})
	if err != nil || r2.Outcome != harness.StepBusy || len(other.views) != 0 {
		t.Fatalf("second driver must be refused: %v %+v", err, r2.Outcome)
	}
	time.Sleep(250 * time.Millisecond)
	r3, err := svc.ObjectiveStep(ctx, obj.ObjectiveID, w, other, harness.ObjectiveStepOptions{})
	if err != nil || r3.Outcome != harness.StepSent {
		t.Fatalf("driver after expiry: %v %+v", err, r3.Outcome)
	}
	close(g.release)
	r1 := <-done
	if r1.Outcome != harness.StepBusy {
		t.Fatalf("fenced driver outcome %q", r1.Outcome)
	}
	if len(w.sent) != 1 {
		t.Fatalf("fenced driver sent: %v", w.sent)
	}
	snap, _ := svc.ObjectiveAttach(ctx, harness.ObjectiveAttachRequest{ObjectiveID: obj.ObjectiveID})
	if snap.Used.Commands != 1 || snap.Used.Steps != 1 || snap.DriverLeaseUntil != "" {
		t.Fatalf("ledger after fencing %+v", snap)
	}
}

// A policy answer that arrives after a supervisor pause has no effect, is not
// charged, and does not invalidate the supervisor's revision.
func TestObjectivePauseDuringDecisionVoidsFinish(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	obj := startLineObjective(t, svc, roundTripLegs()[:1], 10, 10)
	w := &lineWorld{pos: "B"} // already standing on the only leg
	g := &gatedPolicy{entered: make(chan struct{}), release: make(chan struct{}), choice: "finish"}
	done := make(chan harness.ObjectiveStepResult, 1)
	go func() {
		r, err := svc.ObjectiveStep(ctx, obj.ObjectiveID, w, g, harness.ObjectiveStepOptions{})
		if err != nil {
			t.Error(err)
		}
		done <- r
	}()
	<-g.entered
	cur, _ := svc.ObjectiveAttach(ctx, harness.ObjectiveAttachRequest{ObjectiveID: obj.ObjectiveID})
	if cur.CurrentLeg != 1 {
		t.Fatalf("leg should be verified from the observation: %+v", cur)
	}
	paused, err := svc.ObjectivePause(ctx, harness.ObjectiveControlRequest{ObjectiveID: obj.ObjectiveID, RequestID: "p", ExpectedRevision: intPtr(cur.Revision)})
	if err != nil {
		t.Fatal(err)
	}
	close(g.release)
	r := <-done
	if r.Outcome != harness.StepWithheld || r.Snapshot.Status != "paused" || r.Snapshot.Used.Steps != 0 || r.Snapshot.Finish.Requests != 0 {
		t.Fatalf("decision after pause must be void: %+v", r)
	}
	if _, err := svc.ObjectiveResume(ctx, harness.ObjectiveControlRequest{ObjectiveID: obj.ObjectiveID, RequestID: "r", ExpectedRevision: intPtr(paused.Revision)}); err != nil {
		t.Fatalf("supervisor revision must still be current: %v", err)
	}
}

func TestObjectiveCapabilitiesAdvertised(t *testing.T) {
	svc, _ := newTestService(t)
	caps, err := svc.Capabilities(context.Background(), harness.CapabilitiesRequest{})
	if err != nil {
		t.Fatal(err)
	}
	o := caps.Objectives
	if o.Version != "objectives.v1" || len(o.Operations) != 6 || o.MaxLegs != 8 || o.MaxSteps != 200 || o.MaxCommands != 200 || len(o.ViewModes) != 2 {
		t.Fatalf("objectives capability %+v", o)
	}
}

type deadlineWorld struct {
	*lineWorld
	deadline time.Time
	hasDL    bool
	block    chan struct{}
	entered  chan struct{}
}

func (d *deadlineWorld) Send(ctx context.Context, cmd string) error {
	d.deadline, d.hasDL = ctx.Deadline()
	if d.entered != nil {
		close(d.entered)
		select {
		case <-d.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return d.lineWorld.Send(ctx, cmd)
}

// Send is bounded inside the renewed lease, and while a driver is inside Send,
// no other driver, new objective or assignment can act on the session even
// after the objective is stopped.
func TestObjectiveSendBoundedByLeaseAndGuardsSession(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	obj := startLineObjective(t, svc, roundTripLegs(), 10, 10)
	w := &deadlineWorld{lineWorld: &lineWorld{pos: "A"}, block: make(chan struct{}), entered: make(chan struct{})}
	ttl := 400 * time.Millisecond
	start := time.Now()
	done := make(chan harness.ObjectiveStepResult, 1)
	go func() {
		r, err := svc.ObjectiveStep(ctx, obj.ObjectiveID, w, &scripted{choices: []string{"move east"}}, harness.ObjectiveStepOptions{LeaseTTL: ttl})
		if err != nil {
			t.Error(err)
		}
		done <- r
	}()
	<-w.entered
	if !w.hasDL || w.deadline.After(start.Add(ttl)) {
		t.Fatalf("send deadline %v not inside lease (start %v ttl %v)", w.deadline, start, ttl)
	}
	cur, _ := svc.ObjectiveAttach(ctx, harness.ObjectiveAttachRequest{ObjectiveID: obj.ObjectiveID})
	stopped, err := svc.ObjectiveStop(ctx, harness.ObjectiveControlRequest{ObjectiveID: obj.ObjectiveID, RequestID: "stop", ExpectedRevision: intPtr(cur.Revision)})
	if err != nil || !stopped.Uncertain {
		t.Fatalf("stop during send: %v %+v", err, stopped)
	}
	_, err = svc.ObjectiveStart(ctx, harness.ObjectiveStartRequest{SessionID: obj.SessionID, RequestID: "o2", ExpectedSessionRevision: intPtr(stopped.SessionRevision),
		Legs: roundTripLegs(), Budget: harness.ObjectiveBudgetRequest{MaxSteps: intPtr(3), MaxCommands: intPtr(3)}})
	assertErrorCode(t, err, harness.CodeConflict, 4)
	_, err = svc.Assign(ctx, harness.AssignRequest{RequestID: "a", CharacterID: "walker", Objective: "buy bread", SessionID: obj.SessionID, ExpectedSessionRevision: intPtr(stopped.SessionRevision)})
	assertErrorCode(t, err, harness.CodeConflict, 4)
	r := <-done // Send returns at its deadline
	if r.Outcome != harness.StepSendUnknown {
		t.Fatalf("bounded send outcome %q", r.Outcome)
	}
	if _, err := svc.ObjectiveStart(ctx, harness.ObjectiveStartRequest{SessionID: obj.SessionID, RequestID: "o3", ExpectedSessionRevision: intPtr(stopped.SessionRevision),
		Legs: roundTripLegs(), Budget: harness.ObjectiveBudgetRequest{MaxSteps: intPtr(3), MaxCommands: intPtr(3)}}); err != nil {
		t.Fatalf("start after driver finished: %v", err)
	}
}

// session.pause then session.resume while the policy is deciding voids the decision.
func TestObjectiveSessionPauseResumeDuringDecisionVoids(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	obj := startLineObjective(t, svc, roundTripLegs(), 10, 10)
	w := &lineWorld{pos: "A"}
	g := &gatedPolicy{entered: make(chan struct{}), release: make(chan struct{}), choice: "move east"}
	done := make(chan harness.ObjectiveStepResult, 1)
	go func() {
		r, _ := svc.ObjectiveStep(ctx, obj.ObjectiveID, w, g, harness.ObjectiveStepOptions{})
		done <- r
	}()
	<-g.entered
	if _, err := svc.SessionPause(ctx, harness.SessionControlRequest{SessionID: obj.SessionID, RequestID: "sp", ExpectedRevision: intPtr(obj.SessionRevision)}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SessionResume(ctx, harness.SessionControlRequest{SessionID: obj.SessionID, RequestID: "sr", ExpectedRevision: intPtr(obj.SessionRevision + 1)}); err != nil {
		t.Fatal(err)
	}
	close(g.release)
	r := <-done
	if r.Outcome != harness.StepWithheld || len(w.sent) != 0 || r.Snapshot.Used.Steps != 0 {
		t.Fatalf("pre-pause decision executed: %+v sent=%v", r.Outcome, w.sent)
	}
}

// A live lease on an older objective does not starve another session.
func TestObjectiveNextRunnableSkipsLeased(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	o1 := startLineObjective(t, svc, roundTripLegs(), 10, 10)
	s2, _ := svc.SessionStart(ctx, harness.SessionStartRequest{RequestID: "s2", CharacterID: "other"})
	o2, err := svc.ObjectiveStart(ctx, harness.ObjectiveStartRequest{SessionID: s2.SessionID, RequestID: "o2", ExpectedSessionRevision: intPtr(1),
		Legs: roundTripLegs(), Budget: harness.ObjectiveBudgetRequest{MaxSteps: intPtr(3), MaxCommands: intPtr(3)}})
	if err != nil {
		t.Fatal(err)
	}
	g := &gatedPolicy{entered: make(chan struct{}), release: make(chan struct{}), choice: "hold"}
	done := make(chan struct{})
	go func() {
		_, _ = svc.ObjectiveStep(ctx, o1.ObjectiveID, &lineWorld{pos: "A"}, g, harness.ObjectiveStepOptions{})
		close(done)
	}()
	<-g.entered
	id, ok, err := svc.NextRunnableObjective(ctx)
	if err != nil || !ok || id != o2.ObjectiveID {
		t.Fatalf("next runnable = %q %v %v, want %q", id, ok, err, o2.ObjectiveID)
	}
	close(g.release)
	<-done
}

// replayWorld returns scripted observations verbatim, so a test can deliver a
// delayed (old-seq) observation of the target room.
type replayWorld struct {
	obs  []harness.NavObservation
	sent []string
}

func (r *replayWorld) Observe(ctx context.Context) (harness.NavObservation, error) {
	o := r.obs[0]
	if len(r.obs) > 1 {
		r.obs = r.obs[1:]
	}
	return o, nil
}
func (r *replayWorld) Send(ctx context.Context, cmd string) error {
	r.sent = append(r.sent, cmd)
	return nil
}

// An observation of the target room that is not newer than the last accepted
// one is stale and earns no credit, even though it names the right room.
func TestObjectiveStaleObservationOfTargetRoomIsNotCredited(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	obj := startLineObjective(t, svc, roundTripLegs()[:1], 10, 10)
	a := harness.NavObservation{Seq: 5, RoomID: "A", RoomName: "Alpha", Exits: lineEdges["A"]}
	staleB := harness.NavObservation{Seq: 5, RoomID: "B", RoomName: "Beta", Exits: lineEdges["B"]}
	freshB := harness.NavObservation{Seq: 6, RoomID: "B", RoomName: "Beta", Exits: lineEdges["B"]}
	w := &replayWorld{obs: []harness.NavObservation{a, staleB, freshB}}
	p := &scripted{choices: []string{"move east", "finish"}}
	if r, _ := svc.ObjectiveStep(ctx, obj.ObjectiveID, w, p, harness.ObjectiveStepOptions{}); r.Outcome != harness.StepSent {
		t.Fatalf("step 1 %s", r.Outcome)
	}
	r, _ := svc.ObjectiveStep(ctx, obj.ObjectiveID, w, p, harness.ObjectiveStepOptions{})
	if r.Outcome != harness.StepStale || r.Snapshot.CurrentLeg != 0 || r.Snapshot.Legs[0].Evidence != nil {
		t.Fatalf("stale target observation credited: %+v", r.Snapshot)
	}
	r, _ = svc.ObjectiveStep(ctx, obj.ObjectiveID, w, p, harness.ObjectiveStepOptions{})
	if r.Outcome != harness.StepFinishCompleted || r.Snapshot.Legs[0].Evidence.ObservationSeq != 6 {
		t.Fatalf("fresh observation: %+v", r)
	}
}

// A supervisor stop while the policy is choosing a move voids the move.
func TestObjectiveStopDuringMoveDecisionSendsNothing(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	obj := startLineObjective(t, svc, roundTripLegs(), 10, 10)
	w := &lineWorld{pos: "A"}
	g := &gatedPolicy{entered: make(chan struct{}), release: make(chan struct{}), choice: "move east"}
	done := make(chan harness.ObjectiveStepResult, 1)
	go func() {
		r, _ := svc.ObjectiveStep(ctx, obj.ObjectiveID, w, g, harness.ObjectiveStepOptions{})
		done <- r
	}()
	<-g.entered
	cur, _ := svc.ObjectiveAttach(ctx, harness.ObjectiveAttachRequest{ObjectiveID: obj.ObjectiveID})
	stopped, err := svc.ObjectiveStop(ctx, harness.ObjectiveControlRequest{ObjectiveID: obj.ObjectiveID, RequestID: "x", ExpectedRevision: intPtr(cur.Revision)})
	if err != nil || stopped.Uncertain {
		t.Fatalf("stop: %v %+v", err, stopped)
	}
	close(g.release)
	r := <-done
	if r.Outcome != harness.StepTerminal || len(w.sent) != 0 || r.Snapshot.Used.Commands != 0 {
		t.Fatalf("move after stop: %+v sent=%v", r.Outcome, w.sent)
	}
}

type panicWorld struct{ *lineWorld }

func (p panicWorld) Send(ctx context.Context, cmd string) error { panic("worker killed before send") }

// A driver killed after the reservation commits and before Send leaves the
// intent reserved and its lease live. Another driver waits for the lease to
// expire, then observes, reconciles without resending, and decides afresh.
func TestObjectiveReservedIntentSurvivesDriverCrash(t *testing.T) {
	svc, dbPath := newTestService(t)
	ctx := context.Background()
	obj := startLineObjective(t, svc, roundTripLegs()[:1], 10, 10)
	w := &lineWorld{pos: "A"}
	func() {
		defer func() { _ = recover() }()
		_, _ = svc.ObjectiveStep(ctx, obj.ObjectiveID, panicWorld{w}, &scripted{choices: []string{"move east"}}, harness.ObjectiveStepOptions{LeaseTTL: 300 * time.Millisecond})
	}()
	snap, _ := svc.ObjectiveAttach(ctx, harness.ObjectiveAttachRequest{ObjectiveID: obj.ObjectiveID})
	if snap.Pending == nil || snap.Pending.Status != harness.IntentReserved || len(w.sent) != 0 {
		t.Fatalf("want reserved intent and nothing sent: %+v %v", snap.Pending, w.sent)
	}
	// In-process, the deferred lease release ran during the panic. A killed
	// process leaves the lease live; that case is TestReservedIntentWaitsForDeadDriverLease.
	svc2 := harness.NewService(dbPath)
	defer svc2.Close()
	p := &scripted{choices: []string{"move east", "finish"}}
	res, err := svc2.RunObjective(ctx, obj.ObjectiveID, w, p, harness.ObjectiveRunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	final := res[len(res)-1].Snapshot
	if final.Status != "completed" || len(w.sent) != 1 || final.Used.Commands != 2 {
		t.Fatalf("after crash: %+v sent=%v", final, w.sent)
	}
	ev, _ := svc2.SessionEvents(ctx, harness.SessionEventsRequest{SessionID: obj.SessionID})
	found := false
	for _, e := range ev.Events {
		if e.Type == harness.EventObjectiveIntentReconciled && e.Data["previous_status"] == harness.IntentReserved && e.Data["moved"] == false {
			found = true
		}
	}
	if !found {
		t.Fatal("reserved intent was not reconciled as not moved")
	}
}
