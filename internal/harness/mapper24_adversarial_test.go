package harness

// Adversarial contract tests for the Memento 2.4 backtracking hint, written by
// an independent test engineer before any implementation exists.
//
// Contract under test (observed-only mapper, same for both arms):
//   - MementoView gains Backtrack *BacktrackHint `json:"backtrack,omitempty"`;
//     BacktrackHint{Direction, Destination, Confirmed} with lower-case JSON keys.
//   - A separate bounded, loop-erased, confirmed walk from the observed origin
//     that persists through an explicit same-character RecallFrom and does not
//     depend on the per-objective history or on the cycle detector.
//   - The hint prefers a confirmed edge back along the walk. A single guarded
//     tentative reverse (opposite of the direction actually travelled to get
//     here, visible, offered, name-compatible) is allowed but must be flagged
//     unverified. Reciprocal edges are never asserted without travel.
//   - Abstain on ambiguity, refusal, lost location, duplicate names, teleports.
//   - No verifier IDs in hints or policy views. NAVIGATE is confirmed-only.
//     The option menu is never modified.
//
// Everything here is synthetic. Room names, signs and IDs are invented and say
// nothing about any real world. Room IDs carry a "secret-" prefix so any leak
// into a policy view is caught by a substring check.
//
// The hint is read through JSON on purpose: the file compiles against the 2.3
// baseline (where every hint expectation fails at runtime instead of breaking
// the package build) and it pins the wire format the model arm consumes.

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// ---- synthetic world ----------------------------------------------------------

type m24Room struct {
	name  string
	exits []NavExit
	links map[string]string
}

type m24World struct {
	rooms   map[string]*m24Room
	at      string
	seq     uint64
	fail    map[string]string // "roomID|dir" -> lasting refusal reason
	once    map[string]string // "roomID|dir" -> one-shot refusal reason
	pending string
	names   []string // names of rooms actually observed, first seen order
}

func newM24World(rooms map[string]*m24Room, start string) *m24World {
	return &m24World{rooms: rooms, at: start, fail: map[string]string{}, once: map[string]string{}}
}

func (w *m24World) Observe(context.Context) (NavObservation, error) {
	w.seq++
	f := w.pending
	w.pending = ""
	obs := NavObservation{
		Seq:              w.seq,
		RoomID:           w.at,
		LastFailure:      f,
		TransientFailure: f == "exhausted" || f == "posture" || f == "combat",
		Vitals:           &NavVitals{HP: 20, MaxHP: 20, MP: 20, MaxMP: 20, MV: 40, MaxMV: 80, Position: "standing"},
	}
	if r := w.rooms[w.at]; r != nil {
		obs.RoomName = r.name
		obs.Exits = slices.Clone(r.exits)
		if !slices.Contains(w.names, r.name) {
			w.names = append(w.names, r.name)
		}
	}
	return obs, nil
}

func (w *m24World) Send(_ context.Context, cmd string) error {
	dir := strings.TrimPrefix(cmd, NavMovePrefix)
	key := w.at + "|" + dir
	if reason := w.once[key]; reason != "" {
		delete(w.once, key)
		w.pending = reason
		return nil
	}
	if reason := w.fail[key]; reason != "" {
		w.pending = reason
		return nil
	}
	r := w.rooms[w.at]
	if r == nil || r.links[dir] == "" {
		w.pending = "no_exit"
		return nil
	}
	w.at = r.links[dir]
	return nil
}

// teleport moves the character with no command: the next observation shows a
// different room with nothing pending.
func (w *m24World) teleport(id string) { w.at = id }

// ---- driver -------------------------------------------------------------------

type m24Pick struct{ choice string }

func (p *m24Pick) Choose(_ context.Context, _ NavPolicyView) (string, error) { return p.choice, nil }

type m24Run struct {
	t    *testing.T
	svc  *Service
	w    *m24World
	pick *m24Pick
	obj  ObjectiveSnapshot
	n    int
	// home is the observed origin's name. Integration (opus, finish): the 2.4
	// implementation emits the hint only on a leg whose label is the observed
	// origin's name (the return-home leg), so the leg is labelled with it while
	// the verifier target stays a never-reached sentinel id.
	home string
}

func m24Service(t *testing.T) *Service {
	t.Helper()
	svc := NewService(filepath.Join(t.TempDir(), "mapper24.db"))
	t.Cleanup(func() { _ = svc.Close() })
	return svc
}

func m24NewRun(t *testing.T, svc *Service, w *m24World) *m24Run {
	home := ""
	if r := w.rooms[w.at]; r != nil {
		home = r.name
	}
	return &m24Run{t: t, svc: svc, w: w, pick: &m24Pick{}, home: home}
}

