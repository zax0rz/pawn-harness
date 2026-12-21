package harness

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var localAliasLeakRE = regexp.MustCompile(`(?i)room_?id|/home/|password|https?://|@|api_key|help map|[0-9]{4}`)

func TestLocalIdentityJSONContract(t *testing.T) {
	// Empty LocalRoom and LocalDestination must be omitted from JSON.
	empty := MementoView{
		Version: 2,
		Minor:   1,
		Places:  2,
		Visits:  1,
		Exits: []ExitMemory{
			{Direction: "east", Attempts: 1, Destination: "Street"},
			{Direction: "west"},
		},
	}
	raw, err := json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "local_room") || strings.Contains(string(raw), "local_destination") {
		t.Fatalf("empty local identity fields must be omitted: %s", raw)
	}

	// Populated LocalRoom and LocalDestination serialize under exact contract keys.
	pop := MementoView{
		Version:   2,
		Minor:     1,
		Places:    2,
		Visits:    1,
		LocalRoom: "place_1",
		Exits: []ExitMemory{
			{Direction: "east", Attempts: 1, Destination: "Street", LocalDestination: "place_2"},
			{Direction: "west"},
		},
	}
	raw, err = json.Marshal(pop)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	if obj["local_room"] != "place_1" {
		t.Fatalf("local_room = %v, want place_1 in %s", obj["local_room"], raw)
	}
	exits, ok := obj["exits"].([]any)
	if !ok || len(exits) != 2 {
		t.Fatalf("exits = %v", obj["exits"])
	}
	e0 := exits[0].(map[string]any)
	e1 := exits[1].(map[string]any)
	if e0["local_destination"] != "place_2" {
		t.Fatalf("exits[0].local_destination = %v, want place_2", e0["local_destination"])
	}
	if _, exists := e1["local_destination"]; exists {
		t.Fatalf("exits[1] untried exit must omit local_destination: %v", e1)
	}
}

func TestLocalIdentityObservationOrderAndOpacity(t *testing.T) {
	run := func(ids [4]string) (aliases []string, destAliases []string) {
		var m travelMap
		rooms := []NavObservation{
			{RoomID: ids[0], RoomName: "Quiet Square", Exits: []NavExit{{Direction: "east", Name: "Street"}}},
			{RoomID: ids[1], RoomName: "Street", Exits: []NavExit{{Direction: "west", Name: "Quiet Square"}, {Direction: "east", Name: "Street"}}},
			{RoomID: ids[2], RoomName: "Street", Exits: []NavExit{{Direction: "west", Name: "Street"}, {Direction: "north", Name: "Alley"}}},
			{RoomID: ids[3], RoomName: "Alley", Exits: []NavExit{{Direction: "south", Name: "Street"}}},
		}
		v0 := m.observeWithIdentity(rooms[0], nil, true)
		v1 := m.observeWithIdentity(rooms[1], &ObjectiveIntent{FromRoomID: ids[0], Command: "move east", Status: IntentSent}, true)
		v2 := m.observeWithIdentity(rooms[2], &ObjectiveIntent{FromRoomID: ids[1], Command: "move east", Status: IntentSent}, true)
		v3 := m.observeWithIdentity(rooms[3], &ObjectiveIntent{FromRoomID: ids[2], Command: "move north", Status: IntentSent}, true)
		// Walk back so return edges are observed, then check revisited rooms.
		v2b := m.observeWithIdentity(rooms[2], &ObjectiveIntent{FromRoomID: ids[3], Command: "move south", Status: IntentSent}, true)
		v1b := m.observeWithIdentity(rooms[1], &ObjectiveIntent{FromRoomID: ids[2], Command: "move west", Status: IntentSent}, true)
		v0b := m.observeWithIdentity(rooms[0], &ObjectiveIntent{FromRoomID: ids[1], Command: "move west", Status: IntentSent}, true)

		views := []*MementoView{v0, v1, v2, v3, v2b, v1b, v0b}
		for _, v := range views {
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range ids {
				if strings.Contains(string(raw), id) {
					t.Fatalf("view leaked raw room ID %q: %s", id, raw)
				}
			}
			if localAliasLeakRE.MatchString(v.LocalRoom) {
				t.Fatalf("alias %q matches leak pattern", v.LocalRoom)
			}
			for _, ex := range v.Exits {
				if ex.LocalDestination != "" && localAliasLeakRE.MatchString(ex.LocalDestination) {
					t.Fatalf("exit alias %q matches leak pattern", ex.LocalDestination)
				}
			}
		}

		// Two same-name "Street" rooms must have distinct, stable aliases.
		if v1.LocalRoom == v2.LocalRoom {
			t.Fatalf("same-name rooms collided on alias %q", v1.LocalRoom)
		}
		if v2b.LocalRoom != v2.LocalRoom || v1b.LocalRoom != v1.LocalRoom || v0b.LocalRoom != v0.LocalRoom {
			t.Fatalf("aliases changed on revisit: (%q,%q,%q) vs (%q,%q,%q)", v0.LocalRoom, v1.LocalRoom, v2.LocalRoom, v0b.LocalRoom, v1b.LocalRoom, v2b.LocalRoom)
		}

		// Untried reverse exits on first visit must have empty LocalDestination.
		if v1.Exits[0].LocalDestination != "" {
			t.Fatalf("untried reverse west at Street1 had LocalDestination %q", v1.Exits[0].LocalDestination)
		}
		if v3.Exits[0].LocalDestination != "" {
			t.Fatalf("untried reverse south at Alley had LocalDestination %q", v3.Exits[0].LocalDestination)
		}

		// Observed forward edges on revisit must carry exact observed destination aliases.
		if v0b.Exits[0].LocalDestination != v1.LocalRoom {
			t.Fatalf("at origin east local_destination = %q, want %q", v0b.Exits[0].LocalDestination, v1.LocalRoom)
		}
		if v1b.Exits[1].LocalDestination != v2.LocalRoom {
			t.Fatalf("at Street1 east local_destination = %q, want %q", v1b.Exits[1].LocalDestination, v2.LocalRoom)
		}
		if v2b.Exits[1].LocalDestination != v3.LocalRoom {
			t.Fatalf("at Street2 north local_destination = %q, want %q", v2b.Exits[1].LocalDestination, v3.LocalRoom)
		}
		// At Street1, west was NOT travelled yet until v1b -> v0b, so v1b.Exits[0] is still empty.
		if v1b.Exits[0].LocalDestination != "" {
			t.Fatalf("unobserved west at Street1 had local_destination = %q", v1b.Exits[0].LocalDestination)
		}

		return []string{v0.LocalRoom, v1.LocalRoom, v2.LocalRoom, v3.LocalRoom},
			[]string{v0b.Exits[0].LocalDestination, v1b.Exits[1].LocalDestination, v2b.Exits[1].LocalDestination}
	}

	a1, d1 := run([4]string{"vnum-7731-alpha", "secret-room-9001", "priv-3014-street-a", "priv-3015-street-b"})
	a2, d2 := run([4]string{"completely-different-1", "opaque-alt-2", "zz-9999", "omega-room-id"})
	if !slices.Equal(a1, a2) || !slices.Equal(d1, d2) {
		t.Fatalf("aliases depend on raw room IDs: (%v, %v) vs (%v, %v)", a1, d1, a2, d2)
	}
	want := []string{"place_1", "place_2", "place_3", "place_4"}
	if !slices.Equal(a1, want) {
		t.Fatalf("observation-order aliases = %v, want %v", a1, want)
	}
}

