// Package navworld is a deterministic synthetic text world for exercising the
// ordered objective manager without a game server, a model or a network.
//
// World implements harness.NavAdapter. Everything here is test scaffolding:
// observations and policy choices produced by this package are not model
// results and must not be reported as such.
//
// The package imports only the standard library and the harness Nav types.
package navworld

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/zax0rz/pawn-harness/internal/harness"
)

// Errors returned by World. Match with errors.Is.
var (
	// ErrInvalidSpec reports a Spec that cannot be built (unknown room, duplicate exit, ...).
	ErrInvalidSpec = errors.New("navworld: invalid spec")
	// ErrStateMismatch reports a saved state file that was written for a different map.
	ErrStateMismatch = errors.New("navworld: saved state does not match spec")
	// ErrMalformedCommand reports a Send that is not exactly "move <dir>".
	ErrMalformedCommand = errors.New("navworld: malformed command")
	// ErrSendFault reports a Send that failed because of an injected fault.
	ErrSendFault = errors.New("navworld: injected send failure")
)

// Room is one place in the world. ID is the stable identity the objective
// manager verifies against; Name is what a player sees.
type Room struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Edge is one directed exit from From in direction Dir to To.
type Edge struct {
	From string `json:"from"`
	Dir  string `json:"dir"`
	To   string `json:"to"`
}

// Spec describes a map. Exit order inside a room follows the order its edges
// are declared. HideNames blanks the neighbour name on every exit while the
// name of the room the character stands in stays visible.
type Spec struct {
	Rooms     []Room `json:"rooms"`
	Edges     []Edge `json:"edges"`
	Start     string `json:"start"`
	HideNames bool   `json:"hide_names,omitempty"`
}

// Fault is a one-shot injected fault. A stale fault is consumed by the next
// Observe and a send fault by the next Send, whatever else is queued, so
// InjectStaleNext always applies to the next Observe.
type Fault string

const (
	// FaultStaleObserve makes the next Observe return the previous observation
	// unchanged, with its original Seq.
	FaultStaleObserve Fault = "stale_observe"
	// FaultSendErrorAfterMove makes the next Send move and then fail: the
	// effect happened, the reply was lost.
	FaultSendErrorAfterMove Fault = "send_error_after_move"
	// FaultSendErrorNoMove makes the next Send fail without any effect.
	FaultSendErrorNoMove Fault = "send_error_no_move"
)

type faultFamily uint8

const (
	familyObserve faultFamily = iota
	familySend
)

func (f Fault) family() (faultFamily, bool) {
	switch f {
	case FaultStaleObserve:
		return familyObserve, true
	case FaultSendErrorAfterMove, FaultSendErrorNoMove:
		return familySend, true
	}
	return 0, false
}

// stateVersion is written into every saved state file.
const stateVersion = 1

// persistedState is the JSON layout of the state file.
type persistedState struct {
	Version      int                      `json:"version"`
	Fingerprint  string                   `json:"fingerprint"`
	Room         string                   `json:"room"`
	Seq          uint64                   `json:"seq"`
	Last         *harness.NavObservation  `json:"last,omitempty"`
	Commands     []string                 `json:"commands"`
	Observations []harness.NavObservation `json:"observations"`
	Faults       []Fault                  `json:"faults,omitempty"`
}

// World is a deterministic synthetic text world implementing harness.NavAdapter.
// All exported methods serialize on one mutex, so a World is safe for
// concurrent use. Obtain one with New or Open; never copy it.
type World struct {
	mu sync.Mutex

	spec        Spec
	path        string // "" when the world is in-memory only
	fingerprint string
	rooms       map[string]Room
	order       map[string][]string          // room id -> exit directions in declaration order
	dest        map[string]map[string]string // room id -> direction -> destination room id

	room         string
	seq          uint64
	last         *harness.NavObservation // last fresh observation
	commands     []string                // every Send, including malformed and failed ones
	observations []harness.NavObservation
	faults       []Fault
	fatal        error // set when the spec is invalid or a save failed; surfaces from every call
}

// New returns an in-memory World at spec.Start. Nothing is written to disk.
// An invalid spec is not reported here; the first Observe or Send returns the
// error (also available eagerly from Validate).
func New(spec Spec) *World {
	w := newWorld(spec, "")
	if err := Validate(spec); err != nil {
		w.fatal = err
	}
	return w
}

