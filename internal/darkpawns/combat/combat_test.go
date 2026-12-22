package combat

import (
	"reflect"
	"testing"
)

// Synthetic fixture: a level-one character called Pilot stands in "A Quiet
// Courtyard" with one allow-listed rat. Names are invented; nothing here is
// drawn from the live game.
func obs(seq uint64, edits ...func(*Observation)) Observation {
	o := Observation{
		Seq:         seq,
		Fresh:       true,
		Connected:   true,
		Vitals:      &Vitals{HP: 100, MaxHP: 100, MP: 50, MaxMP: 50, MV: 100, MaxMV: 100},
		Status:      &Status{Name: "Pilot", Level: 1},
		Progression: &Progression{Exp: 0, TNL: 1000, Position: "standing"},
		Combat:      &Combat{},
		Equipment:   map[string]Item{"wield": {Name: "a wooden training sword"}},
		Room:        &Room{Name: "A Quiet Courtyard"},
		Entities:    &Entities{Mobs: []Mob{{Name: "a brown rat", Target: "rat"}}},
	}
	for _, e := range edits {
		if e != nil {
			e(&o)
		}
	}
	return o
}

func hp(n int) func(*Observation) {
	return func(o *Observation) { o.Vitals.HP = n }
}

func fighting(target string, bucket, hitPoints int) func(*Observation) {
	return func(o *Observation) {
		o.Combat.Fighting = true
		o.Combat.Target = target
		o.Combat.HealthBucket = &bucket
		o.Combat.Condition = "has some small wounds and scratches"
		o.Progression.Fighting = true
		o.Progression.Position = "fighting"
		o.Vitals.HP = hitPoints
	}
}

func position(p string) func(*Observation) {
	return func(o *Observation) { o.Progression.Position = p }
}

func progression(exp, tnl int) func(*Observation) {
	return func(o *Observation) { o.Progression.Exp, o.Progression.TNL = exp, tnl }
}

func level(n int) func(*Observation) {
	return func(o *Observation) { o.Status.Level = n }
}

func room(name string) func(*Observation) {
	return func(o *Observation) { o.Room.Name = name }
}

func mobs(list ...Mob) func(*Observation) {
	return func(o *Observation) { o.Entities.Mobs = list }
}

func players(names ...string) func(*Observation) {
	return func(o *Observation) {
		for _, n := range names {
			o.Entities.Players = append(o.Entities.Players, Player{Name: n, Position: "standing"})
		}
	}
}

func wield(name string) func(*Observation) {
	return func(o *Observation) {
		if name == "" {
			delete(o.Equipment, "wield")
			return
		}
		o.Equipment["wield"] = Item{Name: name}
	}
}

var wolf = Mob{Name: "a shaggy wolf", Target: "wolf"}
var rat = Mob{Name: "a brown rat", Target: "rat"}

// run drives one pilot and records every effect.
type run struct {
	t   *testing.T
	s   State
	eff []Effect
}

