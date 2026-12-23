package harness

import (
	"slices"
	"strings"
)

// BacktrackHint suggests one next hop back toward the observed origin.
// Confirmed is true only when a confirmed directed route in the observed map
// reaches the observed origin. Confirmed is false for a guarded single
// tentative reverse along the loop-erased prior walk; it never asserts a
// reciprocal edge without travel and never triggers NAVIGATE.
type BacktrackHint struct {
	Direction   string `json:"direction"`
	Destination string `json:"destination"`
	Confirmed   bool   `json:"confirmed"`
}

const maxWalkSteps = MaxObjectiveSteps

type walkStep struct {
	FromID    string `json:"from_id"`
	Direction string `json:"direction"`
	ToID      string `json:"to_id"`
}

// originWalk tracks a separate bounded loop-erased confirmed walk from the
// observed origin using private room IDs, independent of fresh history and
// cycle trail.
type originWalk struct {
	OriginID string     `json:"origin_id"`
	Steps    []walkStep `json:"steps,omitempty"`
	Lost     bool       `json:"lost,omitempty"`
}

func cloneOriginWalk(w *originWalk) *originWalk {
	if w == nil {
		return nil
	}
	cp := *w
	cp.Steps = slices.Clone(w.Steps)
	return &cp
}

func (w *originWalk) tipID() string {
	if w == nil {
		return ""
	}
	if len(w.Steps) == 0 {
		return w.OriginID
	}
	return w.Steps[len(w.Steps)-1].ToID
}

func (m *travelMap) markWalkLost() {
	if m.Walk != nil {
		m.Walk.Lost = true
		m.Walk.Steps = nil
	}
}

func (m *travelMap) updateWalk(id, prev string, obs NavObservation, p *ObjectiveIntent, freshMap bool) {
	if m.Walk == nil {
		if freshMap {
			m.Walk = &originWalk{OriginID: id}
		}
		return
	}
	if m.Walk.OriginID == "" {
		m.markWalkLost()
		return
	}
	// Directly observing the observed origin always re-anchors the walk there.
	if id == m.Walk.OriginID {
		m.Walk.Steps = nil
		m.Walk.Lost = false
		return
	}
	if m.Walk.Lost {
		m.Walk.Steps = nil
		return
	}
	tip := m.Walk.tipID()
	if p == nil {
		if id == tip {
			return
		}
		// Unexpected relocation without a sent command (e.g. teleport or login elsewhere).
		m.markWalkLost()
		return
	}
	if p.Status != IntentSent {
		if id == tip && p.FromRoomID == tip {
			return
		}
		m.markWalkLost()
		return
	}
	if obs.TransientFailure {
		if id == tip && p.FromRoomID == tip {
			return
		}
		m.markWalkLost()
		return
	}
	if prev == "" || prev != tip || p.FromRoomID != tip {
		m.markWalkLost()
		return
	}
	if id == tip {
		// Non-transient stay at tip: walk stays anchored at tip, while the edge
		// in m.Rooms already recorded Stayed++ and cleared To.
		return
	}
	dir, isMove := strings.CutPrefix(p.Command, NavMovePrefix)
	if !isMove || !isCanonicalDirection(dir) {
		m.markWalkLost()
		return
	}
	for i, step := range m.Walk.Steps {
		if step.ToID == id {
			m.Walk.Steps = m.Walk.Steps[:i+1]
			return
		}
	}
	if len(m.Walk.Steps) >= maxWalkSteps {
		m.markWalkLost()
		return
	}
	m.Walk.Steps = append(m.Walk.Steps, walkStep{
		FromID:    tip,
		Direction: dir,
		ToID:      id,
	})
}

// backtrack computes an observed-only hint back toward the observed origin when
// goal matches the observed origin's unique name. It never reads verifier IDs,
// never asserts reciprocal edges, prefers confirmed routes over tentative
// reverses, and abstains on refusals, non-ambulatory postures, ambiguity,
// contradictions, lost location, duplicate origin names, and teleports.
func (m *travelMap) backtrack(obs NavObservation, goal string) *BacktrackHint {
	if m == nil || m.Walk == nil {
		return nil
	}
	goal = strings.TrimSpace(goal)
	origin := m.Rooms[m.Walk.OriginID]
	if goal == "" || obs.RoomName == goal || origin == nil || origin.Name != goal {
		return nil
	}
	for id, rm := range m.Rooms {
		if id != m.Walk.OriginID && rm != nil && rm.Name == origin.Name {
			return nil
		}
	}
	return m.backtrackToOrigin(obs)
}

// backtrackToOrigin is backtrack for a caller that knows the origin by its
// private room ID, so other rooms may share the origin's name.
func (m *travelMap) backtrackToOrigin(obs NavObservation) *BacktrackHint {
	if m == nil || m.Walk == nil || m.Walk.OriginID == "" {
		return nil
	}
	if obs.RoomID == "" || strings.TrimSpace(obs.RoomName) == "" || obs.RoomID == m.Walk.OriginID {
		return nil
	}
	if strings.TrimSpace(obs.LastFailure) != "" || isNonAmbulatoryPosition(obs.Vitals) {
		return nil
	}
	if m.Rooms[obs.RoomID] == nil || m.Rooms[m.Walk.OriginID] == nil {
		return nil
	}
	if hint := m.confirmedBacktrack(obs, m.Walk.OriginID); hint != nil {
		return hint
	}
	return m.tentativeBacktrack(obs)
}

