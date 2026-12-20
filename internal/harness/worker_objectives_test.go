package harness

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
)

// wkWorld is a one-way corridor R0 -> R1 -> R2 with an "east" exit everywhere.
type wkWorld struct {
	mu   sync.Mutex
	pos  int
	seq  uint64
	sent []string
}

func (w *wkWorld) Observe(context.Context) (NavObservation, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seq++
	id := string(rune('0' + w.pos))
	return NavObservation{Seq: w.seq, RoomID: "R" + id, RoomName: "Room " + id, Exits: []NavExit{{Direction: "east"}}}, nil
}

func (w *wkWorld) Send(_ context.Context, cmd string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.sent = append(w.sent, cmd)
	if w.pos < 2 {
		w.pos++
	}
	return nil
}

// wkPolicy walks east and finishes in the last room.
type wkPolicy struct{}

func (wkPolicy) Choose(_ context.Context, v NavPolicyView) (string, error) {
	if v.Observation.RoomName == "Room 2" {
		return "finish", nil
	}
	return "move east", nil
}

func startWkObjective(t *testing.T, svc *Service) ObjectiveSnapshot {
	t.Helper()
	ctx := context.Background()
	sess, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "w-s", CharacterID: "walker"})
	if err != nil {
		t.Fatal(err)
	}
	ten := 10
	rev := sess.Revision
	steps, cmds := 20, ten
	obj, err := svc.ObjectiveStart(ctx, ObjectiveStartRequest{
		SessionID: sess.SessionID, RequestID: "w-o", ExpectedSessionRevision: &rev,
		Legs: []ObjectiveLegSpec{
			{Label: "One", Target: LegTarget{RoomID: "R1"}},
			{Label: "Two", Target: LegTarget{RoomID: "R2"}},
		},
		Budget: ObjectiveBudgetRequest{MaxSteps: &steps, MaxCommands: &cmds},
	})
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

func TestWorkerDrainsObjectiveAndRespectsStepCap(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "w.db")
	svc := NewService(dbPath)
	defer func() { _ = svc.Close() }()
	obj := startWkObjective(t, svc)
	world := &wkWorld{}

	// First worker process stops after 2 steps.
	cfg := &ObjectiveWorkerConfig{Adapter: world, Policy: wkPolicy{}, MaxStepsPerDrain: 2}
	if err := svc.RunWorker(ctx, WorkerOptions{Once: true, Objectives: cfg}); err != nil {
		t.Fatalf("worker once: %v", err)
	}
	snap, err := svc.ObjectiveAttach(ctx, ObjectiveAttachRequest{ObjectiveID: obj.ObjectiveID})
	if err != nil {
		t.Fatal(err)
	}
	if snap.Status != ObjectiveStatusActive || snap.Used.Steps > 2 || snap.Used.Steps == 0 {
		t.Fatalf("expected partial progress within cap, got status=%s used=%+v", snap.Status, snap.Used)
	}

	// Pause blocks a new worker process.
	rev := snap.Revision
	paused, err := svc.ObjectivePause(ctx, ObjectiveControlRequest{ObjectiveID: obj.ObjectiveID, RequestID: "w-p", ExpectedRevision: &rev})
	if err != nil {
		t.Fatal(err)
	}
	before := len(world.sent)
	if err := svc.RunWorker(ctx, WorkerOptions{Once: true, Objectives: &ObjectiveWorkerConfig{Adapter: world, Policy: wkPolicy{}}}); err != nil {
		t.Fatal(err)
	}
	if len(world.sent) != before {
		t.Fatalf("paused objective sent commands")
	}
	rev = paused.Revision
	if _, err := svc.ObjectiveResume(ctx, ObjectiveControlRequest{ObjectiveID: obj.ObjectiveID, RequestID: "w-r", ExpectedRevision: &rev}); err != nil {
		t.Fatal(err)
	}

	// Second worker with no cap finishes the objective.
	if err := svc.RunWorker(ctx, WorkerOptions{Once: true, Objectives: &ObjectiveWorkerConfig{Adapter: world, Policy: wkPolicy{}}}); err != nil {
		t.Fatal(err)
	}
	snap, err = svc.ObjectiveAttach(ctx, ObjectiveAttachRequest{ObjectiveID: obj.ObjectiveID})
	if err != nil {
		t.Fatal(err)
	}
	if snap.Status != ObjectiveStatusCompleted || snap.CurrentLeg != 2 {
		t.Fatalf("expected completed, got %+v", snap)
	}
	for _, l := range snap.Legs {
		if l.Evidence == nil {
			t.Fatalf("leg %s lacks evidence", l.Label)
		}
	}
	if len(world.sent) != 2 {
		t.Fatalf("sent = %v, want exactly 2 moves", world.sent)
	}
}