func start(t *testing.T, cfg Config) *run {
	t.Helper()
	if cfg.SafeTargets == nil {
		cfg.SafeTargets = []string{"rat"}
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return &run{t: t, s: s}
}

func (r *run) observe(o Observation, phase Phase, halt string) {
	t := r.t
	t.Helper()
	before := o
	s, eff := Observe(r.s, o)
	r.s = s
	r.eff = append(r.eff, eff)
	if !eff.Accepted || eff.Kind != EffectObservation {
		t.Fatalf("seq %d rejected: %s", o.Seq, eff.Reason)
	}
	if eff.Phase != phase || eff.Halt != halt {
		t.Fatalf("seq %d: phase %s halt %q, want %s %q", o.Seq, eff.Phase, eff.Halt, phase, halt)
	}
	if !reflect.DeepEqual(before, o) {
		t.Fatalf("seq %d: observation input mutated", o.Seq)
	}
}

func (r *run) rejected(o Observation, reason string) {
	t := r.t
	t.Helper()
	s, eff := Observe(r.s, o)
	r.eff = append(r.eff, eff)
	if eff.Accepted || eff.Reason != reason {
		t.Fatalf("seq %d: accepted=%v reason %q, want rejection %q", o.Seq, eff.Accepted, eff.Reason, reason)
	}
	if s.LastSeq != r.s.LastSeq || s.Phase != r.s.Phase || s.Report() != r.s.Report() {
		t.Fatalf("seq %d: rejected observation changed phase, seq or counters", o.Seq)
	}
	if eff.Phase != r.s.Phase {
		t.Fatalf("seq %d: effect phase %s, want %s", o.Seq, eff.Phase, r.s.Phase)
	}
	r.s = s // only readiness for proposals may have changed
}

func (r *run) propose(p Proposal, accepted bool, reason, cmd string) {
	t := r.t
	t.Helper()
	s, eff := Guard(r.s, p)
	r.eff = append(r.eff, eff)
	if eff.Kind != EffectProposal || eff.Action != p.Action {
		t.Fatalf("%+v: effect %+v does not echo the proposal", p, eff)
	}
	if eff.Accepted != accepted || eff.Reason != reason || eff.Command != cmd {
		t.Fatalf("%+v: accepted=%v reason %q command %q, want %v %q %q", p, eff.Accepted, eff.Reason, eff.Command, accepted, reason, cmd)
	}
	if !accepted && eff.Phase != PhaseHalted && !reflect.DeepEqual(s, r.s) {
		t.Fatalf("%+v: held proposal changed state", p)
	}
	r.s = s
}

func kill(seq uint64, target string) Proposal {
	return Proposal{Seq: seq, Action: ActionKill, Target: target}
}

func TestGuardEngageRules(t *testing.T) {
	for _, tc := range []struct {
		name     string
		edits    []func(*Observation)
		cfg      func(Config) Config
		target   string
		approved bool
		reason   string
		command  string
		phase    Phase
	}{
		{name: "listed mob", target: "rat", approved: true, command: "kill rat"},
		{name: "keyword case is normalised", target: "RAT", approved: true, command: "kill rat"},
		{name: "disambiguated second rat", edits: []func(*Observation){mobs(rat, Mob{Name: "a brown rat", Target: "2.rat"})}, target: "2.rat", approved: true, command: "kill 2.rat"},
		{name: "not in the room", target: "mouse", reason: ReasonTargetNotVisible},
		{name: "visible but not listed", edits: []func(*Observation){mobs(wolf)}, target: "wolf", reason: ReasonUnsafeTarget},
		{name: "shares a player name", edits: []func(*Observation){mobs(Mob{Name: "Walker", Target: "walker"}), players("Walker")}, target: "walker", reason: ReasonUnsafeTarget},
		{name: "player name outranks the allow-list", edits: []func(*Observation){mobs(Mob{Name: "Walker", Target: "walker"}), players("Walker")}, cfg: func(c Config) Config { c.SafeTargets = []string{"rat", "walker"}; return c }, target: "walker", reason: ReasonUnsafeTarget},
		{name: "listed name without a player present", edits: []func(*Observation){mobs(Mob{Name: "Walker", Target: "walker"})}, cfg: func(c Config) Config { c.SafeTargets = []string{"rat", "walker"}; return c }, target: "walker", approved: true, command: "kill walker"},
		{name: "unseen someone", edits: []func(*Observation){mobs(Mob{Name: "Someone", Target: "rat"})}, target: "rat", reason: ReasonUnsafeTarget},
		{name: "unnamed", edits: []func(*Observation){mobs(Mob{Target: "rat"})}, target: "rat", reason: ReasonUnsafeTarget},
		{name: "already in someone else's fight", edits: []func(*Observation){mobs(Mob{Name: "a brown rat", Target: "rat", Fighting: true})}, target: "rat", reason: ReasonUnsafeTarget},
		{name: "malformed keyword", target: "rat;quit", reason: ReasonInvalidProposal},
		{name: "empty target", target: "", reason: ReasonInvalidProposal},
		{name: "no weapon", edits: []func(*Observation){wield("")}, target: "rat", reason: ReasonMissingWeapon},
		{name: "blank weapon", edits: []func(*Observation){wield("  ")}, target: "rat", reason: ReasonMissingWeapon},
		{name: "weapon optional", edits: []func(*Observation){wield("")}, cfg: func(c Config) Config { c.RequireWeapon = false; return c }, target: "rat", approved: true, command: "kill rat"},
		{name: "sitting", edits: []func(*Observation){position("sitting")}, target: "rat", reason: ReasonPostureNotStanding, phase: PhaseRecover},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultConfig()
			if tc.cfg != nil {
				cfg = tc.cfg(cfg)
			}
			r := start(t, cfg)
			phase := tc.phase
			if phase == "" {
				phase = PhaseIdle
			}
			r.observe(obs(1, tc.edits...), phase, "")
			r.propose(kill(1, tc.target), tc.approved, tc.reason, tc.command)
			if tc.approved && r.s.Phase != PhasePending {
				t.Fatalf("approved kill left phase %s", r.s.Phase)
			}
		})
	}
}

