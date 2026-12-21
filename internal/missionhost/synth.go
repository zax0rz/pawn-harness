package missionhost

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zax0rz/pawn-harness/internal/mission"
	_ "modernc.org/sqlite"
)

// Synthetic world: a credential-free generated town used by the offline worker and
// tests. Room keys are opaque per-mission hashes, never displayed to clients.

// SynthRoom is one room of a synthetic layout.
type SynthRoom struct {
	Name     string
	Exits    map[string]int
	Bakery   bool
	Fountain bool
}

// SynthLayout is a small synthetic town. Rooms[0] is the start room.
type SynthLayout struct {
	Name  string
	Rooms []SynthRoom
	Price int
	Gold  int
}

// SynthLayouts returns the built-in synthetic layouts by name.
func SynthLayouts() map[string]SynthLayout {
	return map[string]SynthLayout{
		"town": {
			Name: "town", Price: 6, Gold: 20,
			Rooms: []SynthRoom{
				{Name: "Quiet Square", Exits: map[string]int{"north": 1, "south": 3, "east": 5}},
				{Name: "Lantern Row", Exits: map[string]int{"south": 0, "north": 2}},
				{Name: "Corner Bakery", Exits: map[string]int{"south": 1}, Bakery: true},
				{Name: "Mossy Path", Exits: map[string]int{"north": 0, "west": 4}},
				{Name: "Well Garden", Exits: map[string]int{"east": 3}, Fountain: true},
				{Name: "Dead End", Exits: map[string]int{"west": 0}},
			},
		},
		"loop": {
			Name: "loop", Price: 4, Gold: 9,
			Rooms: []SynthRoom{
				{Name: "Gate Yard", Exits: map[string]int{"east": 1, "west": 3}},
				{Name: "Long Hall", Exits: map[string]int{"west": 0, "east": 2}},
				{Name: "Oven Room", Exits: map[string]int{"west": 1, "south": 4}, Bakery: true},
				{Name: "Cistern Steps", Exits: map[string]int{"east": 0, "down": 4}, Fountain: true},
				{Name: "Long Hall", Exits: map[string]int{"north": 2, "up": 3}},
			},
		},
	}
}

type synthState struct {
	Room  int    `json:"room"`
	Gold  int    `json:"gold"`
	Bread int    `json:"bread"`
	Skin  string `json:"skin"`
	Quote int    `json:"quote"`
	Reply string `json:"reply"`
}

// SynthFaults injects failures in tests.
type SynthFaults struct {
	// BeforeAct fails the action before any effect when it returns an error.
	BeforeAct func(action string) error
	// AfterAct applies the effect and then loses the reply when it returns an error.
	AfterAct func(action string) error
	// Observe fails observation when it returns an error.
	Observe func() error
}

// SynthWorld implements mission.World over a synthetic layout. State persists in the
// missionhost_synth table so a restarted worker continues the same world.
type SynthWorld struct {
	mu      sync.Mutex
	db      *sql.DB
	id      string
	layout  SynthLayout
	Faults  SynthFaults
	Actions int // dispatched actions (including failed ones), for tests and reports
}

// OpenSynthDB opens the synthetic world table in the explicit database file.
func OpenSynthDB(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	for _, q := range []string{
		"PRAGMA busy_timeout = 10000;",
		"PRAGMA journal_mode = WAL;",
		`CREATE TABLE IF NOT EXISTS missionhost_synth (mission_id TEXT PRIMARY KEY, layout TEXT NOT NULL, state TEXT NOT NULL, updated_at TEXT NOT NULL)`,
		// World-side ground truth for independent grading: the observation after
		// every applied action, plus the initial one (action "init").
		`CREATE TABLE IF NOT EXISTS missionhost_synth_log (id INTEGER PRIMARY KEY AUTOINCREMENT, mission_id TEXT NOT NULL, action TEXT NOT NULL, room_key TEXT NOT NULL, state TEXT NOT NULL, at TEXT NOT NULL)`,
	} {
		if _, err := db.Exec(q); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	return db, nil
}

// NewSynthWorld binds a synthetic world to one mission id.
func NewSynthWorld(db *sql.DB, missionID, layout string) (*SynthWorld, error) {
	l, ok := SynthLayouts()[layout]
	if !ok {
		return nil, errors.New("unknown synthetic layout")
	}
	return &SynthWorld{db: db, id: missionID, layout: l}, nil
}

func (w *SynthWorld) roomKey(i int) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("synth|%s|%s|%d", w.id, w.layout.Name, i)))
	return "rk-" + hex.EncodeToString(sum[:8])
}

