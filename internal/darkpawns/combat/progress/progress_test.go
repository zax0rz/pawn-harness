package progress

import "testing"

// Invented character "Pilot" at level 1 with a synthetic threshold of 1000
// (exp+tnl) and 3000 at level 2. No real capture, account or server is used.
const (
	login = "synthetic-connection-1"
	l1    = 1000
	l2    = 3000
)

func read(seq int64, level int, exp, tnl int64) Reading {
	return Reading{Seq: seq, Login: login, Level: level, Exp: exp, TNL: tnl, Position: "Standing"}
}

func fight(seq int64, exp, tnl int64) Reading {
	r := read(seq, 1, exp, tnl)
	r.Position = "Fighting"
	r.Fighting = true
	return r
}

func graded(t *testing.T, target int, rs ...Reading) (*Grader, Report) {
	t.Helper()
	g := New(target)
	for _, r := range rs {
		g.Observe(r)
	}
	return g, g.Report()
}

func want(t *testing.T, got Report, verdict Verdict, net, loss, deathLoss int64) {
	t.Helper()
	if got.Verdict != verdict {
		t.Fatalf("verdict = %q (%v), want %q", got.Verdict, got.Reasons, verdict)
	}
	if got.NetXP != net {
		t.Errorf("NetXP = %d, want %d", got.NetXP, net)
	}
	if got.LossXP != loss {
		t.Errorf("LossXP = %d, want %d", got.LossXP, loss)
	}
	if got.DeathLossXP != deathLoss {
		t.Errorf("DeathLossXP = %d, want %d", got.DeathLossXP, deathLoss)
	}
}

func TestLevelRolloverIsAGainNeverALoss(t *testing.T) {
	// exp keeps rising across the boundary while tnl jumps from 40 to
	// 2990; that jump must not read as a loss.
	_, rep := graded(t, 2,
		read(1, 1, 900, l1-900),
		fight(2, 950, l1-950),
		read(3, 1, 960, l1-960),
		read(4, 2, 1010, l2-1010),
	)
	want(t, rep, VerdictSuccess, 110, 0, 0)
	if rep.Losses != 0 || rep.Deaths != 0 {
		t.Fatalf("rollover read as a loss: %+v", rep)
	}
}

func TestLevelRolloverCounts(t *testing.T) {
	// The kill that crosses the boundary lands while the fight is still
	// shown, so the level-up window has fight evidence.
	g, rep := graded(t, 2,
		read(1, 1, 900, 100),
		fight(2, 950, 50),
		fight(3, 960, 40),
		read(4, 2, 1010, 2990),
	)
	want(t, rep, VerdictSuccess, 110, 0, 0)
	// The level-up window is also a gain of 50.
	if rep.LevelUps != 1 || rep.Gains != 3 || rep.Losses != 0 || rep.Unverified != 0 {
		t.Fatalf("counts = levelups %d gains %d losses %d unverified %d", rep.LevelUps, rep.Gains, rep.Losses, rep.Unverified)
	}
	if rep.GainXP != 110 || rep.MaxLevel != 2 || !rep.Reached || rep.ReachedSeen {
		t.Fatalf("report = %+v", rep)
	}
	last := g.Events()[len(g.Events())-1]
	if last.Kind != KindLevelUp || last.Status != StatusVerified || last.Source != SourceCombat || last.XP != 50 {
		t.Fatalf("level-up event = %+v", last)
	}
}

func TestTNLJumpWithoutLevelChangeIsRejected(t *testing.T) {
	g, rep := graded(t, 2, read(1, 1, 900, 100), read(2, 1, 900, 3000))
	if rep.Verdict != VerdictUnverified || rep.NetXP != 0 || rep.Rejected != 1 || rep.Reasons[0] != "dropped_evidence" {
		t.Fatalf("report = %+v", rep)
	}
	if e := g.Events()[1]; e.Kind != KindRejected || e.Reason != "inconsistent_tnl" {
		t.Fatalf("event = %+v", e)
	}
}

func TestGainWithWrongTNLIsRejected(t *testing.T) {
	// exp rises 40 but tnl only falls 10: evidence contradicts the total.
	_, rep := graded(t, 2, read(1, 1, 900, 100), read(2, 1, 940, 90))
	if rep.Verdict != VerdictUnverified || rep.NetXP != 0 || rep.Rejected != 1 {
		t.Fatalf("report = %+v", rep)
	}
}

