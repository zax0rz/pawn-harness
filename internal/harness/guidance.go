package harness

import (
	"slices"
	"strings"
)

const (
	GuidanceExplore  = "EXPLORE"
	GuidanceNavigate = "NAVIGATE"
	GuidanceRecover  = "RECOVER"
)

// Guidance summarizes travel posture derived solely from a NavPolicyView.
// Use only during travel phases, never for purchase, wait, or refill decisions.
// Callers retain all offered options and may append a cue to the matching
// option when Mode is GuidanceNavigate.
type Guidance struct {
	Mode        string `json:"mode"`
	Direction   string `json:"direction,omitempty"`
	Instruction string `json:"instruction"`
}

// GuidanceCue is the fixed annotation a caller appends to the description of
// the single offered option that matches a NAVIGATE direction.
const GuidanceCue = "[confirmed next hop toward current_leg]"

// CuedOption returns the offered option that carries the cue: "move
// <Direction>" when Mode is NAVIGATE and that exact option is offered, else "".
// It never adds, removes or reorders options.
func (g Guidance) CuedOption(options []string) string {
	if g.Mode != GuidanceNavigate || g.Direction == "" {
		return ""
	}
	if o := NavMovePrefix + g.Direction; slices.Contains(options, o) {
		return o
	}
	return ""
}

// CueFor returns GuidanceCue for the matching NAVIGATE option and "" for every
// other option, so callers can annotate descriptions without filtering.
func (g Guidance) CueFor(option string) string {
	if g.Mode == GuidanceNavigate && g.Direction != "" && option == NavMovePrefix+g.Direction {
		return GuidanceCue
	}
	return ""
}

// Guide derives travel guidance from the observed policy view alone.
// Refusals and non-ambulatory postures take precedence (RECOVER with empty
// Direction). Otherwise a confirmed contiguous route to CurrentLeg with a
// currently visible, conflict-free first hop yields NAVIGATE; everything else
// yields EXPLORE with empty Direction.
func Guide(v NavPolicyView) Guidance {
	if g, ok := recoveryGuidance(v.Observation); ok {
		return g
	}
	if dir, ok := validatedFirstHop(v); ok {
		return Guidance{
			Mode:        GuidanceNavigate,
			Direction:   dir,
			Instruction: "Follow the confirmed route toward current_leg: next confirmed hop is " + dir + " (move " + dir + "). Choose one offered option.",
		}
	}
	if dir, confirmed, ok := validatedBacktrackHop(v); ok {
		if confirmed {
			return Guidance{
				Mode:        GuidanceNavigate,
				Direction:   dir,
				Instruction: "Follow the confirmed route toward current_leg: next confirmed hop is " + dir + " (move " + dir + "). Choose one offered option.",
			}
		}
		return Guidance{
			Mode: GuidanceExplore,
			Instruction: "No confirmed route to current_leg is available from here. " +
				"An unverified tentative backtrack along your prior walk suggests " + dir + " (move " + dir + "); " +
				"do not assume exits are reversible, verify arrival after moving, and choose one offered option.",
		}
	}
	return Guidance{
		Mode:        GuidanceExplore,
		Instruction: "No confirmed route to current_leg is available from here. Explore untried visible exits toward current_leg, avoid loops, and choose one offered option.",
	}
}

func recoveryGuidance(obs NavPolicyObservation) (Guidance, bool) {
	pos := ""
	if obs.Vitals != nil {
		pos = strings.ToLower(strings.TrimSpace(obs.Vitals.Position))
	}
	if reason := strings.ToLower(strings.TrimSpace(obs.LastFailure)); reason != "" {
		return Guidance{
			Mode:        GuidanceRecover,
			Instruction: refusalRecoveryInstruction(reason, pos),
		}, true
	}
	switch pos {
	case "fighting":
		return Guidance{
			Mode:        GuidanceRecover,
			Instruction: "You are in combat. Do not force travel while fighting; pause or recover safely until combat ends; known routes remain valid.",
		}, true
	case "resting", "sitting", "sleeping":
		return Guidance{
			Mode:        GuidanceRecover,
			Instruction: "Your current posture prevents movement. Stand up when ready, or pause while recovering stamina, before continuing; known routes remain valid.",
		}, true
	case "stunned", "incapacitated", "mortally wounded", "mortally_wounded", "dead":
		return Guidance{
			Mode:        GuidanceRecover,
			Instruction: "Your current condition prevents movement. Pause and recover safely before attempting travel; known routes remain valid.",
		}, true
	}
	return Guidance{}, false
}