func TestLocalIdentityObservedEdgesOnlyAndUnknownAliasEmpty(t *testing.T) {
	t.Run("no_edge_on_uncertain_teleport_or_non_move", func(t *testing.T) {
		var m travelMap
		a := NavObservation{RoomID: "priv-a", RoomName: "Square", Exits: []NavExit{{Direction: "east", Name: "Lane"}}}
		b := NavObservation{RoomID: "priv-b", RoomName: "Lane", Exits: []NavExit{{Direction: "west", Name: "Square"}}}

		v := m.observeWithIdentity(a, nil, true)
		if v.LocalRoom != "place_1" || v.Exits[0].LocalDestination != "" {
			t.Fatalf("initial: %+v", v)
		}
		// Uncertain send must not connect east.
		m.observeWithIdentity(b, &ObjectiveIntent{FromRoomID: "priv-a", Command: "move east", Status: IntentUnknown}, true)
		// Teleport back without intent must not connect west.
		v = m.observeWithIdentity(a, nil, true)
		if v.LocalRoom != "place_1" || v.Exits[0].LocalDestination != "" || v.Exits[0].Attempts != 0 {
			t.Fatalf("uncertain send created edge: %+v", v)
		}
		// Non-move command must not connect.
		m.observeWithIdentity(b, &ObjectiveIntent{FromRoomID: "priv-a", Command: "recall", Status: IntentSent}, true)
		v = m.observeWithIdentity(a, nil, true)
		if v.Exits[0].LocalDestination != "" || v.Exits[0].Attempts != 0 {
			t.Fatalf("non-move command created edge: %+v", v)
		}
	})

	t.Run("stay_clears_destination_while_fatigue_preserves_it", func(t *testing.T) {
		var m travelMap
		a := NavObservation{RoomID: "priv-a", RoomName: "Square", Exits: []NavExit{{Direction: "east"}}}
		b := NavObservation{RoomID: "priv-b", RoomName: "Lane", Exits: []NavExit{{Direction: "west"}}}

		m.observeWithIdentity(a, nil, true)
		m.observeWithIdentity(b, &ObjectiveIntent{FromRoomID: "priv-a", Command: "move east", Status: IntentSent}, true)
		v := m.observeWithIdentity(a, &ObjectiveIntent{FromRoomID: "priv-b", Command: "move west", Status: IntentSent}, true)
		if v.Exits[0].LocalDestination != "place_2" {
			t.Fatalf("expected place_2 after observed move, got %+v", v.Exits[0])
		}

		// Transient fatigue failure preserves the confirmed edge and its local destination.
		tired := a
		tired.LastFailure = "exhausted"
		tired.TransientFailure = true
		v = m.observeWithIdentity(tired, &ObjectiveIntent{FromRoomID: "priv-a", Command: "move east", Status: IntentSent}, true)
		if v.Exits[0].LocalDestination != "place_2" || v.Exits[0].Destination != "Lane" {
			t.Fatalf("transient failure erased local destination: %+v", v.Exits[0])
		}

		// Non-transient stay (closed/blocked) clears Destination and LocalDestination.
		blocked := a
		blocked.LastFailure = "closed"
		blocked.TransientFailure = false
		v = m.observeWithIdentity(blocked, &ObjectiveIntent{FromRoomID: "priv-a", Command: "move east", Status: IntentSent}, true)
		if v.Exits[0].LocalDestination != "" || v.Exits[0].Destination != "" || v.Exits[0].Stayed != 1 {
			t.Fatalf("non-transient stay kept stale destination: %+v", v.Exits[0])
		}
	})

	t.Run("unknown_alias_stays_empty_when_destination_unaliased", func(t *testing.T) {
		var m travelMap
		a := NavObservation{RoomID: "priv-a", RoomName: "Square", Exits: []NavExit{{Direction: "east"}}}
		b := NavObservation{RoomID: "priv-b", RoomName: "Lane", Exits: []NavExit{{Direction: "west"}}}

		// Observe A -> B -> A with LocalIdentity disabled: no aliases assigned.
		m.observeWithIdentity(a, nil, false)
		m.observeWithIdentity(b, &ObjectiveIntent{FromRoomID: "priv-a", Command: "move east", Status: IntentSent}, false)
		vOff := m.observeWithIdentity(a, &ObjectiveIntent{FromRoomID: "priv-b", Command: "move west", Status: IntentSent}, false)
		if vOff.LocalRoom != "" || vOff.Exits[0].LocalDestination != "" {
			t.Fatalf("disabled mode populated aliases: %+v", vOff)
		}
		if m.NextAlias != 0 || m.Rooms["priv-a"].Alias != "" || m.Rooms["priv-b"].Alias != "" {
			t.Fatalf("disabled mode mutated persisted alias state: next=%d a=%q b=%q", m.NextAlias, m.Rooms["priv-a"].Alias, m.Rooms["priv-b"].Alias)
		}

		// Re-observe A with LocalIdentity enabled before B has been observed with it:
		// A gets place_1, while east -> B has unknown alias so LocalDestination must be "".
		vOn := m.observeWithIdentity(a, nil, true)
		if vOn.LocalRoom != "place_1" {
			t.Fatalf("A local_room = %q, want place_1", vOn.LocalRoom)
		}
		if vOn.Exits[0].Destination != "Lane" || vOn.Exits[0].LocalDestination != "" {
			t.Fatalf("unaliased destination must have empty local_destination: %+v", vOn.Exits[0])
		}

		// Once B is observed with LocalIdentity enabled, it gets place_2 and revisits to A show place_2.
		vB := m.observeWithIdentity(b, &ObjectiveIntent{FromRoomID: "priv-a", Command: "move east", Status: IntentSent}, true)
		if vB.LocalRoom != "place_2" || vB.Exits[0].LocalDestination != "place_1" {
			t.Fatalf("at B after alias assignment: %+v", vB)
		}
		vA2 := m.observeWithIdentity(a, &ObjectiveIntent{FromRoomID: "priv-b", Command: "move west", Status: IntentSent}, true)
		if vA2.LocalRoom != "place_1" || vA2.Exits[0].LocalDestination != "place_2" {
			t.Fatalf("at A after both aliased: %+v", vA2)
		}
	})
}

