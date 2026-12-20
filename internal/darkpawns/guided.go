package darkpawns

import (
	"slices"
	"strings"

	"github.com/zax0rz/pawn-harness/internal/harness"
)

// IsTravel reports whether the phase moves toward a destination. Actions at a
// destination (purchase, refill, wait) are not travel.
func (p ErrandPhase) IsTravel() bool {
	switch p {
	case Explore, ReturnHome, SeekWater:
		return true
	}
	return false
}

// GuideTravel is an opt-in helper for callers that build model prompts from a
// NavPolicyView. For travel phases it keeps the directive's goal sentence and
// replaces the rest, which may conflict, with harness.Guide's instruction. It
// returns the Guidance so the caller can log it and annotate the cued option
// with Guidance.CueFor. The phase itself is unchanged. Non-travel phases return
// the directive unchanged, a zero Guidance and false. A stale route or a
// recovery cue therefore never replaces a purchase, refill or wait action.
// Options are never filtered.
func GuideTravel(d Directive, v harness.NavPolicyView) (Directive, harness.Guidance, bool) {
	if !d.Phase.IsTravel() {
		return d, harness.Guidance{}, false
	}
	g := harness.Guide(v)
	if d.Phase == ReturnHome && g.Mode == harness.GuidanceExplore {
		g.Instruction = "Retrace your successful moves toward current_leg using the observed map, history and visible exits. Skip failed moves. Do not assume exits are reversible."
		if hint := observedBacktrack(v); hint != "" {
			g.Instruction += " The observed walk offers a guarded single reverse back toward the origin: move " + hint + " (unverified unless confirmed by landing; do not treat it as a confirmed reciprocal edge)."
		} else if dir := homewardExit(v); dir != "" {
			g.Instruction += " The visible exit back along your trail suggests move " + dir + "."
		}
		g.Instruction += " Choose one offered option."
	}
	return Directive{Phase: d.Phase, Instruction: travelGoal(d.Instruction) + " " + g.Instruction}, g, true
}

// travelGoal is the first sentence of a travel instruction, which states the
// destination without prescribing how to move.
func travelGoal(instruction string) string {
	if i := strings.Index(instruction, ". "); i >= 0 {
		return instruction[:i+1]
	}
	return instruction
}

// observedBacktrack validates a tentative single reverse from the persisted
// observed-origin walk against the current view. Confirmed navigation still
// comes exclusively from harness.Guide.
func observedBacktrack(v harness.NavPolicyView) string {
	if v.Memento == nil || v.Memento.Backtrack == nil || v.Memento.Backtrack.Confirmed {
		return ""
	}
	hint := v.Memento.Backtrack
	home, here := v.CurrentLeg, v.Observation.RoomName
	if home == "" || here == "" || home == here || v.Observation.LastFailure != "" {
		return ""
	}
	if _, ok := canonicalDirection(hint.Direction); !ok || !slices.Contains(v.Options, harness.NavMovePrefix+hint.Direction) {
		return ""
	}
	matches := 0
	for _, x := range v.Observation.Exits {
		if x.Direction != hint.Direction {
			continue
		}
		if x.Name != "" && x.Name != hint.Destination {
			return ""
		}
		matches++
	}
	if matches != 1 {
		return ""
	}
	return hint.Direction
}

// homewardExit follows a loop-erased trail starting at home. Use a visible
// sign for the preceding room, never an inferred opposite compass direction.
// Names can collide, so this is never promoted to a confirmed map cue.
func homewardExit(v harness.NavPolicyView) string {
	home, here := v.CurrentLeg, v.Observation.RoomName
	if home == "" || here == "" || home == here {
		return ""
	}
	var trail []string
	for _, m := range v.History {
		if m.Outcome == harness.MoveOutcomeStayed {
			continue
		}
		if m.Outcome != harness.MoveOutcomeMoved || m.FromName == "" || m.ToName == "" || m.FromName == m.ToName {
			return ""
		}
		if m.FromName == home {
			trail = []string{home}
		}
		if len(trail) == 0 {
			continue
		}
		if trail[len(trail)-1] != m.FromName {
			return ""
		}
		if i := slices.Index(trail, m.ToName); i >= 0 {
			trail = trail[:i+1]
		} else {
			trail = append(trail, m.ToName)
		}
	}
	if len(trail) < 2 || trail[len(trail)-1] != here {
		return ""
	}
	prev := trail[len(trail)-2]
	dir := ""
	for _, x := range v.Observation.Exits {
		if x.Name != prev {
			continue
		}
		if dir != "" {
			return ""
		}
		dir = x.Direction
	}
	if d, ok := canonicalDirection(dir); !ok || d != dir || !slices.Contains(v.Options, harness.NavMovePrefix+dir) {
		return ""
	}
	for _, x := range v.Observation.Exits {
		if x.Direction == dir && x.Name != prev {
			return ""
		}
	}
	for i := len(v.History) - 1; i >= 0; i-- {
		m := v.History[i]
		if m.FromName == here && m.Direction == dir {
			if m.Outcome != harness.MoveOutcomeMoved || m.ToName != prev {
				return ""
			}
			break
		}
	}
	return dir
}
