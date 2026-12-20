package harness

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestMementoSameNameCycleAndFrontier(t *testing.T) {
	var m travelMap
	const a, b = "private-1", "private-2"
	visit := func(id, from, dir string, visible ...string) *MementoView {
		o := NavObservation{RoomID: id, RoomName: "Street"}
		for _, d := range visible {
			o.Exits = append(o.Exits, NavExit{Direction: d})
		}
		var p *ObjectiveIntent
		if from != "" {
			p = &ObjectiveIntent{FromRoomID: from, Status: IntentSent, Command: "move " + dir}
		}
		return m.observe(o, p)
	}
	visit(a, "", "", "east", "north")
	v := visit(b, a, "east", "west")
	if v.Places != 2 || v.Exits[0].Attempts != 0 || v.Frontier != nil {
		t.Fatalf("invented reverse: %+v", v)
	}
	visit(a, b, "west", "east", "north")
	v = visit(b, a, "east", "west")
	if v.Cycle != 0 || !slices.Equal(v.Frontier, []string{"west"}) {
		t.Fatalf("bad frontier: %+v", v)
	}
	v = visit(a, b, "west", "east", "north")
	if v.Cycle != 2 || v.Visits != 3 || v.Exits[0].Attempts != 2 || v.Exits[1].Attempts != 0 {
		t.Fatalf("cycle: %+v", v)
	}
	raw, err := json.Marshal(v)
	if err != nil || strings.Contains(string(raw), "private") {
		t.Fatal("leaked map key")
	}
	v = visit(a, a, "east", "east", "north")
	if v.Exits[0].Stayed != 1 || v.Exits[0].Destination != "" || v.Visits != 3 {
		t.Fatalf("stayed: %+v", v)
	}
	v = visit(a, "", "", "north")
	if len(v.Exits) != 1 || v.Exits[0].Direction != "north" {
		t.Fatalf("stale exit: %+v", v)
	}
}
func TestMementoUncertainDoesNotConnect(t *testing.T) {
	for _, status := range []string{IntentReserved, IntentUnknown} {
		var m travelMap
		a := NavObservation{RoomID: "a", Exits: []NavExit{{Direction: "east"}}}
		m.observe(a, nil)
		m.observe(NavObservation{RoomID: "b"}, &ObjectiveIntent{FromRoomID: "a", Command: "move east", Status: status})
		if v := m.observe(a, nil); v.Exits[0].Attempts != 0 || v.Frontier != nil || v.Cycle != 0 {
			t.Fatalf("%s: %+v", status, v)
		}
	}
}

type memoryRecorder struct{ views []NavPolicyView }

func (p *memoryRecorder) Choose(ctx context.Context, v NavPolicyView) (string, error) {
	p.views = append(p.views, v)
	return wkPolicy{}.Choose(ctx, v)
}
func TestMementoRestartAndOptIn(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		path := filepath.Join(t.TempDir(), "state.db")
		s := NewService(path)
		obj := startWkObjective(t, s)
		w := new(frozenWorld)
		p := new(memoryRecorder)
		opts := ObjectiveStepOptions{Memento: enabled}
		ctx := t.Context()
		if _, err := s.ObjectiveStep(ctx, obj.ObjectiveID, w, p, opts); err != nil {
			t.Fatal(err)
		}
		if r, err := s.ObjectiveStep(ctx, obj.ObjectiveID, w, p, opts); err != nil || r.Outcome != StepStale || len(p.views) != 1 {
			t.Fatalf("stale: %v %v", r, err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		s = NewService(path)
		if _, err := s.ObjectiveStep(ctx, obj.ObjectiveID, &w.wkWorld, p, opts); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		v := p.views[1]
		if !slices.Equal(v.Options, []string{"move east", "finish", "hold"}) {
			t.Fatal("changed menu")
		}
		if enabled {
			if v.Memento == nil || v.Memento.Places != 2 || v.Memento.Visits != 1 {
				t.Fatalf("restart: %+v", v)
			}
		} else if v.Memento != nil {
			t.Fatal("map on by default")
		}
	}
}

func TestExhaustionDoesNotEraseRoad(t *testing.T) {
	var m travelMap
	a := NavObservation{RoomID: "a", RoomName: "A", Exits: []NavExit{{Direction: "east", Name: "B"}}}
	b := NavObservation{RoomID: "b", RoomName: "B", Exits: []NavExit{{Direction: "west", Name: "A"}}}
	east := &ObjectiveIntent{Status: IntentSent, Command: "move east", FromRoomID: "a"}
	m.observe(a, nil)
	m.observe(b, east)
	m.observe(a, &ObjectiveIntent{Status: IntentSent, Command: "move west", FromRoomID: "b"})
	a.TransientFailure = true
	m.observe(a, east)
	if route := m.route("a", "B"); len(route) != 1 || route[0].Tentative {
		t.Fatalf("lost road %+v", route)
	}
	a.TransientFailure = false
	m.observe(a, east)
	if len(m.route("a", "B")) != 0 {
		t.Fatal("real obstacle ignored")
	}
}
