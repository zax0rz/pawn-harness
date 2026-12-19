package harness_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/harness"
)

// idTag makes every room id distinctive so any leak is a plain substring match.
const idTag = "vnum-7731-"

// taggedWorld is lineWorld with distinctive room ids. Room D is a decoy named
// "Beta" like the real target B.
type taggedWorld struct{ *lineWorld }

func (w taggedWorld) Observe(ctx context.Context) (harness.NavObservation, error) {
	o, err := w.lineWorld.Observe(ctx)
	o.RoomID = idTag + o.RoomID
	return o, err
}

func taggedLegs() []harness.ObjectiveLegSpec {
	return []harness.ObjectiveLegSpec{
		{Label: "Beta", Target: harness.LegTarget{RoomID: idTag + "B", RoomName: "Beta"}},
		{Label: "Gamma", Target: harness.LegTarget{RoomID: idTag + "C"}},
		{Label: "Alpha", Target: harness.LegTarget{RoomID: idTag + "A"}},
	}
}

// assertNoRoomIDs fails if b mentions any room id, a room_id key or an
// observation sequence number.
func assertNoRoomIDs(t *testing.T, what string, b []byte) {
	t.Helper()
	s := string(b)
	for _, bad := range []string{idTag, `"room_id"`, `"from_room_id"`, `"seq"`} {
		if strings.Contains(s, bad) {
			t.Fatalf("%s leaks %s: %s", what, bad, s)
		}
	}
}

// TestPolicyViewCarriesNoRoomIDs walks through the decoy and the real targets and
// checks that nothing a policy sees (observation, history, legs, options, the
// rendered JSON a prompt would be built from, and the per-step view returned to
// the driver) contains a current or destination room id, while verification
// still credits legs only by trusted room id.
func TestPolicyViewCarriesNoRoomIDs(t *testing.T) {
	for _, mode := range []string{harness.ViewModeCurrentLeg, harness.ViewModeItinerary} {
		t.Run(mode, func(t *testing.T) {
			svc, _ := newTestService(t)
			ctx := context.Background()
			obj := startLineObjective(t, svc, taggedLegs(), 30, 20)
			w := taggedWorld{&lineWorld{pos: "A"}}
			pol := &scripted{choices: []string{"move north", "move south", "move east", "move east", "move west", "move west", "finish"}}
			res, err := svc.RunObjective(ctx, obj.ObjectiveID, w, pol, harness.ObjectiveRunOptions{ObjectiveStepOptions: harness.ObjectiveStepOptions{ViewMode: mode, PolicyKind: "mock"}})
			if err != nil {
				t.Fatal(err)
			}
			if len(pol.views) != 7 {
				t.Fatalf("policy calls = %d, want 7", len(pol.views))
			}
			for i, v := range pol.views {
				b, _ := json.Marshal(v)
				assertNoRoomIDs(t, "policy view", b)
				if i == 1 {
					// At the decoy: same visible name as the target, not credited.
					if v.Observation.RoomName != "Beta" || v.CurrentLeg != "Beta" {
						t.Fatalf("decoy view = %s, want room Beta with leg Beta still current", b)
					}
				}
				if i == 3 && v.CurrentLeg != "Gamma" {
					t.Fatalf("after the real Beta the current leg = %q, want Gamma", v.CurrentLeg)
				}
			}
			for _, r := range res {
				if r.View != nil {
					b, _ := json.Marshal(r.View)
					assertNoRoomIDs(t, "step result view", b)
				}
			}
			final, err := svc.ObjectiveAttach(ctx, harness.ObjectiveAttachRequest{ObjectiveID: obj.ObjectiveID})
			if err != nil {
				t.Fatal(err)
			}
			if final.Status != harness.ObjectiveStatusCompleted {
				t.Fatalf("status = %s/%s, want completed", final.Status, final.Reason)
			}
			// Trusted ids stay in verification evidence.
			for i, want := range []string{"B", "C", "A"} {
				if ev := final.Legs[i].Evidence; ev == nil || ev.RoomID != idTag+want {
					t.Fatalf("leg %d evidence = %+v, want room %s", i, ev, idTag+want)
				}
			}
			// Decision records, which a later prompt could be built from, carry no ids.
			after, lim := int64(0), 100
			evs, err := svc.SessionEvents(ctx, harness.SessionEventsRequest{SessionID: obj.SessionID, After: &after, Limit: &lim})
			if err != nil {
				t.Fatal(err)
			}
			decisions, decoyCredits := 0, 0
			for _, e := range evs.Events {
				b, _ := json.Marshal(e.Data)
				switch e.Type {
				case harness.EventObjectiveDecision:
					decisions++
					assertNoRoomIDs(t, "decision event", b)
				case harness.EventObjectiveLegReached:
					if strings.Contains(string(b), idTag+"D") {
						decoyCredits++
					}
				}
			}
			if decisions != 7 || decoyCredits != 0 {
				t.Fatalf("decisions = %d (want 7), decoy credits = %d (want 0)", decisions, decoyCredits)
			}
		})
	}
}

