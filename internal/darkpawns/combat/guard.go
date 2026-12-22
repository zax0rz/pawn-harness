package combat

import "strings"

// Guard evaluates one proposal against the current state. It is the only way
// a game command leaves the pilot, and it approves at most one command per
// accepted observation. Every rule below denies by default.
func Guard(s State, p Proposal) (State, Effect) {
	eff := Effect{Kind: EffectProposal, Action: p.Action, Phase: s.Phase}
	switch {
	case !s.valid:
		eff.Reason = ReasonInvalidConfig
		return s, eff
	case s.Phase == PhaseHalted:
		eff.Reason, eff.Halt = ReasonHalted, s.HaltReason
		return s, eff
	case !s.ready:
		eff.Reason = ReasonObservationRejected
		if s.LastSeq == 0 {
			eff.Reason = ReasonNoObservation
		}
		return s, eff
	case p.Seq != s.LastSeq:
		// The observation moved on after the policy decided.
		eff.Reason = ReasonStaleProposal
		return s, eff
	case !validProposal(p):
		eff.Reason = ReasonInvalidProposal
		return s, eff
	}

	if p.Action == ActionWait {
		if s.Phase == PhaseEscape {
			eff.Reason = s.escapeHold()
			return s, eff
		}
		eff.Accepted = true
		return s, eff
	}
	if s.approvedSeq == s.LastSeq {
		eff.Reason = ReasonDuplicateCommand
		return s, eff
	}

	// Evaluate on a copy so a hold or a budget halt leaves the state untouched.
	next, reason, cmd := s.command(p)
	if reason != "" {
		eff.Reason = reason
		return s, eff
	}
	if s.Commands >= s.cfg.maxCommands {
		return s.halt(ReasonBudgetExhausted, eff, false)
	}
	s = next
	s.Commands++
	s.approvedSeq = s.LastSeq
	eff.Accepted, eff.Command, eff.Phase = true, cmd, s.Phase
	return s, eff
}

func validProposal(p Proposal) bool {
	switch p.Action {
	case ActionKill:
		return p.Target != ""
	case ActionFlee, ActionRest, ActionStand, ActionWait:
		return p.Target == ""
	}
	return false
}

func (s State) escapeHold() string {
	if s.lowHP() {
		return ReasonLowHPFleeRequired
	}
	return ReasonFleeRequired
}

// command applies the per-phase rules and returns a hold reason or the exact
// command to approve.
func (s State) command(p Proposal) (State, string, string) {
	switch s.Phase {
	case PhaseIdle:
		switch p.Action {
		case ActionKill:
			return s.kill(p.Target)
		case ActionFlee:
			return s, ReasonFleeNotRequired, ""
		}
	case PhasePending:
		return s, ReasonPending, ""
	case PhaseEngaged:
		switch p.Action {
		case ActionKill:
			return s, ReasonAlreadyFighting, ""
		case ActionFlee:
			if !s.cfg.allowEarlyFlee {
				return s, ReasonFleeNotRequired, ""
			}
			s.EarlyFlees++
			s = s.toEscape()
			return s.flee()
		}
		return s, ReasonFighting, ""
	case PhaseEscape:
		if p.Action != ActionFlee {
			return s, s.escapeHold(), ""
		}
		return s.flee()
	case PhaseRecover:
		switch p.Action {
		case ActionKill:
			if s.recovered() {
				return s, ReasonPostureNotStanding, ""
			}
			if s.tired() {
				return s, ReasonTooExhausted, ""
			}
			return s, ReasonRecovering, ""
		case ActionFlee:
			return s, ReasonFleeNotRequired, ""
		case ActionRest:
			if s.recovered() {
				return s, ReasonUnnecessaryAction, ""
			}
			if s.view.position == "resting" {
				return s, ReasonAlreadyResting, ""
			}
			return s, "", "rest"
		case ActionStand:
			if !s.recovered() {
				return s, ReasonRecovering, ""
			}
			if s.view.position == "standing" {
				return s, ReasonUnnecessaryAction, ""
			}
			return s, "", "stand"
		}
	}
	return s, ReasonUnnecessaryAction, ""
}

// flee records one approved flee. MaxFleeAttempts is enforced by the
// observation rule: the snapshot that shows the last approved flee failed
// halts the pilot, so the count never exceeds the maximum here.
func (s State) flee() (State, string, string) {
	s.FleeAttempts++
	s.fleeOutstanding = true
	s.roomAtFlee = s.view.room
	return s, "", "flee"
}

// kill approves engaging one visible, allow-listed, unoccupied mob while
// standing with a weapon. The command uses only the validated keyword.
func (s State) kill(target string) (State, string, string) {
	t := strings.ToLower(target)
	k, ok := keyword(t)
	if !ok {
		return s, ReasonInvalidProposal, ""
	}
	var mob *Mob
	for i := range s.view.mobs {
		if strings.EqualFold(s.view.mobs[i].Target, t) {
			mob = &s.view.mobs[i]
			break
		}
	}
	if mob == nil {
		return s, ReasonTargetNotVisible, ""
	}
	if !s.cfg.safe[k] || mob.Fighting || mob.Name == "" || strings.EqualFold(mob.Name, "someone") || s.isPlayerName(mob.Name) || s.isPlayerName(k) {
		return s, ReasonUnsafeTarget, ""
	}
	if s.cfg.requireWeapon && !s.view.wielding {
		return s, ReasonMissingWeapon, ""
	}
	if s.view.position != "standing" {
		return s, ReasonPostureNotStanding, ""
	}
	s.Phase = PhasePending
	s.TargetKeyword, s.TargetName = t, mob.Name
	s.pendingObs = 0
	s = s.beginEngagement()
	return s, "", "kill " + t
}

func (s State) isPlayerName(name string) bool {
	for _, p := range s.view.players {
		if strings.EqualFold(p.Name, name) {
			return true
		}
	}
	return false
}