func TestCycleDetectionSameNameAndNoFalsePositives(t *testing.T) {
	obs := func(id, name string, dirs ...string) NavObservation {
		ex := make([]NavExit, 0, len(dirs))
		for _, d := range dirs {
			ex = append(ex, NavExit{Direction: d})
		}
		return NavObservation{RoomID: id, RoomName: name, Exits: ex}
	}
	move := func(from, dir string) *ObjectiveIntent {
		return &ObjectiveIntent{FromRoomID: from, Command: NavMovePrefix + dir, Status: IntentSent}
	}

	t.Run("same_name_ABABA_cycle_detected_and_cleared_on_break", func(t *testing.T) {
		var m travelMap
		a := obs("priv-street-1", "Street", "east", "north")
		b := obs("priv-street-2", "Street", "west")
		c := obs("priv-street-3", "Street", "south")

		if v := m.observeWithIdentity(a, nil, true); v.Cycle != 0 || v.LocalRoom != "place_1" {
			t.Fatalf("step 1: %+v", v)
		}
		if v := m.observeWithIdentity(b, move(a.RoomID, "east"), true); v.Cycle != 0 || v.LocalRoom != "place_2" {
			t.Fatalf("step 2: %+v", v)
		}
		if v := m.observeWithIdentity(a, move(b.RoomID, "west"), true); v.Cycle != 0 {
			t.Fatalf("step 3 (A-B-A): %+v", v)
		}
		if v := m.observeWithIdentity(b, move(a.RoomID, "east"), true); v.Cycle != 0 {
			t.Fatalf("step 4 (A-B-A-B): %+v", v)
		}
		v5 := m.observeWithIdentity(a, move(b.RoomID, "west"), true)
		if v5.Cycle != 2 || v5.LocalRoom != "place_1" {
			t.Fatalf("step 5 (A-B-A-B-A): got cycle=%d room=%q, want cycle=2 room=place_1", v5.Cycle, v5.LocalRoom)
		}
		v6 := m.observeWithIdentity(b, move(a.RoomID, "east"), true)
		if v6.Cycle != 2 || v6.LocalRoom != "place_2" {
			t.Fatalf("step 6 (A-B-A-B-A-B): got cycle=%d, want 2", v6.Cycle)
		}
		// Moving back to A then exiting north to C breaks the cycle.
		m.observeWithIdentity(a, move(b.RoomID, "west"), true)
		vBreak := m.observeWithIdentity(c, move(a.RoomID, "north"), true)
		if vBreak.Cycle != 0 || vBreak.LocalRoom != "place_3" {
			t.Fatalf("break cycle: got cycle=%d room=%q, want 0/place_3", vBreak.Cycle, vBreak.LocalRoom)
		}
	})

	t.Run("same_name_3_cycle_ABCABCA", func(t *testing.T) {
		var m travelMap
		a := obs("priv-1", "Street", "east")
		b := obs("priv-2", "Street", "east")
		c := obs("priv-3", "Street", "east")
		seq := []struct {
			o    NavObservation
			from string
		}{
			{a, ""},
			{b, a.RoomID},
			{c, b.RoomID},
			{a, c.RoomID},
			{b, a.RoomID},
			{c, b.RoomID},
			{a, c.RoomID},
		}
		for i, s := range seq {
			var p *ObjectiveIntent
			if s.from != "" {
				p = move(s.from, "east")
			}
			v := m.observeWithIdentity(s.o, p, true)
			want := 0
			if i == len(seq)-1 {
				want = 3
			}
			if v.Cycle != want {
				t.Fatalf("step %d: cycle=%d, want %d", i+1, v.Cycle, want)
			}
		}
	})

	t.Run("no_false_positive_on_stays", func(t *testing.T) {
		var m travelMap
		a := obs("priv-a", "Street", "east", "north")
		b := obs("priv-b", "Street", "west", "north")

		// Repeated stays in place never trigger a cycle.
		m.observeWithIdentity(a, nil, true)
		for i := 0; i < 6; i++ {
			stayed := a
			stayed.LastFailure = "closed"
			if v := m.observeWithIdentity(stayed, move(a.RoomID, "north"), true); v.Cycle != 0 {
				t.Fatalf("repeated stay %d reported cycle=%d", i+1, v.Cycle)
			}
		}

		// Stay immediately after A-B-A-B-A must NOT report a stale cycle.
		m.observeWithIdentity(b, move(a.RoomID, "east"), true)
		m.observeWithIdentity(a, move(b.RoomID, "west"), true)
		m.observeWithIdentity(b, move(a.RoomID, "east"), true)
		if v := m.observeWithIdentity(a, move(b.RoomID, "west"), true); v.Cycle != 2 {
			t.Fatalf("precondition A-B-A-B-A cycle=%d, want 2", v.Cycle)
		}
		blocked := a
		blocked.LastFailure = "blocked"
		if v := m.observeWithIdentity(blocked, move(a.RoomID, "north"), true); v.Cycle != 0 {
			t.Fatalf("non-transient stay after cycle reported cycle=%d, want 0", v.Cycle)
		}

		// Stay interrupting A-B-A-B-[stay at B]-A must NOT trigger a cycle.
		var m2 travelMap
		m2.observeWithIdentity(a, nil, true)
		m2.observeWithIdentity(b, move(a.RoomID, "east"), true)
		m2.observeWithIdentity(a, move(b.RoomID, "west"), true)
		m2.observeWithIdentity(b, move(a.RoomID, "east"), true)
		bStay := b
		bStay.LastFailure = "closed"
		if v := m2.observeWithIdentity(bStay, move(b.RoomID, "north"), true); v.Cycle != 0 {
			t.Fatalf("mid-sequence stay reported cycle=%d", v.Cycle)
		}
		if v := m2.observeWithIdentity(a, move(b.RoomID, "west"), true); v.Cycle != 0 {
			t.Fatalf("move after mid-sequence stay reported cycle=%d, want 0", v.Cycle)
		}
	})

	t.Run("no_false_positive_on_holds_and_posture_recovery", func(t *testing.T) {
		var m travelMap
		a := obs("priv-a", "Street", "east")
		b := obs("priv-b", "Street", "west")

		// Repeated holds in place never trigger a cycle.
		m.observeWithIdentity(a, nil, true)
		for i := 0; i < 6; i++ {
			if v := m.observeWithIdentity(a, nil, true); v.Cycle != 0 {
				t.Fatalf("hold %d reported cycle=%d", i+1, v.Cycle)
			}
		}

		// Hold/rest/wait/stand immediately after A-B-A-B-A must NOT report cycle.
		m.observeWithIdentity(b, move(a.RoomID, "east"), true)
		m.observeWithIdentity(a, move(b.RoomID, "west"), true)
		m.observeWithIdentity(b, move(a.RoomID, "east"), true)
		if v := m.observeWithIdentity(a, move(b.RoomID, "west"), true); v.Cycle != 2 {
			t.Fatalf("precondition cycle=%d, want 2", v.Cycle)
		}
		resting := a
		resting.Vitals = &NavVitals{HP: 20, MaxHP: 20, MV: 2, MaxMV: 40, Position: "resting"}
		if v := m.observeWithIdentity(resting, nil, true); v.Cycle != 0 {
			t.Fatalf("hold/resting after cycle reported cycle=%d, want 0", v.Cycle)
		}
		standing := a
		standing.Vitals = &NavVitals{HP: 20, MaxHP: 20, MV: 12, MaxMV: 40, Position: "standing"}
		if v := m.observeWithIdentity(standing, nil, true); v.Cycle != 0 {
			t.Fatalf("hold/standing after cycle reported cycle=%d, want 0", v.Cycle)
		}

		// Proactive rest/wait/stand holds mid-oscillation never trigger Cycle while resting,
		// and still detect Cycle=2 once the actual A-B-A-B-A movement completes.
		var m2 travelMap
		m2.observeWithIdentity(a, nil, true)
		m2.observeWithIdentity(b, move(a.RoomID, "east"), true)
		m2.observeWithIdentity(a, move(b.RoomID, "west"), true)
		m2.observeWithIdentity(b, move(a.RoomID, "east"), true)
		for _, pos := range []string{"resting", "resting", "standing"} {
			h := b
			h.Vitals = &NavVitals{HP: 20, MaxHP: 20, MV: 8, MaxMV: 40, Position: pos}
			if v := m2.observeWithIdentity(h, nil, true); v.Cycle != 0 {
				t.Fatalf("proactive recovery hold (%s) reported cycle=%d, want 0", pos, v.Cycle)
			}
		}
		if v := m2.observeWithIdentity(a, move(b.RoomID, "west"), true); v.Cycle != 2 {
			t.Fatalf("completing A-B-A-B-A after proactive recovery reported cycle=%d, want 2", v.Cycle)
		}
	})

	t.Run("no_false_positive_on_fatigue", func(t *testing.T) {
		var m travelMap
		a := obs("priv-a", "Street", "east")
		b := obs("priv-b", "Street", "west")

		// Repeated exhaustion refusals never trigger a cycle.
		m.observeWithIdentity(a, nil, true)
		for i := 0; i < 6; i++ {
			tired := a
			tired.LastFailure = "exhausted"
			tired.TransientFailure = true
			if v := m.observeWithIdentity(tired, move(a.RoomID, "east"), true); v.Cycle != 0 {
				t.Fatalf("fatigue %d reported cycle=%d", i+1, v.Cycle)
			}
		}

		// Fatigue immediately after A-B-A-B-A must report cycle=0 and preserve the edge.
		m.observeWithIdentity(b, move(a.RoomID, "east"), true)
		m.observeWithIdentity(a, move(b.RoomID, "west"), true)
		m.observeWithIdentity(b, move(a.RoomID, "east"), true)
		if v := m.observeWithIdentity(a, move(b.RoomID, "west"), true); v.Cycle != 2 {
			t.Fatalf("precondition cycle=%d, want 2", v.Cycle)
		}
		tired := a
		tired.LastFailure = "exhausted"
		tired.TransientFailure = true
		vTired := m.observeWithIdentity(tired, move(a.RoomID, "east"), true)
		if vTired.Cycle != 0 || vTired.Exits[0].LocalDestination != "place_2" {
			t.Fatalf("fatigue after cycle: cycle=%d local_dest=%q, want 0/place_2", vTired.Cycle, vTired.Exits[0].LocalDestination)
		}

		// Fatigue interrupting A-B-A-B-[exhausted at B]-[rest/stand]-A must not false-positive.
		var m2 travelMap
		m2.observeWithIdentity(a, nil, true)
		m2.observeWithIdentity(b, move(a.RoomID, "east"), true)
		m2.observeWithIdentity(a, move(b.RoomID, "west"), true)
		m2.observeWithIdentity(b, move(a.RoomID, "east"), true)
		bTired := b
		bTired.LastFailure = "exhausted"
		bTired.TransientFailure = true
		if v := m2.observeWithIdentity(bTired, move(b.RoomID, "west"), true); v.Cycle != 0 {
			t.Fatalf("mid-sequence fatigue cycle=%d", v.Cycle)
		}
		if v := m2.observeWithIdentity(b, nil, true); v.Cycle != 0 {
			t.Fatalf("post-fatigue hold cycle=%d", v.Cycle)
		}
		if v := m2.observeWithIdentity(a, move(b.RoomID, "west"), true); v.Cycle != 0 {
			t.Fatalf("move after fatigue cycle=%d, want 0", v.Cycle)
		}

		// Fatigue observation even without pending intent (p == nil) clears cycle.
		var m3 travelMap
		m3.observeWithIdentity(a, nil, true)
		m3.observeWithIdentity(b, move(a.RoomID, "east"), true)
		m3.observeWithIdentity(a, move(b.RoomID, "west"), true)
		m3.observeWithIdentity(b, move(a.RoomID, "east"), true)
		if v := m3.observeWithIdentity(a, move(b.RoomID, "west"), true); v.Cycle != 2 {
			t.Fatalf("precondition cycle=%d, want 2", v.Cycle)
		}
		aTired := a
		aTired.LastFailure = "exhausted"
		aTired.TransientFailure = true
		if v := m3.observeWithIdentity(aTired, nil, true); v.Cycle != 0 {
			t.Fatalf("transient failure with nil intent reported cycle=%d", v.Cycle)
		}
	})

	t.Run("no_false_positive_on_teleports", func(t *testing.T) {
		a := obs("priv-a", "Street", "east")
		b := obs("priv-b", "Street", "west")

		// Teleport without intent completing A-B-A-B-[teleport to A].
		var m1 travelMap
		m1.observeWithIdentity(a, nil, true)
		m1.observeWithIdentity(b, move(a.RoomID, "east"), true)
		m1.observeWithIdentity(a, move(b.RoomID, "west"), true)
		m1.observeWithIdentity(b, move(a.RoomID, "east"), true)
		if v := m1.observeWithIdentity(a, nil, true); v.Cycle != 0 {
			t.Fatalf("teleport without intent reported cycle=%d", v.Cycle)
		}

		// Teleport in the middle A-B-[teleport to A]-B-A.
		var m2 travelMap
		m2.observeWithIdentity(a, nil, true)
		m2.observeWithIdentity(b, move(a.RoomID, "east"), true)
		if v := m2.observeWithIdentity(a, nil, true); v.Cycle != 0 {
			t.Fatalf("mid-teleport reported cycle=%d", v.Cycle)
		}
		m2.observeWithIdentity(b, move(a.RoomID, "east"), true)
		if v := m2.observeWithIdentity(a, move(b.RoomID, "west"), true); v.Cycle != 0 {
			t.Fatalf("post-teleport A-B-A reported cycle=%d", v.Cycle)
		}

		// Teleport via non-move command ("recall").
		var m3 travelMap
		m3.observeWithIdentity(a, nil, true)
		m3.observeWithIdentity(b, move(a.RoomID, "east"), true)
		m3.observeWithIdentity(a, move(b.RoomID, "west"), true)
		m3.observeWithIdentity(b, move(a.RoomID, "east"), true)
		if v := m3.observeWithIdentity(a, &ObjectiveIntent{FromRoomID: b.RoomID, Command: "recall", Status: IntentSent}, true); v.Cycle != 0 {
			t.Fatalf("non-move recall teleport reported cycle=%d", v.Cycle)
		}

		// Uncertain send completing A-B-A-B-[unknown to A].
		for _, status := range []string{IntentReserved, IntentUnknown} {
			var m4 travelMap
			m4.observeWithIdentity(a, nil, true)
			m4.observeWithIdentity(b, move(a.RoomID, "east"), true)
			m4.observeWithIdentity(a, move(b.RoomID, "west"), true)
			m4.observeWithIdentity(b, move(a.RoomID, "east"), true)
			if v := m4.observeWithIdentity(a, &ObjectiveIntent{FromRoomID: b.RoomID, Command: "move west", Status: status}, true); v.Cycle != 0 {
				t.Fatalf("status=%s reported cycle=%d", status, v.Cycle)
			}
		}
	})

	t.Run("no_false_positive_on_different_same_name_rooms", func(t *testing.T) {
		// 5 distinct rooms all named "Street": S1 -> S2 -> S3 -> S4 -> S5.
		var m1 travelMap
		rooms := make([]NavObservation, 5)
		for i := range rooms {
			rooms[i] = obs(fmt.Sprintf("priv-street-%d", i+1), "Street", "east", "west")
		}
		m1.observeWithIdentity(rooms[0], nil, true)
		for i := 1; i < len(rooms); i++ {
			v := m1.observeWithIdentity(rooms[i], move(rooms[i-1].RoomID, "east"), true)
			if v.Cycle != 0 {
				t.Fatalf("distinct same-name room %d reported cycle=%d", i+1, v.Cycle)
			}
			wantAlias := fmt.Sprintf("place_%d", i+1)
			if v.LocalRoom != wantAlias {
				t.Fatalf("room %d local_room = %q, want %q", i+1, v.LocalRoom, wantAlias)
			}
		}

		// Hub-and-spoke with different same-name spokes: S1 -> S2 -> S1 -> S3 -> S1.
		var m2 travelMap
		s1 := obs("priv-hub", "Street", "east", "north")
		s2 := obs("priv-spoke-e", "Street", "west")
		s3 := obs("priv-spoke-n", "Street", "south")
		m2.observeWithIdentity(s1, nil, true)
		m2.observeWithIdentity(s2, move(s1.RoomID, "east"), true)
		m2.observeWithIdentity(s1, move(s2.RoomID, "west"), true)
		m2.observeWithIdentity(s3, move(s1.RoomID, "north"), true)
		if v := m2.observeWithIdentity(s1, move(s3.RoomID, "south"), true); v.Cycle != 0 {
			t.Fatalf("hub-and-spoke different same-name rooms reported cycle=%d", v.Cycle)
		}

		// Palindrome S1 -> S2 -> S3 -> S2 -> S1 (clean out-and-back, all named "Street").
		var m3 travelMap
		m3.observeWithIdentity(rooms[0], nil, true)
		m3.observeWithIdentity(rooms[1], move(rooms[0].RoomID, "east"), true)
		m3.observeWithIdentity(rooms[2], move(rooms[1].RoomID, "east"), true)
		m3.observeWithIdentity(rooms[1], move(rooms[2].RoomID, "west"), true)
		if v := m3.observeWithIdentity(rooms[0], move(rooms[1].RoomID, "west"), true); v.Cycle != 0 {
			t.Fatalf("palindrome same-name walk reported cycle=%d", v.Cycle)
		}
	})
}