func TestWorkerObjectivesNilLeavesStatsUnchanged(t *testing.T) {
	svc := NewService(filepath.Join(t.TempDir(), "n.db"))
	defer func() { _ = svc.Close() }()
	startWkObjective(t, svc)
	if err := svc.RunWorker(context.Background(), WorkerOptions{Once: true}); err != nil {
		t.Fatal(err)
	}
	id, ok, err := svc.NextRunnableObjective(context.Background())
	if err != nil || !ok || id == "" {
		t.Fatalf("objective should remain runnable: %v %v", ok, err)
	}
}

func TestWorkerCharacterFilterSkipsOthersUntouched(t *testing.T) {
	ctx := context.Background()
	svc := NewService(filepath.Join(t.TempDir(), "cf.db"))
	defer func() { _ = svc.Close() }()
	obj := startWkObjective(t, svc) // character "walker"
	world := &wkWorld{}

	other := &ObjectiveWorkerConfig{Adapter: world, Policy: wkPolicy{}, CharacterID: "someone-else"}
	if err := svc.RunWorker(ctx, WorkerOptions{Once: true, Objectives: other}); err != nil {
		t.Fatal(err)
	}
	if len(world.sent) != 0 || world.seq != 0 {
		t.Fatalf("non-matching objective was touched: sent=%v observes=%d", world.sent, world.seq)
	}
	snap, err := svc.ObjectiveAttach(ctx, ObjectiveAttachRequest{ObjectiveID: obj.ObjectiveID})
	if err != nil {
		t.Fatal(err)
	}
	if snap.Revision != obj.Revision || snap.Used.Steps != 0 {
		t.Fatalf("objective mutated: rev %d->%d used=%+v", obj.Revision, snap.Revision, snap.Used)
	}

	match := &ObjectiveWorkerConfig{Adapter: world, Policy: wkPolicy{}, CharacterID: "walker"}
	if err := svc.RunWorker(ctx, WorkerOptions{Once: true, Objectives: match}); err != nil {
		t.Fatal(err)
	}
	snap, err = svc.ObjectiveAttach(ctx, ObjectiveAttachRequest{ObjectiveID: obj.ObjectiveID})
	if err != nil || snap.Status != ObjectiveStatusCompleted {
		t.Fatalf("matching character should complete: %+v err=%v", snap, err)
	}
}

// deadWorld fails every observation, as a stopped server or rejected login does.
type deadWorld struct{ sends int }

func (d *deadWorld) Observe(context.Context) (NavObservation, error) {
	return NavObservation{}, UnavailableError("connection refused")
}
func (d *deadWorld) Send(context.Context, string) error { d.sends++; return nil }

func TestWorkerOnceReportsUnavailableAdapter(t *testing.T) {
	svc := NewService(filepath.Join(t.TempDir(), "w.db"))
	defer func() { _ = svc.Close() }()
	startWkObjective(t, svc)
	dead := &deadWorld{}
	err := svc.RunWorker(context.Background(), WorkerOptions{Once: true, Objectives: &ObjectiveWorkerConfig{Adapter: dead, Policy: wkPolicy{}}})
	if err == nil || SanitizeError(err).Code != "unavailable" {
		t.Fatalf("RunWorker = %v, want unavailable", err)
	}
	if dead.sends != 0 {
		t.Fatalf("sent %d commands without an observation", dead.sends)
	}
}
