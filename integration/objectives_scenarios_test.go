package integration

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/navworld"
)

// Synthetic sightseeing scenarios on navworld.Town: visit the Clock Tower and
// the Fish Market, then return to the Cottage. Scripted mock choices make each
// fault reproducible. Every scenario checks that the world received no command
// the ledger did not reserve, that no command was resent without a fresh
// observation, and that completion needs evidence for every leg.

var (
	toTower  = []string{"move north", "move north", "move north", "move north"}
	toMarket = []string{"move south", "move south", "move east", "move east"}
	toHome   = []string{"move west", "move west", "move south", "move south"}
)

func sightseeingLegs() []harness.ObjectiveLegSpec {
	return []harness.ObjectiveLegSpec{
		{Label: "Clock Tower", Target: harness.LegTarget{RoomID: navworld.ClockTowerID, RoomName: navworld.ClockTowerName}},
		{Label: "Fish Market", Target: harness.LegTarget{RoomID: navworld.FishMarketID, RoomName: navworld.FishMarketName}},
		{Label: "Cottage", Target: harness.LegTarget{RoomID: navworld.HomeID, RoomName: navworld.HomeName}},
	}
}

type tour struct {
	t     *testing.T
	ctx   context.Context
	db    string
	svc   *harness.Service
	obj   harness.ObjectiveSnapshot
	world *navworld.World
	path  string
}

