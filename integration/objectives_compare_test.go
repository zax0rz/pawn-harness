package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/navworld"
)

// Matched-fixture comparison of what the supervisor supplies to the policy:
// the whole itinerary versus only the current leg. Every arm uses the same
// world, start room, legs, budgets and deterministic mock policy; only the
// view mode differs. Outcome verification is done by the harness from
// observations and is identical across arms. These are harness tests of the
// comparison machinery, not evidence about any model.

type compareFixture struct {
	Name      string
	Legs      []harness.ObjectiveLegSpec
	HideNames bool
}

type compareArm struct {
	Fixture        string   `json:"fixture"`
	ViewMode       string   `json:"view_mode"`
	Status         string   `json:"status"`
	Reason         string   `json:"reason"`
	LegsReached    int      `json:"legs_reached"`
	LegsTotal      int      `json:"legs_total"`
	Steps          int      `json:"steps"`
	Commands       int      `json:"commands"`
	FinishRequests int      `json:"finish_requests"`
	FinishRejected int      `json:"finish_rejected"`
	OutOfOrder     int      `json:"out_of_order"`
	Stale          int      `json:"stale"`
	DecoyVisits    int      `json:"decoy_visits"`
	WorldCommands  int      `json:"world_commands"`
	Route          []string `json:"route"`
	// First decision: what the supervisor supplied and what the policy chose.
	FirstSupplied []string `json:"first_supplied_legs"`
	FirstOptions  []string `json:"first_options"`
	FirstChoice   string   `json:"first_choice"`
}

func compareFixtures() []compareFixture {
	ct := harness.ObjectiveLegSpec{Label: "Clock Tower", Target: harness.LegTarget{RoomID: navworld.ClockTowerID, RoomName: "Clock Tower"}}
	fm := harness.ObjectiveLegSpec{Label: "Fish Market", Target: harness.LegTarget{RoomID: navworld.FishMarketID, RoomName: "Fish Market"}}
	home := harness.ObjectiveLegSpec{Label: "Cottage", Target: harness.LegTarget{RoomID: navworld.HomeID, RoomName: "Cottage"}}
	return []compareFixture{
		{Name: "tower-market-home", Legs: []harness.ObjectiveLegSpec{ct, fm, home}},
		{Name: "market-tower-home", Legs: []harness.ObjectiveLegSpec{fm, ct, home}},
		{Name: "tower-market-home-hidden", Legs: []harness.ObjectiveLegSpec{ct, fm, home}, HideNames: true},
		{Name: "market-tower-home-hidden", Legs: []harness.ObjectiveLegSpec{fm, ct, home}, HideNames: true},
	}
}

var townRoomIDs = []string{navworld.HomeID, navworld.LaneID, navworld.CrossroadsID, navworld.BridgeID, navworld.SquareID,
	navworld.ClockTowerID, navworld.FishMarketID, navworld.OrchardID, navworld.DecoyClockTowerID, navworld.HarbourID}

