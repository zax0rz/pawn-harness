package harness

import (
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zax0rz/pawn-harness/internal/mission"
)

const (
	maxMissionLabelBytes = 96
	maxMissionReplyBytes = 600
)

// ingestObservation records one verified mission observation into the scoped
// travelMap. Only a confirmed move intent links two rooms; passive observations,
// teleports and reconnects never synthesize a directed edge.
// resolveLocalRoomKey returns the private map key for an observation. When the
// caller supplies RoomKey (direct adapter or warm seed) it is used directly.
// When RoomKey is blank (sanitized mission.Store requests), a local opaque key
// is derived solely from public room name, exit directions and exit signs.
func (s *missionScopeState) resolveLocalRoomKey(obs mission.Observation) (string, error) {
	if strings.TrimSpace(obs.Room) == "" {
		return "", errors.New("verified observation requires a room name")
	}
	if obs.RoomKey != "" {
		return obs.RoomKey, nil
	}
	s.ensure()
	sig := publicRoomSignature(obs)
	if key, ok := s.PublicSigs[sig]; ok {
		return key, nil
	}
	key := newMissionID("pub")
	s.PublicSigs[sig] = key
	return key, nil
}

func publicRoomSignature(obs mission.Observation) string {
	pairs := make([]string, 0, len(obs.Exits))
	for _, ex := range obs.Exits {
		dir := strings.TrimSpace(ex.Direction)
		if isCanonicalDirection(dir) {
			pairs = append(pairs, dir+":"+cleanMissionLabel(ex.Name))
		}
	}
	slices.Sort(pairs)
	return cleanMissionLabel(obs.Room) + "|" + strings.Join(pairs, ",")
}

func (s *missionScopeState) ingestObservation(
	obs mission.Observation,
	at time.Time,
	intent *ObjectiveIntent,
	_ bool,
	_ MissionPolicyOptions,
) (*MementoView, error) {
	if obs.RoomKey == "" || strings.TrimSpace(obs.Room) == "" {
		return nil, errors.New("verified observation requires room key and name")
	}
	if obs.Skin != "empty" && obs.Skin != "full" {
		return nil, errors.New("observation skin must be empty or full")
	}
	if obs.Gold < 0 || obs.Bread < 0 || obs.Price < 0 {
		return nil, errors.New("observation counts and price must be non-negative")
	}
	s.ensure()
	exits := make([]NavExit, 0, len(obs.Exits))
	for _, ex := range obs.Exits {
		dir := strings.TrimSpace(ex.Direction)
		if !isCanonicalDirection(dir) {
			continue
		}
		exits = append(exits, NavExit{Direction: dir, Name: cleanMissionLabel(ex.Name)})
	}
	navObs := NavObservation{
		Seq:         uint64(max(1, at.UnixNano())),
		RoomID:      obs.RoomKey,
		RoomName:    cleanMissionLabel(obs.Room),
		Exits:       exits,
		LastFailure: "",
	}
	if intent != nil && obs.RoomKey == s.LastRoomKey && isTransientMissionReply(obs.Reply) {
		navObs.TransientFailure = true
	}
	view := s.Map.observeWithIdentity(navObs, intent, true)
	if _, exists := s.PublicSigs[publicRoomSignature(obs)]; !exists {
		s.PublicSigs[publicRoomSignature(obs)] = obs.RoomKey
	}
	s.RoomLastSeen[obs.RoomKey] = at.UTC()
	s.LastRoomKey = obs.RoomKey
	s.LastRoomName = navObs.RoomName
	s.LastObservedAt = at.UTC()
	return view, nil
}

func isTransientMissionReply(reply string) bool {
	r := strings.ToLower(reply)
	return strings.Contains(r, "too tired") ||
		strings.Contains(r, "exhausted") ||
		strings.Contains(r, "no movement") ||
		strings.Contains(r, "cannot move right now")
}

