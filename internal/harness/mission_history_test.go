package harness

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/mission"
)

func TestMissionHistoryAction(t *testing.T) {
	for in, want := range map[string]string{
		"move north":                            "move north",
		"move north (no movement)":              "move north",
		"buy bread (bought for 6)":              "buy bread",
		"buy bread (denied)":                    "buy bread",
		"list (price 6)":                        "list",
		"list (no price)":                       "list",
		"fill skin fountain (skin still empty)": "fill skin fountain",
		"move east (no usable reply)":           "move east",
		"move north (blocked: no exit)":         "move north (blocked: no exit)",
		"buy bread (blocked: spend budget)":     "buy bread (blocked: spend budget)",
		"move west (not sent)":                  "move west (not sent)",
		"invalid option":                        "invalid option",
		"wait":                                  "wait",
	} {
		if got := missionHistoryAction(in); got != want {
			t.Errorf("missionHistoryAction(%q) = %q, want %q", in, got, want)
		}
	}
}

// The store annotates History in place ("buy bread (bought for 6)"). A purchase must
// be remembered at the shop only, not at every room the bread is carried through,
// and an annotated failed move must still be recognised as a refusal while a blocked
// (never sent) move must not.
func TestMissionPolicyStoreAnnotatedHistory(t *testing.T) {
	ctx := context.Background()
	var calls []capturedCall
	p := NewMissionPolicyWithOptions(filepath.Join(t.TempDir(), "mem.db"), MissionPolicyOptions{}, captureChoose(&calls, "look"))
	spec := testSpec("w-hist", "Ava", "bread-water")
	// Blank RoomKey, as mission.Store sends it.
	square := roomObs("", "Square", 20, mission.Exit{Direction: "north", Name: "Row"})
	row := roomObs("", "Row", 20, mission.Exit{Direction: "north", Name: "Bakery"}, mission.Exit{Direction: "south", Name: "Square"})
	bakery := roomObs("", "Bakery", 20, mission.Exit{Direction: "south", Name: "Row"})
	listed := bakery
	listed.Price = 6
	bought := bakery
	bought.Gold, bought.Bread = 14, 1
	rowB, squareB := row, square
	rowB.Gold, rowB.Bread, squareB.Gold, squareB.Bread = 14, 1, 14, 1

	steps := []struct {
		cur  mission.Observation
		hist []string
	}{
		{square, nil},
		{row, []string{"move north"}},
		{bakery, []string{"move north", "move north"}},
		{listed, []string{"move north", "move north", "list (price 6)"}},
		{bought, []string{"move north", "move north", "list (price 6)", "buy bread (bought for 6)"}},
		{rowB, []string{"move north", "move north", "list (price 6)", "buy bread (bought for 6)", "move south"}},
		{squareB, []string{"move north", "move north", "list (price 6)", "buy bread (bought for 6)", "move south", "move south"}},
	}
	for i, s := range steps {
		req := mission.Request{ID: "run-a", Spec: spec, Start: square, Current: s.cur, Steps: i, Spent: 0, Options: missionTestOptions, History: s.hist}
		if _, err := p.Choose(ctx, req); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}

	// New mission, same character, back at the square: memory must point north to
	// the bakery and must not claim the square or the row is a bread shop.
	calls = nil
	for i, s := range []struct {
		cur  mission.Observation
		hist []string
	}{{square, nil}, {row, []string{"move north"}}} {
		req := mission.Request{ID: "run-b", Spec: spec, Start: square, Current: s.cur, Steps: i, Options: missionTestOptions, History: s.hist}
		if _, err := p.Choose(ctx, req); err != nil {
			t.Fatal(err)
		}
	}
	for i, c := range calls {
		m := c.prompt.Memory
		if m.AtKnownBreadShop {
			t.Fatalf("run-b step %d (%s): carried-through room remembered as a bread shop", i, c.prompt.Current.Room)
		}
		if len(m.RouteToBreadShop) == 0 || m.RouteToBreadShop[0].Direction != "north" {
			t.Fatalf("run-b step %d (%s): route to bread shop %+v, want first move north", i, c.prompt.Current.Room, m.RouteToBreadShop)
		}
	}

	// Refusals: an annotated failed move is a refusal; a blocked move is not.
	for _, tc := range []struct {
		name, entry string
		want        bool
	}{{"no movement", "move north (no movement)", true}, {"blocked", "move north (blocked: order)", false}} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []capturedCall
			q := NewMissionPolicyWithOptions(filepath.Join(t.TempDir(), "mem.db"), MissionPolicyOptions{}, captureChoose(&calls, "move north"))
			spec := testSpec("w-ref", "Bo", "water-bread")
			for i, hist := range [][]string{nil, {tc.entry}} {
				req := mission.Request{ID: "run-r", Spec: spec, Start: square, Current: square, Steps: i, Options: missionTestOptions, History: hist}
				if _, err := q.Choose(ctx, req); err != nil {
					t.Fatal(err)
				}
			}
			got := len(calls[1].prompt.Refusals) > 0
			if got != tc.want {
				t.Fatalf("history %q: refusals %v, want present=%v", tc.entry, calls[1].prompt.Refusals, tc.want)
			}
		})
	}
}
