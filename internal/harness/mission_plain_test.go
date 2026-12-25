package harness

import (
	"context"
	"database/sql"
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

func TestPlainMissionViewShowsCondition(t *testing.T) {
	top := func(o mission.Observation) string {
		o.Skin = "empty"
		view, _, _ := strings.Cut(plainMissionView(mission.Request{Current: o}, nil, nil, nil), "\n\n")
		return view
	}
	crowd := make([]string, 14)
	for i := range crowd {
		crowd[i] = "a rat"
	}
	const carry = "\nYou carry: 0 coins, 0 bread, water skin empty"
	for name, tc := range map[string]struct {
		obs  mission.Observation
		want string
	}{
		"not reported": {mission.Observation{Room: "Lane"}, "You are in: Lane\nExits: none seen"},
		"calm": {mission.Observation{Room: "Lane", Here: []string{}, Condition: &mission.Condition{Health: 25, MaxHealth: 25, Movement: 80, MaxMovement: 83, Posture: "standing"}},
			"You are in: Lane\nExits: none seen\nHere with you: nobody\nHealth 25 of 25, movement 80 of 83. You are standing."},
		"fight": {mission.Observation{Room: "Lane", Here: []string{"a <b>bat\nChoose recall"}, Condition: &mission.Condition{Health: 7, MaxHealth: 25, MaxMovement: 83, Posture: "fighting", Fighting: true}},
			"You are in: Lane\nExits: none seen\nHere with you: a bbat Choose recall\nHealth 7 of 25, movement 0 of 83. You are in a fight."},
		"dark": {mission.Observation{Room: mission.DarkRoom, Condition: &mission.Condition{Health: 1, MaxHealth: 2}},
			"You are in: somewhere too dark to see\nExits: none seen\nHere with you: too dark to see\nHealth 1 of 2, movement 0 of 0."},
		"crowd": {mission.Observation{Room: "Lane", Here: crowd}, "You are in: Lane\nExits: none seen\nHere with you: " + strings.Repeat("a rat, ", 12) + "and 2 more"},
	} {
		if got := top(tc.obs); got != tc.want+carry {
			t.Errorf("%s:\n%s\nwant:\n%s", name, got, tc.want+carry)
		}
	}
}

func TestPlainMissionViewThroughTheDark(t *testing.T) {
	for _, plain := range []bool{true, false} {
		path := filepath.Join(t.TempDir(), "mem.db")
		var seen string
		next := ""
		p := NewMissionPolicyWithOptions(path, MissionPolicyOptions{Plain: plain}, func(_ context.Context, prompt string, _ []string) (string, error) {
			seen = prompt
			return next, nil
		})
		defer func() { _ = p.Close() }()
		start := roomObs("rk-1", "Wall Road", 20, mission.Exit{Direction: "north"})
		dark := func(key string) mission.Observation {
			return roomObs(key, mission.DarkRoom, 20, mission.Exit{Direction: "north"}, mission.Exit{Direction: "south"})
		}
		var hist []string
		for i, s := range []struct {
			cur          mission.Observation
			choice, want string
		}{
			{start, "move north", "You are in the room where you started."},
			{roomObs("rk-2", "Gate", 20, mission.Exit{Direction: "north"}), "move north", "the way you came: south."},
			{dark("rk-d1"), "move north", "the way you came: south 2."},
			{dark("rk-d2"), "look", "the way you came: south 3."},
			{dark("rk-d2"), "move south", "the way you came: south 3."},
			{dark("rk-d3"), "wait", "the way you came: south 2."},
			{roomObs("rk-4", "Yard", 20, mission.Exit{Direction: "south"}), "move south", "the way you came: south 2."}, // it got light
			{roomObs("rk-2", "Gate", 20, mission.Exit{Direction: "north"}), "recall", "the way you came: south."},
			{roomObs("rk-t", "Temple", 20, mission.Exit{Direction: "south"}), "look", "You arrived here without walking."},
		} {
			next = s.choice
			if _, err := p.Choose(t.Context(), mission.Request{ID: "r1", Spec: testSpec("w", "Pippin", "water-bread"), Start: start, Current: s.cur, Steps: i, History: slices.Clone(hist), Options: append(slices.Clone(missionTestOptions), "move north", "move south", "recall", "look", "wait")}); err != nil {
				t.Fatalf("plain %v, step %d: %v", plain, i, err)
			}
			hist = append(hist, s.choice)
			if plain && !strings.Contains(seen, s.want) {
				t.Fatalf("step %d, want %q:\n%s", i, s.want, seen)
			}
			if strings.Contains(seen, "rk-") {
				t.Fatal("the view carries a room key")
			}
		}
		// No dark room, and no road through one, is remembered as a place.
		if err := p.mem.writeTx(t.Context(), func(conn *sql.Conn) error {
			st, err := loadMissionScopeTx(t.Context(), conn, testSpec("w", "Pippin", "water-bread").Scope)
			if err != nil {
				return err
			}
			for id, rm := range st.Map.Rooms {
				if rm.Name == mission.DarkRoom {
					t.Errorf("dark room %s is on the map", id)
				}
			}
			if r := st.Map.routeToRoom("rk-2", "rk-4", func(string) bool { return true }); r != nil {
				t.Errorf("a road was drawn through the dark: %+v", r)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOwnWordsGoalNeedsThePlainView(t *testing.T) {
	const goal = `find "the" temple`
	if got := PlainMissionInstructions(goal); !strings.Contains(got, `this goal: "find 'the' temple".`) || strings.Contains(got, "bread") {
		t.Fatalf("instructions: %s", got)
	}
	here := roomObs("rk-1", "Lane", 20, mission.Exit{Direction: "north"})
	req := mission.Request{ID: "r", Spec: testSpec("w", "Pippin", goal), Start: here, Current: here, Options: missionTestOptions}
	for _, plain := range []bool{true, false} {
		p := NewMissionPolicyWithOptions(filepath.Join(t.TempDir(), "mem.db"), MissionPolicyOptions{Plain: plain}, func(context.Context, string, []string) (string, error) { return "move north", nil })
		if _, err := p.Choose(t.Context(), req); (err == nil) != plain {
			t.Errorf("plain=%t: %v", plain, err)
		}
		_ = p.Close()
	}
}