func (m *travelMap) confirmedBacktrack(obs NavObservation, originID string) *BacktrackHint {
	start := obs.RoomID
	startVis := visibleExitCounts(obs.Exits)
	type hop struct {
		id        string
		firstDir  string
		firstDest string
		depth     int
	}
	queue := []hop{{id: start}}
	seen := map[string]bool{start: true}
	for len(queue) > 0 {
		h := queue[0]
		queue = queue[1:]
		if h.depth >= maxWalkSteps {
			continue
		}
		r := m.Rooms[h.id]
		if r == nil {
			continue
		}
		var visCounts map[string]int
		if h.id == start {
			visCounts = startVis
		} else {
			visCounts = visibleDirCounts(r.Visible)
		}
		for _, dir := range r.Visible {
			if !isCanonicalDirection(dir) || visCounts[dir] != 1 {
				continue
			}
			e := r.Edges[dir]
			if e.To == "" || e.Attempts <= 0 || e.Stayed < 0 || e.Attempts <= e.Stayed {
				continue
			}
			dest := m.Rooms[e.To]
			if dest == nil || strings.TrimSpace(dest.Name) == "" || seen[e.To] {
				continue
			}
			sign := r.Signs[dir]
			if sign != "" && sign != dest.Name {
				continue
			}
			firstDir, firstDest := h.firstDir, h.firstDest
			if h.depth == 0 {
				if !visibleExitSupportsHop(obs.Exits, dir, dest.Name) {
					continue
				}
				firstDir, firstDest = dir, dest.Name
			}
			if e.To == originID {
				return &BacktrackHint{
					Direction:   firstDir,
					Destination: firstDest,
					Confirmed:   true,
				}
			}
			seen[e.To] = true
			queue = append(queue, hop{
				id:        e.To,
				firstDir:  firstDir,
				firstDest: firstDest,
				depth:     h.depth + 1,
			})
		}
	}
	return nil
}

func (m *travelMap) tentativeBacktrack(obs NavObservation) *BacktrackHint {
	if m.Walk == nil || m.Walk.Lost || len(m.Walk.Steps) == 0 {
		return nil
	}
	last := m.Walk.Steps[len(m.Walk.Steps)-1]
	if last.ToID != obs.RoomID || last.FromID == "" || last.FromID == obs.RoomID {
		return nil
	}
	prevRoom := m.Rooms[last.FromID]
	here := m.Rooms[obs.RoomID]
	if prevRoom == nil || here == nil || strings.TrimSpace(prevRoom.Name) == "" {
		return nil
	}
	fwd, ok := prevRoom.Edges[last.Direction]
	if !ok || fwd.Attempts <= 0 || fwd.To != obs.RoomID {
		return nil
	}
	revDir, ok := oppositeDirection(last.Direction)
	if !ok {
		return nil
	}
	visCounts := visibleExitCounts(obs.Exits)
	// If another currently visible exit already has a confirmed edge to prevRoom,
	// abstain rather than guessing the geometric opposite.
	for _, ex := range obs.Exits {
		if ex.Direction == revDir || !isCanonicalDirection(ex.Direction) || visCounts[ex.Direction] != 1 {
			continue
		}
		if e := here.Edges[ex.Direction]; e.To == last.FromID && e.Attempts > 0 && e.Stayed >= 0 && e.Attempts > e.Stayed {
			return nil
		}
	}
	if visCounts[revDir] != 1 {
		return nil
	}
	var visExit NavExit
	for _, ex := range obs.Exits {
		if ex.Direction == revDir {
			visExit = ex
			break
		}
	}
	if visExit.Name != "" && visExit.Name != prevRoom.Name {
		return nil
	}
	if visExit.Name == "" && visibleExitHasAmbiguousSign(obs.Exits, revDir, prevRoom.Name) {
		return nil
	}
	revEdge := here.Edges[revDir]
	if revEdge.Attempts > 0 || revEdge.Stayed > 0 || revEdge.To != "" {
		if revEdge.To != last.FromID || revEdge.Attempts <= 0 || revEdge.Stayed < 0 || revEdge.Attempts <= revEdge.Stayed {
			return nil
		}
	}
	return &BacktrackHint{
		Direction:   revDir,
		Destination: prevRoom.Name,
		Confirmed:   false,
	}
}

func oppositeDirection(dir string) (string, bool) {
	switch dir {
	case "north":
		return "south", true
	case "south":
		return "north", true
	case "east":
		return "west", true
	case "west":
		return "east", true
	case "northeast":
		return "southwest", true
	case "southwest":
		return "northeast", true
	case "northwest":
		return "southeast", true
	case "southeast":
		return "northwest", true
	case "up":
		return "down", true
	case "down":
		return "up", true
	case "in":
		return "out", true
	case "out":
		return "in", true
	default:
		return "", false
	}
}

func visibleExitCounts(exits []NavExit) map[string]int {
	counts := make(map[string]int, len(exits))
	for _, ex := range exits {
		counts[ex.Direction]++
	}
	return counts
}

func visibleDirCounts(dirs []string) map[string]int {
	counts := make(map[string]int, len(dirs))
	for _, d := range dirs {
		counts[d]++
	}
	return counts
}

func visibleExitHasAmbiguousSign(exits []NavExit, dir, dest string) bool {
	if dest == "" {
		return false
	}
	hasSignOnDir := false
	for _, ex := range exits {
		if ex.Direction == dir {
			hasSignOnDir = ex.Name != ""
			break
		}
	}
	if hasSignOnDir {
		return false
	}
	for _, ex := range exits {
		if ex.Direction != dir && ex.Name == dest {
			return true
		}
	}
	return false
}

func isNonAmbulatoryPosition(v *NavVitals) bool {
	if v == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(v.Position)) {
	case "fighting", "resting", "sitting", "sleeping",
		"stunned", "incapacitated", "mortally wounded", "mortally_wounded", "dead":
		return true
	default:
		return false
	}
}
