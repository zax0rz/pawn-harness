package harness

// Regression coverage for the two Private Memento 2.6 mutations that survived
// the 2.6 suite:
//   1. resetting the local alias counter (NextAlias) on same-character recall;
//   2. enabling LocalIdentity on only one leg of a survey -> recall -> return
//      errand instead of both.
//
// Both tests use synthetic private room IDs that never enter a policy view.

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type reg27World struct {
	seq   uint64
	pos   string
	rooms map[string]NavObservation
	links map[string]map[string]string
}

func newReg27World(start string) *reg27World {
	return &reg27World{
		pos: start,
		rooms: map[string]NavObservation{
			"secret-temple-01": {RoomID: "secret-temple-01", RoomName: "At the Temple Altar", Exits: []NavExit{{Direction: "east", Name: "Bakery Lane"}}},
			"secret-lane-02":   {RoomID: "secret-lane-02", RoomName: "Bakery Lane", Exits: []NavExit{{Direction: "west", Name: "At the Temple Altar"}, {Direction: "east", Name: "Bakery"}}},
			"secret-bakery-03": {RoomID: "secret-bakery-03", RoomName: "Bakery", Exits: []NavExit{{Direction: "west", Name: "Bakery Lane"}, {Direction: "north", Name: "Back Oven"}}},
			"secret-oven-04":   {RoomID: "secret-oven-04", RoomName: "Back Oven", Exits: []NavExit{{Direction: "south", Name: "Bakery"}}},
		},
		links: map[string]map[string]string{
			"secret-temple-01": {"east": "secret-lane-02"},
			"secret-lane-02":   {"west": "secret-temple-01", "east": "secret-bakery-03"},
			"secret-bakery-03": {"west": "secret-lane-02", "north": "secret-oven-04"},
			"secret-oven-04":   {"south": "secret-bakery-03"},
		},
	}
}

func (w *reg27World) Observe(context.Context) (NavObservation, error) {
	w.seq++
	o := w.rooms[w.pos]
	o.Seq = w.seq
	o.Exits = slices.Clone(o.Exits)
	o.Vitals = &NavVitals{HP: 20, MaxHP: 20, MV: 60, MaxMV: 80, Position: "standing"}
	return o, nil
}

func (w *reg27World) Send(_ context.Context, cmd string) error {
	dir := strings.TrimPrefix(cmd, NavMovePrefix)
	if next, ok := w.links[w.pos][dir]; ok {
		w.pos = next
	}
	return nil
}

type reg27Script struct {
	choices []string
	views   []NavPolicyView
}

func (p *reg27Script) Choose(_ context.Context, v NavPolicyView) (string, error) {
	cp := v
	cp.Memento = cloneMementoView(v.Memento)
	p.views = append(p.views, cp)
	if len(p.views) > len(p.choices) {
		return NavOptionHold, nil
	}
	return p.choices[len(p.views)-1], nil
}

func reg27StartSessionObjective(t *testing.T, svc *Service, char, reqID, recallFrom string, leg ObjectiveLegSpec) ObjectiveSnapshot {
	t.Helper()
	ctx := context.Background()
	sess, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: reqID + "-sess", CharacterID: char})
	if err != nil {
		t.Fatal(err)
	}
	steps, cmds := 20, 20
	obj, err := svc.ObjectiveStart(ctx, ObjectiveStartRequest{
		SessionID: sess.SessionID, RequestID: reqID + "-obj", ExpectedSessionRevision: &sess.Revision,
		RecallFrom: recallFrom, Legs: []ObjectiveLegSpec{leg},
		Budget: ObjectiveBudgetRequest{MaxSteps: &steps, MaxCommands: &cmds},
	})
	if err != nil {
		t.Fatal(err)
	}
	return obj
}

