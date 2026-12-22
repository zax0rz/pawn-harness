package combat

import "testing"

// Below level two each landed hit grants experience, so the goal can arrive
// while the opponent is still alive. The pilot must keep its guard up until
// the fight ends.
func TestGoalReachedMidFight(t *testing.T) {
	engage := func(t *testing.T, cfg Config) *run {
		r := start(t, cfg)
		r.observe(obs(1), PhaseIdle, "")
		r.propose(kill(1, "rat"), true, "", "kill rat")
		r.observe(obs(2, fighting("a brown rat", 2, 90), progression(990, 10)), PhaseEngaged, "")
		if r.s.Report().GoalReached {
			t.Fatal("goal reported before the level changed")
		}
		return r
	}
	leveled := func(target string, hitPoints int) []func(*Observation) {
		return []func(*Observation){fighting(target, 1, hitPoints), progression(1000, 2000), level(2),
			func(o *Observation) { o.Progression.Fighting, o.Progression.Position = true, "fighting" }}
	}

	t.Run("fights on, then halts when the fight ends", func(t *testing.T) {
		r := engage(t, DefaultConfig())
		r.observe(obs(3, leveled("a brown rat", 80)...), PhaseEngaged, "")
		if got := r.s.Report(); !got.GoalReached || got.HaltReason != "" || got.Kills != 0 {
			t.Fatalf("mid-fight report %+v", got)
		}
		r.propose(Proposal{Seq: 3, Action: ActionWait}, true, "", "")
		r.observe(obs(4, hp(75), level(2), progression(1100, 1900), mobs()), PhaseHalted, ReasonLevelReached)
		if got := r.s.Report(); !got.GoalReached || got.Kills != 1 || got.Fighting {
			t.Fatalf("final report %+v", got)
		}
	})
	t.Run("can still flee at low HP", func(t *testing.T) {
		r := engage(t, DefaultConfig())
		r.observe(obs(3, leveled("a brown rat", 20)...), PhaseEscape, "")
		r.propose(Proposal{Seq: 3, Action: ActionFlee}, true, "", "flee")
		r.observe(obs(4, hp(20), level(2), progression(1000, 2000), room("A Dusty Lane"), mobs()), PhaseHalted, ReasonLevelReached)
		if got := r.s.Report(); got.Escapes != 1 || got.Kills != 0 || !got.GoalReached {
			t.Fatalf("report %+v", got)
		}
	})
	t.Run("never starts another fight", func(t *testing.T) {
		r := engage(t, DefaultConfig())
		r.observe(obs(3, leveled("a brown rat", 80)...), PhaseEngaged, "")
		r.propose(kill(3, "rat"), false, ReasonAlreadyFighting, "")
		r.observe(obs(4, level(2), progression(1100, 1900)), PhaseHalted, ReasonLevelReached)
		r.propose(kill(4, "rat"), false, ReasonHalted, "")
	})
	t.Run("a failed escape is not reported as success", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.MaxFleeAttempts = 1
		r := engage(t, cfg)
		r.observe(obs(3, leveled("a brown rat", 20)...), PhaseEscape, "")
		r.propose(Proposal{Seq: 3, Action: ActionFlee}, true, "", "flee")
		r.observe(obs(4, leveled("a brown rat", 10)...), PhaseHalted, ReasonFleeExhausted)
		if !r.s.Report().GoalReached {
			t.Fatal("goal evidence lost")
		}
	})
	t.Run("death after the goal is still death", func(t *testing.T) {
		r := engage(t, DefaultConfig())
		r.observe(obs(3, leveled("a brown rat", 80)...), PhaseEngaged, "")
		r.observe(obs(4, hp(0), level(2), position("dead")), PhaseHalted, ReasonCharacterDead)
	})
}
