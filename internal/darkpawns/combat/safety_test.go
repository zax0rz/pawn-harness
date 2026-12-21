package combat

import "testing"

func TestLowHPEscapeThenSafeRecovery(t *testing.T) {
	r := start(t, DefaultConfig())
	r.observe(obs(1), PhaseIdle, "")
	r.propose(kill(1, "rat"), true, "", "kill rat")
	r.observe(obs(2, fighting("a brown rat", 2, 30)), PhaseEngaged, "")
	r.observe(obs(3, fighting("a brown rat", 3, 25)), PhaseEscape, "")
	r.propose(Proposal{Seq: 3, Action: ActionWait}, false, ReasonLowHPFleeRequired, "")
	r.propose(kill(3, "rat"), false, ReasonLowHPFleeRequired, "")
	r.propose(Proposal{Seq: 3, Action: ActionRest}, false, ReasonLowHPFleeRequired, "")
	r.propose(Proposal{Seq: 3, Action: ActionFlee}, true, "", "flee")
	// Flee moves the character to another room; the fight is over.
	r.observe(obs(4, hp(25), room("A Dusty Lane"), mobs()), PhaseRecover, "")
	r.propose(Proposal{Seq: 4, Action: ActionKill, Target: "rat"}, false, ReasonRecovering, "")
	r.propose(Proposal{Seq: 4, Action: ActionStand}, false, ReasonRecovering, "")
	r.propose(Proposal{Seq: 4, Action: ActionFlee}, false, ReasonFleeNotRequired, "")
	r.propose(Proposal{Seq: 4, Action: ActionRest}, true, "", "rest")
	r.observe(obs(5, hp(60), position("resting"), room("A Dusty Lane"), mobs()), PhaseRecover, "")
	r.propose(Proposal{Seq: 5, Action: ActionStand}, false, ReasonRecovering, "")
	r.observe(obs(6, hp(92), position("resting"), room("A Dusty Lane"), mobs()), PhaseRecover, "")
	r.propose(Proposal{Seq: 6, Action: ActionStand}, true, "", "stand")
	r.observe(obs(7, hp(92), room("A Dusty Lane"), mobs()), PhaseIdle, "")

	want := Report{Phase: PhaseIdle, Level: 1, TNL: 1000, HP: 92, MaxHP: 100, Position: "standing",
		RoomChangedAfterFlee: true, Escapes: 1, FleeAttempts: 1, Commands: 4, Observations: 7}
	if got := r.s.Report(); got != want {
		t.Fatalf("report %+v, want %+v", got, want)
	}
}

func TestRepeatedFailedFleeEscalates(t *testing.T) {
	for _, tc := range []struct {
		max     int
		haltSeq uint64
	}{
		{3, 6}, {1, 4},
	} {
		cfg := DefaultConfig()
		cfg.MaxFleeAttempts = tc.max
		r := start(t, cfg)
		r.observe(obs(1), PhaseIdle, "")
		r.propose(kill(1, "rat"), true, "", "kill rat")
		r.observe(obs(2, fighting("a brown rat", 2, 100)), PhaseEngaged, "")
		r.observe(obs(3, fighting("a brown rat", 2, 10)), PhaseEscape, "")
		for seq := uint64(3); seq < tc.haltSeq; seq++ {
			r.propose(Proposal{Seq: seq, Action: ActionFlee}, true, "", "flee")
			// The flee fails: the next prompt still shows the same fight and room.
			phase, halt := PhaseEscape, ""
			if seq+1 == tc.haltSeq {
				phase, halt = PhaseHalted, ReasonFleeExhausted
			}
			r.observe(obs(seq+1, fighting("a brown rat", 2, 9)), phase, halt)
		}
		r.propose(Proposal{Seq: tc.haltSeq, Action: ActionFlee}, false, ReasonHalted, "")
		r.rejected(obs(tc.haltSeq+1, hp(100)), ReasonHalted)
		if got := r.s.Report(); got.HaltReason != ReasonFleeExhausted || got.FleeAttempts != tc.max || got.FailedFlees != tc.max || got.Escapes != 0 {
			t.Fatalf("max %d: report %+v", tc.max, got)
		}
	}
}