func TestGuardProposalShape(t *testing.T) {
	r := start(t, DefaultConfig())
	r.propose(kill(1, "rat"), false, ReasonNoObservation, "")
	r.observe(obs(1), PhaseIdle, "")
	r.propose(kill(0, "rat"), false, ReasonStaleProposal, "")
	r.propose(kill(2, "rat"), false, ReasonStaleProposal, "")
	r.propose(Proposal{Seq: 1, Action: "quit"}, false, ReasonInvalidProposal, "")
	r.propose(Proposal{Seq: 1, Action: ActionFlee, Target: "rat"}, false, ReasonInvalidProposal, "")
	r.propose(Proposal{Seq: 1, Action: ActionFlee}, false, ReasonFleeNotRequired, "")
	r.propose(Proposal{Seq: 1, Action: ActionRest}, false, ReasonUnnecessaryAction, "")
	r.propose(Proposal{Seq: 1, Action: ActionStand}, false, ReasonUnnecessaryAction, "")
	r.propose(Proposal{Seq: 1, Action: ActionWait}, true, "", "")
	if r.s.Commands != 0 {
		t.Fatalf("wait or a hold charged a command: %d", r.s.Commands)
	}
}

func TestHappyPathToSecondLevel(t *testing.T) {
	r := start(t, DefaultConfig())
	r.observe(obs(1), PhaseIdle, "")
	r.propose(kill(1, "rat"), true, "", "kill rat")
	r.observe(obs(2, fighting("a brown rat", 2, 95)), PhaseEngaged, "")
	r.propose(Proposal{Seq: 2, Action: ActionWait}, true, "", "")
	r.propose(kill(2, "rat"), false, ReasonAlreadyFighting, "")
	r.propose(Proposal{Seq: 2, Action: ActionRest}, false, ReasonFighting, "")
	r.propose(Proposal{Seq: 2, Action: ActionStand}, false, ReasonFighting, "")
	r.propose(Proposal{Seq: 2, Action: ActionFlee}, false, ReasonFleeNotRequired, "")
	r.observe(obs(3, fighting("a brown rat", 3, 90)), PhaseEngaged, "")
	// The rat dies: the room no longer lists it and tnl drops.
	r.observe(obs(4, hp(85), progression(120, 880), mobs()), PhaseRecover, "")
	r.propose(Proposal{Seq: 4, Action: ActionRest}, true, "", "rest")
	r.propose(Proposal{Seq: 4, Action: ActionRest}, false, ReasonDuplicateCommand, "")
	r.observe(obs(5, hp(85), position("resting"), progression(120, 880), mobs()), PhaseRecover, "")
	r.propose(Proposal{Seq: 5, Action: ActionWait}, true, "", "")
	r.propose(Proposal{Seq: 5, Action: ActionRest}, false, ReasonAlreadyResting, "")
	r.propose(Proposal{Seq: 5, Action: ActionStand}, false, ReasonRecovering, "")
	r.propose(kill(5, "rat"), false, ReasonRecovering, "")
	r.observe(obs(6, hp(95), position("resting"), progression(120, 880), mobs()), PhaseRecover, "")
	r.propose(Proposal{Seq: 6, Action: ActionRest}, false, ReasonUnnecessaryAction, "")
	r.propose(Proposal{Seq: 6, Action: ActionStand}, true, "", "stand")
	r.observe(obs(7, hp(100), progression(120, 880)), PhaseIdle, "")
	r.propose(kill(7, "rat"), true, "", "kill rat")
	r.observe(obs(8, fighting("a brown rat", 1, 96), progression(120, 880)), PhaseEngaged, "")
	// Level two: level rises and tnl resets to the next level's requirement.
	r.observe(obs(9, hp(96), level(2), progression(1200, 2400), mobs()), PhaseHalted, ReasonLevelReached)

	want := Report{Phase: PhaseHalted, HaltReason: ReasonLevelReached, GoalReached: true, Level: 2, TNL: 2400, HP: 96, MaxHP: 100,
		Position: "standing", Kills: 2, Commands: 4, Observations: 9}
	if got := r.s.Report(); got != want {
		t.Fatalf("report %+v, want %+v", got, want)
	}
	r.rejected(obs(10), ReasonHalted)
	r.propose(kill(9, "rat"), false, ReasonHalted, "")
	var commands []string
	for _, e := range r.eff {
		if e.Kind == EffectProposal && e.Accepted && e.Command != "" {
			commands = append(commands, e.Command)
		}
	}
	if want := []string{"kill rat", "rest", "stand", "kill rat"}; !reflect.DeepEqual(commands, want) {
		t.Fatalf("commands %v, want %v", commands, want)
	}
}

