package combat

import "testing"

func movement(n int) func(*Observation) {
	return func(o *Observation) { o.Vitals.MV = n }
}

// The game refuses a flee without movement points, so a tired character must
// not start a fight it cannot leave.
func TestMovementReserve(t *testing.T) {
	t.Run("tired but healthy rests before fighting", func(t *testing.T) {
		r := start(t, DefaultConfig())
		r.observe(obs(1, movement(19)), PhaseRecover, "")
		r.propose(kill(1, "rat"), false, ReasonTooExhausted, "")
		r.propose(Proposal{Seq: 1, Action: ActionRest}, true, "", "rest")
		r.observe(obs(2, movement(19), position("resting")), PhaseRecover, "")
		r.propose(Proposal{Seq: 2, Action: ActionStand}, false, ReasonRecovering, "")
		r.observe(obs(3, movement(20), position("resting")), PhaseRecover, "")
		r.propose(Proposal{Seq: 3, Action: ActionStand}, true, "", "stand")
		r.observe(obs(4, movement(20)), PhaseIdle, "")
		r.propose(kill(4, "rat"), true, "", "kill rat")
	})
	t.Run("a fight already under way keeps its flee rules", func(t *testing.T) {
		r := start(t, DefaultConfig())
		r.observe(obs(1, movement(20)), PhaseIdle, "")
		r.propose(kill(1, "rat"), true, "", "kill rat")
		r.observe(obs(2, fighting("a brown rat", 2, 90), movement(0)), PhaseEngaged, "")
		r.observe(obs(3, fighting("a brown rat", 2, 20), movement(0)), PhaseEscape, "")
		r.propose(Proposal{Seq: 3, Action: ActionFlee}, true, "", "flee")
	})
	t.Run("zero disables the reserve", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.MinMovement = 0
		r := start(t, cfg)
		r.observe(obs(1, movement(0)), PhaseIdle, "")
		r.propose(kill(1, "rat"), true, "", "kill rat")
	})
	t.Run("negative is invalid", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.SafeTargets, cfg.MinMovement = []string{"rat"}, -1
		if _, err := New(cfg); err == nil {
			t.Fatal("accepted a negative reserve")
		}
	})
}