func TestLevelUpWithoutExpGainIsRejected(t *testing.T) {
	g, rep := graded(t, 2, read(1, 1, 900, 100), read(2, 2, 900, 2100))
	// A rejected transition counts for nothing, including its level.
	if rep.Verdict != VerdictUnverified || rep.Reached || rep.ReachedSeen || rep.MaxLevel != 1 || rep.NetXP != 0 {
		t.Fatalf("report = %+v", rep)
	}
	if e := g.Events()[1]; e.Status != StatusRejected || e.Reason != "level_up_without_exp_gain" {
		t.Fatalf("event = %+v", e)
	}
}

func TestLevelDecreaseIsRejected(t *testing.T) {
	g, rep := graded(t, 3, read(1, 2, 3100, 2900), read(2, 1, 3100, 0))
	if rep.Verdict != VerdictUnverified || rep.Rejected != 1 || rep.LevelUps != 0 {
		t.Fatalf("report = %+v", rep)
	}
	if e := g.Events()[1]; e.Reason != "level_decrease" {
		t.Fatalf("event = %+v", e)
	}
}

func TestDroppedEvidenceIsCountedButUnattributed(t *testing.T) {
	// Readings 2 and 3 never arrived. The +40 between 1 and 4 is real;
	// whether it was a kill is not observable.
	g, rep := graded(t, 2,
		fight(1, 900, 100),
		read(4, 1, 940, 60),
		read(5, 1, 940, 60),
	)
	want(t, rep, VerdictUnverified, 40, 0, 0)
	if rep.Unverified != 1 || rep.Gains != 1 || rep.UnknownXP != 40 {
		t.Fatalf("report = %+v", rep)
	}
	e := g.Events()[1]
	if e.Status != StatusUnverified || e.Source != SourceUnknown {
		t.Fatalf("event = %+v", e)
	}
	// The reading after the gap is consecutive again.
	if e := g.Events()[2]; e.Kind != KindNone || e.Status != StatusVerified {
		t.Fatalf("event = %+v", e)
	}
}

func TestRejectedReadingDropsTheWindow(t *testing.T) {
	// A reading with no level is rejected; the gain measured across it
	// cannot be attributed even though the sequence is contiguous.
	g, rep := graded(t, 2,
		fight(1, 900, 100),
		Reading{Seq: 2, Login: login, Exp: 950, TNL: 50},
		read(3, 1, 950, 50),
	)
	if rep.Rejected != 1 || rep.Unverified != 1 || rep.NetXP != 50 || rep.GainXP != 50 {
		t.Fatalf("report = %+v", rep)
	}
	if e := g.Events()[1]; e.Kind != KindRejected || e.Reason != "level_missing" {
		t.Fatalf("event = %+v", e)
	}
	if e := g.Events()[2]; e.Source != SourceUnknown || e.Status != StatusUnverified {
		t.Fatalf("event = %+v", e)
	}
}

func TestContradictoryDuplicateIsRejectedAndExactDuplicateIgnored(t *testing.T) {
	g, rep := graded(t, 2,
		read(1, 1, 900, 100),
		read(1, 1, 900, 100),
		read(1, 1, 950, 50),
		read(2, 1, 950, 50),
	)
	if e := g.Events()[1]; e.Kind != KindNone || e.Reason != "duplicate" {
		t.Fatalf("duplicate event = %+v", e)
	}
	if e := g.Events()[2]; e.Status != StatusRejected || e.Reason != "contradictory_duplicate" {
		t.Fatalf("event = %+v", e)
	}
	if rep.Readings != 2 || rep.Rejected != 1 || rep.Unverified != 1 || rep.NetXP != 50 {
		t.Fatalf("report = %+v", rep)
	}
}

func TestNewLoginResetsBaselineWithoutDelta(t *testing.T) {
	// Another login starts far below the first one's last total. That is
	// not a loss and nothing is measured across the boundary.
	g := New(2)
	g.Observe(read(1, 1, 900, 100))
	g.Observe(read(2, 1, 950, 50))
	other := Reading{Seq: 1, Login: "synthetic-connection-2", Level: 1, Exp: 200, TNL: 800, Position: "Standing"}
	e := g.Observe(other)
	if e.Kind != KindLogin || e.XP != 0 || e.Status != StatusVerified {
		t.Fatalf("login event = %+v", e)
	}
	e = g.Observe(Reading{Seq: 2, Login: "synthetic-connection-2", Level: 1, Exp: 240, TNL: 760, Position: "Standing"})
	if e.Kind != KindGain || e.XP != 40 || e.Source != SourceOther {
		t.Fatalf("gain event = %+v", e)
	}
	rep := g.Report()
	want(t, rep, VerdictIncomplete, 90, 0, 0)
	if rep.Logins != 1 || rep.Losses != 0 || rep.Baseline != 1 {
		t.Fatalf("report = %+v", rep)
	}
}