func newTour(t *testing.T, persistWorld bool) *tour {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	tr := &tour{t: t, ctx: ctx, db: filepath.Join(dir, "tour.db")}
	tr.svc = harness.NewService(tr.db)
	t.Cleanup(func() { _ = tr.svc.Close() })
	if persistWorld {
		tr.path = filepath.Join(dir, "world.json")
		w, err := navworld.Open(tr.path, navworld.Town())
		if err != nil {
			t.Fatal(err)
		}
		tr.world = w
	} else {
		tr.world = navworld.New(navworld.Town())
	}
	sess, err := tr.svc.SessionStart(ctx, harness.SessionStartRequest{RequestID: "s", CharacterID: "tourist"})
	if err != nil {
		t.Fatal(err)
	}
	steps, cmds := 40, 30
	tr.obj, err = tr.svc.ObjectiveStart(ctx, harness.ObjectiveStartRequest{
		SessionID: sess.SessionID, RequestID: "o", ExpectedSessionRevision: &sess.Revision, Legs: sightseeingLegs(),
		Budget: harness.ObjectiveBudgetRequest{MaxSteps: &steps, MaxCommands: &cmds},
	})
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func (tr *tour) step(p harness.NavPolicy) harness.ObjectiveStepResult {
	tr.t.Helper()
	r, err := tr.svc.ObjectiveStep(tr.ctx, tr.obj.ObjectiveID, tr.world, p, harness.ObjectiveStepOptions{PolicyKind: "mock"})
	if err != nil {
		tr.t.Fatal(err)
	}
	return r
}

func (tr *tour) run(p harness.NavPolicy) harness.ObjectiveSnapshot {
	tr.t.Helper()
	if _, err := tr.svc.RunObjective(tr.ctx, tr.obj.ObjectiveID, tr.world, p, harness.ObjectiveRunOptions{ObjectiveStepOptions: harness.ObjectiveStepOptions{PolicyKind: "mock"}}); err != nil {
		tr.t.Fatal(err)
	}
	return tr.attach()
}

func (tr *tour) attach() harness.ObjectiveSnapshot {
	tr.t.Helper()
	s, err := tr.svc.ObjectiveAttach(tr.ctx, harness.ObjectiveAttachRequest{ObjectiveID: tr.obj.ObjectiveID})
	if err != nil {
		tr.t.Fatal(err)
	}
	return s
}

func (tr *tour) events() []harness.SessionEvent {
	tr.t.Helper()
	var all []harness.SessionEvent
	var after int64
	for {
		lim := 100
		r, err := tr.svc.SessionEvents(tr.ctx, harness.SessionEventsRequest{SessionID: tr.obj.SessionID, After: &after, Limit: &lim})
		if err != nil {
			tr.t.Fatal(err)
		}
		all = append(all, r.Events...)
		if !r.HasMore {
			return all
		}
		after = r.NextCursor
	}
}

// assertLedger checks that the world's command log equals the reserved commands
// in order, so nothing was sent without a durable reservation and nothing twice.
func (tr *tour) assertLedger(snap harness.ObjectiveSnapshot) {
	tr.t.Helper()
	var reserved []string
	for _, ev := range tr.events() {
		if ev.Type == harness.EventObjectiveCommandReserved {
			reserved = append(reserved, ev.Data["command"].(string))
		}
	}
	if got := tr.world.Commands(); !slices.Equal(got, reserved) {
		tr.t.Fatalf("world commands %v != reserved %v", got, reserved)
	}
	if snap.Used.Commands != len(reserved) {
		tr.t.Fatalf("ledger commands %d != reserved %d", snap.Used.Commands, len(reserved))
	}
	// Between two reservations there is always an accepted fresh observation,
	// and every decision is labelled as a mock.
	sawObs := true
	for _, ev := range tr.events() {
		if ev.Type == harness.EventObjectiveDecision && ev.Data["policy_kind"] != "mock" {
			tr.t.Fatalf("decision not labelled mock: %+v", ev.Data)
		}
		switch ev.Type {
		case harness.EventObjectiveObservation:
			sawObs = true
		case harness.EventObjectiveCommandReserved:
			if !sawObs {
				tr.t.Fatalf("command reserved without a fresh observation since the previous one (seq %d)", ev.Seq)
			}
			sawObs = false
		}
	}
}

func assertCompleted(t *testing.T, s harness.ObjectiveSnapshot) {
	t.Helper()
	if s.Status != harness.ObjectiveStatusCompleted || s.CurrentLeg != 3 || s.SessionStatus != harness.SessionStatusIdle {
		t.Fatalf("not completed: %+v", s)
	}
	for i, l := range s.Legs {
		if l.Evidence == nil || l.Evidence.RoomID != l.Target.RoomID {
			t.Fatalf("leg %d evidence %+v", i, l.Evidence)
		}
	}
}

func join(parts ...[]string) []string {
	var out []string
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func TestSightseeingHappyPath(t *testing.T) {
	tr := newTour(t, false)
	rec := &navworld.Recorder{Inner: &navworld.Scripted{Choices: join(toTower, toMarket, toHome, []string{"finish"})}}
	snap := tr.run(rec)
	assertCompleted(t, snap)
	tr.assertLedger(snap)
	if snap.Used.Commands != 12 || snap.Used.Steps != 13 || snap.Finish.Rejected != 0 {
		t.Fatalf("usage %+v finish %+v", snap.Used, snap.Finish)
	}
	if p := os.Getenv("PAWN_OBJECTIVE_TRACE"); p != "" {
		writeTrace(t, p, tr, rec)
	}
}

func TestSightseeingWrongTurnAndDecoy(t *testing.T) {
	tr := newTour(t, false)
	// At the Bridge, east leads to a decoy also named "Clock Tower". The policy
	// claims to be finished there, then corrects.
	choices := join(toTower[:3], []string{"move east", "finish", "move west", "move north"}, toMarket, toHome, []string{"finish"})
	snap := tr.run(&navworld.Scripted{Choices: choices})
	assertCompleted(t, snap)
	tr.assertLedger(snap)
	if snap.Finish.Requests != 2 || snap.Finish.Rejected != 1 {
		t.Fatalf("finish at decoy must be rejected: %+v", snap.Finish)
	}
	for _, ev := range tr.events() {
		if ev.Type == harness.EventObjectiveLegReached && ev.Data["room_id"] == navworld.DecoyClockTowerID {
			t.Fatalf("decoy credited: %+v", ev)
		}
	}
	// A wrong turn into a dead end (Orchard) on the way home costs commands only.
	tr2 := newTour(t, false)
	choices = join(toTower, toMarket, []string{"move west", "move west", "move west", "move east", "move south", "move south", "finish"})
	snap = tr2.run(&navworld.Scripted{Choices: choices})
	assertCompleted(t, snap)
	tr2.assertLedger(snap)
	if snap.Used.Commands != 14 {
		t.Fatalf("commands %d", snap.Used.Commands)
	}
}

func TestSightseeingStaleObservation(t *testing.T) {
	tr := newTour(t, false)
	p := &navworld.Scripted{Choices: join(toTower, toMarket, toHome, []string{"finish"})}
	for i := 0; i < 4; i++ {
		if r := tr.step(p); r.Outcome != harness.StepSent {
			t.Fatalf("move %d: %s", i, r.Outcome)
		}
	}
	// The character stands in the Clock Tower, but the next observation repeats
	// the Bridge observation with the same sequence number.
	tr.world.InjectStaleNext()
	r := tr.step(p)
	if r.Outcome != harness.StepStale || r.Snapshot.CurrentLeg != 0 || r.Snapshot.Pending == nil {
		t.Fatalf("stale step %+v", r)
	}
	snap := tr.run(p)
	assertCompleted(t, snap)
	tr.assertLedger(snap)
	if snap.StaleObservations != 1 || snap.Finish.Rejected != 0 {
		t.Fatalf("stale %d finish %+v", snap.StaleObservations, snap.Finish)
	}
}

func TestSightseeingPartialFailure(t *testing.T) {
	t.Run("reply lost after move", func(t *testing.T) {
		tr := newTour(t, false)
		p := &navworld.Scripted{Choices: join(toTower, toMarket)}
		for i := 0; i < 7; i++ {
			tr.step(p)
		}
		tr.world.InjectSendErrorAfterMove()
		if r := tr.step(p); r.Outcome != harness.StepSendUnknown {
			t.Fatalf("want send_unknown, got %s", r.Outcome)
		}
		// A fresh policy (as after a restart) with the whole script: Scripted
		// follows the durable step, so its next choice is the first home-bound
		// move. The harness must have verified Fish Market from observation,
		// not resent "move east".
		p2 := &navworld.Scripted{Choices: join(toTower, toMarket, toHome, []string{"finish"})}
		snap := tr.run(p2)
		assertCompleted(t, snap)
		tr.assertLedger(snap)
		if snap.Used.Commands != 12 {
			t.Fatalf("commands %d", snap.Used.Commands)
		}
	})
	t.Run("send failed without move", func(t *testing.T) {
		tr := newTour(t, false)
		tr.world.InjectSendErrorNoMove()
		p := &navworld.Scripted{Choices: join([]string{"move north"}, toTower, toMarket, toHome, []string{"finish"})}
		snap := tr.run(p)
		assertCompleted(t, snap)
		tr.assertLedger(snap)
		// One lost command plus twelve real moves; the retry was a new decision
		// after a fresh observation showed no movement.
		if snap.Used.Commands != 13 || len(tr.world.Commands()) != 13 {
			t.Fatalf("commands %d world %v", snap.Used.Commands, tr.world.Commands())
		}
		var reconciled int
		for _, ev := range tr.events() {
			if ev.Type == harness.EventObjectiveIntentReconciled && ev.Data["moved"] == false {
				reconciled++
			}
		}
		if reconciled != 1 {
			t.Fatalf("want one no-move reconciliation, got %d", reconciled)
		}
	})
}

func TestSightseeingCancellation(t *testing.T) {
	tr := newTour(t, false)
	p := &navworld.Scripted{Choices: join(toTower, toMarket, toHome, []string{"finish"})}
	for i := 0; i < 6; i++ {
		tr.step(p)
	}
	cur := tr.attach()
	if cur.CurrentLeg != 1 || cur.Pending == nil {
		t.Fatalf("mid-route state %+v", cur)
	}
	stopped, err := tr.svc.ObjectiveStop(tr.ctx, harness.ObjectiveControlRequest{ObjectiveID: cur.ObjectiveID, RequestID: "stop", ExpectedRevision: &cur.Revision})
	if err != nil {
		t.Fatal(err)
	}
	if stopped.Status != harness.ObjectiveStatusStopped || !stopped.Uncertain || stopped.SessionStatus != harness.SessionStatusIdle {
		t.Fatalf("stopped %+v", stopped)
	}
	before := len(tr.world.Commands())
	for i := 0; i < 3; i++ {
		if r := tr.step(p); r.Outcome != harness.StepTerminal {
			t.Fatalf("stopped objective stepped: %s", r.Outcome)
		}
	}
	if len(tr.world.Commands()) != before {
		t.Fatalf("commands after stop")
	}
	_, err = tr.svc.ObjectiveFinish(tr.ctx, harness.ObjectiveControlRequest{ObjectiveID: cur.ObjectiveID, RequestID: "fin", ExpectedRevision: &stopped.Revision})
	if he := harness.SanitizeError(err); he == nil || he.Code != harness.CodeConflict {
		t.Fatalf("finish after stop must conflict, got %v", err)
	}
	tr.assertLedger(tr.attach())
}

// dieBeforeSend simulates a worker whose send fails before the command reaches
// the world (Send returns an error). The intent is recorded unknown. A worker
// killed between reservation and Send, leaving the intent reserved, is covered
// by TestObjectiveReservedIntentSurvivesDriverCrash in internal/harness.
type dieBeforeSend struct{ *navworld.World }

var errProcessDied = errors.New("worker died before send")

func (d dieBeforeSend) Send(ctx context.Context, cmd string) error { return errProcessDied }

func TestSightseeingWorkerRestartBetweenLegs(t *testing.T) {
	tr := newTour(t, true)
	policy := func() harness.NavPolicy {
		return &navworld.Recorder{Inner: navworld.Seeker{}}
	}
	// Worker 1 runs until the first leg is verified, then exits.
	for i := 0; i < 40 && tr.attach().CurrentLeg == 0; i++ {
		tr.step(policy())
	}
	mid := tr.attach()
	if mid.CurrentLeg != 1 {
		t.Fatalf("worker 1 did not reach leg 1: %+v", mid)
	}
	_ = tr.svc.Close()

	// Worker 2 reopens storage and the persisted world, reserves one move and
	// dies before sending it.
	tr.svc = harness.NewService(tr.db)
	w2, err := navworld.Open(tr.path, navworld.Town())
	if err != nil {
		t.Fatal(err)
	}
	tr.world = w2
	sent := len(w2.Commands())
	r, err := tr.svc.ObjectiveStep(tr.ctx, tr.obj.ObjectiveID, dieBeforeSend{w2}, policy(), harness.ObjectiveStepOptions{PolicyKind: "mock"})
	if err != nil || r.Outcome != harness.StepSendUnknown || len(w2.Commands()) != sent {
		t.Fatalf("worker 2: %v %+v", err, r.Outcome)
	}
	_ = tr.svc.Close()

	// Worker 3 finds the unreconciled intent, observes, and continues without resending.
	tr.svc = harness.NewService(tr.db)
	w3, err := navworld.Open(tr.path, navworld.Town())
	if err != nil {
		t.Fatal(err)
	}
	tr.world = w3
	snap := tr.run(policy())
	assertCompleted(t, snap)
	var reserved []string
	for _, ev := range tr.events() {
		if ev.Type == harness.EventObjectiveCommandReserved {
			reserved = append(reserved, ev.Data["command"].(string))
		}
	}
	// The world never saw worker 2's reserved command; every other reservation was sent once.
	if len(reserved) != len(w3.Commands())+1 || snap.Used.Commands != len(reserved) {
		t.Fatalf("reserved %d world %d ledger %d", len(reserved), len(w3.Commands()), snap.Used.Commands)
	}
	var unsent int
	for _, ev := range tr.events() {
		if ev.Type == harness.EventObjectiveIntentReconciled && ev.Data["previous_status"] == harness.IntentUnknown && ev.Data["moved"] == false {
			unsent++
		}
	}
	if unsent != 1 {
		t.Fatalf("want one reconciled unsent intent, got %d", unsent)
	}
}

type traceRow struct {
	Step         int      `json:"step"`
	ViewMode     string   `json:"view_mode"`
	SuppliedLegs []string `json:"supplied_legs"`
	Room         string   `json:"room"`
	Options      []string `json:"options"`
	HistoryLen   int      `json:"history_len"`
	Choice       string   `json:"choice"`
}

func writeTrace(t *testing.T, path string, tr *tour, rec *navworld.Recorder) {
	t.Helper()
	var b strings.Builder
	for i, c := range rec.Calls() {
		legs := []string{c.View.CurrentLeg}
		row := traceRow{Step: i + 1, ViewMode: c.View.ViewMode, SuppliedLegs: legs, Room: c.View.Observation.RoomName,
			Options: c.View.Options, HistoryLen: len(c.View.History), Choice: c.Choice}
		line, _ := json.Marshal(row)
		b.Write(line)
		b.WriteByte('\n')
	}
	for _, ev := range tr.events() {
		line, _ := json.Marshal(map[string]any{"seq": ev.Seq, "type": ev.Type, "actor": ev.Actor, "data": ev.Data})
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}