func TestUnexpectedOpponentEscapesThenEscalates(t *testing.T) {
	t.Run("opponent changes mid-fight", func(t *testing.T) {
		r := start(t, DefaultConfig())
		r.observe(obs(1), PhaseIdle, "")
		r.propose(kill(1, "rat"), true, "", "kill rat")
		r.observe(obs(2, fighting("a brown rat", 2, 95)), PhaseEngaged, "")
		// A wolf joins and lands the hit the prompt reports.
		r.observe(obs(3, fighting("a shaggy wolf", 0, 80), mobs(rat, wolf)), PhaseEscape, "")
		r.propose(Proposal{Seq: 3, Action: ActionWait}, false, ReasonFleeRequired, "")
		r.propose(Proposal{Seq: 3, Action: ActionFlee}, true, "", "flee")
		r.observe(obs(4, hp(80), room("A Dusty Lane")), PhaseHalted, ReasonUnexpectedCombat)
		if got := r.s.Report(); got.Escapes != 1 || got.Kills != 0 || !got.RoomChangedAfterFlee {
			t.Fatalf("report %+v", got)
		}
	})
	t.Run("attacked while idle by an unlisted mob", func(t *testing.T) {
		r := start(t, DefaultConfig())
		r.observe(obs(1), PhaseIdle, "")
		r.observe(obs(2, fighting("a shaggy wolf", 0, 90), mobs(wolf)), PhaseEscape, "")
		r.propose(kill(2, "wolf"), false, ReasonFleeRequired, "")
		r.propose(Proposal{Seq: 2, Action: ActionFlee}, true, "", "flee")
		r.observe(obs(3, hp(90), room("A Dusty Lane")), PhaseHalted, ReasonUnexpectedCombat)
	})
	t.Run("experience arrives while escaping", func(t *testing.T) {
		r := start(t, DefaultConfig())
		r.observe(obs(1), PhaseIdle, "")
		r.propose(kill(1, "rat"), true, "", "kill rat")
		r.observe(obs(2, fighting("a brown rat", 2, 20)), PhaseEscape, "")
		r.propose(Proposal{Seq: 2, Action: ActionFlee}, true, "", "flee")
		// Damage XP may arrive before fleeing. A gain alone cannot credit a kill.
		r.observe(obs(3, hp(20), progression(100, 900), room("A Dusty Lane"), mobs()), PhaseRecover, "")
		if got := r.s.Report(); got.Kills != 0 || got.Escapes != 1 || got.HaltReason != "" {
			t.Fatalf("report %+v", got)
		}
	})
	t.Run("unseen attacker", func(t *testing.T) {
		r := start(t, DefaultConfig())
		r.observe(obs(1), PhaseIdle, "")
		r.propose(kill(1, "rat"), true, "", "kill rat")
		r.observe(obs(2, fighting("Someone", 0, 90)), PhaseEscape, "")
		r.propose(Proposal{Seq: 2, Action: ActionWait}, false, ReasonFleeRequired, "")
	})
	t.Run("listed mob attacks a healthy character", func(t *testing.T) {
		r := start(t, DefaultConfig())
		r.observe(obs(1), PhaseIdle, "")
		r.observe(obs(2, fighting("a brown rat", 2, 95)), PhaseEngaged, "")
		r.propose(Proposal{Seq: 2, Action: ActionWait}, true, "", "")
		r.observe(obs(3, hp(95), progression(50, 950), mobs()), PhaseIdle, "")
		if got := r.s.Report(); got.Kills != 1 || got.Target != "" || got.Escapes != 0 {
			t.Fatalf("report %+v", got)
		}
	})
	t.Run("listed mob attacks a hurt character", func(t *testing.T) {
		r := start(t, DefaultConfig())
		r.observe(obs(1, hp(30)), PhaseRecover, "")
		r.propose(Proposal{Seq: 1, Action: ActionRest}, true, "", "rest")
		r.observe(obs(2, fighting("a brown rat", 2, 24)), PhaseEscape, "")
		r.propose(Proposal{Seq: 2, Action: ActionFlee}, true, "", "flee")
		r.observe(obs(3, hp(24), room("A Dusty Lane"), mobs()), PhaseRecover, "")
		if got := r.s.Report(); got.Escapes != 1 || got.HaltReason != "" {
			t.Fatalf("report %+v", got)
		}
	})
	t.Run("already fighting when the pilot attaches", func(t *testing.T) {
		r := start(t, DefaultConfig())
		r.observe(obs(1, fighting("a brown rat", 2, 95)), PhaseEngaged, "")
		r2 := start(t, DefaultConfig())
		r2.observe(obs(1, fighting("a shaggy wolf", 0, 95), mobs(wolf)), PhaseEscape, "")
	})
}

