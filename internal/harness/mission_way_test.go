package harness

import (
	"strings"
	"testing"
)

func TestMissionWay(t *testing.T) {
	type stop struct{ key, name, walked, want string }
	const from = "The way you walked here from the room where you started: "
	for name, stops := range map[string][]stop{
		"retraced": {
			{"w1", "Wall", "", "You are in the room where you started."},
			{"w2", "Wall", "north", from + "north."},
			{"w3", "Wall", "north", from + "north 2."},
			{"g", "Gate", "west", from + "north 2, west."},
			{"g", "Gate", "east", from + "north 2, west."}, // refused move
			{"g", "Gate", "", from + "north 2, west."},     // look
			{"w3", "Wall", "east", from + "north 2."},
			{"w2", "Wall", "south", from + "north."},
			{"w1", "Wall", "south", "You are in the room where you started."},
		},
		"known room by another road": {
			{"w1", "Wall", "", "You are in the room where you started."},
			{"m", "Market", "north", from + "north."},
			{"a", "Alley", "east", from + "north, east."},
			{"b", "Yard", "north", from + "north, east, north."},
			{"m", "Market", "west", from + "north."},
		},
		// Only the hidden key says this is the start. A player could not tell.
		"lookalike room by another road": {
			{"w1", "Wall", "", "You are in the room where you started."},
			{"w2", "Wall", "north", from + "north."},
			{"a", "Alley", "east", from + "north, east."},
			{"w1", "Wall", "south", from + "north, east, south."},
		},
		"recall": {
			{"w1", "Wall", "", "You are in the room where you started."},
			{"w2", "Wall", "north", from + "north."},
			{"t", "Temple", "", "You arrived here without walking."},
			{"s", "Square", "south", "The way you walked here from Temple, where you arrived without walking: south."},
		},
		// Coming back by a one-way exit is not stepping back.
		"twisted exit": {
			{"w1", "Wall", "", "You are in the room where you started."},
			{"w2", "Wall", "north", from + "north."},
			{"w1", "Wall", "east", from + "north, east."},
		},
	} {
		t.Run(name, func(t *testing.T) {
			st := &missionScopeState{Way: &missionWay{RunID: "old", Moved: true}}
			for i, s := range stops {
				st.walkWay("r1", "rk-w1", "Wall", "rk-"+s.key, s.name, s.walked)
				if got := st.Way.String(); got != s.want {
					t.Fatalf("stop %d: %q, want %q", i, got, s.want)
				}
				if strings.Contains(st.Way.String(), "rk-") {
					t.Fatal("the way shows a room key")
				}
			}
		})
	}
}
