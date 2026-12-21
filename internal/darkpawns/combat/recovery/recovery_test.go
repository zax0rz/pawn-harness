package recovery

import (
	"testing"

	"github.com/zax0rz/pawn-harness/internal/darkpawns/combat"
)

var (
	arena = combat.Room{Name: "Muddy Lane", Area: "Testville", Environment: "city"}
	alley = combat.Room{Name: "Back Alley", Area: "Testville", Environment: "city"}
	inn   = combat.Room{Name: "Quiet Inn", Area: "Testville", Environment: "inside"}
	other = combat.Room{Name: "Cellar", Area: "Testville", Environment: "inside"}
)

var seq uint64

func ob(room *combat.Room, hp int, pos string, fight bool, mobs ...combat.Mob) Observation {
	seq++
	r := *room
	o := Observation{Observation: combat.Observation{
		Seq: seq, Fresh: true, Connected: true,
		Vitals:      &combat.Vitals{HP: hp, MaxHP: 100},
		Progression: &combat.Progression{Position: pos, Fighting: fight},
		Combat:      &combat.Combat{Fighting: fight},
		Room:        &r,
		Entities:    &combat.Entities{Mobs: mobs},
	}}
	return o
}

func mk(t *testing.T, c Config) State {
	t.Helper()
	if c.SafeRooms == nil {
		c.SafeRooms = []Location{Signature(&inn)}
	}
	if c.Routes == nil {
		c.Routes = map[Location]string{Signature(&alley): "east"}
	}
	c.SafeMobs = append(c.SafeMobs, "rat")
	s, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func step(t *testing.T, s State, o Observation) (State, Decision) {
	t.Helper()
	return s.Step(o)
}

func fightThen(t *testing.T, s State, after Observation) State {
	s, _ = step(t, s, ob(&arena, 30, "fighting", true, combat.Mob{Target: "wolf", Fighting: true}))
	seq++
	after.Seq = seq
	s, _ = step(t, s, after)
	return s
}

func TestUnexpectedWimpyFleeIsClassifiedWithoutRequest(t *testing.T) {
	s := mk(t, Config{})
	o := ob(&alley, 20, "standing", false)
	s = fightThen(t, s, o)
	if s.Relocation != RelocationYes || s.Cause != CauseUnexpected || s.Flees != 1 {
		t.Fatalf("%+v", s)
	}
	// requested flee is distinguished
	s2 := mk(t, Config{})
	o = ob(&alley, 20, "standing", false)
	o.FleeRequested = true
	s2 = fightThen(t, s2, o)
	if s2.Cause != CauseRequested {
		t.Fatal(s2.Cause)
	}
}

func TestFightEndSameRoomIsNotEscape(t *testing.T) {
	s := mk(t, Config{})
	s = fightThen(t, s, ob(&arena, 30, "standing", false))
	if s.Relocation != RelocationNone || s.Cause != CauseFightEnd || s.Flees != 0 {
		t.Fatalf("%+v", s)
	}
	// no route from here and not safe: escalate rather than rest in the fight room
	if s.Phase != PhaseEscalated || s.Reason != ReasonNoSafeLocation {
		t.Fatalf("%s %s", s.Phase, s.Reason)
	}
}

func TestMissingRoomLeavesRelocationUnknownAndLooks(t *testing.T) {
	s := mk(t, Config{})
	s, _ = step(t, s, ob(&arena, 30, "fighting", true))
	o := ob(&arena, 30, "standing", false)
	o.Room = &combat.Room{}
	var d Decision
	s, d = step(t, s, o)
	if s.Relocation != RelocationUnknown || d.Command != "look" || s.Flees != 0 {
		t.Fatalf("%+v %+v", s, d)
	}
}

func TestNoBlindReverseAndRouteThenRest(t *testing.T) {
	s := mk(t, Config{})
	s = fightThen(t, s, ob(&alley, 20, "standing", false))
	// the machine never emits a reverse; only the configured step
	if s.Phase != PhaseSeeking {
		t.Fatal(s.Phase)
	}
	var d Decision
	s, d = step(t, s, ob(&alley, 20, "standing", false))
	if d.Command != "" || d.Reason != "awaiting_move" {
		t.Fatalf("%+v", d)
	}
	s, d = step(t, s, ob(&inn, 20, "standing", false))
	if d.Command != "rest" || s.Phase != PhaseResting {
		t.Fatalf("%+v %s", d, s.Phase)
	}
	// rest command not repeated while unconfirmed
	_, d = step(t, s, ob(&inn, 21, "standing", false))
	if d.Command != "" {
		t.Fatalf("%+v", d)
	}
}

func TestHealingRequiresConsecutiveVerifiedRecoveryThenStand(t *testing.T) {
	s := mk(t, Config{})
	s = fightThen(t, s, ob(&inn, 20, "standing", false))
	s, d := step(t, s, ob(&inn, 20, "standing", false))
	_ = d
	s, d = step(t, s, ob(&inn, 40, "resting", false))
	if d.Command != "wait" {
		t.Fatalf("%+v", d)
	}
	s, d = step(t, s, ob(&inn, 85, "resting", false))
	if s.Phase == PhaseRecovered || d.Command != "" {
		t.Fatalf("first recovered obs must not finish: %+v", d)
	}
	// dip resets confirmation
	s, _ = step(t, s, ob(&inn, 50, "resting", false))
	s, _ = step(t, s, ob(&inn, 90, "resting", false))
	if s.Phase == PhaseRecovered {
		t.Fatal("dip should reset")
	}
	s, d = step(t, s, ob(&inn, 95, "resting", false))
	if d.Command != "stand" {
		t.Fatalf("%+v", d)
	}
	s, _ = step(t, s, ob(&inn, 96, "standing", false))
	if s.Phase != PhaseRecovered {
		t.Fatal(s.Phase)
	}
}

func TestUnsafeRoomsEscalateInsteadOfResting(t *testing.T) {
	cases := map[string][]combat.Mob{
		"unknown mob":  {{Target: "ogre"}},
		"fighting mob": {{Target: "rat", Fighting: true}},
	}
	for name, mobs := range cases {
		s := mk(t, Config{})
		s = fightThen(t, s, ob(&inn, 20, "standing", false, mobs...))
		if s.Phase != PhaseEscalated || s.Reason != ReasonThreat {
			t.Errorf("%s: %s %s", name, s.Phase, s.Reason)
		}
	}
	// negative control: allow-listed idle mob is tolerated
	s := mk(t, Config{})
	s = fightThen(t, s, ob(&inn, 20, "standing", false, combat.Mob{Target: "2.rat"}))
	if s.Phase != PhaseResting {
		t.Fatalf("%s %s", s.Phase, s.Reason)
	}
}

func TestUnknownEntitiesCannotVerifySafety(t *testing.T) {
	s := mk(t, Config{})
	o := ob(&inn, 20, "standing", false)
	o.Entities = nil
	s = fightThen(t, s, o)
	_, d := step(t, s, o)
	_ = d
	for i := 0; i < 5; i++ {
		o2 := ob(&inn, 20, "standing", false)
		o2.Entities = nil
		s, d = step(t, s, o2)
	}
	if s.Phase != PhaseEscalated || s.Reason != ReasonReorientBudget {
		t.Fatalf("%s %s", s.Phase, s.Reason)
	}
}

func TestRestInPlaceOnlyWhenConfigured(t *testing.T) {
	s := mk(t, Config{Routes: map[Location]string{Signature(&other): "up"}})
	s = fightThen(t, s, ob(&alley, 20, "standing", false))
	if s.Reason != ReasonNoSafeLocation {
		t.Fatal(s.Reason)
	}
	s = mk(t, Config{AllowRestInPlace: true})
	s = fightThen(t, s, ob(&other, 20, "standing", false))
	if s.Phase != PhaseResting {
		t.Fatalf("%s %s", s.Phase, s.Reason)
	}
}

func TestReengagementDuringRecoveryEscalates(t *testing.T) {
	s := mk(t, Config{})
	s = fightThen(t, s, ob(&inn, 20, "standing", false))
	s, d := step(t, s, ob(&inn, 20, "fighting", true))
	if !d.Escalate || s.Reason != ReasonReengaged || d.Command != "" {
		t.Fatalf("%+v %s", d, s.Reason)
	}
	// terminal: later healthy observation does not resume
	s, d = step(t, s, ob(&inn, 100, "standing", false))
	if s.Phase != PhaseEscalated || d.Command != "" {
		t.Fatal("must stay escalated")
	}
}

func TestRouteLoopsAndReturnToFightRoomEscalate(t *testing.T) {
	routes := map[Location]string{Signature(&alley): "east", Signature(&other): "west", Signature(&arena): "north"}
	s := mk(t, Config{Routes: routes})
	s = fightThen(t, s, ob(&alley, 20, "standing", false))
	s, _ = step(t, s, ob(&other, 20, "standing", false))
	s, _ = step(t, s, ob(&alley, 20, "standing", false))
	if s.Reason != ReasonLoop {
		t.Fatalf("%s %s", s.Phase, s.Reason)
	}
	s = mk(t, Config{Routes: routes})
	s = fightThen(t, s, ob(&alley, 20, "standing", false))
	s, _ = step(t, s, ob(&arena, 20, "standing", false))
	if s.Reason != ReasonReturnedToFight {
		t.Fatalf("%s", s.Reason)
	}
}

func TestStalledMoveAndBudget(t *testing.T) {
	s := mk(t, Config{MaxStepObs: 2})
	s = fightThen(t, s, ob(&alley, 20, "standing", false))
	for i := 0; i < 3; i++ {
		s, _ = step(t, s, ob(&alley, 20, "standing", false))
	}
	if s.Reason != ReasonRouteStalled {
		t.Fatal(s.Phase, s.Reason)
	}
}

func TestNoHealingProgressEscalates(t *testing.T) {
	s := mk(t, Config{MaxNoGainObs: 3})
	s = fightThen(t, s, ob(&inn, 20, "standing", false))
	for i := 0; i < 6 && s.Phase != PhaseEscalated; i++ {
		s, _ = step(t, s, ob(&inn, 20, "resting", false))
	}
	if s.Reason != ReasonNoRecoveryGain {
		t.Fatal(s.Phase, s.Reason)
	}
}

func TestRepeatFleesEscalate(t *testing.T) {
	s := mk(t, Config{MaxFlees: 1})
	s = fightThen(t, s, ob(&inn, 20, "standing", false))
	// emulate a fresh machine continuing after supervisor-free recovery
	s.Phase = PhaseWatching
	s = fightThen(t, s, ob(&alley, 20, "standing", false))
	if s.Reason != ReasonRepeatFlee {
		t.Fatal(s.Phase, s.Reason)
	}
}

func TestStaleDuplicateAndDeadInputs(t *testing.T) {
	s := mk(t, Config{})
	o := ob(&inn, 50, "standing", false)
	s, _ = step(t, s, o)
	_, d := step(t, s, o) // duplicate seq
	if d.Command != "" || d.Reason != ReasonDuplicateOrOrder {
		t.Fatalf("%+v", d)
	}
	for i := 0; i < 4; i++ {
		b := ob(&inn, 50, "standing", false)
		b.Fresh = false
		s, d = step(t, s, b)
	}
	if s.Reason != ReasonStaleInput {
		t.Fatal(s.Reason)
	}
	s = mk(t, Config{})
	s, d = step(t, s, ob(&inn, 0, "dead", false))
	if s.Reason != ReasonCharacterDown || d.Command != "" {
		t.Fatal(s.Reason)
	}
}

func TestSleepingEscalates(t *testing.T) {
	s := mk(t, Config{})
	s = fightThen(t, s, ob(&inn, 20, "sleeping", false))
	if s.Reason != ReasonSleeping {
		t.Fatal(s.Reason)
	}
}

func TestConfigValidation(t *testing.T) {
	for _, c := range []Config{
		{RecoverToPct: 101},
		{SafeRooms: []Location{{}}},
		{Routes: map[Location]string{{Name: "x"}: "go north"}},
		{SafeMobs: []string{" "}},
	} {
		if _, err := New(c); err == nil {
			t.Errorf("accepted %+v", c)
		}
	}
}
