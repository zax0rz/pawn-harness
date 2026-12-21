// Package progress is a pure, offline grader for the experience and level
// observations of one mortal character. It answers one question from a
// recorded sequence of player-visible readings: did this character reach the
// target level, and what experience was gained or lost along the way?
//
// It executes nothing, sends nothing, reads no clock and keeps no global
// state. A Grader is fed readings in arrival order; each Observe returns the
// Event it classified and Report summarises everything seen so far.
//
// # Evidence model
//
// A Reading carries only what the character can see: its level, total
// experience, experience remaining to the next level, position and whether it
// is fighting, plus two markers an adapter may set from player-visible text
// (the fight ended, the character died). World identifiers, grading data and
// server internals are never inputs.
//
// The server's experience is a running total that never resets at a level
// change, and "to next level" is the level's threshold minus that total. So
// within one level, exp+tnl is constant: a gain lowers tnl by exactly what it
// raises exp, and a death loss raises tnl by what it lowers exp. A level
// change raises the threshold, so exp keeps rising while tnl jumps up. The
// grader uses that single relation and no experience table.
//
// # Classification
//
//   - The first valid reading of a login is a baseline. Nothing is measured
//     against it.
//   - A reading from another login, or a sequence number at or below the last
//     one, is a new login: the baseline resets and no difference is taken
//     across the boundary. An exact repeat of the current reading is ignored.
//   - An invalid reading (missing level, negative exp or tnl, exp+tnl changed
//     within a level, level fell, or level rose without an exp rise) is
//     rejected. The next valid reading is measured from the last good one and
//     is marked unverified because evidence in between was dropped.
//   - A sequence gap also marks the next transition unverified: the net change
//     between two good readings is real, but its cause is not observable.
//   - A rise in exp is a gain. Its source is combat when the window shows a
//     fight, otherwise other. Across dropped evidence it is unknown.
//   - A fall in exp is a loss. Its source is death when the reading shows the
//     character dead, otherwise unattributed; the grader never guesses a
//     cause it did not see. Zero hit points alone are not death.
//   - A level rise is a level-up. The target is reached only through a
//     verified level-up from a baseline below it.
//
// # Verdicts
//
//   - success: the target level was reached through verified transitions.
//   - failed: not reached, and either a death was observed, or the evidence is
//     complete and shows no positive net experience.
//   - unverified: the evidence cannot decide. Nothing valid was seen, a
//     reading was rejected or dropped before the target, or the target level
//     was only observed, never measured.
//   - incomplete: not reached, the evidence is complete and net experience is
//     positive. The window ended before the outcome.
//
// A verdict describes the evidence window, not the character. A failed
// verdict with no gain can mean the recording stopped early.
package progress

import (
	"strconv"
	"strings"
)

// Verdict is the grader's answer for the evidence seen so far.
type Verdict string

const (
	VerdictSuccess    Verdict = "success"
	VerdictFailed     Verdict = "failed"
	VerdictUnverified Verdict = "unverified"
	VerdictIncomplete Verdict = "incomplete"
)

// Status says how much a single Event can be trusted.
type Status string

const (
	StatusVerified   Status = "verified"
	StatusUnverified Status = "unverified"
	StatusRejected   Status = "rejected"
)

// Kind is what an Event records.
type Kind string

const (
	KindNone     Kind = "none"
	KindBaseline Kind = "baseline"
	KindLogin    Kind = "new_login"
	KindGain     Kind = "gain"
	KindLoss     Kind = "loss"
	KindLevelUp  Kind = "level_up"
	KindRejected Kind = "rejected"
)

// Source attributes an experience change to what the window showed.
type Source string

const (
	SourceCombat       Source = "combat"
	SourceOther        Source = "other"
	SourceDeath        Source = "death"
	SourceUnattributed Source = "unattributed"
	SourceUnknown      Source = "unknown"
)

// Reading is one player-visible progression snapshot.
type Reading struct {
	// Seq is the adapter's arrival sequence. It rises by one per reading
	// within a login; a gap means evidence was dropped and a value at or
	// below the previous one means a new login or replay.
	Seq int64
	// Login is an opaque identity for the connection, from the adapter. A
	// change starts a new baseline. Empty is treated as "same as before".
	Login string
	// Level is the character's level. Below 1 means unknown.
	Level int
	// Exp is total experience and TNL is experience remaining to the next
	// level. Both are as the character sees them.
	Exp int64
	TNL int64
	// Position is the character's position text as sent, e.g. "Standing",
	// "Fighting", "Dead". Case and surrounding space are ignored.
	Position string
	// Fighting is the character's own fighting flag.
	Fighting bool
	// FightEnded and DeathSeen are set by the adapter when player-visible
	// text or slots since the previous reading showed the fight ending or
	// the character dying. They are evidence only; the grader derives
	// nothing else from them.
	FightEnded bool
	DeathSeen  bool
}