// routeToRoom finds the shortest confirmed directed path between two exact
// private room keys. It never infers reverse edges, requires the exit to remain
// visible on the last visit, checks exit sign consistency, and skips rooms that
// failed the freshness predicate.
func (m *travelMap) routeToRoom(start, target string, roomFresh func(string) bool) []RouteStep {
	if m == nil || start == "" || target == "" || start == target || m.Rooms[start] == nil || m.Rooms[target] == nil {
		return nil
	}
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
		if r == nil {
			continue
		}
		for _, dir := range r.Visible {
			if !isCanonicalDirection(dir) {
				continue
			}
			e, ok := r.Edges[dir]
			if !ok || e.To == "" || e.Attempts <= 0 || e.Stayed < 0 || e.Attempts <= e.Stayed || seen[e.To] {
				continue
			}
			dest := m.Rooms[e.To]
			if dest == nil || (roomFresh != nil && !roomFresh(e.To)) {
				continue
			}
			if sign := r.Signs[dir]; sign != "" && sign != dest.Name {
				continue
			}
			path := append(append([]RouteStep(nil), h.path...), RouteStep{
				Direction:   dir,
				Destination: dest.Name,
				Tentative:   false,
			})
			if e.To == target {
				return path
			}
			seen[e.To] = true
			queue = append(queue, hop{id: e.To, path: path})
		}
	}
	return nil
}

// nearestRoomToAny finds the shortest confirmed directed route from start to
// any reachable room in targets (ordered by BFS distance, then exit order).
func (m *travelMap) nearestRoomToAny(start string, targets []string, roomFresh func(string) bool) ([]RouteStep, string) {
	if len(targets) == 0 || m == nil || m.Rooms[start] == nil {
		return nil, ""
	}
	if len(targets) == 1 {
		return m.routeToRoom(start, targets[0], roomFresh), targets[0]
	}
	want := make(map[string]bool, len(targets))
	for _, id := range targets {
		if id != "" && id != start && m.Rooms[id] != nil && (roomFresh == nil || roomFresh(id)) {
			want[id] = true
		}
	}
	if len(want) == 0 {
		return nil, ""
	}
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
		if r == nil {
			continue
		}
		for _, dir := range r.Visible {
			if !isCanonicalDirection(dir) {
				continue
			}
			e, ok := r.Edges[dir]
			if !ok || e.To == "" || e.Attempts <= 0 || e.Stayed < 0 || e.Attempts <= e.Stayed || seen[e.To] {
				continue
			}
			dest := m.Rooms[e.To]
			if dest == nil || (roomFresh != nil && !roomFresh(e.To)) {
				continue
			}
			if sign := r.Signs[dir]; sign != "" && sign != dest.Name {
				continue
			}
			path := append(append([]RouteStep(nil), h.path...), RouteStep{
				Direction:   dir,
				Destination: dest.Name,
				Tentative:   false,
			})
			if want[e.To] {
				return path, e.To
			}
			seen[e.To] = true
			queue = append(queue, hop{id: e.To, path: path})
		}
	}
	return nil, ""
}

// cleanMissionLabel strips ANSI escapes, control characters and angle brackets
// from untrusted game labels (room names, exit signs) and bounds their size.
func cleanMissionLabel(raw string) string {
	s := stripMissionANSI(raw)
	var b strings.Builder
	b.Grow(min(len(s), maxMissionLabelBytes))
	for _, r := range s {
		if r == '<' || r == '>' || unicode.IsControl(r) || !unicode.IsPrint(r) {
			if r == '\r' || r == '\n' || r == '\t' {
				b.WriteByte(' ')
			}
			continue
		}
		if b.Len()+utf8.RuneLen(r) > maxMissionLabelBytes {
			break
		}
		b.WriteRune(r)
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// sanitizeMissionReply bounds untrusted game reply text, strips ANSI/control
// characters and removes angle brackets so the text cannot close its prompt delimiter.
func sanitizeMissionReply(raw string) string {
	s := stripMissionANSI(raw)
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	var b strings.Builder
	b.Grow(min(len(s), maxMissionReplyBytes))
	for _, r := range s {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || !unicode.IsPrint(r)) {
			continue
		}
		if r == '<' || r == '>' {
			r = ' '
		}
		if b.Len()+utf8.RuneLen(r) > maxMissionReplyBytes {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func stripMissionANSI(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			if i+1 < len(s) && s[i+1] == '[' {
				i += 2
				for i < len(s) && ((s[i] >= '0' && s[i] <= '9') || s[i] == ';' || s[i] == '?') {
					i++
				}
				if i < len(s) && s[i] >= 0x40 && s[i] <= 0x7e {
					i++
				}
				continue
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			i++
			continue
		}
		b.WriteRune(r)
		i += size
	}
	return b.String()
}
