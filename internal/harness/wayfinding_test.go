package harness

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestWayfindingEvidence(t *testing.T) {
	var m travelMap
	home := NavObservation{RoomID: "private-a", RoomName: "Home", Exits: []NavExit{{Direction: "east", Name: "Lane"}}}
	lane := NavObservation{RoomID: "private-b", RoomName: "Lane", Exits: []NavExit{{Direction: "west"}, {Direction: "north", Name: "Inn"}}}
	inn := NavObservation{RoomID: "private-c", RoomName: "Inn", Exits: []NavExit{{Direction: "south", Name: "Lane"}}}
	walk := func(from NavObservation, dir string, to NavObservation) {
		m.observe(to, &ObjectiveIntent{FromRoomID: from.RoomID, Command: "move " + dir, Status: IntentSent})
	}
	m.observe(home, nil)
	if m.route(home.RoomID, "Lane") != nil {
		t.Fatal("sign alone cannot establish a visit")
	}
	walk(home, "east", lane)
	if m.route(lane.RoomID, "Home") != nil {
		t.Fatal("invented reverse exit")
	}
	lane.Exits[0].Name = "Home"
	m.observe(lane, nil)
	walk(lane, "north", inn)
	want := []RouteStep{{"south", "Lane", true}, {"west", "Home", true}}
	if got := m.route(inn.RoomID, "Home"); !slices.Equal(got, want) {
		t.Fatalf("tentative route = %+v", got)
	}
	walk(inn, "south", lane)
	walk(lane, "west", home)
	walk(home, "east", lane)
	walk(lane, "north", inn)
	want[0].Tentative = false
	want[1].Tentative = false
	got := m.route(inn.RoomID, "Home")
	if !slices.Equal(got, want) {
		t.Fatalf("confirmed route = %+v", got)
	}
	raw, err := json.Marshal(got)
	if err != nil || strings.Contains(string(raw), "private") {
		t.Fatal("route disclosed a key")
	}
	walk(inn, "south", inn)
	if m.route(inn.RoomID, "Home") != nil {
		t.Fatal("stayed must invalidate even with a matching sign")
	}
}
func TestWayfindingAmbiguityAndConflict(t *testing.T) {
	var m travelMap
	a := NavObservation{RoomID: "one", RoomName: "Lane"}
	b := NavObservation{RoomID: "two", RoomName: "Lane"}
	c := NavObservation{RoomID: "three", RoomName: "Inn", Exits: []NavExit{{Direction: "west", Name: "Lane"}}}
	m.observe(a, nil)
	m.observe(b, nil)
	m.observe(c, nil)
	if m.route(c.RoomID, "Lane") != nil {
		t.Fatal("ambiguous goal")
	}
	b.RoomName = "Gate"
	m.observe(b, nil)
	m.observe(c, nil)
	if len(m.route(c.RoomID, "Lane")) != 1 {
		t.Fatal("unique match missing")
	}
	m.observe(a, &ObjectiveIntent{FromRoomID: c.RoomID, Command: "move west", Status: IntentSent})
	c.Exits[0].Name = "Gate"
	m.observe(c, nil)
	if m.route(c.RoomID, "Lane") != nil {
		t.Fatal("current sign contradicts history")
	}
}

func TestWayfindingPrefersObservedPath(t *testing.T) {
	m := travelMap{Rooms: map[string]*mappedRoom{
		"a": {Name: "Start", Visible: []string{"east", "south"}, Signs: map[string]string{"east": "Home"}, Edges: map[string]travelEdge{"south": {Attempts: 1, To: "b"}}},
		"b": {Name: "Lane", Visible: []string{"west"}, Edges: map[string]travelEdge{"west": {Attempts: 1, To: "c"}}},
		"c": {Name: "Home"},
	}}
	if got := m.route("a", "Home"); !slices.Equal(got, []RouteStep{{"south", "Lane", false}, {"west", "Home", false}}) {
		t.Fatalf("shortcut beat observed path: %+v", got)
	}
	m.Rooms["b"].Visible = nil
	if got := m.route("a", "Home"); !slices.Equal(got, []RouteStep{{"east", "Home", true}}) {
		t.Fatalf("missing exit retained: %+v", got)
	}
}
