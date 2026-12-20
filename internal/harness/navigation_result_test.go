package harness

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestMovementFeedbackPreservesAllOptions(t *testing.T) {
	for _, tc := range []struct{ status, id, want string }{
		{IntentSent, "hidden-b", "moved"},
		{IntentSent, "hidden-a", "stayed"},
		{IntentReserved, "hidden-b", "unconfirmed"},
		{IntentUnknown, "hidden-a", "unconfirmed"},
		{IntentSent, "", "unconfirmed"},
	} {
		row := objectiveRow{Status: ObjectiveStatusActive}
		row.State.Pending = &ObjectiveIntent{Status: tc.status, Command: "move west", FromRoomID: "hidden-a", FromRoomName: "Lane"}
		obs := NavObservation{Seq: 1, RoomID: tc.id, RoomName: "Lane", Exits: []NavExit{{Direction: "west"}, {Direction: "north"}}}
		applyObservation(&row, obs, "")
		v := buildPolicyView(ObjectiveSnapshot{History: row.State.History, LastObservation: &obs}, ViewModeCurrentLeg)
		if len(v.History) != 1 || v.History[0].Outcome != tc.want || !slices.Equal(v.Options, []string{"move west", "move north", "finish", "hold"}) {
			t.Fatalf("%+v: %+v", tc, v)
		}
		data, err := json.Marshal(v)
		if err != nil || strings.Contains(string(data), "hidden-") {
			t.Fatalf("bad policy view %s: %v", data, err)
		}
	}
}

func TestLegacyMovementIsUnconfirmed(t *testing.T) {
	ctx := t.Context()
	svc := NewService(filepath.Join(t.TempDir(), "test.db"))
	defer svc.Close()
	obj := startWkObjective(t, svc)
	_, err := svc.objectiveTx(ctx, "test.legacy", obj.ObjectiveID, "", "", nil,
		func(conn *sql.Conn, row *objectiveRow, s *sessionRecord, now string) ([]pendingSessionEvent, error) {
			row.State.LastObservation = &NavObservation{Seq: 1, RoomID: "A", RoomName: "Alpha"}
			row.State.Used = ObjectiveUsage{Steps: 1, Commands: 1}
			row.State.History = []NavMove{{FromName: "Start", Direction: "east", ToName: "Alpha"}}
			return nil, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	before, err := svc.ObjectiveAttach(ctx, ObjectiveAttachRequest{ObjectiveID: obj.ObjectiveID})

	if err != nil || len(before.History) != 1 || before.History[0].Outcome != MoveOutcomeUnconfirmed {
		t.Fatalf("legacy attach: %+v %v", before, err)
	}
	steps, err := svc.RunObjective(ctx, obj.ObjectiveID, &wkWorld{seq: 1}, wkPolicy{}, ObjectiveRunOptions{})
	if err != nil || len(steps) == 0 {
		t.Fatalf("resume: %v", err)
	}
	history := steps[len(steps)-1].Snapshot.History
	if len(history) != 3 || history[0].Outcome != MoveOutcomeUnconfirmed || history[1].Outcome != MoveOutcomeMoved || history[2].Outcome != MoveOutcomeMoved {
		t.Fatalf("history after resume: %+v", history)
	}
}