// start opens a session and an objective whose single leg is a sentinel that is
// never reached unless a test passes its real target.
func (r *m24Run) start(char, label, recallFrom string) {
	r.t.Helper()
	sess, err := r.svc.SessionStart(context.Background(), SessionStartRequest{RequestID: "sess-" + label, CharacterID: char})
	if err != nil {
		r.t.Fatalf("session start %s: %v", label, err)
	}
	n := 120
	r.obj, err = r.svc.ObjectiveStart(context.Background(), ObjectiveStartRequest{
		SessionID:               sess.SessionID,
		RequestID:               "obj-" + label,
		ExpectedSessionRevision: &sess.Revision,
		Legs:                    []ObjectiveLegSpec{{Label: r.home, Target: LegTarget{RoomID: "secret-never", RoomName: "Sentinel"}}},
		Budget:                  ObjectiveBudgetRequest{MaxSteps: &n, MaxCommands: &n},
		RecallFrom:              recallFrom,
	})
	if err != nil {
		r.t.Fatalf("objective start %s: %v", label, err)
	}
}

// step runs one ObjectiveStep whose policy answer is choice, and returns the
// view the policy was given (the observation taken before the send).
func (r *m24Run) step(choice string) NavPolicyView {
	r.t.Helper()
	r.pick.choice = choice
	res, err := r.svc.ObjectiveStep(context.Background(), r.obj.ObjectiveID, r.w, r.pick, ObjectiveStepOptions{Memento: true, Wayfinding: true, PolicyKind: "mapper24_adversarial"})
	if err != nil {
		r.t.Fatalf("step %d (%s): %v", r.n, choice, err)
	}
	where := fmt.Sprintf("step %d (%s)", r.n, choice)
	r.n++
	want := StepSent
	switch choice {
	case NavOptionHold:
		want = StepHold
	case NavOptionFinish:
		want = StepFinishCompleted
	}
	if res.Outcome != want {
		r.t.Fatalf("%s: outcome %s, want %s", where, res.Outcome, want)
	}
	if res.View == nil {
		r.t.Fatalf("%s: no view", where)
	}
	v := *res.View
	for _, problem := range r.check(v, where) {
		r.t.Errorf("%s", problem)
	}
	return v
}

func m24Places(t *testing.T, v NavPolicyView) int {
	t.Helper()
	if v.Memento == nil {
		return 0
	}
	return v.Memento.Places
}

// ---- hint decoding through JSON ----------------------------------------------

type m24Hint struct {
	direction, destination string
	confirmed              bool
	raw                    map[string]any
}

func m24Backtrack(t *testing.T, v NavPolicyView) *m24Hint {
	t.Helper()
	if v.Memento == nil {
		return nil
	}
	b, err := json.Marshal(v.Memento)
	if err != nil {
		t.Fatalf("marshal memento: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal memento %s: %v", b, err)
	}
	raw, ok := m["backtrack"]
	if !ok || raw == nil {
		return nil
	}
	h, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("backtrack is %T (%v), want an object", raw, raw)
	}
	dir, _ := h["direction"].(string)
	dest, _ := h["destination"].(string)
	conf, _ := h["confirmed"].(bool)
	return &m24Hint{direction: dir, destination: dest, confirmed: conf, raw: h}
}

type m24Want struct {
	dir, dest string
	confirmed bool
}

func (r *m24Run) expectNoHint(v NavPolicyView, where string) {
	r.t.Helper()
	if h := m24Backtrack(r.t, v); h != nil {
		r.t.Errorf("%s: backtrack must abstain, got %v", where, h.raw)
	}
}

func (r *m24Run) expectHint(v NavPolicyView, where string, want m24Want) {
	r.t.Helper()
	h := m24Backtrack(r.t, v)
	if h == nil {
		r.t.Errorf("%s: backtrack hint missing, want direction=%q destination=%q confirmed=%v", where, want.dir, want.dest, want.confirmed)
		return
	}
	if h.direction != want.dir || h.destination != want.dest || h.confirmed != want.confirmed {
		r.t.Errorf("%s: backtrack = %v, want direction=%q destination=%q confirmed=%v", where, h.raw, want.dir, want.dest, want.confirmed)
	}
}

// ---- per-view invariants (menu, leakage, shape, confirmed-only NAVIGATE) -----

var m24TopKeys = []string{"memento", "view_mode", "step", "current_leg", "itinerary", "observation", "history", "options"}

var m24MementoKeys = []string{"minor", "return_route", "version", "places_seen", "visits_here", "repeated_cycle_length", "exits", "known_path_to_other_untried_exits", "backtrack"}

var m24HintKeys = []string{"direction", "destination", "confirmed"}

var m24VerifierKeys = []string{"room_id", "from_room_id", "intent_id", "objective_id", "session_id", "run_id", "request_id", "obs_seq_before", "lease", "token", "driver_lease_until", "last_observation", "pending", "trail", "rooms"}