func TestUnverifiedFightEndsHaltAsNoProgress(t *testing.T) {
	r := start(t, DefaultConfig())
	for i := 0; i < 4; i++ {
		seq := uint64(1 + 3*i)
		r.observe(obs(seq), PhaseIdle, "")
		r.propose(kill(seq, "rat"), true, "", "kill rat")
		r.observe(obs(seq+1, fighting("a brown rat", 2, 99)), PhaseEngaged, "")
		// Fight ends with no visible experience change.
		phase, halt := PhaseIdle, ""
		if i == 3 {
			phase, halt = PhaseHalted, ReasonNoProgress
		}
		r.observe(obs(seq+2, hp(99)), phase, halt)
	}
	if got := r.s.Report(); got.HaltReason != ReasonNoProgress || got.UnverifiedEnds != 4 || got.Kills != 0 {
		t.Fatalf("report %+v", got)
	}
}

func TestProposalsBindToTheCurrentObservation(t *testing.T) {
	r := start(t, DefaultConfig())
	r.observe(obs(1), PhaseIdle, "")
	// Damage arrives after the policy decided on seq 1.
	r.observe(obs(2, fighting("a shaggy wolf", 0, 40), mobs(wolf)), PhaseEscape, "")
	r.propose(kill(1, "rat"), false, ReasonStaleProposal, "")
	r.propose(Proposal{Seq: 2, Action: ActionWait}, false, ReasonFleeRequired, "")
	r.propose(Proposal{Seq: 2, Action: ActionFlee}, true, "", "flee")
	// The game has not answered yet; the same observation cannot carry a second command.
	r.propose(Proposal{Seq: 2, Action: ActionFlee}, false, ReasonDuplicateCommand, "")
}

func TestKillWaitsForTheGameWithinBudget(t *testing.T) {
	r := start(t, DefaultConfig())
	r.observe(obs(1), PhaseIdle, "")
	r.propose(kill(1, "rat"), true, "", "kill rat")
	for seq := uint64(2); seq <= 4; seq++ {
		r.observe(obs(seq), PhasePending, "")
		r.propose(Proposal{Seq: seq, Action: ActionWait}, true, "", "")
		r.propose(kill(seq, "rat"), false, ReasonPending, "")
		r.propose(Proposal{Seq: seq, Action: ActionFlee}, false, ReasonPending, "")
	}
	r.observe(obs(5), PhaseHalted, ReasonEngageUnconfirmed)
	if got := r.s.Report(); got.Commands != 1 {
		t.Fatalf("report %+v", got)
	}
}
