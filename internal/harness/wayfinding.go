package harness

import "slices"

// RouteStep describes remembered travel or a tentative match between a
// visible exit sign and a previously visited room. Neither proves arrival.
type RouteStep struct {
	Direction   string `json:"direction"`
	Destination string `json:"destination"`
	Tentative   bool   `json:"tentative"`
}

// route has no access to the verifier's target. Only a unique, previously
// visited label may be a destination. Never assume opposite exits connect.
func (m *travelMap) route(start, goal string) []RouteStep {
	if goal == "" || m.Rooms[start] == nil {
		return nil
	}
	names := map[string]string{}
	for id, r := range m.Rooms {
		if _, dup := names[r.Name]; dup {
			names[r.Name] = ""
		} else {
			names[r.Name] = id
		}
	}
	target := names[goal]
	if target == "" || target == start {
		return nil
	}
	// Prefer a known walk even when sign matching offers a shortcut.
	for _, allowSigns := range []bool{false, true} {
		type hop struct {
			id   string
			path []RouteStep
		}
		queue := []hop{{id: start}}
		seen := map[string]bool{start: true}
		for len(queue) > 0 {
			h := queue[0]
			queue = queue[1:]
			if len(h.path) >= 16 {
				continue
			}
			r := m.Rooms[h.id]
			for _, dir := range r.Visible {
				e, sign := r.Edges[dir], r.Signs[dir]
				to := e.To
				tentative := false
				if to == "" && allowSigns && sign != "" && e.Attempts == 0 {
					to = names[sign]
					tentative = true
				}
				dest := m.Rooms[to]
				if dest == nil || seen[to] || sign != "" && sign != dest.Name {
					continue
				}
				seen[to] = true
				path := append(slices.Clone(h.path), RouteStep{Direction: dir, Destination: dest.Name, Tentative: tentative})
				if to == target {
					return path
				}
				queue = append(queue, hop{to, path})
			}
		}
	}
	return nil
}