func TestSequenceResetStartsNewLogin(t *testing.T) {
	g := New(2)
	g.Observe(read(7, 1, 900, 100))
	e := g.Observe(read(1, 1, 100, 900))
	if e.Kind != KindLogin || e.XP != 0 {
		t.Fatalf("event = %+v", e)
	}
	if rep := g.Report(); rep.Losses != 0 || rep.NetXP != 0 || rep.Logins != 1 {
		t.Fatalf("report = %+v", rep)
	}
}

func TestLevelAtLoginIsObservedNotVerified(t *testing.T) {
	// The character already has the level when evidence begins. Nothing
	// was measured, so this is not a success.
	_, rep := graded(t, 2, read(1, 2, 3100, 2900))
	if rep.Verdict != VerdictUnverified || rep.Reasons[0] != "level_observed_not_verified" || rep.Reached || !rep.ReachedSeen {
		t.Fatalf("report = %+v", rep)
	}
}

func TestDeathLossIsAttributedToDeath(t *testing.T) {
	// The server removes one thirty-seventh of total experience on death.
	dead := read(3, 1, 360, 640)
	dead.Position = "Dead"
	g, rep := graded(t, 2, read(1, 1, 370, 630), fight(2, 370, 630), dead)
	want(t, rep, VerdictFailed, -10, 10, 10)
	if rep.Reasons[0] != "death" || rep.Deaths != 1 || rep.OtherLossXP != 0 || rep.Losses != 1 {
		t.Fatalf("report = %+v", rep)
	}
	e := g.Events()[2]
	if e.Kind != KindLoss || e.Source != SourceDeath || e.XP != -10 || !e.Death {
		t.Fatalf("event = %+v", e)
	}
}

func TestDeathSeenMarkerWithLowercasePosition(t *testing.T) {
	dead := read(2, 1, 360, 640)
	dead.Position = " dead "
	g, _ := graded(t, 2, read(1, 1, 370, 630), dead)
	if e := g.Events()[1]; e.Source != SourceDeath || !e.Death {
		t.Fatalf("event = %+v", e)
	}
}

func TestDeathWithoutExperienceIsStillADeath(t *testing.T) {
	// 5/37 rounds to zero lost, but a death is a disproof on its own.
	dead := read(2, 1, 5, 995)
	dead.DeathSeen = true
	g, rep := graded(t, 2, read(1, 1, 5, 995), dead)
	want(t, rep, VerdictFailed, 0, 0, 0)
	if rep.Deaths != 1 || rep.Reasons[0] != "death" {
		t.Fatalf("report = %+v", rep)
	}
	if e := g.Events()[1]; e.Kind != KindNone || !e.Death {
		t.Fatalf("event = %+v", e)
	}
}

func TestLossWithoutDeathEvidenceIsUnattributed(t *testing.T) {
	// Zero hit points alone are not death; the cause of this loss was
	// not seen and must not be guessed.
	g, rep := graded(t, 2, read(1, 1, 370, 630), read(2, 1, 360, 640))
	want(t, rep, VerdictFailed, -10, 10, 0)
	if rep.OtherLossXP != 10 || rep.Deaths != 0 || rep.Reasons[0] != "no_positive_net_xp" {
		t.Fatalf("report = %+v", rep)
	}
	if e := g.Events()[1]; e.Source != SourceUnattributed {
		t.Fatalf("event = %+v", e)
	}
}

func TestGainAfterDeathStillCountsAndDeathStaysFailed(t *testing.T) {
	dead := read(2, 1, 360, 640)
	dead.Position = "Dead"
	_, rep := graded(t, 2, read(1, 1, 370, 630), dead, fight(3, 360, 640), read(4, 1, 410, 590))
	// Net is positive but a death was observed: failed, by the plan's rule.
	want(t, rep, VerdictFailed, 40, 10, 10)
	if rep.Deaths != 1 || rep.Gains != 1 {
		t.Fatalf("report = %+v", rep)
	}
}

