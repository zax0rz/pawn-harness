package mission

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeClock is an injectable ledger clock. I/O deadlines use real time.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{t: time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)} }

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type fakeRoom struct {
	key, name string
	links     []Exit // Direction -> destination key, Name -> destination name
	fountain  bool
	price     int // 0 = no shop
}

type actFailure struct {
	deliver bool   // the command's effect happens even though Act reports an error
	notSent bool   // the error is a NotSent refusal
	reason  string // text for the NotSent refusal
	rawErr  error  // an arbitrary error to return instead (uncertain unless coded as a refusal)
}

// fakeWorld is a deterministic synthetic world: three rooms, one fountain,
// one shop. Every failure mode is injected explicitly.
type fakeWorld struct {
	mu             sync.Mutex
	rooms          map[string]*fakeRoom
	here           string
	gold, bread    int
	skin           string
	listedRoom     string
	listedPrice    int
	lastReply      string
	denyBuy        bool
	observeErr     error
	observeErrOnce error // returned by the next Observe, then cleared
	mutate         func(o *Observation)
	actFailures    map[int]actFailure // keyed by 1-based Act call number
	staleActSnap   bool               // Act returns the pre-action snapshot
	onAct          func(cmd string)   // runs while the world lock is held
	observeCalls   int
	actCalls       int
	actLog         []string
	lostReply      bool // the reply text is dropped after a command
}

func newFakeWorld() *fakeWorld {
	w := &fakeWorld{
		rooms: map[string]*fakeRoom{
			"key-home":     {key: "key-home", name: "Temple Altar", links: []Exit{{Direction: "north", Name: "Market Square"}}},
			"key-square":   {key: "key-square", name: "Market Square", links: []Exit{{Direction: "south", Name: "Temple Altar"}, {Direction: "east", Name: "Bakery"}, {Direction: "west", Name: "Garden Fountain"}}},
			"key-bakery":   {key: "key-bakery", name: "Bakery", links: []Exit{{Direction: "west", Name: "Market Square"}}, price: 28},
			"key-fountain": {key: "key-fountain", name: "Garden Fountain", links: []Exit{{Direction: "east", Name: "Market Square"}}, fountain: true},
		},
		here:        "key-home",
		gold:        40,
		skin:        SkinEmpty,
		actFailures: map[int]actFailure{},
	}
	return w
}

func (w *fakeWorld) snapshot() Observation {
	room := w.rooms[w.here]
	price := 0
	if w.listedRoom == w.here {
		price = w.listedPrice
	}
	return Observation{
		RoomKey:  room.key,
		Room:     room.name,
		Exits:    cloneExits(room.links),
		Gold:     w.gold,
		Bread:    w.bread,
		Skin:     w.skin,
		Price:    price,
		Fountain: room.fountain,
		Reply:    w.lastReply,
	}
}

func (w *fakeWorld) Observe(ctx context.Context) (Observation, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.observeCalls++
	if w.observeErr != nil {
		return Observation{}, w.observeErr
	}
	if w.observeErrOnce != nil {
		err := w.observeErrOnce
		w.observeErrOnce = nil
		return Observation{}, err
	}
	o := w.snapshot()
	if w.mutate != nil {
		w.mutate(&o)
	}
	return o, nil
}

func (w *fakeWorld) Act(ctx context.Context, cmd string) (Observation, error) {
	w.mu.Lock()
	w.actCalls++
	n := w.actCalls
	w.actLog = append(w.actLog, cmd)
	if f, ok := w.actFailures[n]; ok {
		if f.deliver {
			w.apply(cmd)
		}
		w.mu.Unlock()
		if f.notSent {
			return Observation{}, NotSentError(f.reason)
		}
		if f.rawErr != nil {
			return Observation{}, f.rawErr
		}
		return Observation{}, errors.New("connection reset by peer")
	}
	w.mu.Unlock()
	// The command is in flight here; the world lock is free so other
	// goroutines can observe or take control meanwhile.
	if w.onAct != nil {
		w.onAct(cmd)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	before := w.snapshot()
	w.apply(cmd)
	after := w.snapshot()
	if w.staleActSnap {
		return before, nil
	}
	return after, nil
}

func (w *fakeWorld) apply(cmd string) {
	room := w.rooms[w.here]
	reply := ""
	switch {
	case cmd == OptList:
		if room.price > 0 {
			w.listedRoom, w.listedPrice = w.here, room.price
			reply = fmt.Sprintf("Bread costs %d gold.", room.price)
		} else {
			reply = "Nothing is for sale here."
		}
	case cmd == OptBuy:
		if !w.denyBuy && room.price > 0 && w.gold >= room.price && w.bread == 0 {
			w.gold -= room.price
			w.bread++
			reply = fmt.Sprintf("You buy a loaf of bread for %d gold.", room.price)
		} else {
			reply = "The baker shakes his head."
		}
	case cmd == OptFill:
		if room.fountain && w.skin == SkinEmpty {
			w.skin = SkinFull
			reply = "You gently fill your skin."
		} else {
			reply = "Nothing happens."
		}
	case strings.HasPrefix(cmd, MovePrefix):
		dir := strings.TrimPrefix(cmd, MovePrefix)
		moved := false
		for _, e := range room.links {
			if e.Direction == dir {
				for k, r := range w.rooms {
					if r.name == e.Name {
						w.here = k
						moved = true
					}
				}
			}
		}
		if moved {
			w.listedRoom = ""
			reply = ""
		} else {
			reply = "You cannot go that way."
		}
	case cmd == OptLook:
		reply = "You are standing in " + room.name + ".\x07\x1b[31m"
	case cmd == OptHelpFill || cmd == OptHelpBuy:
		reply = "Help: fill your skin at a fountain, buy bread at a bakery."
	default:
		reply = "What?"
	}
	if w.lostReply {
		reply = ""
	}
	w.lastReply = reply
}

func (w *fakeWorld) actLogCopy() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.actLog...)
}

