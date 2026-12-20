package harness

import (
	"context"
	"path/filepath"
	"testing"
)

type recallProbe struct{ view NavPolicyView }

func (p *recallProbe) Choose(_ context.Context, v NavPolicyView) (string, error) {
	p.view = v
	return NavOptionHold, nil
}

func TestRecallAfterRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "recall.db")
	svc := NewService(path)
	defer func() { svc.Close() }()
	start := func(name string) ObjectiveStartRequest {
		t.Helper()
		sess, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: name, CharacterID: name[:1]})
		if err != nil {
			t.Fatal(err)
		}
		n := 6
		return ObjectiveStartRequest{SessionID: sess.SessionID, RequestID: name + "-trip", ExpectedSessionRevision: &sess.Revision, Legs: []ObjectiveLegSpec{{Label: "B", Target: LegTarget{RoomID: "dest"}}}, Budget: ObjectiveBudgetRequest{MaxSteps: &n, MaxCommands: &n}}
	}
	first := start("a1")
	first.Legs[0].Target.RoomID = "B"
	first.Legs[0].Label = "Beta"
	obj, err := svc.ObjectiveStart(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	w := &oneRoomWorld{pos: "A"}
	opts := ObjectiveStepOptions{Wayfinding: true}
	p := &fixedPolicy{choices: []string{"move east", "finish"}}
	for _, want := range []string{StepSent, StepFinishCompleted} {
		r, err := svc.ObjectiveStep(ctx, obj.ObjectiveID, w, p, opts)
		if err != nil || string(r.Outcome) != want {
			t.Fatalf("%v %v", r.Outcome, err)
		}
	}
	sess, err := svc.SessionAttach(ctx, SessionAttachRequest{SessionID: first.SessionID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.SessionStop(ctx, SessionControlRequest{SessionID: first.SessionID, RequestID: "stop", ExpectedRevision: &sess.Revision}); err != nil {
		t.Fatal(err)
	}
	svc.Close()
	svc = NewService(path)
	other := start("b1")
	other.RecallFrom = obj.ObjectiveID
	if _, err = svc.ObjectiveStart(ctx, other); err == nil {
		t.Fatal("cross-character recall")
	}
	next := start("a2")
	next.RecallFrom = obj.ObjectiveID
	trip, err := svc.ObjectiveStart(ctx, next)
	if err != nil {
		t.Fatal(err)
	}
	next.RecallFrom = ""
	if _, err = svc.ObjectiveStart(ctx, next); err == nil {
		t.Fatal("changed recall replayed")
	}
	probe := new(recallProbe)
	if _, err = svc.ObjectiveStep(ctx, trip.ObjectiveID, &oneRoomWorld{pos: "A"}, probe, opts); err != nil {
		t.Fatal(err)
	}
	m := probe.view.Memento
	if m == nil || m.Places != 2 || len(m.Route) != 1 || m.Route[0].Tentative || m.Route[0].Direction != "east" || m.Cycle != 0 || len(probe.view.History) != 0 {
		t.Fatalf("unexpected recall %+v", probe.view)
	}
}