func m24VerifierKeysIn(node any, path string, found *[]string) {
	switch n := node.(type) {
	case map[string]any:
		for k, val := range n {
			if slices.Contains(m24VerifierKeys, k) {
				*found = append(*found, path+"."+k)
			}
			m24VerifierKeysIn(val, path+"."+k, found)
		}
	case []any:
		for _, val := range n {
			m24VerifierKeysIn(val, path+"[]", found)
		}
	}
}

func m24Canonical(dir string) bool {
	return slices.Contains([]string{"north", "south", "east", "west", "northeast", "northwest", "southeast", "southwest", "up", "down", "in", "out"}, dir)
}

// m24Confirmed mirrors the 2.3 rule for a confirmed exit: exactly one memory
// for the direction, at least one landed attempt, and a named destination.
func m24Confirmed(exits []ExitMemory, dir string) (string, bool) {
	matches, dest := 0, ""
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

// check returns every contract violation it finds in a policy view. It is
// pure so that TestMapper24InvariantCheckersHaveTeeth can prove the checkers
// are not vacuous.
func (r *m24Run) check(v NavPolicyView, where string) []string {
	var problems []string

	// Menu intact: one move per visible exit in order, then finish and hold.
	var want []string
	for _, e := range v.Observation.Exits {
		want = append(want, NavMovePrefix+e.Direction)
	}
	want = append(want, NavOptionFinish, NavOptionHold)
	if !slices.Equal(v.Options, want) {
		problems = append(problems, fmt.Sprintf("%s: menu modified: got %v want %v", where, v.Options, want))
	}

	// No private identifier reaches the policy view, in any key or value.
	raw, err := json.Marshal(v)
	if err != nil {
		return append(problems, fmt.Sprintf("%s: marshal view: %v", where, err))
	}
	if strings.Contains(string(raw), "secret-") {
		problems = append(problems, fmt.Sprintf("%s: view leaks a private room ID: %s", where, raw))
	}
	var top map[string]any
	if err := json.Unmarshal(raw, &top); err != nil {
		return append(problems, fmt.Sprintf("%s: unmarshal view: %v", where, err))
	}
	for k := range top {
		if !slices.Contains(m24TopKeys, k) {
			problems = append(problems, fmt.Sprintf("%s: unexpected top-level view key %q (2.3 API must be unchanged)", where, k))
		}
	}
	if mem, ok := top["memento"].(map[string]any); ok {
		for k := range mem {
			if !slices.Contains(m24MementoKeys, k) {
				problems = append(problems, fmt.Sprintf("%s: unexpected memento key %q (2.3 API plus backtrack only)", where, k))
			}
		}
	}
	var found []string
	m24VerifierKeysIn(top, "view", &found)
	if len(found) > 0 {
		problems = append(problems, fmt.Sprintf("%s: verifier-only fields in policy view: %v", where, found))
	}

	if h := m24Backtrack(r.t, v); h != nil {
		for k := range h.raw {
			if !slices.Contains(m24HintKeys, k) {
				problems = append(problems, fmt.Sprintf("%s: backtrack key %q is outside the contract {direction,destination,confirmed}: %v", where, k, h.raw))
			}
		}
		if !m24Canonical(h.direction) {
			problems = append(problems, fmt.Sprintf("%s: backtrack direction %q is not canonical", where, h.direction))
		}
		if !slices.Contains(v.Options, NavMovePrefix+h.direction) {
			problems = append(problems, fmt.Sprintf("%s: backtrack direction %q is not an offered option", where, h.direction))
		}
		visible := 0
		for _, e := range v.Observation.Exits {
			if e.Direction == h.direction {
				visible++
			}
		}
		if visible != 1 {
			problems = append(problems, fmt.Sprintf("%s: backtrack direction %q visible %d times, want exactly once", where, h.direction, visible))
		}
		if !slices.Contains(r.w.names, h.destination) {
			problems = append(problems, fmt.Sprintf("%s: backtrack destination %q was never observed as a room", where, h.destination))
		}
		if h.confirmed {
			if d, ok := m24Confirmed(v.Memento.Exits, h.direction); !ok || d != h.destination {
				problems = append(problems, fmt.Sprintf("%s: backtrack claims confirmed but no confirmed exit memory %q->%q (exits=%v)", where, h.direction, h.destination, v.Memento.Exits))
			}
		}
	}

	// Confirmed-only NAVIGATE: never along an unverified backtrack.
	if g := Survey(v); g.Mode == GuidanceNavigate {
		if d, ok := m24Confirmed(v.Memento.Exits, g.Direction); !ok {
			problems = append(problems, fmt.Sprintf("%s: NAVIGATE %q without a confirmed exit (exits=%v)", where, g.Direction, v.Memento.Exits))
		} else if h := m24Backtrack(r.t, v); h != nil && h.direction == g.Direction && !h.confirmed {
			problems = append(problems, fmt.Sprintf("%s: NAVIGATE %q follows an unverified backtrack (exit memory says %q)", where, g.Direction, d))
		}
	}
	return problems
}

// ---- worlds -------------------------------------------------------------------

// o: Foyer --north--> l: Landing; Landing: south Foyer, east Nook, north Attic.
func m24BranchWorld() *m24World {
	return newM24World(map[string]*m24Room{
		"secret-o": {name: "Foyer", exits: []NavExit{{Direction: "north", Name: "Landing"}}, links: map[string]string{"north": "secret-l"}},
		"secret-l": {name: "Landing", exits: []NavExit{{Direction: "south", Name: "Foyer"}, {Direction: "east", Name: "Nook"}, {Direction: "north", Name: "Attic"}},
			links: map[string]string{"south": "secret-o", "east": "secret-n", "north": "secret-t"}},
		"secret-n": {name: "Nook", exits: []NavExit{{Direction: "west", Name: "Landing"}}, links: map[string]string{"west": "secret-l"}},
		"secret-t": {name: "Attic", exits: []NavExit{{Direction: "south", Name: "Landing"}}, links: map[string]string{"south": "secret-l"}},
	}, "secret-o")
}

// o: Foyer --east--> a: Landing --east--> b: Den, each with the visible way back.
func m24LineWorld() *m24World {
	return newM24World(map[string]*m24Room{
		"secret-o": {name: "Foyer", exits: []NavExit{{Direction: "east", Name: "Landing"}}, links: map[string]string{"east": "secret-a"}},
		"secret-a": {name: "Landing", exits: []NavExit{{Direction: "west", Name: "Foyer"}, {Direction: "east", Name: "Den"}}, links: map[string]string{"west": "secret-o", "east": "secret-b"}},
		"secret-b": {name: "Den", exits: []NavExit{{Direction: "west", Name: "Landing"}}, links: map[string]string{"west": "secret-a"}},
	}, "secret-o")
}

// ---- tests --------------------------------------------------------------------

// Walk: Foyer -north-> Landing; Landing: south Foyer, east Nook, north Attic.
//
// The walk follows actual travel, erases loops, abstains at the origin, and
// only calls a reverse "confirmed" once that direction has been travelled.
func TestMapper24WalkLoopErasureAndTentativeVsConfirmed(t *testing.T) {
	r := m24NewRun(t, m24Service(t), m24BranchWorld())
	r.start("scout", "walk", "")

	v := r.step("move north") // view at Foyer
	r.expectNoHint(v, "at the observed origin")
	if p := m24Places(t, v); p != 1 {
		t.Errorf("origin places = %d, want 1", p)
	}

	v = r.step("move east") // view at Landing
	r.expectHint(v, "Landing after north", m24Want{"south", "Foyer", false})

	v = r.step("move west") // view at Nook
	r.expectHint(v, "Nook after east", m24Want{"west", "Landing", false})

	v = r.step("move north") // view at Landing again: the Nook loop is erased
	r.expectHint(v, "Landing after the Nook loop", m24Want{"south", "Foyer", false})
	if p := m24Places(t, v); p != 3 {
		t.Errorf("places after loop = %d, want 3", p)
	}

	v = r.step("move south") // view at Attic
	r.expectHint(v, "Attic", m24Want{"south", "Landing", false})

	v = r.step("move south") // view at Landing: still unverified toward Foyer
	r.expectHint(v, "Landing after the Attic loop", m24Want{"south", "Foyer", false})

	v = r.step("hold") // view at Foyer: Landing->Foyer south has now been travelled
	r.expectNoHint(v, "at the origin after returning")
	if p := m24Places(t, v); p != 4 {
		t.Errorf("places after Attic = %d, want 4", p)
	}

	r.step("move north") // view at Foyer, sends north
	v = r.step("hold")   // view at Landing, reached by a real traversal
	r.expectHint(v, "Landing once Landing->Foyer south has been travelled", m24Want{"south", "Foyer", true})
}

// Two distinct rooms share the name "Arch". Identity is the private observed
// ID: they are never merged, the walk keeps both, and an unverified hint whose
// destination name is ambiguous abstains.
func TestMapper24SameNameRoomsKeepSeparateIdentity(t *testing.T) {
	w := newM24World(map[string]*m24Room{
		"secret-o":  {name: "Foyer", exits: []NavExit{{Direction: "north", Name: "Arch"}}, links: map[string]string{"north": "secret-x1"}},
		"secret-x1": {name: "Arch", exits: []NavExit{{Direction: "south", Name: "Foyer"}, {Direction: "east"}}, links: map[string]string{"south": "secret-o", "east": "secret-y"}},
		"secret-y":  {name: "Yard", exits: []NavExit{{Direction: "west", Name: "Arch"}, {Direction: "east"}}, links: map[string]string{"west": "secret-x1", "east": "secret-x2"}},
		"secret-x2": {name: "Arch", exits: []NavExit{{Direction: "west", Name: "Yard"}}, links: map[string]string{"west": "secret-y"}},
	}, "secret-o")
	r := m24NewRun(t, m24Service(t), w)
	r.start("scout", "samename", "")

	r.step("move north") // view at Foyer

	v := r.step("move east") // view at the first Arch
	r.expectHint(v, "first Arch", m24Want{"south", "Foyer", false})
	if p := m24Places(t, v); p != 2 {
		t.Errorf("places at first Arch = %d, want 2", p)
	}

	v = r.step("move east") // view at Yard
	r.expectHint(v, "Yard", m24Want{"west", "Arch", false})

	v = r.step("move west") // view at the second Arch: new identity, known name
	if p := m24Places(t, v); p != 4 {
		t.Errorf("places at second Arch = %d, want 4 (same-name rooms merged?)", p)
	}
	r.expectHint(v, "second Arch must point back to Yard, not to Foyer", m24Want{"west", "Yard", false})

	v = r.step("move west") // view at Yard: two known rooms are named "Arch"
	// Integration decision I2 (opus, finish): the walk is keyed by private ID,
	// so a tentative reverse to the walk predecessor is allowed even when its
	// name is shared with another known room; landing is verified by ID below.
	// Anything other than abstaining, a confirmed hint, or exactly the
	// predecessor reverse is still a failure.
	if h := m24Backtrack(t, v); h != nil && !h.confirmed && (h.direction != "west" || h.destination != "Arch") {
		t.Errorf("Yard: unverified backtrack %v is not the walk predecessor reverse", h.raw)
	}

	v = r.step("hold") // view at the first Arch, by identity
	if p := m24Places(t, v); p != 4 {
		t.Errorf("places at first Arch again = %d, want 4", p)
	}
	r.expectHint(v, "first Arch after returning", m24Want{"south", "Foyer", false})
}

// A tentative reverse goes stale when the exit disappears, is refused, or is
// contradicted by travel. It must never be re-offered as if still valid.
func TestMapper24StaleReverseIsWithdrawn(t *testing.T) {
	// Foyer -north-> Landing; Landing: south "Foyer", east "Den".
	northWorld := func() *m24World {
		w := m24LineWorld()
		w.rooms["secret-o"].exits = []NavExit{{Direction: "north", Name: "Landing"}}
		w.rooms["secret-o"].links = map[string]string{"north": "secret-a"}
		w.rooms["secret-a"].exits = []NavExit{{Direction: "south", Name: "Foyer"}, {Direction: "east", Name: "Den"}}
		w.rooms["secret-a"].links = map[string]string{"south": "secret-o", "east": "secret-b"}
		return w
	}

	t.Run("exit_vanished", func(t *testing.T) {
		w := northWorld()
		r := m24NewRun(t, m24Service(t), w)
		r.start("scout", "vanished", "")
		r.step("move north")
		v := r.step("hold") // view at Landing
		r.expectHint(v, "Landing before the exit changes", m24Want{"south", "Foyer", false})

		w.rooms["secret-a"].exits = []NavExit{{Direction: "east", Name: "Den"}} // south is gone
		v = r.step("hold")
		r.expectNoHint(v, "Landing after the reverse exit vanished")
		if slices.Contains(v.Options, "move south") {
			t.Errorf("menu still offers the vanished exit: %v", v.Options)
		}
	})

	t.Run("hard_refusal", func(t *testing.T) {
		w := northWorld()
		w.fail["secret-a|south"] = "closed"
		r := m24NewRun(t, m24Service(t), w)
		r.start("scout", "refused", "")
		r.step("move north")
		v := r.step("move south") // view at Landing; the world refuses: closed
		r.expectHint(v, "Landing before trying south", m24Want{"south", "Foyer", false})

		v = r.step("hold") // still at Landing, LastFailure=closed
		if v.Observation.LastFailure != "closed" {
			t.Fatalf("expected the closed refusal, got %+v", v.Observation)
		}
		if h := m24Backtrack(t, v); h != nil && h.direction == "south" {
			t.Errorf("Landing: backtrack %v re-offers the refused reverse", h.raw)
		}
		if g := Survey(v); g.Mode == GuidanceNavigate && g.Direction == "south" {
			t.Errorf("Survey NAVIGATEs into the refused reverse: %+v", g)
		}
	})

	t.Run("contradicted_by_travel", func(t *testing.T) {
		w := northWorld()
		// The sign lies: "south" from Landing is labelled Foyer but lands in Den.
		w.rooms["secret-a"].links["south"] = "secret-b"
		w.rooms["secret-b"].exits = []NavExit{{Direction: "north", Name: "Landing"}}
		w.rooms["secret-b"].links = map[string]string{"north": "secret-a"}
		r := m24NewRun(t, m24Service(t), w)
		r.start("scout", "contradict", "")
		r.step("move north")
		v := r.step("move south") // view at Landing
		r.expectHint(v, "Landing with the misleading sign", m24Want{"south", "Foyer", false})

		v = r.step("move north") // view at Den: landed elsewhere, verified by ID
		if v.Observation.RoomName != "Den" {
			t.Fatalf("expected to land in Den, at %q", v.Observation.RoomName)
		}
		if p := m24Places(t, v); p != 3 {
			t.Errorf("places after contradiction = %d, want 3", p)
		}
		if h := m24Backtrack(t, v); h != nil && h.destination == "Foyer" {
			t.Errorf("Den: backtrack %v still claims the contradicted Foyer reverse", h.raw)
		}
		r.expectHint(v, "Den after the landing was verified by ID", m24Want{"north", "Landing", false})

		v = r.step("hold") // view at Landing: back by identity after the Den move
		if h := m24Backtrack(t, v); h != nil {
			t.Errorf("Landing: backtrack %v offered although the only candidate (south) is known to lead elsewhere; must abstain", h.raw)
		}
	})
}

// A transient refusal (exhaustion) says nothing about the exit and must leave
// the walk and its hint intact and still unverified. A real refusal of the
// reverse direction must withdraw it.
func TestMapper24RefusalVsExhaustion(t *testing.T) {
	w := m24LineWorld()
	r := m24NewRun(t, m24Service(t), w)
	r.start("scout", "refusal", "")

	r.step("move east") // view at Foyer
	r.step("move east") // view at Landing
	w.once["secret-b|west"] = "exhausted"
	v := r.step("move west") // view at Den; the world refuses the reverse for exhaustion
	r.expectHint(v, "Den before the exhausted attempt", m24Want{"west", "Landing", false})

	v = r.step("hold") // view at Den, LastFailure=exhausted
	if v.Observation.LastFailure != "exhausted" {
		t.Fatalf("expected the exhaustion refusal, got %+v", v.Observation)
	}
	// Integration decision I3 (opus, finish): the view carrying a refusal is
	// guarded (RECOVER first), so the hint may be withheld there; the next clean
	// observation must restore exactly the same unverified hint, which proves
	// exhaustion did not truncate the walk or invalidate the reverse.
	if h := m24Backtrack(t, v); h != nil && (h.direction != "west" || h.destination != "Landing" || h.confirmed) {
		t.Errorf("Den after exhaustion: backtrack %v changed", h.raw)
	}
	if p := m24Places(t, v); p != 3 {
		t.Errorf("places after exhaustion = %d, want 3", p)
	}
	v = r.step("hold") // clean view at Den after the transient refusal
	r.expectHint(v, "Den after exhaustion cleared", m24Want{"west", "Landing", false})

	w.fail["secret-b|west"] = "closed"
	r.step("move west") // refused: closed
	v = r.step("hold")  // view at Den, LastFailure=closed
	if v.Observation.LastFailure != "closed" {
		t.Fatalf("expected the closed refusal, got %+v", v.Observation)
	}
	if h := m24Backtrack(t, v); h != nil && h.direction == "west" {
		t.Errorf("Den: backtrack %v re-offers the refused reverse", h.raw)
	}
	v = r.step("hold") // clean view at Den after the lasting refusal
	if h := m24Backtrack(t, v); h != nil && h.direction == "west" {
		t.Errorf("Den after the closed refusal cleared: backtrack %v re-offers the refused reverse", h.raw)
	}
}

// The walk and its origin persist through an explicit same-character RecallFrom
// (across a store restart) and do not depend on the fresh objective's history.
func TestMapper24PersistentReturnAcrossRecallWithFreshHistory(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "recall.db")
	svc := NewService(path)
	defer func() { _ = svc.Close() }()

	r := m24NewRun(t, svc, m24LineWorld())
	// Objective one really travels Foyer -> Landing -> Den and finishes there.
	sess, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "sess-one", CharacterID: "scout"})
	if err != nil {
		t.Fatal(err)
	}
	n := 60
	first, err := svc.ObjectiveStart(ctx, ObjectiveStartRequest{
		SessionID: sess.SessionID, RequestID: "obj-one", ExpectedSessionRevision: &sess.Revision,
		Legs:   []ObjectiveLegSpec{{Label: "Den", Target: LegTarget{RoomID: "secret-b", RoomName: "Den"}}},
		Budget: ObjectiveBudgetRequest{MaxSteps: &n, MaxCommands: &n},
	})
	if err != nil {
		t.Fatal(err)
	}
	r.obj = first
	r.step("move east") // view at Foyer
	r.step("move east") // view at Landing
	v := r.step("finish")
	if v.Observation.RoomName != "Den" || len(v.History) != 2 {
		t.Fatalf("objective one did not travel to Den: %+v", v.Observation)
	}

	cur, err := svc.SessionAttach(ctx, SessionAttachRequest{SessionID: sess.SessionID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SessionStop(ctx, SessionControlRequest{SessionID: sess.SessionID, RequestID: "stop-one", ExpectedRevision: &cur.Revision}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}
	svc = NewService(path)
	r.svc = svc

	r.start("scout", "two", first.ObjectiveID)

	v = r.step("hold") // same character, fresh history, still standing in Den
	if len(v.History) != 0 {
		t.Fatalf("fresh objective should start with empty history, got %d entries", len(v.History))
	}
	if p := m24Places(t, v); p != 3 {
		t.Errorf("recalled places = %d, want 3", p)
	}
	r.expectHint(v, "Den after recall with empty history", m24Want{"west", "Landing", false})

	v = r.step("move west") // view at Den again; sends west toward Landing
	r.expectHint(v, "Den before following the recalled reverse", m24Want{"west", "Landing", false})

	v = r.step("move west") // view at Landing after recall
	r.expectHint(v, "Landing after recall: the origin is still Foyer, not Den", m24Want{"west", "Foyer", false})

	v = r.step("hold") // view at Foyer: the persisted origin
	r.expectNoHint(v, "at the persisted origin after recall")

	r.step("move east") // view at Foyer, sends east
	v = r.step("hold")  // view at Landing; Foyer->Landing east travelled in this objective
	r.expectHint(v, "Landing after travelling east from the origin", m24Want{"west", "Foyer", true})
}

// Teleports and lost location break continuity: no reverse is invented from a
// room that is not on the walk, and nothing is asserted while location is lost.
func TestMapper24TeleportAndLostLocationAbstain(t *testing.T) {
	w := m24LineWorld()
	w.rooms["secret-t"] = &m24Room{name: "Well", exits: []NavExit{{Direction: "north", Name: "Spring"}}}
	r := m24NewRun(t, m24Service(t), w)
	r.start("scout", "teleport", "")

	r.step("move east") // view at Foyer
	r.step("move east") // view at Landing
	v := r.step("hold") // view at Den
	r.expectHint(v, "Den before the teleport", m24Want{"west", "Landing", false})

	w.teleport("secret-t")
	v = r.step("hold") // view at Well: never seen, no command was sent
	if v.Observation.RoomName != "Well" {
		t.Fatalf("expected Well, at %q", v.Observation.RoomName)
	}
	if p := m24Places(t, v); p != 4 {
		t.Errorf("places after teleport = %d, want 4", p)
	}
	r.expectNoHint(v, "Well after a teleport: not on the walk")

	w.teleport("secret-o")
	v = r.step("hold") // view at the origin
	r.expectNoHint(v, "origin after a teleport back")

	w.teleport("") // lost location
	v = r.step("hold")
	if h := m24Backtrack(t, v); h != nil {
		t.Errorf("backtrack %v offered while location is lost", h.raw)
	}

	w.teleport("secret-b")
	v = r.step("hold") // view at Den: back on the walk by identity
	if h := m24Backtrack(t, v); h != nil && (h.destination != "Landing" || h.direction != "west") {
		t.Errorf("Den after relocation: backtrack %v is not the way back along the walk", h.raw)
	}
}

// JSON shape of the hint and of the view: lower-case keys, nothing beyond the
// contract, no verifier IDs anywhere.
func TestMapper24BacktrackJSONShapeAndNoVerifierIDs(t *testing.T) {
	r := m24NewRun(t, m24Service(t), m24LineWorld())
	r.start("scout", "shape", "")

	v := r.step("move east") // view at Foyer
	if b, _ := json.Marshal(v.Memento); strings.Contains(string(b), `"backtrack"`) {
		t.Errorf("backtrack present at the origin: %s", b)
	}

	v = r.step("hold") // view at Landing
	h := m24Backtrack(t, v)
	if h == nil {
		b, _ := json.Marshal(v.Memento)
		t.Fatalf("no backtrack at Landing; memento JSON: %s", b)
	}
	for _, k := range []string{"direction", "destination"} {
		if _, ok := h.raw[k]; !ok {
			t.Errorf("backtrack lacks lower-case key %q: %v", k, h.raw)
		}
	}
	for _, k := range []string{"Direction", "Destination", "Confirmed", "room_id", "from", "to", "id"} {
		if _, ok := h.raw[k]; ok {
			t.Errorf("backtrack carries a non-contract key %q: %v", k, h.raw)
		}
	}
	raw, _ := json.Marshal(v)
	for _, s := range []string{"secret-", "scout", "obj-", "sess-"} {
		if strings.Contains(string(raw), s) {
			t.Errorf("policy view contains %q: %s", s, raw)
		}
	}
}

// A long walk stays correct at its head (whatever bound truncates it) and the
// origin is still recognised after returning along it.
func TestMapper24LongWalkBoundedAndReturnsToOrigin(t *testing.T) {
	const n = 14
	rooms := map[string]*m24Room{}
	for i := 0; i < n; i++ {
		rm := &m24Room{name: fmt.Sprintf("Wing %d", i), links: map[string]string{}}
		if i > 0 {
			rm.exits = append(rm.exits, NavExit{Direction: "west", Name: fmt.Sprintf("Wing %d", i-1)})
			rm.links["west"] = fmt.Sprintf("secret-c%d", i-1)
		}
		if i < n-1 {
			rm.exits = append(rm.exits, NavExit{Direction: "east", Name: fmt.Sprintf("Wing %d", i+1)})
			rm.links["east"] = fmt.Sprintf("secret-c%d", i+1)
		}
		rooms[fmt.Sprintf("secret-c%d", i)] = rm
	}
	r := m24NewRun(t, m24Service(t), newM24World(rooms, "secret-c0"))
	r.start("scout", "long", "")

	r.step("move east") // view at Wing 0
	for i := 1; i < n-1; i++ {
		r.step("move east") // views at Wing 1 .. Wing n-2
	}
	v := r.step("hold") // view at Wing n-1
	if v.Observation.RoomName != fmt.Sprintf("Wing %d", n-1) {
		t.Fatalf("expected Wing %d, at %q", n-1, v.Observation.RoomName)
	}
	if p := m24Places(t, v); p != n {
		t.Errorf("places = %d, want %d", p, n)
	}
	if h := m24Backtrack(t, v); h != nil && (h.direction != "west" || h.destination != fmt.Sprintf("Wing %d", n-2)) {
		t.Errorf("head of a long walk: backtrack %v is not the way back to Wing %d", h.raw, n-2)
	}
	for i := n - 1; i >= 1; i-- {
		v = r.step("move west") // view at Wing i
		if h := m24Backtrack(t, v); h != nil && h.destination != fmt.Sprintf("Wing %d", i-1) {
			t.Errorf("Wing %d: backtrack %v does not name Wing %d", i, h.raw, i-1)
		}
	}
	v = r.step("hold") // view at Wing 0
	r.expectNoHint(v, "origin at the end of a long walk")
}

// The per-view invariant checkers must have teeth: each mutation of a valid
// view has to be flagged, and the valid view itself must pass. The views are
// built from JSON, so on a tree without the backtrack field the hint-bearing
// mutations cannot be flagged and this test is red until integration.
func TestMapper24InvariantCheckersHaveTeeth(t *testing.T) {
	w := newM24World(map[string]*m24Room{}, "secret-a")
	w.names = []string{"Foyer", "Landing"}
	r := m24NewRun(t, nil, w)
	build := func(memento string) NavPolicyView {
		t.Helper()
		var m MementoView
		if err := json.Unmarshal([]byte(memento), &m); err != nil {
			t.Fatalf("unmarshal %s: %v", memento, err)
		}
		return NavPolicyView{
			Memento: &m,
			Observation: NavPolicyObservation{
				Vitals:   &NavVitals{MV: 40, MaxMV: 80, Position: "standing"},
				RoomName: "Landing",
				Exits:    []NavExit{{Direction: "west", Name: "Foyer"}, {Direction: "east", Name: "Den"}},
			},
			Options: []string{"move west", "move east", NavOptionFinish, NavOptionHold},
		}
	}
	const good = `{"version":2,"places_seen":2,"exits":[{"direction":"west","confirmed_attempts":1,"last_destination":"Foyer"}],"backtrack":{"direction":"west","destination":"Foyer","confirmed":true}}`
	if problems := r.check(build(good), "good"); len(problems) > 0 {
		t.Fatalf("valid view flagged: %v", problems)
	}

	cases := []struct {
		name, memento, mutate, want string
	}{
		{"confirmed_without_travel", `{"version":2,"exits":[{"direction":"west","confirmed_attempts":0}],"backtrack":{"direction":"west","destination":"Foyer","confirmed":true}}`, "", "claims confirmed"},
		{"direction_not_offered", `{"version":2,"exits":[{"direction":"west","confirmed_attempts":0}],"backtrack":{"direction":"north","destination":"Foyer","confirmed":false}}`, "", "not an offered option"},
		{"destination_never_observed", `{"version":2,"exits":[{"direction":"west","confirmed_attempts":0}],"backtrack":{"direction":"west","destination":"Nowhere","confirmed":false}}`, "", "never observed"},
		{"room_id_in_name", `{"version":2,"exits":[]}`, "room", "leaks a private room ID"},
		{"menu_trimmed", `{"version":2,"exits":[]}`, "menu", "menu modified"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := build(c.memento)
			switch c.mutate {
			case "room":
				v.Observation.RoomName = "secret-a"
			case "menu":
				v.Options = v.Options[1:]
			}
			problems := r.check(v, c.name)
			if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, c.want) }) {
				t.Errorf("%s: checker did not flag %q; problems=%v", c.name, c.want, problems)
			}
		})
	}
}
