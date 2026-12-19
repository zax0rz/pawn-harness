package harness

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

type oneRoomWorld struct {
	seq  uint64
	pos  string
	sent []string
}

func (w *oneRoomWorld) Observe(ctx context.Context) (NavObservation, error) {
	w.seq++
	return NavObservation{Seq: w.seq, RoomID: w.pos, RoomName: w.pos, Exits: []NavExit{{Direction: "east", Name: "B"}}}, nil
}
func (w *oneRoomWorld) Send(ctx context.Context, cmd string) error {
	w.sent = append(w.sent, cmd)
	w.pos = "B"
	return nil
}

type fixedPolicy struct{ choices []string }

func (p *fixedPolicy) Choose(ctx context.Context, v NavPolicyView) (string, error) {
	if len(p.choices) == 0 {
		return NavOptionHold, nil
	}
	c := p.choices[0]
	p.choices = p.choices[1:]
	return c, nil
}

// A reserved intent whose driver died with its lease live: other drivers are
// refused until the lease expires, then the intent is reconciled from a fresh
// observation and never resent.
func TestReservedIntentWaitsForDeadDriverLease(t *testing.T) {
	ctx := context.Background()
	svc := NewService(filepath.Join(t.TempDir(), "s.db"))
	defer svc.Close()
	sess, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "s", CharacterID: "c"})
	if err != nil {
		t.Fatal(err)
	}
	steps, cmds := 5, 5
	obj, err := svc.ObjectiveStart(ctx, ObjectiveStartRequest{SessionID: sess.SessionID, RequestID: "o", ExpectedSessionRevision: &sess.Revision,
		Legs: []ObjectiveLegSpec{{Label: "Beta", Target: LegTarget{RoomID: "B"}}}, Budget: ObjectiveBudgetRequest{MaxSteps: &steps, MaxCommands: &cmds}})
	if err != nil {
		t.Fatal(err)
	}
	// Reproduce the durable state a killed driver leaves behind: an accepted
	// observation, a reserved intent and a live lease held by a dead token.
	_, err = svc.objectiveTx(ctx, "test.crash", obj.ObjectiveID, "", "", nil,
		func(conn *sql.Conn, row *objectiveRow, s *sessionRecord, now string) ([]pendingSessionEvent, error) {
			row.State.LastObservation = &NavObservation{Seq: 1, RoomID: "A", RoomName: "A"}
			row.State.Used = ObjectiveUsage{Steps: 1, Commands: 1}
			row.State.Pending = &ObjectiveIntent{IntentID: "int_dead", Step: 1, Command: "move east", FromRoomID: "A", FromRoomName: "A", ObsSeqBefore: 1, Status: IntentReserved}
			row.State.Lease = &objectiveLease{Token: "drv_dead", Expires: time.Now().UTC().Add(300 * time.Millisecond).Format(time.RFC3339Nano)}
			return nil, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	w := &oneRoomWorld{seq: 1, pos: "A"}
	p := &fixedPolicy{choices: []string{"move east", "finish"}}
	r, err := svc.ObjectiveStep(ctx, obj.ObjectiveID, w, p, ObjectiveStepOptions{})
	if err != nil || r.Outcome != StepBusy || w.seq != 1 {
		t.Fatalf("live dead-driver lease must refuse: %v %s seq=%d", err, r.Outcome, w.seq)
	}
	time.Sleep(350 * time.Millisecond)
	r, err = svc.ObjectiveStep(ctx, obj.ObjectiveID, w, p, ObjectiveStepOptions{})
	if err != nil || r.Outcome != StepSent || len(w.sent) != 1 {
		t.Fatalf("after expiry: %v %s sent=%v", err, r.Outcome, w.sent)
	}
	r, err = svc.ObjectiveStep(ctx, obj.ObjectiveID, w, p, ObjectiveStepOptions{})
	if err != nil || r.Outcome != StepFinishCompleted || len(w.sent) != 1 || r.Snapshot.Used.Commands != 2 {
		t.Fatalf("finish: %v %+v sent=%v", err, r, w.sent)
	}
}