func (w *SynthWorld) load(ctx context.Context) (synthState, error) {
	var layout, raw string
	err := w.db.QueryRowContext(ctx, `SELECT layout, state FROM missionhost_synth WHERE mission_id = ?`, w.id).Scan(&layout, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		st := synthState{Room: 0, Gold: w.layout.Gold, Skin: "empty"}
		return st, w.save(ctx, "init", st)
	}
	if err != nil {
		return synthState{}, err
	}
	if layout != w.layout.Name {
		return synthState{}, errors.New("synthetic layout mismatch for mission")
	}
	var st synthState
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return synthState{}, err
	}
	return st, nil
}

// Commit the synthetic effect and its independent receipt together. A worker
// death must leave both present or neither present.
func (w *SynthWorld) save(ctx context.Context, action string, st synthState) error {
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	b, _ := json.Marshal(st)
	_, err = tx.ExecContext(ctx, `INSERT INTO missionhost_synth (mission_id, layout, state, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(mission_id) DO UPDATE SET state = excluded.state, updated_at = excluded.updated_at`,
		w.id, w.layout.Name, string(b), time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return err
	}
	b, _ = json.Marshal(w.obs(st))
	_, err = tx.ExecContext(ctx, `INSERT INTO missionhost_synth_log (mission_id, action, room_key, state, at) VALUES (?, ?, ?, ?, ?)`,
		w.id, action, w.roomKey(st.Room), string(b), time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (w *SynthWorld) obs(st synthState) mission.Observation {
	r := w.layout.Rooms[st.Room]
	dirs := make([]string, 0, len(r.Exits))
	for d := range r.Exits {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	exits := make([]mission.Exit, 0, len(dirs))
	for _, d := range dirs {
		exits = append(exits, mission.Exit{Direction: d, Name: w.layout.Rooms[r.Exits[d]].Name})
	}
	return mission.Observation{
		RoomKey: w.roomKey(st.Room), Room: r.Name, Exits: exits,
		Gold: st.Gold, Bread: st.Bread, Skin: st.Skin, Price: st.Quote, Fountain: r.Fountain, Reply: st.Reply,
	}
}

// Observe returns the current synthetic state. A valid quote is preserved.
func (w *SynthWorld) Observe(ctx context.Context) (mission.Observation, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.Faults.Observe != nil {
		if err := w.Faults.Observe(); err != nil {
			return mission.Observation{}, err
		}
	}
	st, err := w.load(ctx)
	if err != nil {
		return mission.Observation{}, err
	}
	return w.obs(st), nil
}

// Act applies one allowlisted action. finish and escalate are controller actions and
// are rejected here.
func (w *SynthWorld) Act(ctx context.Context, action string) (mission.Observation, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.Actions++
	if w.Faults.BeforeAct != nil {
		if err := w.Faults.BeforeAct(action); err != nil {
			return mission.Observation{}, err
		}
	}
	st, err := w.load(ctx)
	if err != nil {
		return mission.Observation{}, err
	}
	r := w.layout.Rooms[st.Room]
	switch {
	case strings.HasPrefix(action, "move "):
		d := strings.TrimPrefix(action, "move ")
		if next, ok := r.Exits[d]; ok {
			st.Room, st.Quote = next, 0
			st.Reply = "You walk " + d + "."
		} else {
			st.Reply = "You cannot go that way."
		}
	case action == "list":
		if r.Bakery {
			st.Quote = w.layout.Price
			st.Reply = fmt.Sprintf("The baker lists: bread, %d coins.", w.layout.Price)
		} else {
			st.Quote = 0
			st.Reply = "Nobody here is selling anything."
		}
	case action == "buy bread":
		if r.Bakery && st.Gold >= w.layout.Price {
			st.Gold -= w.layout.Price
			st.Bread++
			st.Reply = "You buy a loaf of bread."
		} else {
			st.Reply = "You cannot buy that here."
		}
	case action == "fill skin fountain":
		if r.Fountain {
			st.Skin = "full"
			st.Reply = "You fill your skin at the fountain."
		} else {
			st.Reply = "There is no fountain here."
		}
	case action == "help fill":
		st.Reply = "FILL <container> <source>: fill a container from a water source you can see."
	case action == "help buy":
		st.Reply = "BUY <item>: purchase an item a shopkeeper has listed. Use LIST first."
	case action == "look":
		st.Reply = "You look around " + r.Name + "."
	case action == "wait":
		st.Reply = "Time passes."
	default:
		return mission.Observation{}, errors.New("unsupported synthetic action")
	}
	if err := w.save(ctx, action, st); err != nil {
		return mission.Observation{}, err
	}
	if w.Faults.AfterAct != nil {
		if err := w.Faults.AfterAct(action); err != nil {
			return mission.Observation{}, err
		}
	}
	return w.obs(st), nil
}

// OraclePolicy is a deterministic synthetic fixture policy. It plans over the public
// room names and exits of a known synthetic layout; it never sees room keys. It is a
// plumbing fixture, not a measure of model or memory quality.
type OraclePolicy struct {
	Layout SynthLayout
}

// Choose returns one option from req.Options.
func (p OraclePolicy) Choose(_ context.Context, req mission.Request) (string, error) {
	cur := req.Current
	water := cur.Skin == "full"
	bread := cur.Bread >= 1
	order := []string{"water", "bread"}
	if req.Spec.Goal == GoalBreadWater {
		order = []string{"bread", "water"}
	}
	target := "home"
	for _, g := range order {
		if (g == "water" && !water) || (g == "bread" && !bread) {
			target = g
			break
		}
	}
	pick := func(opt string) (string, error) {
		for _, o := range req.Options {
			if o == opt {
				return opt, nil
			}
		}
		if contains(req.Options, "escalate") {
			return "escalate", nil
		}
		return "", errors.New("oracle: option unavailable")
	}
	here := func(match func(SynthRoom) bool) bool {
		for _, r := range p.Layout.Rooms {
			if r.Name == cur.Room && match(r) {
				return true
			}
		}
		return false
	}
	switch target {
	case "water":
		if cur.Fountain {
			return pick("fill skin fountain")
		}
		return p.toward(req, func(r SynthRoom) bool { return r.Fountain }, pick)
	case "bread":
		if here(func(r SynthRoom) bool { return r.Bakery }) {
			if cur.Price > 0 {
				return pick("buy bread")
			}
			return pick("list")
		}
		return p.toward(req, func(r SynthRoom) bool { return r.Bakery }, pick)
	}
	if cur.Room == req.Start.Room && sameExits(cur.Exits, req.Start.Exits) {
		return pick("finish")
	}
	return p.toward(req, func(r SynthRoom) bool { return r.Name == req.Start.Room && len(r.Exits) == len(req.Start.Exits) }, pick)
}

// toward plans by public room name and exit set (names may repeat; exits disambiguate).
func (p OraclePolicy) toward(req mission.Request, goal func(SynthRoom) bool, pick func(string) (string, error)) (string, error) {
	start := -1
	for i, r := range p.Layout.Rooms {
		if r.Name == req.Current.Room && len(r.Exits) == len(req.Current.Exits) {
			ok := true
			for _, e := range req.Current.Exits {
				if _, has := r.Exits[e.Direction]; !has {
					ok = false
				}
			}
			if ok {
				start = i
				break
			}
		}
	}
	if start < 0 {
		return pick("escalate")
	}
	type node struct {
		room  int
		first string
	}
	seen := map[int]bool{start: true}
	queue := []node{{room: start}}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if goal(p.Layout.Rooms[n.room]) && n.first != "" {
			return pick("move " + n.first)
		}
		dirs := make([]string, 0)
		for d := range p.Layout.Rooms[n.room].Exits {
			dirs = append(dirs, d)
		}
		sort.Strings(dirs)
		for _, d := range dirs {
			nx := p.Layout.Rooms[n.room].Exits[d]
			if seen[nx] {
				continue
			}
			seen[nx] = true
			f := n.first
			if f == "" {
				f = d
			}
			queue = append(queue, node{room: nx, first: f})
		}
	}
	return pick("escalate")
}

func sameExits(a, b []mission.Exit) bool {
	if len(a) != len(b) {
		return false
	}
	set := map[string]bool{}
	for _, e := range a {
		set[e.Direction] = true
	}
	for _, e := range b {
		if !set[e.Direction] {
			return false
		}
	}
	return true
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}
