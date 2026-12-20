package harness

import (
	"slices"
	"strings"
)

// MementoView is the policy's local map. Only names and directions observed
// from this character’s selected objectives leave the graph. No target or world data is consulted.
type MementoView struct {
	Minor   int          `json:"minor,omitempty"`
	Route   []RouteStep  `json:"return_route,omitempty"`
	Version int          `json:"version"`
	Places  int          `json:"places_seen"`
	Visits  int          `json:"visits_here"`
	Cycle   int          `json:"repeated_cycle_length,omitempty"`
	Exits   []ExitMemory `json:"exits"`
	// A previously observed path to another room with an untried exit.
	Frontier []string `json:"known_path_to_other_untried_exits,omitempty"`
}
type ExitMemory struct {
	Direction   string `json:"direction"`
	Attempts    int    `json:"confirmed_attempts"`
	Stayed      int    `json:"stayed,omitempty"`
	Destination string `json:"last_destination,omitempty"`
}

// Persisted inside the objective transaction. IDs are private graph keys.
type travelMap struct {
	Rooms map[string]*mappedRoom `json:"rooms"`
	Trail []string               `json:"trail"`
}
type mappedRoom struct {
	Name    string
	Visits  int
	Visible []string
	Signs   map[string]string `json:"signs,omitempty"`
	Edges   map[string]travelEdge
}
type travelEdge struct {
	Attempts, Stayed int
	To               string
}

const maxCycle = 6

// observe runs once per accepted observation. A reservation alone proves
// neither movement nor an attempted exit. Never synthesize the reverse edge.
func (m *travelMap) observe(obs NavObservation, p *ObjectiveIntent) *MementoView {
	if obs.RoomID == "" {
		m.Trail = nil
		return nil
	}
	if m.Rooms == nil {
		m.Rooms = make(map[string]*mappedRoom)
	}
	id := obs.RoomID
	r := m.Rooms[id]
	if r == nil {
		if len(m.Rooms) >= MaxObjectiveSteps+1 {
			m.Trail = nil
			return nil
		}
		r = &mappedRoom{Edges: make(map[string]travelEdge)}
		m.Rooms[id] = r
	}
	r.Name = obs.RoomName
	r.Visible = nil
	r.Signs = make(map[string]string)
	for _, x := range obs.Exits {
		r.Visible = append(r.Visible, x.Direction)
		if x.Name != "" {
			r.Signs[x.Direction] = x.Name
		}
	}
	prev := ""
	if n := len(m.Trail); n > 0 {
		prev = m.Trail[n-1]
	}
	if prev != id {
		r.Visits++
	}
	if !obs.TransientFailure && p != nil && p.Status == IntentSent && prev != "" && p.FromRoomID == prev {
		from := m.Rooms[prev]
		dir := strings.TrimPrefix(p.Command, NavMovePrefix)
		e := from.Edges[dir]
		e.Attempts++
		e.To = id
		if id == prev {
			e.Stayed++
			e.To = ""
		}
		from.Edges[dir] = e
	} else if p != nil || prev != id {
		m.Trail = nil
	}
	if len(m.Trail) == 0 || prev != id {
		m.Trail = append(m.Trail, id)
	}
	if len(m.Trail) > 2*maxCycle+1 {
		m.Trail = m.Trail[1:]
	}
	v := &MementoView{Version: 2, Places: len(m.Rooms), Visits: r.Visits, Exits: []ExitMemory{}}
	for _, d := range r.Visible {
		e := r.Edges[d]
		x := ExitMemory{Direction: d, Attempts: e.Attempts, Stayed: e.Stayed}
		if dest := m.Rooms[e.To]; dest != nil {
			x.Destination = dest.Name
		}
		v.Exits = append(v.Exits, x)
	}
	for k := 2; k <= maxCycle; k++ {
		n := len(m.Trail)
		if n >= 2*k+1 && slices.Equal(m.Trail[n-2*k-1:n-k], m.Trail[n-k-1:]) {
			v.Cycle = k
			break
		}
	}
	v.Frontier = m.frontier(id)
	return v
}

// Breadth first in observed exit order. Only traverse last-known successful
// edges that were still visible on the last visit. The route is fallible.
func (m *travelMap) frontier(start string) []string {
	type hop struct {
		id   string
		path []string
	}
	q := []hop{{id: start}}
	seen := map[string]bool{start: true}
	for len(q) > 0 {
		h := q[0]
		q = q[1:]
		r := m.Rooms[h.id]
		for _, d := range r.Visible {
			e := r.Edges[d]
			if h.id != start && e.Attempts == 0 {
				return h.path
			}
			if e.To != "" && !seen[e.To] && len(h.path) < 8 {
				seen[e.To] = true
				q = append(q, hop{e.To, append(slices.Clone(h.path), d)})
			}
		}
	}
	return nil
}