func refusalRecoveryInstruction(reason, pos string) string {
	switch reason {
	case "exhausted":
		if pos == "resting" || pos == "sitting" || pos == "sleeping" {
			return "Movement was refused due to exhaustion. Remain resting or pause to recover stamina before standing and continuing; known routes remain valid."
		}
		return "Movement was refused due to exhaustion. Rest or pause to recover stamina before moving again; known routes remain valid."
	case "posture":
		return "Movement was refused due to posture. Stand up or restore a standing posture before moving again; known routes remain valid."
	case "combat":
		return "Movement was refused due to combat. Do not force travel while fighting; pause or recover safely until combat ends; known routes remain valid."
	case "closed":
		return "The last exit was closed or locked. Open or unlock it if available, or choose a different visible exit to look for another route."
	case "blocked":
		return "The last exit was blocked. Avoid repeating that blocked exit and choose a different visible exit or pause to reassess."
	case "no_exit":
		return "There is no passable exit in that direction. Check the currently visible exits and choose a different offered direction."
	case "boat_required":
		return "That passage requires a boat. Avoid repeating it without one and choose an alternate visible exit."
	default:
		return "The last movement attempt was refused. Pause or choose a safe recovery action or alternate visible exit before continuing."
	}
}

func validatedFirstHop(v NavPolicyView) (string, bool) {
	room := v.Observation.RoomName
	leg := v.CurrentLeg
	if strings.TrimSpace(room) == "" || strings.TrimSpace(leg) == "" || room == leg {
		return "", false
	}
	if v.ViewMode == ViewModeItinerary && len(v.Itinerary) > 0 && !itineraryMatchesCurrentLeg(v.Itinerary, leg) {
		return "", false
	}
	if v.Memento == nil || len(v.Memento.Route) == 0 {
		return "", false
	}

	route := v.Memento.Route
	for i, step := range route {
		if step.Tentative || !isCanonicalDirection(step.Direction) || strings.TrimSpace(step.Destination) == "" {
			return "", false
		}
		if i < len(route)-1 && step.Destination == leg {
			return "", false
		}
	}
	if route[len(route)-1].Destination != leg {
		return "", false
	}

	first := route[0]
	dir := first.Direction
	if !visibleExitSupportsHop(v.Observation.Exits, dir, first.Destination) {
		return "", false
	}
	if !slices.Contains(v.Options, NavMovePrefix+dir) {
		return "", false
	}
	if len(v.Memento.Exits) > 0 && !exitMemorySupportsHop(v.Memento.Exits, dir, first.Destination) {
		return "", false
	}
	switch historyConflict(v.History, room, dir, first.Destination) {
	case conflictMismatch:
		return "", false
	case conflictStayed:
		if !transientStayRecovered(v, dir, first.Destination) {
			return "", false
		}
	}
	return dir, true
}

// recoveredMinMV matches the stand threshold of the vitals protocol.
const recoveredMinMV = 8

// transientStayRecovered accepts later recovery evidence for a stay: the map
// still holds the edge with zero recorded stays (Memento records only
// non-transient refusals) and current vitals show a standing character with
// stamina at or above recoveredMinMV. Missing vitals or exit memory fail closed.
func transientStayRecovered(v NavPolicyView, dir, dest string) bool {
	vit := v.Observation.Vitals
	if vit == nil || v.Memento == nil || vit.MV < recoveredMinMV ||
		strings.ToLower(strings.TrimSpace(vit.Position)) != "standing" {
		return false
	}
	matches := 0
	for _, ex := range v.Memento.Exits {
		if ex.Direction != dir {
			continue
		}
		if ex.Stayed != 0 || ex.Attempts <= 0 || ex.Destination != dest {
			return false
		}
		matches++
	}
	return matches == 1
}

// TentativeBacktrack lets a travel adapter phrase the same unverified hint
// as Guide. Never restore a suggestion rejected by recovery or exit evidence.
func TentativeBacktrack(v NavPolicyView) string {
	if _, recoverFirst := recoveryGuidance(v.Observation); recoverFirst {
		return ""
	}
	if _, routed := validatedFirstHop(v); routed {
		return ""
	}
	dir, confirmed, ok := validatedBacktrackHop(v)
	if !ok || confirmed {
		return ""
	}
	return dir
}