// TestDecoyIsIndistinguishableToPolicy checks the policy receives byte-identical
// views at the decoy and at the real target when both look the same, so a
// policy cannot have used a hidden id to tell them apart.
func TestDecoyIsIndistinguishableToPolicy(t *testing.T) {
	decoy := harness.NavObservation{Seq: 4, RoomID: idTag + "D", RoomName: "Beta", Exits: []harness.NavExit{{Direction: "south", Name: "Alpha"}}}
	real := harness.NavObservation{Seq: 9, RoomID: idTag + "B", RoomName: "Beta", Exits: []harness.NavExit{{Direction: "south", Name: "Alpha"}}}
	a, _ := json.Marshal(harness.PolicyObservation(decoy))
	b, _ := json.Marshal(harness.PolicyObservation(real))
	if string(a) != string(b) {
		t.Fatalf("policy observations differ: %s vs %s", a, b)
	}
	assertNoRoomIDs(t, "policy observation", a)
	// The copy is independent of the trusted observation.
	p := harness.PolicyObservation(real)
	p.Exits[0].Name = "edited"
	if real.Exits[0].Name != "Alpha" {
		t.Fatal("PolicyObservation shares the exits slice")
	}
}

// TestObjectiveLabelMustNotNameRoomID rejects labels that would carry a target
// room id to the policy.
func TestObjectiveLabelMustNotNameRoomID(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := context.Background()
	sess, err := svc.SessionStart(ctx, harness.SessionStartRequest{RequestID: "s1", CharacterID: "walker"})
	if err != nil {
		t.Fatal(err)
	}
	for i, label := range []string{"3014", "Gate 3014", "Gate (3014)", "Gate-3014", "vnum_3014", "At z:77"} {
		_, err := svc.ObjectiveStart(ctx, harness.ObjectiveStartRequest{
			SessionID: sess.SessionID, RequestID: "bad" + string(rune('a'+i)), ExpectedSessionRevision: intPtr(sess.Revision),
			Legs:   []harness.ObjectiveLegSpec{{Label: "Market", Target: harness.LegTarget{RoomID: "z:77"}}, {Label: label, Target: harness.LegTarget{RoomID: "3014"}}},
			Budget: harness.ObjectiveBudgetRequest{MaxSteps: intPtr(5), MaxCommands: intPtr(5)},
		})
		if harness.SanitizeError(err).Code != "invalid" {
			t.Fatalf("label %q: err = %v, want invalid", label, err)
		}
	}
	// A label that only shares letters with an id is fine.
	if _, err := svc.ObjectiveStart(ctx, harness.ObjectiveStartRequest{
		SessionID: sess.SessionID, RequestID: "ok", ExpectedSessionRevision: intPtr(sess.Revision),
		Legs:   []harness.ObjectiveLegSpec{{Label: "Beta", Target: harness.LegTarget{RoomID: "B"}}, {Label: "Gate 30140", Target: harness.LegTarget{RoomID: "3014"}}},
		Budget: harness.ObjectiveBudgetRequest{MaxSteps: intPtr(5), MaxCommands: intPtr(5)},
	}); err != nil {
		t.Fatalf("valid labels rejected: %v", err)
	}
}