type localIdentityWorld struct {
	pos      string
	seq      uint64
	stale    bool
	rooms    map[string]NavObservation
	edges    map[string]map[string]string
	nextFail string
	nextTr   bool
}

func (w *localIdentityWorld) Observe(_ context.Context) (NavObservation, error) {
	if !w.stale {
		w.seq++
	}
	o := w.rooms[w.pos]
	o.Seq = w.seq
	o.LastFailure = w.nextFail
	o.TransientFailure = w.nextTr
	w.nextFail = ""
	w.nextTr = false
	return o, nil
}

func (w *localIdentityWorld) Send(_ context.Context, cmd string) error {
	if dir, ok := strings.CutPrefix(cmd, NavMovePrefix); ok {
		if to, exists := w.edges[w.pos][dir]; exists && to != "" {
			w.pos = to
		} else if w.nextFail == "" {
			w.nextFail = "closed"
		}
	}
	return nil
}

type mutatingCapturePolicy struct {
	choices []string
	idx     int
	views   []NavPolicyView
}

func (p *mutatingCapturePolicy) Choose(_ context.Context, v NavPolicyView) (string, error) {
	// Save a deep snapshot before mutating v to verify driver isolation.
	raw, _ := json.Marshal(v)
	var snap NavPolicyView
	_ = json.Unmarshal(raw, &snap)
	p.views = append(p.views, snap)
	if v.Memento != nil {
		v.Memento.LocalRoom = "mutated_by_policy"
		if len(v.Memento.Exits) > 0 {
			v.Memento.Exits[0].LocalDestination = "mutated_dest"
		}
	}
	if p.idx >= len(p.choices) {
		return NavOptionHold, nil
	}
	c := p.choices[p.idx]
	p.idx++
	return c, nil
}