// Open returns a World backed by path. If path holds a state file written for
// the same map (same rooms, edges and start; declaration order does not
// matter), the saved position, sequence counter, logs and pending faults are
// restored. Otherwise the world starts at spec.Start.
//
// Nothing is written until the first Send, Observe or injected fault. Each of
// those rewrites the whole file atomically (temp file in the same directory,
// fsync, rename, fsync of the directory, mode 0600), so a crash leaves either
// the previous or the new state and never a partial one.
func Open(path string, spec Spec) (*World, error) {
	if err := Validate(spec); err != nil {
		return nil, err
	}
	if path == "" {
		return nil, errors.New("navworld: Open requires a path")
	}
	if info, err := os.Stat(filepath.Dir(path)); err != nil {
		return nil, fmt.Errorf("navworld: state directory: %w", err)
	} else if !info.IsDir() {
		return nil, fmt.Errorf("navworld: state directory %q is not a directory", filepath.Dir(path))
	}
	w := newWorld(spec, path)
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return w, nil
	case err != nil:
		return nil, fmt.Errorf("navworld: read state %s: %w", path, err)
	}
	var st persistedState
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("navworld: decode state %s: %w", path, err)
	}
	if st.Version != stateVersion {
		return nil, fmt.Errorf("navworld: state %s has version %d, want %d", path, st.Version, stateVersion)
	}
	if st.Fingerprint != w.fingerprint {
		return nil, fmt.Errorf("%w: %s was saved for a different rooms/edges/start", ErrStateMismatch, path)
	}
	if _, ok := w.rooms[st.Room]; !ok {
		return nil, fmt.Errorf("%w: %s places the character in unknown room %q", ErrStateMismatch, path, st.Room)
	}
	for _, f := range st.Faults {
		if _, ok := f.family(); !ok {
			return nil, fmt.Errorf("navworld: state %s has unknown fault %q", path, f)
		}
	}
	w.room = st.Room
	w.seq = st.Seq
	w.last = st.Last
	w.commands = slices.Clone(st.Commands)
	w.observations = st.Observations
	for i := range w.observations {
		w.observations[i] = cloneObservation(w.observations[i])
	}
	w.faults = slices.Clone(st.Faults)
	return w, nil
}

// Validate reports whether spec can be built: at least one room, unique ids,
// Start declared, every edge between declared rooms, no empty direction and no
// duplicate exit.
func Validate(spec Spec) error {
	if len(spec.Rooms) == 0 {
		return fmt.Errorf("%w: no rooms", ErrInvalidSpec)
	}
	ids := make(map[string]bool, len(spec.Rooms))
	for _, r := range spec.Rooms {
		if r.ID == "" {
			return fmt.Errorf("%w: room %q has an empty id", ErrInvalidSpec, r.Name)
		}
		if ids[r.ID] {
			return fmt.Errorf("%w: duplicate room id %q", ErrInvalidSpec, r.ID)
		}
		ids[r.ID] = true
	}
	if !ids[spec.Start] {
		return fmt.Errorf("%w: start room %q is not declared", ErrInvalidSpec, spec.Start)
	}
	exits := make(map[Edge]bool, len(spec.Edges))
	for _, e := range spec.Edges {
		switch {
		case e.Dir == "":
			return fmt.Errorf("%w: exit from %q has an empty direction", ErrInvalidSpec, e.From)
		case !ids[e.From]:
			return fmt.Errorf("%w: exit %q from unknown room %q", ErrInvalidSpec, e.Dir, e.From)
		case !ids[e.To]:
			return fmt.Errorf("%w: exit %q from %q leads to unknown room %q", ErrInvalidSpec, e.Dir, e.From, e.To)
		case exits[Edge{From: e.From, Dir: e.Dir}]:
			return fmt.Errorf("%w: room %q has two exits %q", ErrInvalidSpec, e.From, e.Dir)
		}
		exits[Edge{From: e.From, Dir: e.Dir}] = true
	}
	return nil
}

func newWorld(spec Spec, path string) *World {
	w := &World{
		spec:        spec,
		path:        path,
		rooms:       make(map[string]Room, len(spec.Rooms)),
		order:       make(map[string][]string, len(spec.Rooms)),
		dest:        make(map[string]map[string]string, len(spec.Rooms)),
		room:        spec.Start,
		fingerprint: fingerprint(spec),
	}
	for _, r := range spec.Rooms {
		w.rooms[r.ID] = r
	}
	for _, e := range spec.Edges {
		if w.dest[e.From] == nil {
			w.dest[e.From] = map[string]string{}
		}
		if _, dup := w.dest[e.From][e.Dir]; dup {
			continue
		}
		w.dest[e.From][e.Dir] = e.To
		w.order[e.From] = append(w.order[e.From], e.Dir)
	}
	return w
}

