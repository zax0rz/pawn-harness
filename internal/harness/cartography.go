package harness

import (
	"slices"
	"strings"
)

// Survey derives cartography exploration guidance from the observed policy view
// alone. Refusals and non-ambulatory postures take precedence (RECOVER with
// empty Direction). Otherwise, validated untried visible exits yield EXPLORE
// with empty Direction; once local untried exits are exhausted, a validated
// confirmed first hop along Memento's frontier yields NAVIGATE; any remaining
// state yields EXPLORE that explicitly distinguishes having no known frontier
// from being fully mapped. Options are never filtered or modified.
func Survey(v NavPolicyView) Guidance {
	if g, ok := recoveryGuidance(v.Observation); ok {
		return g
	}

	cleanUntried, recoveredUntried, offeredVisible := surveyUntriedExits(v)
	looping := v.Memento != nil && v.Memento.Cycle > 0

	if len(cleanUntried) > 0 {
		return exploreUntriedGuidance(cleanUntried, looping)
	}
	if len(recoveredUntried) > 0 {
		return exploreUntriedGuidance(recoveredUntried, looping)
	}

	if dir, ok := validatedFrontierFirstHop(v); ok {
		if looping {
			return Guidance{
				Mode:        GuidanceNavigate,
				Direction:   dir,
				Instruction: "A recent movement loop was detected and no local untried visible exits remain. Follow the confirmed path toward a known untried frontier: next confirmed hop is " + dir + " (" + NavMovePrefix + dir + "). Choose one offered option.",
			}
		}
		return Guidance{
			Mode:        GuidanceNavigate,
			Direction:   dir,
			Instruction: "No local untried visible exits remain here. Follow the confirmed path toward a known untried frontier: next confirmed hop is " + dir + " (" + NavMovePrefix + dir + "). Choose one offered option.",
		}
	}

	if offeredVisible == 0 {
		return Guidance{
			Mode:        GuidanceExplore,
			Instruction: "No validated offered movement exit is available from here, and no known frontier can be reached; this does not mean coverage is complete. Choose one offered option.",
		}
	}
	if v.Memento == nil {
		return Guidance{
			Mode:        GuidanceExplore,
			Instruction: "No untried visible exits are apparent from recent history and map memory is unavailable, so no frontier path is known; this does not mean coverage is complete. Avoid loops and refused moves. Choose one offered option.",
		}
	}
	if len(v.Memento.Frontier) > 0 {
		if looping {
			return Guidance{
				Mode:        GuidanceExplore,
				Instruction: "A recent movement loop was detected, no local untried visible exits remain, and the remembered frontier path could not be confirmed from current observations; this does not mean coverage is complete. Avoid loops and refused moves. Choose one offered option.",
			}
		}
		return Guidance{
			Mode:        GuidanceExplore,
			Instruction: "No local untried visible exits remain here, and the remembered frontier path could not be confirmed from current observations; this does not mean coverage is complete. Avoid loops and refused moves. Choose one offered option.",
		}
	}
	if looping {
		return Guidance{
			Mode:        GuidanceExplore,
			Instruction: "A recent movement loop was detected, no local untried visible exits remain, and no known frontier is reachable in the observed map. No known frontier does not mean coverage is complete; unexplored areas may remain beyond blocked exits, one-way routes, or map limits. Avoid loops and refused moves. Choose one offered option.",
		}
	}
	return Guidance{
		Mode:        GuidanceExplore,
		Instruction: "No local untried visible exits remain here and no known frontier is reachable in the observed map. No known frontier does not mean coverage is complete; unexplored areas may remain beyond blocked exits, one-way routes, or map limits. Avoid loops and refused moves. Choose one offered option.",
	}
}

func exploreUntriedGuidance(dirs []string, looping bool) Guidance {
	formatted := formatSurveyDirections(dirs)
	if looping {
		if len(dirs) == 1 {
			return Guidance{
				Mode:        GuidanceExplore,
				Instruction: "A recent movement loop was detected. Break the cycle by taking the untried visible exit: " + formatted + ". Avoid repeating tried exits and refused moves. Choose one offered option.",
			}
		}
		return Guidance{
			Mode:        GuidanceExplore,
			Instruction: "A recent movement loop was detected. Break the cycle by choosing an untried visible exit: " + formatted + ". Avoid repeating tried exits and refused moves. Choose one offered option.",
		}
	}
	if len(dirs) == 1 {
		return Guidance{
			Mode:        GuidanceExplore,
			Instruction: "Prefer the untried visible exit: " + formatted + ". Avoid loops and refused moves. Choose one offered option.",
		}
	}
	return Guidance{
		Mode:        GuidanceExplore,
		Instruction: "Prefer an untried visible exit: " + formatted + ". Avoid loops and refused moves. Choose one offered option.",
	}
}