func validatedBacktrackHop(v NavPolicyView) (string, bool, bool) {
	room := v.Observation.RoomName
	leg := v.CurrentLeg
	if strings.TrimSpace(room) == "" || strings.TrimSpace(leg) == "" || room == leg {
		return "", false, false
	}
	if v.ViewMode == ViewModeItinerary && len(v.Itinerary) > 0 && !itineraryMatchesCurrentLeg(v.Itinerary, leg) {
		return "", false, false
	}
	if v.Memento == nil || v.Memento.Backtrack == nil {
		return "", false, false
	}
	bt := v.Memento.Backtrack
	dir := bt.Direction
	dest := bt.Destination
	if !isCanonicalDirection(dir) || strings.TrimSpace(dest) == "" {
		return "", false, false
	}
	if !visibleExitSupportsHop(v.Observation.Exits, dir, dest) {
		return "", false, false
	}
	if !slices.Contains(v.Options, NavMovePrefix+dir) {
		return "", false, false
	}
	if bt.Confirmed {
		if len(v.Memento.Exits) > 0 && !exitMemorySupportsHop(v.Memento.Exits, dir, dest) {
			return "", false, false
		}
		switch historyConflict(v.History, room, dir, dest) {
		case conflictMismatch:
			return "", false, false
		case conflictStayed:
			if !transientStayRecovered(v, dir, dest) {
				return "", false, false
			}
		}
		return dir, true, true
	}
	if visibleExitHasAmbiguousSign(v.Observation.Exits, dir, dest) {
		return "", false, false
	}
	if len(v.Memento.Exits) > 0 && !tentativeExitMemoryAllows(v.Memento.Exits, dir, dest) {
		return "", false, false
	}
	untriedHere := len(v.Memento.Exits) > 0 && exitMemoryUntried(v.Memento.Exits, dir)
	switch historyConflict(v.History, room, dir, dest) {
	case conflictMismatch:
		// When private-ID exit memory confirms this direction has zero attempts
		// here, a prior moved entry in name-only history belongs to a different
		// same-named room (matching Survey's untried-exit rule).
		if !untriedHere {
			return "", false, false
		}
	case conflictStayed:
		if !transientStayRecoveredTentative(v, dir, dest) {
			return "", false, false
		}
	}
	return dir, false, true
}

func exitMemoryUntried(exits []ExitMemory, dir string) bool {
	matches := 0
	for _, ex := range exits {
		if ex.Direction != dir {
			continue
		}
		if ex.Attempts != 0 || ex.Stayed != 0 || ex.Destination != "" {
			return false
		}
		matches++
	}
	return matches == 1
}

func tentativeExitMemoryAllows(exits []ExitMemory, dir, dest string) bool {
	matches := 0
	for _, ex := range exits {
		if ex.Direction != dir {
			continue
		}
		matches++
		if ex.Stayed < 0 {
			return false
		}
		if ex.Attempts == 0 {
			if ex.Stayed != 0 || ex.Destination != "" {
				return false
			}
			continue
		}
		if ex.Attempts <= ex.Stayed || ex.Destination != dest {
			return false
		}
	}
	return matches == 1
}

func transientStayRecoveredTentative(v NavPolicyView, dir, dest string) bool {
	vit := v.Observation.Vitals
	if vit == nil || v.Memento == nil || vit.MV < recoveredMinMV ||
		strings.ToLower(strings.TrimSpace(vit.Position)) != "standing" {
		return false
	}
	matches := 0
	for _, ex := range v.Memento.Exits {
		if ex.Direction != dir {
			continue
		}
		if ex.Stayed != 0 {
			return false
		}
		if ex.Attempts == 0 {
			if ex.Destination != "" {
				return false
			}
		} else if ex.Destination != dest {
			return false
		}
		matches++
	}
	return matches == 1
}

func itineraryMatchesCurrentLeg(itinerary []NavLegView, leg string) bool {
	for _, item := range itinerary {
		if !item.Reached {
			return item.Label == leg
		}
	}
	return false
}

func visibleExitSupportsHop(exits []NavExit, dir, dest string) bool {
	matches := 0
	for _, ex := range exits {
		if ex.Direction != dir {
			continue
		}
		if ex.Name != "" && ex.Name != dest {
			return false
		}
		matches++
	}
	return matches == 1
}

func exitMemorySupportsHop(exits []ExitMemory, dir, dest string) bool {
	matches := 0
	for _, ex := range exits {
		if ex.Direction != dir {
			continue
		}
		if ex.Attempts <= 0 || ex.Stayed < 0 || ex.Attempts <= ex.Stayed || ex.Destination != dest {
			return false
		}
		matches++
	}
	return matches == 1
}

const (
	conflictNone = iota
	conflictStayed
	conflictMismatch
)

// historyConflict classifies the most recent history entry from this room on
// the proposed direction: a stay, a move that arrived at a differently named
// room (the map disagrees with observation), or none. Unconfirmed entries are
// skipped. NavPolicyView has no room IDs, so same-named rooms are conflated
// and the check fails closed.
func historyConflict(history []NavMove, room, dir, dest string) int {
	for i := len(history) - 1; i >= 0; i-- {
		m := history[i]
		if m.FromName != room || m.Direction != dir {
			continue
		}
		switch m.Outcome {
		case MoveOutcomeStayed:
			return conflictStayed
		case MoveOutcomeMoved:
			if m.ToName != "" && m.ToName != dest {
				return conflictMismatch
			}
			return conflictNone
		}
	}
	return conflictNone
}

func isCanonicalDirection(dir string) bool {
	switch dir {
	case "north", "south", "east", "west",
		"northeast", "northwest", "southeast", "southwest",
		"up", "down", "in", "out":
		return true
	default:
		return false
	}
}
