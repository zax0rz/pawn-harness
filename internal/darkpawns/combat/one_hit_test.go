package combat

import "testing"

// A weak opponent can die to the opening blow. The game then never reports
// fighting, only the experience, so waiting for a fight would wait forever.
func TestOneHitKill(t *testing.T) {
	t.Run("counts the kill and carries on", func(t *testing.T) {
		r := start(t, DefaultConfig())
		r.observe(obs(1), PhaseIdle, "")
		r.propose(kill(1, "rat"), true, "", "kill rat")
		r.observe(obs(2, progression(1000, 900), mobs()), PhaseIdle, "")
		if got := r.s.Report(); got.Kills != 1 || got.UnverifiedEnds != 0 || got.Target != "" {
			t.Fatalf("report %+v", got)
		}
		r.observe(obs(3, progression(1000, 900)), PhaseIdle, "")
		r.propose(kill(3, "rat"), true, "", "kill rat")
	})
	t.Run("recovers first when hurt", func(t *testing.T) {
		r := start(t, DefaultConfig())
		r.observe(obs(1), PhaseIdle, "")
		r.propose(kill(1, "rat"), true, "", "kill rat")
		r.observe(obs(2, hp(50), progression(1000, 900), mobs()), PhaseRecover, "")
	})
	t.Run("halts when it reaches the goal", func(t *testing.T) {
		r := start(t, DefaultConfig())
		r.observe(obs(1), PhaseIdle, "")
		r.propose(kill(1, "rat"), true, "", "kill rat")
		r.observe(obs(2, level(2), progression(1100, 1900), mobs()), PhaseHalted, ReasonLevelReached)
		if got := r.s.Report(); got.Kills != 1 {
			t.Fatalf("report %+v", got)
		}
	})
	t.Run("a missing target without experience is still unconfirmed", func(t *testing.T) {
		r := start(t, DefaultConfig())
		r.observe(obs(1), PhaseIdle, "")
		r.propose(kill(1, "rat"), true, "", "kill rat")
		for seq := uint64(2); seq < 5; seq++ {
			r.observe(obs(seq, mobs()), PhasePending, "")
		}
		r.observe(obs(5, mobs()), PhaseHalted, ReasonEngageUnconfirmed)
		if got := r.s.Report(); got.Kills != 0 {
			t.Fatalf("report %+v", got)
		}
	})
}
