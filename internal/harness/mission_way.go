package harness

import (
	"fmt"
	"strings"

	"github.com/zax0rz/pawn-harness/internal/mission"
)

// missionWay is the way the character walked to where it is now, as a player
// would remember it. Room keys decide what happened. They are never shown, and
// the way only shortens where a player could tell: see step.
type missionWay struct {
	RunID string           `json:"run"`
	From  missionWayRoom   `json:"from"`
	Moved bool             `json:"moved,omitempty"` // From is not the start: the character arrived without walking
	Steps []missionWayStep `json:"steps,omitempty"`
	// Walked is the move that led into this room, empty at the start and after
	// arriving without walking.
	Walked string `json:"walked,omitempty"`
}

type missionWayRoom struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

type missionWayStep struct {
	Direction string         `json:"direction"`
	To        missionWayRoom `json:"to"`
}

// walkWay updates the way after an observation. walked is the direction of the
// last move, or empty when the last action was not a move.
func (s *missionScopeState) walkWay(runID, startKey, startName, key, name, walked string) {
	if s.Way == nil || s.Way.RunID != runID {
		s.Way = &missionWay{RunID: runID, From: missionWayRoom{startKey, startName}}
	}
	s.Way.step(missionWayRoom{key, name}, walked)
}

func (w *missionWay) step(at missionWayRoom, walked string) {
	rooms := []missionWayRoom{w.From}
	for _, st := range w.Steps {
		rooms = append(rooms, st.To)
	}
	last := len(rooms) - 1
	if rooms[last].Key == at.Key {
		return
	}
	if walked == "" {
		*w = missionWay{RunID: w.RunID, From: at, Moved: true}
		return
	}
	w.Walked = walked
	// In the dark a player takes a step back to lead where they came from.
	if last > 0 && (rooms[last-1].Key == at.Key || rooms[last-1].Name == mission.DarkRoom || at.Name == mission.DarkRoom) {
		if back, ok := oppositeDirection(w.Steps[last-1].Direction); ok && back == walked {
			w.Steps = w.Steps[:last-1]
			*w.here() = at
			return
		}
	}
	// A room is recognized by its name only when no other room on the way has it.
	known, same := -1, 0
	for i, r := range rooms {
		if r.Name == at.Name {
			same++
		}
		if r.Key == at.Key {
			known = i
		}
	}
	if known >= 0 && same == 1 {
		w.Steps = w.Steps[:known]
		return
	}
	w.Steps = append(w.Steps, missionWayStep{Direction: walked, To: at})
}

func (w *missionWay) here() *missionWayRoom {
	if n := len(w.Steps); n > 0 {
		return &w.Steps[n-1].To
	}
	return &w.From
}

// lightUp names the dark room the character stands in once it can be seen.
func (w *missionWay) lightUp(at missionWayRoom) {
	if w != nil && at.Name != mission.DarkRoom && w.here().Name == mission.DarkRoom {
		*w.here() = at
	}
}

// String tells how the character came.
func (w *missionWay) String() string {
	if w == nil {
		return ""
	}
	if len(w.Steps) == 0 {
		if w.Moved {
			return "You arrived here without walking."
		}
		return "You are in the room where you started."
	}
	dirs := make([]string, len(w.Steps))
	for i, st := range w.Steps {
		dirs[i] = st.Direction
	}
	from := "the room where you started"
	if w.Moved {
		from = w.From.Name + ", where you arrived without walking"
	}
	return "The way you walked here from " + from + ": " + missionLegs(dirs) + "."
}

// cameFrom is the direction the character came from, or empty. A player knows
// this from the last move alone, so it goes by direction, not by room key.
func (w *missionWay) cameFrom() string {
	if w == nil {
		return ""
	}
	back, _ := oppositeDirection(w.Walked)
	return back
}

// back is the same memory turned round. It is empty when there is nothing to
// walk back or a step has no known opposite.
func (w *missionWay) back() string {
	if w == nil || len(w.Steps) == 0 {
		return ""
	}
	dirs := make([]string, 0, len(w.Steps))
	for i := len(w.Steps) - 1; i >= 0; i-- {
		dir, ok := oppositeDirection(w.Steps[i].Direction)
		if !ok {
			return ""
		}
		dirs = append(dirs, dir)
	}
	to := "the room where you started"
	if w.Moved {
		to = w.From.Name
	}
	return "To go back to " + to + ", the way you came: " + missionLegs(dirs) + "."
}

// missionLegs shortens a walk to "north 6, west".
func missionLegs(dirs []string) string {
	var legs []string
	for i := 0; i < len(dirs); {
		j := i
		for j < len(dirs) && dirs[j] == dirs[i] {
			j++
		}
		leg := dirs[i]
		if j-i > 1 {
			leg += fmt.Sprintf(" %d", j-i)
		}
		legs = append(legs, leg)
		i = j
	}
	return strings.Join(legs, ", ")
}