// fingerprint identifies the map (rooms, edges, start) independently of
// declaration order, so a state file can be checked against the spec on reopen.
func fingerprint(spec Spec) string {
	rooms := slices.Clone(spec.Rooms)
	slices.SortFunc(rooms, func(a, b Room) int { return strings.Compare(a.ID, b.ID) })
	edges := slices.Clone(spec.Edges)
	slices.SortFunc(edges, func(a, b Edge) int {
		if c := strings.Compare(a.From, b.From); c != 0 {
			return c
		}
		if c := strings.Compare(a.Dir, b.Dir); c != 0 {
			return c
		}
		return strings.Compare(a.To, b.To)
	})
	h := sha256.New()
	_ = json.NewEncoder(h).Encode(struct {
		Rooms []Room
		Edges []Edge
		Start string
	}{rooms, edges, spec.Start})
	return hex.EncodeToString(h.Sum(nil))
}

// Observe returns a fresh observation of the current room. Seq increases by one
// per fresh observation, also across reopen. Exits follow declaration order,
// each carrying the destination room name ("" when the spec hides names).
//
// A queued stale fault is consumed first: the previous observation is returned
// unchanged, with its original Seq, and the counter does not advance. Before
// any fresh observation a stale reply carries Seq 0. Every result, stale or
// fresh, is logged in Observations and counted by ObserveCount.
func (w *World) Observe(ctx context.Context) (harness.NavObservation, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ready(ctx); err != nil {
		return harness.NavObservation{}, err
	}
	var obs harness.NavObservation
	if _, ok := w.consumeLocked(familyObserve); ok {
		obs = w.previousLocked()
	} else {
		w.seq++
		obs = w.snapshotLocked(w.seq)
		w.last = &obs
	}
	w.observations = append(w.observations, cloneObservation(obs))
	if err := w.saveLocked(); err != nil {
		return harness.NavObservation{}, err
	}
	return obs, nil
}

// Send accepts exactly "move <dir>". A well-formed move through an unknown
// direction does nothing and returns nil: the game would say "you can't go that
// way", and the next observation shows the same room. Anything else is
// malformed: it is recorded and returns an error without touching the world or
// the fault queue. A queued send fault is consumed by the next well-formed
// command, whether or not its direction exists.
//
// Every command is recorded in Commands before it runs, so failed and
// malformed sends appear in the log too.
func (w *World) Send(ctx context.Context, command string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ready(ctx); err != nil {
		return err
	}
	w.commands = append(w.commands, command)
	err := w.executeLocked(command)
	if saveErr := w.saveLocked(); err == nil {
		err = saveErr
	}
	return err
}

func (w *World) executeLocked(command string) error {
	dir, ok := parseMove(command)
	if !ok {
		return fmt.Errorf("%w: %q", ErrMalformedCommand, command)
	}
	if f, ok := w.consumeLocked(familySend); ok {
		if f == FaultSendErrorAfterMove {
			w.moveLocked(dir)
			return fmt.Errorf("%w: %q took effect but the reply was lost", ErrSendFault, command)
		}
		return fmt.Errorf("%w: %q was not applied", ErrSendFault, command)
	}
	w.moveLocked(dir)
	return nil
}

// InjectStaleNext queues a stale reply for the next Observe.
func (w *World) InjectStaleNext() { w.inject(FaultStaleObserve) }

// InjectSendErrorAfterMove queues a Send failure for the next Send that moves
// first: the effect happens, the reply is lost.
func (w *World) InjectSendErrorAfterMove() { w.inject(FaultSendErrorAfterMove) }

// InjectSendErrorNoMove queues a Send failure for the next Send that has no
// effect.
func (w *World) InjectSendErrorNoMove() { w.inject(FaultSendErrorNoMove) }

// inject queues a fault and persists it. These methods return nothing, so a
// failed save is remembered and returned by every later Observe and Send until
// the world is reopened.
func (w *World) inject(f Fault) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.fatal != nil {
		return
	}
	w.faults = append(w.faults, f)
	if err := w.saveLocked(); err != nil {
		w.fatal = fmt.Errorf("navworld: persist injected fault: %w", err)
	}
}