func (w *fakeWorld) counts() (observed, acted int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.observeCalls, w.actCalls
}

func (w *fakeWorld) setActFailure(n int, f actFailure) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.actFailures[n] = f
}

var errScriptExhausted = errors.New("script exhausted")

// scriptPolicy returns queued choices and records every Request it saw.
type scriptPolicy struct {
	mu       sync.Mutex
	choices  []string
	failAt   map[int]error
	calls    int
	requests []Request
	onChoose func()
}

func newScript(choices ...string) *scriptPolicy {
	return &scriptPolicy{choices: choices, failAt: map[int]error{}}
}

func (p *scriptPolicy) Choose(ctx context.Context, req Request) (string, error) {
	p.mu.Lock()
	p.calls++
	n := p.calls
	p.requests = append(p.requests, req)
	p.mu.Unlock()
	if p.onChoose != nil {
		p.onChoose()
	}
	if err, ok := p.failAt[n]; ok {
		return "", err
	}
	if n > len(p.choices) {
		return "", errScriptExhausted
	}
	return p.choices[n-1], nil
}

func (p *scriptPolicy) Calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func (p *scriptPolicy) Requests() []Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Request(nil), p.requests...)
}

func newTestStore(t *testing.T, path string) (*Store, *fakeClock) {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	clock := newFakeClock()
	s.now = clock.Now
	return s, clock
}

func testSpec(goal string, maxSteps, maxSpend int, clock *fakeClock) Spec {
	return Spec{
		Scope:    Scope{World: "world-alpha", Character: "pippin"},
		Goal:     goal,
		MaxSteps: maxSteps,
		MaxSpend: maxSpend,
		Deadline: clock.Now().Add(time.Hour),
	}
}

func mustStart(t *testing.T, s *Store, spec Spec) Status {
	t, s0 := t, s
	st, err := s0.Start(context.Background(), spec)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	return st
}

// runSteps steps until the mission leaves the active state, the script is
// exhausted or limit is reached. It fails on any Step error.
func runSteps(t *testing.T, s *Store, id string, w *fakeWorld, p *scriptPolicy, limit int) []Status {
	t.Helper()
	var statuses []Status
	for i := 0; i < limit; i++ {
		st, err := s.Step(context.Background(), id, w, p)
		if err != nil {
			t.Fatalf("step %d: %v (state %s)", i+1, err, st.State)
		}
		statuses = append(statuses, st)
		if st.State != StateActive {
			return statuses
		}
	}
	return statuses
}

func events(t *testing.T, s *Store, id string) []Event {
	t.Helper()
	evs, err := s.Events(context.Background(), id, 0)
	if err != nil {
		t.Fatalf("events: %v", err)
	}
	return evs
}

// eventTrail renders kind/action/reason for readable assertions.
func eventTrail(evs []Event) []string {
	out := make([]string, 0, len(evs))
	for _, e := range evs {
		s := e.Kind
		if e.Action != "" {
			s += " " + e.Action
		}
		if e.Reason != "" {
			s += " [" + e.Reason + "]"
		}
		out = append(out, s)
	}
	return out
}

func countKind(evs []Event, kind string) int {
	n := 0
	for _, e := range evs {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

func countDispatch(evs []Event, action string) int {
	n := 0
	for _, e := range evs {
		if e.Kind == KindDispatch && e.Action == action {
			n++
		}
	}
	return n
}

func lastEvent(evs []Event, kind string) *Event {
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Kind == kind {
			return &evs[i]
		}
	}
	return nil
}

// assertNoRoomKey fails if any private room key appears in external data.
func assertNoRoomKey(t *testing.T, v any, keys ...string) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, k := range keys {
		if k != "" && strings.Contains(string(b), k) {
			t.Fatalf("private room key %q leaked in %s", k, b)
		}
	}
}

func loadRow(t *testing.T, s *Store, id string) *missionRow {
	t.Helper()
	var row *missionRow
	err := s.read(context.Background(), func(conn *sql.Conn) error {
		var err error
		row, err = loadMission(context.Background(), conn, id)
		return err
	})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if row == nil {
		t.Fatalf("mission %s not found", id)
	}
	return row
}