func TestDeathAndIncapacitationHalt(t *testing.T) {
	for _, tc := range []struct {
		name  string
		edits []func(*Observation)
		halt  string
	}{
		{"dead", []func(*Observation){position("dead"), hp(0)}, ReasonCharacterDead},
		{"mortally wounded", []func(*Observation){position("mortally wounded"), hp(0)}, ReasonCharacterDown},
		{"mortally wounded, underscored and upper case", []func(*Observation){position(" Mortally_Wounded "), hp(0)}, ReasonCharacterDown},
		{"incapacitated", []func(*Observation){position("incapacitated"), hp(0)}, ReasonCharacterDown},
		{"stunned", []func(*Observation){position("stunned"), hp(0)}, ReasonCharacterDown},
		{"zero hp while standing", []func(*Observation){hp(0)}, ReasonCharacterDown},
		{"dead with stale combat flag", []func(*Observation){position("dead"), hp(0), func(o *Observation) { o.Combat.Fighting = true; o.Combat.Target = "a brown rat" }}, ReasonCharacterDead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := start(t, DefaultConfig())
			r.observe(obs(1), PhaseIdle, "")
			r.propose(kill(1, "rat"), true, "", "kill rat")
			r.observe(obs(2, tc.edits...), PhaseHalted, tc.halt)
			r.propose(Proposal{Seq: 2, Action: ActionFlee}, false, ReasonHalted, "")
			r.propose(Proposal{Seq: 2, Action: ActionWait}, false, ReasonHalted, "")
			// A later snapshot showing the character alive cannot resume the pilot.
			r.rejected(obs(3, hp(100)), ReasonHalted)
			if got := r.s.Report(); got.HaltReason != tc.halt || got.HP != 0 {
				t.Fatalf("report %+v", got)
			}
		})
	}
}

func TestStaleAndUnknownObservationsFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		seq     uint64 // 0 means the next sequence, 6
		edit    func(*Observation)
		reason  string
		stillOK bool // an exact duplicate carries nothing new, so seq 5 proposals stay valid
	}{
		{"exact duplicate", 5, nil, ReasonDuplicateObservation, true},
		{"zero sequence", 0, func(o *Observation) { o.Seq = 0 }, ReasonStaleObservation, false},
		{"older sequence", 3, nil, ReasonStaleObservation, false},
		{"not fresh", 0, func(o *Observation) { o.Fresh = false }, ReasonStaleObservation, false},
		{"disconnected", 0, func(o *Observation) { o.Connected = false }, ReasonDisconnected, false},
		{"no vitals", 0, func(o *Observation) { o.Vitals = nil }, ReasonUnknownVitals, false},
		{"no status", 0, func(o *Observation) { o.Status = nil }, ReasonUnknownStatus, false},
		{"no progression", 0, func(o *Observation) { o.Progression = nil }, ReasonUnknownProgression, false},
		{"no combat", 0, func(o *Observation) { o.Combat = nil }, ReasonUnknownCombat, false},
		{"no room", 0, func(o *Observation) { o.Room = nil }, ReasonUnknownRoom, false},
		{"darkness: no entities", 0, func(o *Observation) { o.Entities = nil }, ReasonUnknownRoom, false},
		{"zero max hp", 0, func(o *Observation) { o.Vitals.MaxHP = 0 }, ReasonInvalidVitals, false},
		{"hp above max", 0, func(o *Observation) { o.Vitals.HP = 101 }, ReasonInvalidVitals, false},
		{"negative hp", 0, func(o *Observation) { o.Vitals.HP = -1 }, ReasonInvalidVitals, false},
		{"negative move", 0, func(o *Observation) { o.Vitals.MV = -1 }, ReasonInvalidVitals, false},
		{"level zero", 0, func(o *Observation) { o.Status.Level = 0 }, ReasonInvalidStatus, false},
		{"negative tnl", 0, func(o *Observation) { o.Progression.TNL = -1 }, ReasonInvalidProgression, false},
		{"unknown position", 0, func(o *Observation) { o.Progression.Position = "Floating" }, ReasonUnknownPosition, false},
		{"progression and combat disagree", 0, func(o *Observation) {
			o.Combat.Fighting, o.Combat.Target = true, "a brown rat"
		}, ReasonContradictoryObservation, false},
		{"fighting position without a fight", 0, func(o *Observation) { o.Progression.Position = "fighting" }, ReasonContradictoryObservation, false},
		{"bucket above range", 0, func(o *Observation) { b := 8; o.Combat.HealthBucket = &b }, ReasonInvalidCombat, false},
		{"bucket below range", 0, func(o *Observation) { b := -1; o.Combat.HealthBucket = &b }, ReasonInvalidCombat, false},
		{"fighting nobody", 0, func(o *Observation) {
			o.Combat.Fighting, o.Progression.Fighting, o.Progression.Position = true, true, "fighting"
		}, ReasonUnknownCombat, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := start(t, DefaultConfig())
			r.observe(obs(5), PhaseIdle, "")
			seq := tc.seq
			if seq == 0 {
				seq = 6
			}
			r.rejected(obs(seq, tc.edit), tc.reason)
			if r.s.LastSeq != 5 {
				t.Fatalf("rejected snapshot advanced seq to %d", r.s.LastSeq)
			}
			hold := ReasonObservationRejected
			if tc.stillOK {
				hold = ""
			}
			r.propose(Proposal{Seq: 5, Action: ActionWait}, tc.stillOK, hold, "")
			// The next good snapshot restores proposals.
			r.observe(obs(7), PhaseIdle, "")
			r.propose(kill(7, "rat"), true, "", "kill rat")
		})
	}
}