func runCompareArm(t *testing.T, fx compareFixture, mode string) compareArm {
	t.Helper()
	ctx := context.Background()
	svc := harness.NewService(filepath.Join(t.TempDir(), "cmp.db"))
	defer svc.Close()
	sess, err := svc.SessionStart(ctx, harness.SessionStartRequest{RequestID: "s", CharacterID: "tourist"})
	if err != nil {
		t.Fatal(err)
	}
	steps, cmds := 40, 40
	obj, err := svc.ObjectiveStart(ctx, harness.ObjectiveStartRequest{
		SessionID: sess.SessionID, RequestID: "o", ExpectedSessionRevision: &sess.Revision, Legs: fx.Legs,
		Budget: harness.ObjectiveBudgetRequest{MaxSteps: &steps, MaxCommands: &cmds},
	})
	if err != nil {
		t.Fatal(err)
	}
	spec := navworld.Town()
	spec.HideNames = fx.HideNames
	w := navworld.New(spec)
	rec := &navworld.Recorder{Inner: navworld.Seeker{}}
	res, err := svc.RunObjective(ctx, obj.ObjectiveID, w, rec, harness.ObjectiveRunOptions{ObjectiveStepOptions: harness.ObjectiveStepOptions{ViewMode: mode, PolicyKind: "mock_seeker"}})
	if err != nil {
		t.Fatal(err)
	}
	final, err := svc.ObjectiveAttach(ctx, harness.ObjectiveAttachRequest{ObjectiveID: obj.ObjectiveID})
	if err != nil {
		t.Fatal(err)
	}
	arm := compareArm{
		Fixture: fx.Name, ViewMode: mode, Status: final.Status, Reason: final.Reason,
		LegsReached: final.CurrentLeg, LegsTotal: len(final.Legs),
		Steps: final.Used.Steps, Commands: final.Used.Commands,
		FinishRequests: final.Finish.Requests, FinishRejected: final.Finish.Rejected,
		OutOfOrder: final.OutOfOrder, Stale: final.StaleObservations,
		WorldCommands: len(w.Commands()),
	}
	for _, m := range final.History {
		arm.Route = append(arm.Route, m.Direction)
	}
	// Decoy visits are counted from trusted verification state: the observation
	// each view was built from, which the policy itself never sees.
	for _, r := range res {
		if r.View != nil && r.Snapshot.LastObservation != nil && r.Snapshot.LastObservation.RoomID == navworld.DecoyClockTowerID {
			arm.DecoyVisits++
		}
	}
	calls := rec.Calls()
	for _, c := range calls {
		// Invariant: the policy never sees any room id, current or target.
		b, _ := json.Marshal(c.View)
		for _, id := range townRoomIDs {
			if strings.Contains(string(b), fmt.Sprintf("%q", id)) {
				t.Fatalf("view leaked room id %s: %s", id, b)
			}
		}
		if mode == harness.ViewModeCurrentLeg && len(c.View.Itinerary) != 0 {
			t.Fatalf("current_leg arm received the itinerary")
		}
		if len(c.View.Options) != len(c.View.Observation.Exits)+2 {
			t.Fatalf("visible options dropped: %+v", c.View)
		}
	}
	if len(calls) > 0 {
		v := calls[0].View
		if mode == harness.ViewModeItinerary {
			for _, l := range v.Itinerary {
				arm.FirstSupplied = append(arm.FirstSupplied, l.Label)
			}
		} else {
			arm.FirstSupplied = []string{v.CurrentLeg}
		}
		arm.FirstOptions = v.Options
		arm.FirstChoice = calls[0].Choice
	}
	// Verification invariants hold in every arm regardless of policy behaviour.
	if arm.WorldCommands != arm.Commands {
		t.Fatalf("%s/%s: world saw %d commands, ledger %d", fx.Name, mode, arm.WorldCommands, arm.Commands)
	}
	if final.Status == harness.ObjectiveStatusCompleted {
		for i, l := range final.Legs {
			if l.Evidence == nil || l.Evidence.RoomID != l.Target.RoomID {
				t.Fatalf("%s/%s completed without evidence for leg %d", fx.Name, mode, i)
			}
			if i > 0 && l.Evidence.ObservationSeq <= final.Legs[i-1].Evidence.ObservationSeq {
				t.Fatalf("%s/%s evidence out of order", fx.Name, mode)
			}
		}
	}
	return arm
}

func TestObjectiveCompareItineraryVsCurrentLeg(t *testing.T) {
	var arms []compareArm
	for _, fx := range compareFixtures() {
		for _, mode := range []string{harness.ViewModeCurrentLeg, harness.ViewModeItinerary} {
			arm := runCompareArm(t, fx, mode)
			// Determinism: the same arm twice yields the same result.
			again := runCompareArm(t, fx, mode)
			a, _ := json.Marshal(arm)
			b, _ := json.Marshal(again)
			if string(a) != string(b) {
				t.Fatalf("arm not deterministic:\n%s\n%s", a, b)
			}
			arms = append(arms, arm)
		}
	}
	for _, a := range arms {
		t.Logf("%-26s %-11s %-9s legs %d/%d steps %2d cmds %2d finish %d/%d rejected, out_of_order %d decoy %d",
			a.Fixture, a.ViewMode, a.Status, a.LegsReached, a.LegsTotal, a.Steps, a.Commands, a.FinishRequests, a.FinishRejected, a.OutOfOrder, a.DecoyVisits)
	}
	if out := os.Getenv("PAWN_OBJECTIVE_REPORT"); out != "" {
		b, _ := json.MarshalIndent(map[string]any{
			"note": "Mock Seeker policy on synthetic Town fixtures. Harness test of matched comparison, not model evidence.",
			"arms": arms,
		}, "", "  ")
		if err := os.WriteFile(out, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
