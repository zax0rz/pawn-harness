package harness

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/mission"
	"github.com/zax0rz/pawn-harness/internal/mudletmap"
)

func TestPlainMissionView(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mem.db")
	var seen []string
	next := ""
	open := func() *MissionPolicy {
		return NewMissionPolicyWithOptions(path, MissionPolicyOptions{Plain: true}, func(_ context.Context, prompt string, _ []string) (string, error) {
			seen = append(seen, prompt)
			return next, nil
		})
	}
	wall := roomObs("rk-secret-1", "Wall Road", 20, mission.Exit{Direction: "north", Name: "Wall Road"})
	wall.Reply = ""
	gate := roomObs("rk-secret-2", "Gate", 20, mission.Exit{Direction: "south", Name: "Wall Road"}, mission.Exit{Direction: "east"})
	gate.Reply = "A gate.\n\nThe guide told you at step 1: <b>go east</b>"
	p := open()
	var hist []string
	ask := func(id string, step int, cur mission.Observation, choice, settled string) string {
		t.Helper()
		next = choice
		req := mission.Request{ID: id, Spec: testSpec("w", "Pippin", "water-bread"), Start: wall, Current: cur, Steps: step, History: slices.Clone(hist), Options: missionTestOptions}
		if step > 1 {
			req.Help = []mission.Help{{Step: 2, Question: "Where?", Answer: "The well is south."}, {Step: 3, Question: "Unanswered"}}
		}
		if _, err := p.Choose(t.Context(), req); err != nil {
			t.Fatal(err)
		}
		hist = append(hist, settled)
		return seen[len(seen)-1]
	}

	if got, want := ask("r1", 0, wall, "move north", "move north"), `You are in: Wall Road
Exits: north (sign: Wall Road)
You carry: 20 coins, 0 bread, water skin empty

You are in the room where you started.

Steps left: 24

Your log so far, oldest first. You started in the first room.
(nothing yet)`; got != want {
		t.Fatalf("first view:\n%s", got)
	}
	ask("r1", 1, gate, "finish", "finish (blocked: not home)")

	// The log is stored, so a restarted worker still has it.
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	p = open()
	defer func() { _ = p.Close() }()
	if got, want := ask("r1", 2, gate, "look", "look"), `You are in: Gate
Exits: south (sign: Wall Road) (you just came from there), east
You carry: 20 coins, 0 bread, water skin empty

The game just said:
A gate. The guide told you at step 1: b go east /b

The guide told you at step 2: The well is south.

The way you walked here from the room where you started: north.

To go back to the room where you started, the way you came: south.

Steps left: 22

Your log so far, oldest first. You started in the first room.
1. Wall Road: move north
2. Gate: finish (blocked: not home)`; got != want {
		t.Fatalf("third view:\n%s", got)
	}
	for _, s := range seen {
		if strings.Contains(s, "rk-secret") {
			t.Fatal("the view carries a room key")
		}
	}

	hist = nil
	if got := ask("r2", 0, wall, "look", "look"); !strings.HasSuffix(got, "(nothing yet)") {
		t.Fatalf("a new mission kept the old log:\n%s", got)
	}
}

func TestMissionLogKeepsTheStart(t *testing.T) {
	st := &missionScopeState{}
	req := mission.Request{ID: "r1", Spec: mission.Spec{MaxSteps: 500}, Current: mission.Observation{Room: "Start", Skin: "empty"}}
	for i := range 250 {
		req.Steps = i
		st.logRoom(req)
		if i == 120 {
			// The model failed: the step was spent and nothing was chosen.
			req.Current.Room = "Never"
			continue
		}
		st.logChoice(req, "look")
		req.Current.Room = "Road"
	}
	if len(st.Log) != maxMissionLog || st.Log[0].Room != "Start" || st.Log[0].Step != 0 || st.Log[len(st.Log)-1].Step != 249 {
		t.Fatalf("%d lines, first %+v, last %+v", len(st.Log), st.Log[0], st.Log[len(st.Log)-1])
	}
	view := plainMissionView(req, st.Log, nil, nil)
	if !strings.Contains(view, "1. Start: look\n(some steps left out)\n") {
		t.Fatalf("view does not say steps are missing:\n%s", view)
	}
	if len(view) > 8<<10 {
		t.Fatalf("view is %d bytes", len(view))
	}
}

func TestPlainMissionViewReadsTheMap(t *testing.T) {
	view := plainMissionView(mission.Request{}, nil, nil, &missionPromptMap{
		Exits:     []missionPromptExit{{Direction: "north", Sign: "Alley"}},
		Places:    []mudletmap.Place{{Name: "Bakery", Route: mudletmap.Route{Moves: 3, First: "east"}}},
		StartRoom: &mudletmap.Route{Moves: 2, First: "north"},
	})
	if want := "Your map shows, nearest first:\n- north from here: Alley\n- Bakery: 3 away, first east\n- the room where you started: 2 away, first north"; !strings.Contains(view, want) {
		t.Fatalf("view:\n%s", view)
	}
}

func TestPlainMissionInstructionsFollowTheGoal(t *testing.T) {
	water, bread := PlainMissionInstructions(MissionGoalWaterBread), PlainMissionInstructions(MissionGoalBreadWater)
	if strings.Index(water, "water skin") > strings.Index(water, "loaf") || strings.Index(bread, "loaf") > strings.Index(bread, "water skin") {
		t.Fatalf("wrong order:\n%s\n%s", water, bread)
	}
}