func formatSurveyDirections(dirs []string) string {
	parts := make([]string, len(dirs))
	for i, dir := range dirs {
		parts[i] = dir + " (" + NavMovePrefix + dir + ")"
	}
	return strings.Join(parts, ", ")
}

func surveyUntriedExits(v NavPolicyView) (clean []string, recovered []string, offeredVisible int) {
	visCounts := make(map[string]int, len(v.Observation.Exits))
	for _, ex := range v.Observation.Exits {
		visCounts[ex.Direction]++
	}

	var memByDir map[string]ExitMemory
	var memDup map[string]bool
	hasMemExits := v.Memento != nil && len(v.Memento.Exits) > 0
	if hasMemExits {
		memByDir = make(map[string]ExitMemory, len(v.Memento.Exits))
		memDup = make(map[string]bool)
		for _, ex := range v.Memento.Exits {
			if _, exists := memByDir[ex.Direction]; exists {
				memDup[ex.Direction] = true
			} else {
				memByDir[ex.Direction] = ex
			}
		}
	}

	room := v.Observation.RoomName
	hasRoom := strings.TrimSpace(room) != ""
	canRecoverTransient := v.Memento != nil && surveyVitalsRecovered(v.Observation.Vitals)

	for _, ex := range v.Observation.Exits {
		dir := ex.Direction
		if !isCanonicalDirection(dir) || visCounts[dir] != 1 {
			continue
		}
		if !slices.Contains(v.Options, NavMovePrefix+dir) {
			continue
		}
		offeredVisible++

		if hasMemExits {
			if memDup[dir] {
				continue
			}
			if mem, ok := memByDir[dir]; ok {
				if mem.Attempts != 0 || mem.Stayed != 0 {
					continue
				}
				if hasRoom && historyLastConfirmedIsStayed(v.History, room, dir) {
					if canRecoverTransient {
						recovered = append(recovered, dir)
					}
					continue
				}
				clean = append(clean, dir)
				continue
			}
		}

		if hasRoom && historyHasConfirmedOutcome(v.History, room, dir) {
			continue
		}
		clean = append(clean, dir)
	}
	return clean, recovered, offeredVisible
}

func validatedFrontierFirstHop(v NavPolicyView) (string, bool) {
	room := v.Observation.RoomName
	if strings.TrimSpace(room) == "" {
		return "", false
	}
	if v.Memento == nil || len(v.Memento.Frontier) == 0 {
		return "", false
	}
	for _, step := range v.Memento.Frontier {
		if !isCanonicalDirection(step) {
			return "", false
		}
	}
	dir := v.Memento.Frontier[0]
	if !slices.Contains(v.Options, NavMovePrefix+dir) {
		return "", false
	}
	dest, ok := confirmedExitDestination(v.Memento.Exits, dir)
	if !ok {
		return "", false
	}
	if !visibleExitSupportsHop(v.Observation.Exits, dir, dest) {
		return "", false
	}
	switch historyConflict(v.History, room, dir, dest) {
	case conflictMismatch:
		return "", false
	case conflictStayed:
		if !transientStayRecovered(v, dir, dest) {
			return "", false
		}
	}
	return dir, true
}

func confirmedExitDestination(exits []ExitMemory, dir string) (string, bool) {
	matches := 0
	dest := ""
	for _, ex := range exits {
		if ex.Direction != dir {
			continue
		}
		if ex.Attempts <= 0 || ex.Stayed < 0 || ex.Attempts <= ex.Stayed || strings.TrimSpace(ex.Destination) == "" {
			return "", false
		}
		dest = ex.Destination
		matches++
	}
	if matches != 1 {
		return "", false
	}
	return dest, true
}

func surveyVitalsRecovered(vit *NavVitals) bool {
	return vit != nil && vit.MV >= recoveredMinMV &&
		strings.ToLower(strings.TrimSpace(vit.Position)) == "standing"
}

func historyLastConfirmedIsStayed(history []NavMove, room, dir string) bool {
	for i := len(history) - 1; i >= 0; i-- {
		m := history[i]
		if m.FromName != room || m.Direction != dir {
			continue
		}
		switch m.Outcome {
		case MoveOutcomeStayed:
			return true
		case MoveOutcomeMoved:
			return false
		}
	}
	return false
}

func historyHasConfirmedOutcome(history []NavMove, room, dir string) bool {
	for i := len(history) - 1; i >= 0; i-- {
		m := history[i]
		if m.FromName != room || m.Direction != dir {
			continue
		}
		switch m.Outcome {
		case MoveOutcomeStayed, MoveOutcomeMoved:
			return true
		}
	}
	return false
}