func TestRecoveryPostureIsGuarded(t *testing.T) {
	afterFight := func(r *run) {
		r.observe(obs(1), PhaseIdle, "")
		r.propose(kill(1, "rat"), true, "", "kill rat")
		r.observe(obs(2, fighting("a brown rat", 2, 60)), PhaseEngaged, "")
	}
	t.Run("unlisted mob in the room blocks resting", func(t *testing.T) {
		r := start(t, DefaultConfig())
		afterFight(r)
		r.observe(obs(3, hp(60), progression(100, 900), mobs(wolf)), PhaseHalted, ReasonRecoveryUnsafe)
	})
	t.Run("someone else's fight in the room blocks resting", func(t *testing.T) {
		r := start(t, DefaultConfig())
		afterFight(r)
		r.observe(obs(3, hp(60), progression(100, 900), mobs(Mob{Name: "a brown rat", Target: "rat", Fighting: true})), PhaseHalted, ReasonRecoveryUnsafe)
	})
	t.Run("listed idle mobs allow resting", func(t *testing.T) {
		r := start(t, DefaultConfig())
		afterFight(r)
		r.observe(obs(3, hp(60), progression(100, 900), mobs(rat)), PhaseRecover, "")
		r.propose(Proposal{Seq: 3, Action: ActionRest}, true, "", "rest")
	})
	t.Run("sleeping is not actionable", func(t *testing.T) {
		r := start(t, DefaultConfig())
		afterFight(r)
		r.observe(obs(3, hp(60), progression(100, 900), position("sleeping")), PhaseHalted, ReasonPostureUnavailable)
		r2 := start(t, DefaultConfig())
		r2.observe(obs(1, position("sleeping")), PhaseHalted, ReasonPostureUnavailable)
	})
	t.Run("healthy while sitting must stand before engaging", func(t *testing.T) {
		r := start(t, DefaultConfig())
		r.observe(obs(1, position("sitting")), PhaseRecover, "")
		r.propose(Proposal{Seq: 1, Action: ActionRest}, false, ReasonUnnecessaryAction, "")
		r.propose(Proposal{Seq: 1, Action: ActionStand}, true, "", "stand")
	})
}

func TestBudgetsHalt(t *testing.T) {
	t.Run("commands", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.MaxCommands = 1
		r := start(t, cfg)
		r.observe(obs(1, position("sitting")), PhaseRecover, "")
		r.propose(Proposal{Seq: 1, Action: ActionStand}, true, "", "stand")
		r.observe(obs(2), PhaseIdle, "")
		// A held proposal and a wait spend nothing and do not trip the budget.
		r.propose(Proposal{Seq: 2, Action: ActionRest}, false, ReasonUnnecessaryAction, "")
		r.propose(Proposal{Seq: 2, Action: ActionWait}, true, "", "")
		r.propose(kill(2, "rat"), false, ReasonBudgetExhausted, "")
		r.propose(kill(2, "rat"), false, ReasonHalted, "")
		if got := r.s.Report(); got.HaltReason != ReasonBudgetExhausted || got.Commands != 1 {
			t.Fatalf("report %+v", got)
		}
	})
	t.Run("fighting observations", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.MaxFightingObs = 2
		r := start(t, cfg)
		r.observe(obs(1), PhaseIdle, "")
		r.propose(kill(1, "rat"), true, "", "kill rat")
		r.observe(obs(2, fighting("a brown rat", 2, 99)), PhaseEngaged, "")
		r.observe(obs(3, fighting("a brown rat", 2, 98)), PhaseEngaged, "")
		r.observe(obs(4, fighting("a brown rat", 2, 97)), PhaseHalted, ReasonCombatStalled)
	})
	t.Run("observations", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.MaxObservations = 2
		r := start(t, cfg)
		r.observe(obs(1), PhaseIdle, "")
		r.observe(obs(2), PhaseIdle, "")
		r.observe(obs(3), PhaseHalted, ReasonBudgetExhausted)
		if got := r.s.Report(); got.Observations != 2 || got.Commands != 0 {
			t.Fatalf("report %+v", got)
		}
	})
}

func TestRecoveryPermissionNeverAuthorizesAttack(t *testing.T) {
	cfg := DefaultConfig()
	cfg.RestNear = []string{"recruiter"}
	r := start(t, cfg)
	clerk := Mob{Name: "a recruiter", Target: "recruiter"}
	r.observe(obs(1, hp(30), mobs(clerk)), PhaseRecover, "")
	r.propose(Proposal{Seq: 1, Action: ActionRest}, true, "", "rest")
	r.observe(obs(2, mobs(clerk)), PhaseIdle, "")
	r.propose(kill(2, "recruiter"), false, ReasonUnsafeTarget, "")
	r.observe(obs(3, hp(30), mobs(rat)), PhaseHalted, ReasonRecoveryUnsafe)
}