func TestLocalIdentityDriverRestartRecallAndWorkerWiring(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "local_identity.db")

	makeWorld := func(start string) *localIdentityWorld {
		return &localIdentityWorld{
			pos: start,
			rooms: map[string]NavObservation{
				"secret-origin-01": {
					RoomID:   "secret-origin-01",
					RoomName: "Quiet Square",
					Exits:    []NavExit{{Direction: "east", Name: "Street"}},
				},
				"secret-street-02": {
					RoomID:   "secret-street-02",
					RoomName: "Street",
					Exits:    []NavExit{{Direction: "west", Name: "Quiet Square"}, {Direction: "east", Name: "Street"}, {Direction: "north"}},
				},
				"secret-street-03": {
					RoomID:   "secret-street-03",
					RoomName: "Street",
					Exits:    []NavExit{{Direction: "west", Name: "Street"}, {Direction: "east", Name: "Alley"}},
				},
				"secret-alley-04": {
					RoomID:   "secret-alley-04",
					RoomName: "Alley",
					Exits:    []NavExit{{Direction: "west", Name: "Street"}},
				},
			},
			edges: map[string]map[string]string{
				"secret-origin-01": {"east": "secret-street-02"},
				"secret-street-02": {"west": "secret-origin-01", "east": "secret-street-03"},
				"secret-street-03": {"west": "secret-street-02", "east": "secret-alley-04"},
				"secret-alley-04":  {"west": "secret-street-03"},
			},
		}
	}

	svc := NewService(dbPath)
	startObj := func(s *Service, charID, reqID, recallFrom string, legs []ObjectiveLegSpec) ObjectiveSnapshot {
		t.Helper()
		sess, err := s.SessionStart(ctx, SessionStartRequest{RequestID: reqID + "-sess", CharacterID: charID})
		if err != nil {
			t.Fatal(err)
		}
		budget := 40
		obj, err := s.ObjectiveStart(ctx, ObjectiveStartRequest{
			SessionID:               sess.SessionID,
			RequestID:               reqID + "-obj",
			ExpectedSessionRevision: &sess.Revision,
			RecallFrom:              recallFrom,
			Legs:                    legs,
			Budget:                  ObjectiveBudgetRequest{MaxSteps: &budget, MaxCommands: &budget},
		})
		if err != nil {
			t.Fatal(err)
		}
		return obj
	}

	stopSess := func(s *Service, sessID, reqID string) {
		t.Helper()
		sess, err := s.SessionAttach(ctx, SessionAttachRequest{SessionID: sessID})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.SessionStop(ctx, SessionControlRequest{SessionID: sessID, RequestID: reqID, ExpectedRevision: &sess.Revision}); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Outbound leg for character "walker-a" with LocalIdentity enabled.
	outObj := startObj(svc, "walker-a", "out-a", "", []ObjectiveLegSpec{
		{Label: "Street", Target: LegTarget{RoomID: "secret-street-03", RoomName: "Street"}},
	})
	w := makeWorld("secret-origin-01")
	pol := &mutatingCapturePolicy{choices: []string{"move east", "move east"}}
	opts := ObjectiveStepOptions{Wayfinding: true, LocalIdentity: true, PolicyKind: "test26"}

	// Step 1: at origin -> place_1, moves east.
	r1, err := svc.ObjectiveStep(ctx, outObj.ObjectiveID, w, pol, opts)
	if err != nil || r1.Outcome != StepSent {
		t.Fatalf("step 1: %v %v", r1.Outcome, err)
	}
	if r1.View.Memento == nil || r1.View.Memento.LocalRoom != "place_1" || r1.View.Memento.Exits[0].LocalDestination != "" {
		t.Fatalf("step 1 memento: %+v", r1.View.Memento)
	}
	// Menu must remain completely unchanged.
	if !slices.Equal(r1.View.Options, []string{"move east", NavOptionFinish, NavOptionHold}) {
		t.Fatalf("menu changed: %v", r1.View.Options)
	}

	// Stale observation must not allocate aliases or call policy.
	w.stale = true
	if rStale, err := svc.ObjectiveStep(ctx, outObj.ObjectiveID, w, pol, opts); err != nil || rStale.Outcome != StepStale {
		t.Fatalf("stale step: %v %v", rStale.Outcome, err)
	}
	w.stale = false

	// Step 2: arrives at secret-street-02 -> place_2, moves east.
	r2, err := svc.ObjectiveStep(ctx, outObj.ObjectiveID, w, pol, opts)
	if err != nil || r2.Outcome != StepSent {
		t.Fatalf("step 2: %v %v", r2.Outcome, err)
	}
	if r2.View.Memento.LocalRoom != "place_2" {
		t.Fatalf("step 2 local_room = %q, want place_2", r2.View.Memento.LocalRoom)
	}
	// Reverse west exit at street-02 was not observed yet.
	if r2.View.Memento.Exits[0].LocalDestination != "" {
		t.Fatalf("step 2 invented reverse local_destination: %+v", r2.View.Memento.Exits[0])
	}

	// Mid-objective service restart: aliases and NextAlias must persist cleanly.
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}
	svc = NewService(dbPath)
	polFinish := &mutatingCapturePolicy{choices: []string{NavOptionFinish}}
	r3, err := svc.ObjectiveStep(ctx, outObj.ObjectiveID, w, polFinish, opts)
	if err != nil || r3.Outcome != StepFinishCompleted {
		t.Fatalf("step 3 after restart: %v %v", r3.Outcome, err)
	}
	if r3.View.Memento.LocalRoom != "place_3" {
		t.Fatalf("step 3 after restart local_room = %q, want place_3", r3.View.Memento.LocalRoom)
	}
	stopSess(svc, outObj.SessionID, "stop-out-a")
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}

	// 2. Restart service, verify cross-character isolation and independent aliases.
	svc = NewService(dbPath)
	defer svc.Close()

	sessB, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "char-b-sess", CharacterID: "walker-b"})
	if err != nil {
		t.Fatal(err)
	}
	budget := 10
	if _, err := svc.ObjectiveStart(ctx, ObjectiveStartRequest{
		SessionID:               sessB.SessionID,
		RequestID:               "char-b-recall",
		ExpectedSessionRevision: &sessB.Revision,
		RecallFrom:              outObj.ObjectiveID,
		Legs:                    []ObjectiveLegSpec{{Label: "Quiet Square", Target: LegTarget{RoomID: "secret-origin-01"}}},
		Budget:                  ObjectiveBudgetRequest{MaxSteps: &budget, MaxCommands: &budget},
	}); err == nil {
		t.Fatal("cross-character RecallFrom should be rejected")
	}
	objB, err := svc.ObjectiveStart(ctx, ObjectiveStartRequest{
		SessionID:               sessB.SessionID,
		RequestID:               "char-b-own",
		ExpectedSessionRevision: &sessB.Revision,
		Legs:                    []ObjectiveLegSpec{{Label: "Quiet Square", Target: LegTarget{RoomID: "secret-origin-01"}}},
		Budget:                  ObjectiveBudgetRequest{MaxSteps: &budget, MaxCommands: &budget},
	})
	if err != nil {
		t.Fatal(err)
	}
	polB := &mutatingCapturePolicy{choices: []string{NavOptionHold}}
	wB := makeWorld("secret-street-03")
	rB, err := svc.ObjectiveStep(ctx, objB.ObjectiveID, wB, polB, opts)
	if err != nil {
		t.Fatal(err)
	}
	if rB.View.Memento.LocalRoom != "place_1" {
		t.Fatalf("character B must have independent character-local alias place_1, got %q", rB.View.Memento.LocalRoom)
	}

	// 3. Return objective for character "walker-a" via RecallFrom.
	retObj := startObj(svc, "walker-a", "ret-a", outObj.ObjectiveID, []ObjectiveLegSpec{
		{Label: "Quiet Square", Target: LegTarget{RoomID: "secret-origin-01", RoomName: "Quiet Square"}},
	})
	wRet := makeWorld("secret-street-03")
	// Sequence on return:
	// 1. At street-03 (place_3): move east -> alley-04 (NEW room must get place_4, not place_1!)
	// 2. At alley-04 (place_4): move west -> street-03 (place_3)
	// 3. At street-03 (place_3): move west -> street-02 (place_2)
	// 4. At street-02 (place_2): move east -> street-03 (place_3)
	// 5. At street-03 (place_3): move west -> street-02 (place_2)
	// 6. At street-02 (place_2): move east -> street-03 (place_3) => A-B-A-B-A cycle (s3-s2-s3-s2-s3)!
	// 7. At street-03 (place_3): hold => cycle must drop to 0!
	// 8. At street-03 (place_3): move west -> street-02 (place_2)
	// 9. At street-02 (place_2): move north (closed door stay!) => cycle must be 0!
	// 10. At street-02 (place_2): move west -> origin-01 (place_1)
	// 11. At origin-01 (place_1): finish!
	retPol := &mutatingCapturePolicy{
		choices: []string{
			"move east",   // 1: s3 -> alley
			"move west",   // 2: alley -> s3
			"move west",   // 3: s3 -> s2
			"move east",   // 4: s2 -> s3
			"move west",   // 5: s3 -> s2
			"move east",   // 6: s2 -> s3 (cycle=2 on arrival at step 7!)
			NavOptionHold, // 7: hold at s3
			"move west",   // 8: s3 -> s2
			"move north",  // 9: closed door stay at s2
			"move west",   // 10: s2 -> origin
			NavOptionFinish,
		},
	}

	// Run steps via worker wiring (ObjectiveWorkerConfig.LocalIdentity: true) for the first 2 steps,
	// then ObjectiveStep for the rest to verify both worker and direct driver wiring!
	if err := svc.RunWorker(ctx, WorkerOptions{
		Once: true,
		Objectives: &ObjectiveWorkerConfig{
			Wayfinding:       true,
			LocalIdentity:    true,
			Adapter:          wRet,
			Policy:           retPol,
			PolicyKind:       "worker26",
			CharacterID:      "walker-a",
			MaxStepsPerDrain: 2,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if len(retPol.views) != 2 {
		t.Fatalf("worker took %d steps, want 2", len(retPol.views))
	}
	// Step 1 (at street-03 after RecallFrom): stable place_3, fresh cycle=0, untried east/west have empty local_destination.
	if m := retPol.views[0].Memento; m == nil || m.LocalRoom != "place_3" || m.Cycle != 0 || m.Exits[0].LocalDestination != "" || m.Exits[1].LocalDestination != "" {
		t.Fatalf("recalled step 1 memento: %+v", m)
	}
	// Step 2 (at newly discovered alley-04): must be place_4 (NextAlias preserved across RecallFrom!).
	if m := retPol.views[1].Memento; m == nil || m.LocalRoom != "place_4" || m.Cycle != 0 || m.Exits[0].LocalDestination != "" {
		t.Fatalf("new room after recall step 2 memento: %+v", m)
	}

	// Run remaining steps directly with ObjectiveStep.
	for i := 0; i < 12; i++ {
		res, err := svc.ObjectiveStep(ctx, retObj.ObjectiveID, wRet, retPol, opts)
		if err != nil {
			t.Fatalf("return step %d: %v", i+3, err)
		}
		if res.Outcome == StepFinishCompleted {
			break
		}
	}
	if len(retPol.views) != 11 {
		t.Fatalf("total return views = %d, want 11", len(retPol.views))
	}

	// View index 2 (step 3): back at s3 (place_3), east -> alley (place_4) is now observed!
	if m := retPol.views[2].Memento; m.LocalRoom != "place_3" || m.Exits[1].LocalDestination != "place_4" || m.Cycle != 0 {
		t.Fatalf("step 3 memento: %+v", m)
	}
	// View index 3 (step 4): at s2 (place_2), east -> s3 (place_3) was observed on outbound and preserved through RecallFrom!
	if m := retPol.views[3].Memento; m.LocalRoom != "place_2" || m.Exits[1].LocalDestination != "place_3" || m.Exits[0].LocalDestination != "" || m.Cycle != 0 {
		t.Fatalf("step 4 memento: %+v", m)
	}
	// View index 6 (step 7): arrived at s3 after s3 -> s2 -> s3 -> s2 -> s3 => same-name cycle=2!
	if m := retPol.views[6].Memento; m.LocalRoom != "place_3" || m.Cycle != 2 {
		t.Fatalf("step 7 (s3-s2-s3-s2-s3): local_room=%q cycle=%d, want place_3/2", m.LocalRoom, m.Cycle)
	}
	// View index 7 (step 8): after hold at s3 => cycle MUST be 0 (no false positive on hold)!
	if m := retPol.views[7].Memento; m.LocalRoom != "place_3" || m.Cycle != 0 {
		t.Fatalf("step 8 (after hold): local_room=%q cycle=%d, want place_3/0", m.LocalRoom, m.Cycle)
	}
	// View index 9 (step 10): after closed-door stay at s2 => cycle MUST be 0!
	if m := retPol.views[9].Memento; m.LocalRoom != "place_2" || m.Cycle != 0 || m.Exits[2].Stayed != 1 || m.Exits[2].LocalDestination != "" {
		t.Fatalf("step 10 (after stay): %+v", m)
	}
	// View index 10 (step 11): arrived at origin => stable place_1, east -> place_2!
	if m := retPol.views[10].Memento; m.LocalRoom != "place_1" || m.Exits[0].LocalDestination != "place_2" || m.Cycle != 0 {
		t.Fatalf("step 11 (at origin): %+v", m)
	}

	// Verify decision events contain NO raw room IDs and were NOT mutated by the policy.
	after, lim := int64(0), 100
	decisions := 0
	for {
		evs, err := svc.SessionEvents(ctx, SessionEventsRequest{SessionID: retObj.SessionID, After: &after, Limit: &lim})
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range evs.Events {
			after = ev.Seq
			if ev.Type != EventObjectiveDecision {
				continue
			}
			decisions++
			raw, _ := json.Marshal(ev.Data)
			s := string(raw)
			if strings.Contains(s, "secret-") || strings.Contains(s, "mutated_") {
				t.Fatalf("decision event leaked raw ID or policy mutation: %s", s)
			}
		}
		if len(evs.Events) < lim {
			break
		}
	}
	if decisions != 11 {
		t.Fatalf("decision events = %d, want 11", decisions)
	}

	// 4. Verify prior modes (LocalIdentity: false) remain completely unaffected even when recalling a 2.6 map.
	stopSess(svc, retObj.SessionID, "stop-ret-a")
	legacyObj := startObj(svc, "walker-a", "legacy-a", retObj.ObjectiveID, []ObjectiveLegSpec{
		{Label: "Quiet Square", Target: LegTarget{RoomID: "secret-origin-01"}},
	})
	wLegacy := makeWorld("secret-street-02")
	for _, mode := range []ObjectiveStepOptions{
		{Memento: true, Wayfinding: false, LocalIdentity: false},
		{Memento: false, Wayfinding: true, LocalIdentity: false},
	} {
		probe := &mutatingCapturePolicy{choices: []string{NavOptionHold}}
		res, err := svc.ObjectiveStep(ctx, legacyObj.ObjectiveID, wLegacy, probe, mode)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(res.View)
		if strings.Contains(string(raw), "local_room") || strings.Contains(string(raw), "local_destination") {
			t.Fatalf("prior mode %+v leaked local identity fields: %s", mode, raw)
		}
	}
	stopSess(svc, legacyObj.SessionID, "stop-legacy-a")

	// 5. Verify LocalIdentity alone (without Memento/Wayfinding) enables base map + aliases without Route/Backtrack.
	aloneObj := startObj(svc, "walker-a", "alone-a", "", []ObjectiveLegSpec{
		{Label: "Street", Target: LegTarget{RoomID: "secret-street-02"}},
	})
	wAlone := makeWorld("secret-origin-01")
	alonePol := &mutatingCapturePolicy{choices: []string{NavOptionHold}}
	resAlone, err := svc.ObjectiveStep(ctx, aloneObj.ObjectiveID, wAlone, alonePol, ObjectiveStepOptions{LocalIdentity: true})
	if err != nil {
		t.Fatal(err)
	}
	if resAlone.View.Memento == nil || resAlone.View.Memento.LocalRoom != "place_1" || resAlone.View.Memento.Minor != 0 || resAlone.View.Memento.Backtrack != nil || len(resAlone.View.Memento.Route) != 0 {
		t.Fatalf("LocalIdentity-only view unexpected: %+v", resAlone.View.Memento)
	}

	// 6. Verify Guide and Survey do not break or echo local aliases.
	for _, v := range retPol.views {
		g := Guide(v)
		sv := Survey(v)
		if strings.Contains(g.Instruction, "place_") || strings.Contains(sv.Instruction, "place_") {
			t.Fatalf("guidance echoed local alias: guide=%q survey=%q", g.Instruction, sv.Instruction)
		}
	}
}

func TestLocalIdentityDisabledLeavesPersistedStateClean(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "persist_clean.db")
	svc := NewService(dbPath)
	defer svc.Close()

	sess, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "s1", CharacterID: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	budget := 10
	obj, err := svc.ObjectiveStart(ctx, ObjectiveStartRequest{
		SessionID:               sess.SessionID,
		RequestID:               "o1",
		ExpectedSessionRevision: &sess.Revision,
		Legs:                    []ObjectiveLegSpec{{Label: "Beta", Target: LegTarget{RoomID: "priv-b"}}},
		Budget:                  ObjectiveBudgetRequest{MaxSteps: &budget, MaxCommands: &budget},
	})
	if err != nil {
		t.Fatal(err)
	}
	w := &oneRoomWorld{pos: "A"}
	pol := &mutatingCapturePolicy{choices: []string{NavOptionHold}}
	if _, err := svc.ObjectiveStep(ctx, obj.ObjectiveID, w, pol, ObjectiveStepOptions{Wayfinding: true, LocalIdentity: false}); err != nil {
		t.Fatal(err)
	}

	store, err := svc.ensureStore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var stateJSON string
	if err := store.withReadTx(ctx, func(conn *sql.Conn) error {
		return conn.QueryRowContext(ctx, `SELECT state_json FROM objectives WHERE objective_id = ?`, obj.ObjectiveID).Scan(&stateJSON)
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stateJSON, `"alias"`) || strings.Contains(stateJSON, `"next_alias"`) {
		t.Fatalf("disabled LocalIdentity wrote alias fields to state_json: %s", stateJSON)
	}
}

func TestCycleDetectionEmptyRoomIDAndMaxCycle6(t *testing.T) {
	var m travelMap
	rooms := make([]NavObservation, maxCycle)
	for i := range rooms {
		rooms[i] = NavObservation{
			RoomID:   fmt.Sprintf("priv-ring-%d", i),
			RoomName: "Ring",
			Exits:    []NavExit{{Direction: "east"}},
		}
	}
	// Walk a 6-room same-name ring twice: 0->1->2->3->4->5->0->1->2->3->4->5->0.
	m.observeWithIdentity(rooms[0], nil, true)
	prev := rooms[0].RoomID
	for step := 1; step <= 2*maxCycle; step++ {
		cur := rooms[step%maxCycle]
		v := m.observeWithIdentity(cur, &ObjectiveIntent{FromRoomID: prev, Command: "move east", Status: IntentSent}, true)
		want := 0
		if step == 2*maxCycle {
			want = maxCycle
		}
		if v.Cycle != want {
			t.Fatalf("ring step %d: cycle=%d, want %d", step, v.Cycle, want)
		}
		prev = cur.RoomID
	}
	if len(m.Trail) != 2*maxCycle+1 {
		t.Fatalf("trail len = %d, want %d", len(m.Trail), 2*maxCycle+1)
	}
	// Empty room ID clears trail and returns nil.
	if v := m.observeWithIdentity(NavObservation{}, nil, true); v != nil {
		t.Fatalf("empty room ID returned %+v, want nil", v)
	}
	if len(m.Trail) != 0 {
		t.Fatalf("empty room ID left trail %v", m.Trail)
	}
}
