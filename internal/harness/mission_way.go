package harness

import (
	"fmt"
	"strings"
)

// missionWay is the way the character walked to where it is now, as a player
// would remember it. Room keys decide what happened. They are never shown, and
// the way only shortens where a player could tell: see step.
type missionWay struct {
	RunID string           `json:"run"`
	From  missionWayRoom   `json:"from"`
	Moved bool             `json:"moved,omitempty"` // From is not the start: the character arrived without walking
	Steps []missionWayStep `json:"steps,omitempty"`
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
	if last > 0 && rooms[last-1].Key == at.Key {
		if back, ok := oppositeDirection(w.Steps[last-1].Direction); ok && back == walked {
			w.Steps = w.Steps[:last-1]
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

// String tells how the character came. It never says which way to go.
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
	var legs []string
	for i := 0; i < len(w.Steps); {
		j := i
		for j < len(w.Steps) && w.Steps[j].Direction == w.Steps[i].Direction {
			j++
		}
		leg := w.Steps[i].Direction
		if j-i > 1 {
			leg += fmt.Sprintf(" %d", j-i)
		}
		legs = append(legs, leg)
		i = j
	}
	from := "the room where you started"
	if w.Moved {
		from = w.From.Name + ", where you arrived without walking"
	}
	return "The way you walked here from " + from + ": " + strings.Join(legs, ", ") + "."
}