// Commands returns every Send command in order, including malformed and failed
// ones.
func (w *World) Commands() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.commands)
}

// Observations returns every Observe result in order, including stale replies.
func (w *World) Observations() []harness.NavObservation {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]harness.NavObservation, 0, len(w.observations))
	for _, o := range w.observations {
		out = append(out, cloneObservation(o))
	}
	return out
}

// Position returns the id of the room the character is really in. It is ground
// truth, independent of what any observation said.
func (w *World) Position() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.room
}

// ObserveCount returns how many times Observe has been called, counting stale
// replies.
func (w *World) ObserveCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.observations)
}

// PendingFaults returns the queued faults in injection order.
func (w *World) PendingFaults() []Fault {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.faults)
}

func (w *World) ready(ctx context.Context) error {
	if w.fatal != nil {
		return w.fatal
	}
	return ctx.Err()
}

// consumeLocked removes and returns the first queued fault of the family.
func (w *World) consumeLocked(family faultFamily) (Fault, bool) {
	for i, f := range w.faults {
		if ff, ok := f.family(); ok && ff == family {
			w.faults = slices.Delete(w.faults, i, i+1)
			return f, true
		}
	}
	return "", false
}

func (w *World) moveLocked(dir string) {
	if to, ok := w.dest[w.room][dir]; ok {
		w.room = to
	}
}

// snapshotLocked builds a fresh observation of the current room with the given Seq.
func (w *World) snapshotLocked(seq uint64) harness.NavObservation {
	here := w.rooms[w.room]
	obs := harness.NavObservation{
		Seq:      seq,
		RoomID:   here.ID,
		RoomName: here.Name,
		Exits:    make([]harness.NavExit, 0, len(w.order[w.room])),
	}
	for _, dir := range w.order[w.room] {
		name := ""
		if !w.spec.HideNames {
			name = w.rooms[w.dest[w.room][dir]].Name
		}
		obs.Exits = append(obs.Exits, harness.NavExit{Direction: dir, Name: name})
	}
	return obs
}

// previousLocked is what a stale Observe returns: the last fresh observation,
// or the current room with the not-yet-incremented Seq when there is none.
func (w *World) previousLocked() harness.NavObservation {
	if w.last != nil {
		return cloneObservation(*w.last)
	}
	return w.snapshotLocked(w.seq)
}

// saveLocked atomically rewrites the state file. It is a no-op in memory.
func (w *World) saveLocked() error {
	if w.path == "" {
		return nil
	}
	data, err := json.MarshalIndent(persistedState{
		Version:      stateVersion,
		Fingerprint:  w.fingerprint,
		Room:         w.room,
		Seq:          w.seq,
		Last:         w.last,
		Commands:     w.commands,
		Observations: w.observations,
		Faults:       w.faults,
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("navworld: encode state: %w", err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(w.path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(w.path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("navworld: create temp state: %w", err)
	}
	tmpName := tmp.Name()
	fail := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(fmt.Errorf("navworld: write temp state: %w", err))
	}
	if err := tmp.Sync(); err != nil {
		return fail(fmt.Errorf("navworld: fsync temp state: %w", err))
	}
	if err := tmp.Chmod(0o600); err != nil {
		return fail(fmt.Errorf("navworld: chmod temp state: %w", err))
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("navworld: close temp state: %w", err)
	}
	if err := os.Rename(tmpName, w.path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("navworld: replace state: %w", err)
	}
	// Make the new directory entry durable too.
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("navworld: open state directory: %w", err)
	}
	if err := d.Sync(); err != nil {
		_ = d.Close()
		return fmt.Errorf("navworld: fsync state directory: %w", err)
	}
	if err := d.Close(); err != nil {
		return fmt.Errorf("navworld: close state directory: %w", err)
	}
	return nil
}

// parseMove accepts exactly "move <dir>": the prefix, then a non-empty
// direction with no surrounding whitespace. Matching is case-sensitive.
func parseMove(command string) (string, bool) {
	rest, ok := strings.CutPrefix(command, harness.NavMovePrefix)
	if !ok || rest == "" || rest != strings.TrimSpace(rest) {
		return "", false
	}
	return rest, true
}

func cloneObservation(o harness.NavObservation) harness.NavObservation {
	o.Exits = slices.Clone(o.Exits)
	return o
}