func reg27StopSession(t *testing.T, svc *Service, sessID, reqID string) {
	t.Helper()
	ctx := context.Background()
	at, err := svc.SessionAttach(ctx, SessionAttachRequest{SessionID: sessID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SessionStop(ctx, SessionControlRequest{SessionID: sessID, RequestID: reqID, ExpectedRevision: &at.Revision}); err != nil {
		t.Fatal(err)
	}
}

func TestRegression27RecallPreservesLocalAliasCounter(t *testing.T) {
	ctx := context.Background()
	db := filepath.Join(t.TempDir(), "recall27.db")
	svc := NewService(db)

	out := reg27StartSessionObjective(t, svc, "pippin", "out", "", ObjectiveLegSpec{
		Label: "Bakery", Target: LegTarget{RoomID: "secret-bakery-03"},
	})
	w := newReg27World("secret-temple-01")
	pol := &reg27Script{choices: []string{"move east", "move east", NavOptionFinish}}
	opts := ObjectiveStepOptions{Wayfinding: true, LocalIdentity: true, PolicyKind: "reg27"}
	for i := 0; i < 3; i++ {
		res, err := svc.ObjectiveStep(ctx, out.ObjectiveID, w, pol, opts)
		if err != nil {
			t.Fatalf("outbound step %d: %v", i+1, err)
		}
		if i < 2 && res.Outcome != StepSent {
			t.Fatalf("outbound step %d: outcome=%s, want sent", i+1, res.Outcome)
		}
		if i == 2 && res.Outcome != StepFinishCompleted {
			t.Fatalf("outbound finish: outcome=%s, want finish_completed", res.Outcome)
		}
	}
	reg27StopSession(t, svc, out.SessionID, "stop-out")
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen and recall the completed outbound map for the same character.
	svc = NewService(db)
	defer svc.Close()
	ret := reg27StartSessionObjective(t, svc, "pippin", "ret", out.ObjectiveID, ObjectiveLegSpec{
		Label: "At the Temple Altar", Target: LegTarget{RoomID: "secret-temple-01"},
	})

	// The persisted recall must carry the outbound counter itself, not merely
	// rely on ensureAlias's used-alias scan to skip place_1..place_3 later.
	store, err := svc.ensureStore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var recalledNext int
	var stateJSON string
	if err := store.withReadTx(ctx, func(conn *sql.Conn) error {
		row, err := getObjective(ctx, conn, ret.ObjectiveID)
		if err != nil {
			return err
		}
		if row.State.Map == nil {
			t.Fatal("recalled objective lost its map")
		}
		recalledNext = row.State.Map.NextAlias
		return conn.QueryRowContext(ctx, `SELECT state_json FROM objectives WHERE objective_id = ?`, ret.ObjectiveID).Scan(&stateJSON)
	}); err != nil {
		t.Fatal(err)
	}
	if recalledNext != 3 {
		t.Fatalf("recall reset local alias counter: NextAlias=%d, want 3 (persisted: %s)", recalledNext, stateJSON)
	}

	// Observing a brand-new room on the recalled leg continues at place_4.
	wRet := newReg27World("secret-bakery-03")
	retPol := &reg27Script{choices: []string{"move north", "move south", "move west", "move west", NavOptionFinish}}
	res, err := svc.ObjectiveStep(ctx, ret.ObjectiveID, wRet, retPol, opts)
	if err != nil || res.Outcome != StepSent {
		t.Fatalf("return step 1: outcome=%s err=%v", res.Outcome, err)
	}
	if m := res.View.Memento; m == nil || m.LocalRoom != "place_3" {
		t.Fatalf("return step 1 local_room=%q, want place_3", res.View.Memento.LocalRoom)
	}
	res2, err := svc.ObjectiveStep(ctx, ret.ObjectiveID, wRet, retPol, opts)
	if err != nil || res2.Outcome != StepSent {
		t.Fatalf("return step 2: outcome=%s err=%v", res2.Outcome, err)
	}
	if m := res2.View.Memento; m == nil || m.LocalRoom != "place_4" {
		t.Fatalf("new room after recall local_room=%q, want place_4", res2.View.Memento.LocalRoom)
	}
	raw, _ := json.Marshal(res2.View)
	if strings.Contains(string(raw), "secret-") {
		t.Fatalf("return view leaked private room ID: %s", raw)
	}
	// After stepping into the oven (place_4) and back to the bakery, the
	// observed bakery->oven north edge carries the new room's alias.
	if _, err := svc.ObjectiveStep(ctx, ret.ObjectiveID, wRet, retPol, opts); err != nil {
		t.Fatal(err)
	}
	if len(retPol.views) < 3 || retPol.views[2].Memento.Exits[1].LocalDestination != "place_4" {
		t.Fatalf("bakery north exit after oven visit = %+v, want local_destination place_4", retPol.views)
	}
}

func TestRegression27LocalIdentityBothLegsObservationOrder(t *testing.T) {
	ctx := context.Background()
	db := filepath.Join(t.TempDir(), "bothlegs27.db")
	svc := NewService(db)

	out := reg27StartSessionObjective(t, svc, "pippin", "out", "", ObjectiveLegSpec{
		Label: "Bakery", Target: LegTarget{RoomID: "secret-bakery-03"},
	})
	wOut := newReg27World("secret-temple-01")
	outPol := &reg27Script{choices: []string{"move east", "move east", NavOptionFinish}}
	if err := svc.RunWorker(ctx, WorkerOptions{Once: true, Objectives: &ObjectiveWorkerConfig{
		Wayfinding: true, LocalIdentity: true, Adapter: wOut, Policy: outPol,
		PolicyKind: "reg27-survey", CharacterID: "pippin",
	}}); err != nil {
		t.Fatal(err)
	}
	if len(outPol.views) != 3 {
		t.Fatalf("survey made %d decisions, want 3", len(outPol.views))
	}
	reg27StopSession(t, svc, out.SessionID, "stop-out")
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}

	svc = NewService(db)
	defer svc.Close()
	ret := reg27StartSessionObjective(t, svc, "pippin", "ret", out.ObjectiveID, ObjectiveLegSpec{
		Label: "At the Temple Altar", Target: LegTarget{RoomID: "secret-temple-01"},
	})
	wRet := newReg27World("secret-bakery-03")
	retPol := &reg27Script{choices: []string{"move west", "move west", NavOptionFinish}}
	if err := svc.RunWorker(ctx, WorkerOptions{Once: true, Objectives: &ObjectiveWorkerConfig{
		Wayfinding: true, LocalIdentity: true, Adapter: wRet, Policy: retPol,
		PolicyKind: "reg27-return", CharacterID: "pippin",
	}}); err != nil {
		t.Fatal(err)
	}
	if len(retPol.views) != 3 {
		t.Fatalf("return made %d decisions, want 3", len(retPol.views))
	}

	// Outbound observed temple=place_1, lane=place_2, bakery=place_3. With
	// LocalIdentity on both legs, the recalled return must keep those exact
	// aliases and observed exit destinations (never renumbering from bakery).
	wantRooms := []string{"place_3", "place_2", "place_1"}
	// Outbound travelled temple->lane->bakery, so at the lane and temple the
	// confirmed east edges carry observed destination aliases, while the
	// untried west exit at the bakery starts with an empty alias.
	wantDir := []string{"west", "east", "east"}
	wantExit := []string{"", "place_3", "place_2"}
	for i, v := range retPol.views {
		if v.Memento == nil || v.Memento.LocalRoom != wantRooms[i] {
			t.Fatalf("return step %d local_room=%v, want %s (LocalIdentity dropped on one leg?)", i+1, v.Memento, wantRooms[i])
		}
		ex, ok := exitByDir(v.Memento.Exits, wantDir[i])
		if !ok || ex.LocalDestination != wantExit[i] {
			t.Fatalf("return step %d exit=%+v, want local_destination %q", i+1, ex, wantExit[i])
		}
		raw, _ := json.Marshal(v)
		if strings.Contains(string(raw), "secret-") {
			t.Fatalf("return view %d leaked private room ID: %s", i, raw)
		}
	}
	if wRet.pos != "secret-temple-01" {
		t.Fatalf("return ended at %s, want exact origin", wRet.pos)
	}
	if snap, err := svc.ObjectiveAttach(ctx, ObjectiveAttachRequest{ObjectiveID: ret.ObjectiveID}); err != nil || snap.Status != ObjectiveStatusCompleted {
		t.Fatalf("return objective status=%s err=%v, want completed", snap.Status, err)
	}
}

func exitByDir(exits []ExitMemory, dir string) (ExitMemory, bool) {
	for _, ex := range exits {
		if ex.Direction == dir {
			return ex, true
		}
	}
	return ExitMemory{}, false
}