func TestSourceAttribution(t *testing.T) {
	cases := []struct {
		name string
		rs   []Reading
		want Source
	}{
		{"fight at start of window", []Reading{fight(1, 900, 100), read(2, 1, 940, 60)}, SourceCombat},
		{"fight at end of window", []Reading{read(1, 1, 900, 100), fight(2, 940, 60)}, SourceCombat},
		{"fight ended marker", []Reading{read(1, 1, 900, 100), Reading{Seq: 2, Login: login, Level: 1, Exp: 940, TNL: 60, FightEnded: true}}, SourceCombat},
		{"position text fighting", []Reading{Reading{Seq: 1, Login: login, Level: 1, Exp: 900, TNL: 100, Position: "Fighting"}, read(2, 1, 940, 60)}, SourceCombat},
		{"no fight evidence", []Reading{read(1, 1, 900, 100), read(2, 1, 940, 60)}, SourceOther},
		{"fight evidence lost with dropped readings", []Reading{fight(1, 900, 100), read(4, 1, 940, 60)}, SourceUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g, rep := graded(t, 2, tc.rs...)
			e := g.Events()[1]
			if e.Source != tc.want || e.XP != 40 {
				t.Fatalf("event = %+v, want source %q", e, tc.want)
			}
			if rep.GainXP != 40 || rep.LossXP != 0 {
				t.Fatalf("report = %+v", rep)
			}
		})
	}
}

func TestNoProgressIsFailedOnCompleteEvidence(t *testing.T) {
	_, rep := graded(t, 2, read(1, 1, 900, 100), fight(2, 900, 100), read(3, 1, 900, 100), read(4, 1, 900, 100))
	want(t, rep, VerdictFailed, 0, 0, 0)
	if rep.Reasons[0] != "no_positive_net_xp" || rep.Transitions != 3 {
		t.Fatalf("report = %+v", rep)
	}
}

func TestOnlyOneReadingIsUnverified(t *testing.T) {
	// One baseline measures nothing: that is missing evidence, not failure.
	_, rep := graded(t, 2, read(1, 1, 900, 100))
	if rep.Verdict != VerdictUnverified || rep.Reasons[0] != "insufficient_evidence" {
		t.Fatalf("report = %+v", rep)
	}
}

func TestNothingValidIsUnverified(t *testing.T) {
	_, rep := graded(t, 2, Reading{Seq: 1, Exp: 10, TNL: 10}, Reading{Seq: 2, Level: 1, Exp: -1, TNL: 1}, Reading{Seq: 3, Level: 1, Exp: 1, TNL: -1})
	if rep.Verdict != VerdictUnverified || rep.Reasons[0] != "no_valid_reading" || rep.Readings != 0 || rep.Rejected != 3 {
		t.Fatalf("report = %+v", rep)
	}
}

func TestZeroGraderRejectsEverything(t *testing.T) {
	var g Grader
	e := g.Observe(read(1, 1, 0, 1000))
	if e.Status != StatusRejected || e.Reason != "no_target" {
		t.Fatalf("event = %+v", e)
	}
	if rep := g.Report(); rep.Verdict != VerdictUnverified || rep.Readings != 0 {
		t.Fatalf("report = %+v", rep)
	}
}

func TestDeathAfterVerifiedLevelIsSuccessWithNote(t *testing.T) {
	dead := read(6, 2, 1010, 2990)
	dead.Position = "Dead"
	_, rep := graded(t, 2, read(1, 1, 900, 100), fight(2, 950, 50), read(3, 1, 960, 40), read(4, 2, 1010, 2990), read(5, 2, 1010, 2990), dead)
	want(t, rep, VerdictSuccess, 110, 0, 0)
	if rep.Deaths != 1 || len(rep.Reasons) != 2 || rep.Reasons[1] != "death_after_level" {
		t.Fatalf("report = %+v", rep)
	}
}

func TestVerdictsAreMonotoneAcrossGraders(t *testing.T) {
	// A grader that has decided does not change its mind on repeats, and
	// two graders fed the same readings agree (no shared state).
	rs := []Reading{read(1, 1, 900, 100), fight(2, 950, 50), read(3, 1, 960, 40), read(4, 2, 1010, 2990)}
	a, ra := graded(t, 2, rs...)
	b, rb := graded(t, 2, rs...)
	if ra.Verdict != rb.Verdict || ra.NetXP != rb.NetXP || len(a.Events()) != len(b.Events()) {
		t.Fatalf("graders disagree: %+v vs %+v", ra, rb)
	}
}
