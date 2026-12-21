package combat

import "testing"

func TestKeywordAlsoNamesPlayer(t *testing.T) {
	r := start(t, DefaultConfig())
	r.observe(obs(1, mobs(Mob{Name: "a hungry rat", Target: "rat"}), players("Rat")), PhaseIdle, "")
	r.propose(kill(1, "rat"), false, ReasonUnsafeTarget, "")
}

func TestSwitchToAnotherAllowedOpponent(t *testing.T) {
	cfg := DefaultConfig()
	cfg.SafeTargets = []string{"rat", "wolf"}
	r := start(t, cfg)
	r.observe(obs(1), PhaseIdle, "")
	r.propose(kill(1, "rat"), true, "", "kill rat")
	r.observe(obs(2, fighting("a brown rat", 2, 95)), PhaseEngaged, "")
	r.observe(obs(3, fighting("a shaggy wolf", 0, 80), mobs(rat, wolf)), PhaseEscape, "")
}