// Dead reports whether the reading shows the character dead.
func (r Reading) Dead() bool {
	return r.DeathSeen || strings.EqualFold(strings.TrimSpace(r.Position), "dead")
}

func (r Reading) fighting() bool {
	return r.Fighting || strings.EqualFold(strings.TrimSpace(r.Position), "fighting")
}

// Event is the classification of one reading.
type Event struct {
	Seq    int64
	Kind   Kind
	Status Status
	Source Source
	// XP is the signed experience change of the window. It is 0 for
	// baselines, logins, unchanged readings and rejections.
	XP    int64
	Level int
	// Death is true when this reading is the first in the login to show the
	// character dead.
	Death  bool
	Reason string
}

// Report is the player-visible summary of everything observed.
type Report struct {
	Target      int
	Verdict     Verdict
	Reasons     []string
	Baseline    int // level of the current login's first valid reading, 0 if none
	MaxLevel    int
	Reached     bool // target level seen in a valid reading
	ReachedSeen bool // target level seen, but not through a verified level-up
	Readings    int  // valid readings, including baselines
	Rejected    int
	Transitions int // windows with a measured difference
	Unverified  int // measured windows across dropped evidence
	Gains       int
	Losses      int
	LevelUps    int
	Logins      int
	Deaths      int
	GainXP      int64
	LossXP      int64 // magnitude
	DeathLossXP int64 // magnitude
	OtherLossXP int64 // magnitude, cause not observed
	UnknownXP   int64 // signed, across dropped evidence
	NetXP       int64 // signed sum over measured windows
}

// Grader is the reducer. Create it with New; the zero value grades nothing
// because it has no target.
type Grader struct {
	target int
	prev   Reading
	valid  bool
	gap    bool
	dead   bool
	events []Event
	rep    Report
}

// New returns a Grader for reaching target. A target below 2 can never be
// reached by a level-up, so such evidence is unverified.
func New(target int) *Grader {
	g := &Grader{target: target}
	g.rep.Target = target
	return g
}

// Events returns the classifications so far. The slice must not be modified.
func (g *Grader) Events() []Event { return g.events }

func (g *Grader) emit(e Event) Event {
	g.events = append(g.events, e)
	return e
}

func (g *Grader) reject(r Reading, reason string) Event {
	g.rep.Rejected++
	g.gap = true
	return g.emit(Event{Seq: r.Seq, Kind: KindRejected, Status: StatusRejected, Source: SourceUnknown, Level: r.Level, Reason: reason})
}

// Observe classifies one reading and updates the grader.
func (g *Grader) Observe(r Reading) Event {
	if g.target == 0 {
		return g.reject(r, "no_target")
	}
	if r.Level < 1 {
		return g.reject(r, "level_missing")
	}
	if r.Exp < 0 {
		return g.reject(r, "negative_exp")
	}
	if r.TNL < 0 {
		return g.reject(r, "negative_tnl")
	}

	if !g.valid {
		return g.start(r, false)
	}
	if r.Login != "" && g.prev.Login != "" && r.Login != g.prev.Login {
		return g.start(r, true)
	}
	if r.Seq == g.prev.Seq {
		if r.Level == g.prev.Level && r.Exp == g.prev.Exp && r.TNL == g.prev.TNL {
			return g.emit(Event{Seq: r.Seq, Kind: KindNone, Status: StatusVerified, Reason: "duplicate"})
		}
		return g.reject(r, "contradictory_duplicate")
	}
	if r.Seq < g.prev.Seq {
		return g.start(r, true)
	}

	gap := g.gap || r.Seq > g.prev.Seq+1
	prev := g.prev
	g.prev = r
	g.gap = false
	g.rep.Readings++
	maxBefore := g.rep.MaxLevel
	g.rep.MaxLevel = max(g.rep.MaxLevel, r.Level)

	e := Event{Seq: r.Seq, Level: r.Level}
	if r.Dead() && !g.dead {
		e.Death = true
		g.rep.Deaths++
	}
	g.dead = g.dead || r.Dead()

	switch {
	case r.Level > prev.Level && r.Exp <= prev.Exp:
		return g.drop(e, maxBefore, KindLevelUp, "level_up_without_exp_gain")
	case r.Level < prev.Level:
		return g.drop(e, maxBefore, KindRejected, "level_decrease")
	case r.Level == prev.Level && r.Exp+r.TNL != prev.Exp+prev.TNL:
		return g.drop(e, maxBefore, KindRejected, "inconsistent_tnl")
	case r.Level > prev.Level:
		e.Kind, e.XP = KindLevelUp, r.Exp-prev.Exp
		g.rep.LevelUps++
	case r.Exp > prev.Exp:
		e.Kind, e.XP = KindGain, r.Exp-prev.Exp
	case r.Exp < prev.Exp:
		e.Kind, e.XP = KindLoss, r.Exp-prev.Exp
	default:
		e.Kind, e.Status = KindNone, StatusVerified
		g.rep.Transitions++
		return g.emit(e)
	}
	g.rep.Transitions++

	switch {
	case gap:
		e.Status, e.Source = StatusUnverified, SourceUnknown
		g.rep.Unverified++
		g.rep.UnknownXP += e.XP
	case e.Kind == KindLoss:
		e.Status = StatusVerified
		if r.Dead() {
			e.Source = SourceDeath
		} else {
			e.Source = SourceUnattributed
		}
	default:
		e.Status = StatusVerified
		e.Source = g.windowSource(prev, r)
	}
	g.rep.NetXP += e.XP
	switch {
	case e.XP > 0:
		g.rep.Gains++
		g.rep.GainXP += e.XP
	case e.XP < 0:
		g.rep.Losses++
		g.rep.LossXP -= e.XP
		if e.Source == SourceDeath {
			g.rep.DeathLossXP -= e.XP
		} else {
			g.rep.OtherLossXP -= e.XP
		}
	}
	if e.Kind == KindLevelUp {
		if e.Status == StatusVerified && prev.Level < g.target && r.Level >= g.target {
			g.rep.Reached = true
		} else if r.Level >= g.target {
			g.rep.ReachedSeen = true
		}
	}
	return g.emit(e)
}

