package combat

import "testing"

func TestEarlyFlee(t *testing.T) {
	engage := func(t *testing.T, allow bool) *run {
		cfg := DefaultConfig()
		cfg.AllowEarlyFlee = allow
		r := start(t, cfg)
		r.observe(obs(1), PhaseIdle, "")
		r.propose(kill(1, "rat"), true, "", "kill rat")
		r.observe(obs(2, fighting("a brown rat", 2, 60)), PhaseEngaged, "")
		return r
	}
	flee := func(seq uint64) Proposal { return Proposal{Seq: seq, Action: ActionFlee} }

	t.Run("held by default", func(t *testing.T) {
		r := engage(t, false)
		r.propose(flee(2), false, ReasonFleeNotRequired, "")
		if r.s.Phase != PhaseEngaged || r.s.Report().EarlyFlees != 0 {
			t.Fatalf("held flee changed state %+v", r.s.Report())
		}
	})
	t.Run("opt in escapes and recovers", func(t *testing.T) {
		r := engage(t, true)
		r.propose(flee(2), true, "", "flee")
		r.observe(obs(3, hp(60), room("A Dusty Lane")), PhaseRecover, "")
		if got := r.s.Report(); got.EarlyFlees != 1 || got.Escapes != 1 || got.Kills != 0 || !got.RoomChangedAfterFlee {
			t.Fatalf("report %+v", got)
		}
	})
	t.Run("a failed early flee stays committed", func(t *testing.T) {
		r := engage(t, true)
		r.propose(flee(2), true, "", "flee")
		r.observe(obs(3, fighting("a brown rat", 2, 55)), PhaseEscape, "")
		r.propose(Proposal{Seq: 3, Action: ActionWait}, false, ReasonFleeRequired, "")
		r.propose(flee(3), true, "", "flee")
		if got := r.s.Report(); got.EarlyFlees != 1 || got.FleeAttempts != 2 || got.FailedFlees != 1 {
			t.Fatalf("report %+v", got)
		}
	})
	t.Run("a required flee is not counted as early", func(t *testing.T) {
		r := engage(t, true)
		r.observe(obs(3, fighting("a brown rat", 2, 20)), PhaseEscape, "")
		r.propose(flee(3), true, "", "flee")
		if got := r.s.Report(); got.EarlyFlees != 0 || got.FleeAttempts != 1 {
			t.Fatalf("report %+v", got)
		}
	})
}