// drop rejects a transition whose two ends contradict each other. Neither
// end is trusted for level or experience, and the window after it is marked
// as having dropped evidence.
func (g *Grader) drop(e Event, maxBefore int, kind Kind, reason string) Event {
	g.rep.MaxLevel = maxBefore
	g.gap = true
	g.rep.Rejected++
	e.Kind, e.Status, e.Source, e.Reason = kind, StatusRejected, SourceUnknown, reason
	return g.emit(e)
}

// windowSource attributes a gain to what the window showed. A fight at either
// end, or a reported fight end, is combat evidence; anything else is other.
func (g *Grader) windowSource(prev, r Reading) Source {
	if prev.fighting() || r.fighting() || r.FightEnded {
		return SourceCombat
	}
	return SourceOther
}

// start installs r as the baseline of a login.
func (g *Grader) start(r Reading, newLogin bool) Event {
	g.prev = r
	g.valid = true
	g.gap = false
	g.dead = r.Dead()
	g.rep.Readings++
	g.rep.MaxLevel = max(g.rep.MaxLevel, r.Level)
	e := Event{Seq: r.Seq, Kind: KindBaseline, Status: StatusVerified, Level: r.Level}
	if newLogin {
		e.Kind = KindLogin
		g.rep.Logins++
	}
	if r.Dead() {
		e.Death = true
		g.rep.Deaths++
	}
	if r.Level >= g.target {
		g.rep.ReachedSeen = true
	}
	g.emit(e)
	g.rep.Baseline = r.Level
	return e
}

// Report summarises everything observed so far.
func (g *Grader) Report() Report {
	rep := g.rep
	var reasons []string
	switch {
	case rep.Reached:
		rep.Verdict = VerdictSuccess
		reasons = []string{"level_" + strconv.Itoa(g.target) + "_verified"}
	case rep.ReachedSeen:
		rep.Verdict = VerdictUnverified
		reasons = []string{"level_observed_not_verified"}
	case rep.Readings == 0:
		rep.Verdict = VerdictUnverified
		reasons = []string{"no_valid_reading"}
	case rep.Deaths > 0:
		rep.Verdict = VerdictFailed
		reasons = []string{"death"}
	case rep.Unverified > 0 || rep.Rejected > 0:
		rep.Verdict = VerdictUnverified
		reasons = []string{"dropped_evidence"}
	case rep.Transitions == 0:
		rep.Verdict = VerdictUnverified
		reasons = []string{"insufficient_evidence"}
	case rep.NetXP <= 0:
		rep.Verdict = VerdictFailed
		reasons = []string{"no_positive_net_xp"}
		if rep.NetXP < 0 {
			reasons = append(reasons, "net_loss")
		}
	default:
		rep.Verdict = VerdictIncomplete
		reasons = []string{"target_not_reached"}
	}
	if rep.Deaths > 0 && rep.Reached {
		reasons = append(reasons, "death_after_level")
	}
	rep.Reasons = reasons
	return rep
}
