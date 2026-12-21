package integration

// Night 30 process-reliability stress harness for the mission pilot.
//
// Every case uses the real file-backed SQLite store (mission_* tables), the
// real synthetic world (missionhost.SynthWorld, state in missionhost_synth) and
// the real pawn / pawn-worker / pawn-mcp binaries built from this tree. Faults
// are injected only through the seams the product offers a world adapter or a
// policy (World.Observe, World.Act, Policy.Choose) inside a helper process,
// which is this test binary re-executed. Crashes are real process deaths
// (os.Exit, SIGKILL, SIGTERM). The helper never sets store internals; the
// store's own wall clock cannot be injected from outside the package, so
// "time passed" cases move the stored deadline or lease expiry into the past
// in the real database, which is what the store compares its clock against.
//
// The parent test process runs no SQLite itself: it reads the ledger and the
// world's log through the helper ("dump" mode) and writes through the real CLI
// or the helper's two clock-jump controls. The helper binary is built at test
// time without the race detector (a race-instrumented pure-Go SQLite makes a
// twelve-step mission take seconds); the product binaries never carry it
// either. The race detector therefore covers the parent's bookkeeping and the
// package's own tests, not the helper process.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/mission"
	"github.com/zax0rz/pawn-harness/internal/missionhost"
	_ "modernc.org/sqlite"
)

const (
	n30EnvHelper = "N30_HELPER"
	n30EnvDB     = "N30_DB"
	n30EnvID     = "N30_ID"
	n30EnvLayout = "N30_LAYOUT"
	n30EnvPlan   = "N30_PLAN"
	n30EnvDir    = "N30_DIR"
	n30EnvSteps  = "N30_MAXSTEPS"
	n30EnvFollow = "N30_FOLLOW"
	n30EnvPace   = "N30_PACE"
	n30EnvPolicy = "N30_POLICY" // oracle (default) | memento
	n30EnvMode   = "N30_MODE"   // worker (default) | dump | expirelease | passdeadline
	n30EnvCtl    = "N30_CTL"    // expirelease | passdeadline

	n30Poll      = 2 * time.Millisecond
	n30ReachWait = 20 * time.Second
	n30HangWait  = 60 * time.Second
)

// n30Fault is one deterministic fault in a helper schedule.
type n30Fault struct {
	At     string `json:"at"`     // choose | act | observe
	Action string `json:"action"` // act: only this action; choose: only when the oracle is about to pick it ("" = any)
	N      int    `json:"n"`      // 1-based occurrence; 0 = every occurrence
	Then   string `json:"then"`   // see the helper body for the vocabulary
}

type n30Reached struct {
	Tag    string `json:"tag"`
	Action string `json:"action,omitempty"`
	Steps  int    `json:"steps,omitempty"`
	Spent  int    `json:"spent,omitempty"`
}

type n30Report struct {
	Chooses    int      `json:"chooses"`
	Acts       []string `json:"acts"`
	LeakedKeys int      `json:"leaked_keys"` // non-empty RoomKey seen in a Request
	Reached    []string `json:"reached"`
	Prompts    int      `json:"prompts"`
}

var n30Tally = struct {
	mu     sync.Mutex
	family map[string]*[3]int // cases, pass, fail
}{family: map[string]*[3]int{}}

// n30Slot bounds the schedules running at once; each is a handful of processes.
var n30Slot = make(chan struct{}, 6)

// n30Run runs one schedule as a subtest and tallies it under a family.
// Families run in parallel (t.Parallel), schedules inside a family in order.
func n30Run(t *testing.T, family, name string, body func(t *testing.T)) {
	t.Helper()
	t.Run(family+"/"+name, func(t *testing.T) {
		n30Slot <- struct{}{}
		defer func() { <-n30Slot }()
		defer func() {
			n30Tally.mu.Lock()
			defer n30Tally.mu.Unlock()
			row := n30Tally.family[family]
			if row == nil {
				row = &[3]int{}
				n30Tally.family[family] = row
			}
			row[0]++
			if t.Failed() {
				row[2]++
			} else {
				row[1]++
			}
		}()
		body(t)
	})
}

func n30LogTally(t *testing.T) {
	t.Helper()
	n30Tally.mu.Lock()
	defer n30Tally.mu.Unlock()
	// Cumulative at the end of each family; the last family to finish prints
	// the complete table. stats.py reads the go test -json results instead.
	families := make([]string, 0, len(n30Tally.family))
	for f := range n30Tally.family {
		families = append(families, f)
	}
	sort.Strings(families)
	total := [3]int{}
	for _, f := range families {
		r := n30Tally.family[f]
		for i := range r {
			total[i] += r[i]
		}
		t.Logf("N30_TALLY family=%s cases=%d pass=%d fail=%d", f, r[0], r[1], r[2])
	}
	t.Logf("N30_TALLY family=TOTAL cases=%d pass=%d fail=%d", total[0], total[1], total[2])
}

// ---- binaries and environment ----

var n30Bins = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "pawn-night30-stress-")
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	for _, name := range []string{"pawn", "pawn-worker", "pawn-mcp"} {
		cmd := exec.CommandContext(ctx, "go", "build", "-o", filepath.Join(dir, name), "../cmd/"+name)
		if out, err := cmd.CombinedOutput(); err != nil {
			_ = os.RemoveAll(dir)
			return "", fmt.Errorf("build %s: %v\n%s", name, err, out)
		}
	}
	// The helper is this test binary without the race detector.
	cmd := exec.CommandContext(ctx, "go", "test", "-c", "-o", filepath.Join(dir, n30HelperBin), ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("build helper: %v\n%s", err, out)
	}
	return dir, nil
})

const n30HelperBin = "night30-stress-helper.test"

type n30Env struct {
	t    *testing.T
	bin  string
	exe  string // helper binary (this test binary without -race)
	root string
	db   string
	sync string // barrier directory shared with helper processes
	base []string
	// allowUnderreport is set only by cases whose fault is an adapter that
	// breaks the NotSent contract on purpose.
	allowUnderreport bool
}

func n30New(t *testing.T) *n30Env {
	t.Helper()
	bin, err := n30Bins()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	e := &n30Env{t: t, bin: bin, exe: filepath.Join(bin, n30HelperBin), root: root, db: filepath.Join(root, "pawn.db"), sync: filepath.Join(root, "sync")}
	_ = os.MkdirAll(e.sync, 0o700)
	e.base = append(os.Environ(), "PAWN_MISSION=1", "PAWN_DB="+e.db, "PAWN_MODEL_URL=", "PAWN_MODEL_ID=",
		"HOME="+root, "PAWN_MISSION_LIVE=", "PAWN_MISSION_WORLD=", "PAWN_GEMINI_API_KEY=", "DP_CHAR_NAME=")
	return e
}

// withEnv returns a copy of the environment with each key replaced.
func (e *n30Env) withEnv(kv ...string) *n30Env {
	c := *e
	c.base = nil
	for _, entry := range e.base {
		key := strings.SplitN(entry, "=", 2)[0]
		skip := false
		for i := 0; i+1 < len(kv); i += 2 {
			if kv[i] == key {
				skip = true
			}
		}
		if !skip {
			c.base = append(c.base, entry)
		}
	}
	for i := 0; i+1 < len(kv); i += 2 {
		c.base = append(c.base, kv[i]+"="+kv[i+1])
	}
	return &c
}

func (e *n30Env) cmd(name string, args ...string) *exec.Cmd {
	c := exec.Command(filepath.Join(e.bin, name), args...)
	c.Env = e.base
	c.Dir = e.root
	return c
}

// cli runs the real pawn binary for one mission.* operation.
func (e *n30Env) cli(op string, in any) (int, string) {
	e.t.Helper()
	b, _ := json.Marshal(in)
	c := e.cmd("pawn", op, "--json")
	c.Stdin = bytes.NewReader(b)
	out, err := c.Output()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			e.t.Fatalf("%s: %v", op, err)
		}
		code = ee.ExitCode()
	}
	return code, string(out)
}

func (e *n30Env) mustCLI(op string, in any) missionhost.PublicStatus {
	e.t.Helper()
	code, out := e.cli(op, in)
	var st missionhost.PublicStatus
	if code != 0 || json.Unmarshal([]byte(out), &st) != nil {
		e.t.Fatalf("%s: exit %d %s", op, code, out)
	}
	return st
}

func (e *n30Env) assign(world, goal string, maxSteps, maxSpend int) missionhost.PublicStatus {
	e.t.Helper()
	return e.mustCLI("mission.assign", map[string]any{
		"world": world, "character": "pippin", "goal": goal, "max_steps": maxSteps, "max_spend": maxSpend,
		"deadline": time.Now().UTC().Add(time.Hour).Truncate(time.Second).Format(time.RFC3339),
	})
}

func (e *n30Env) status(id string) missionhost.PublicStatus {
	e.t.Helper()
	return e.mustCLI("mission.status", map[string]any{"id": id})
}

// worker runs the real pawn-worker binary to completion. The status it prints
// is the store's own answer after its last step.
func (e *n30Env) worker(id string, args ...string) (int, missionhost.WorkerResult, string) {
	e.t.Helper()
	c := e.cmd("pawn-worker", append([]string{"--mission", id, "--mission-world", "synthetic"}, args...)...)
	var stdout, stderr bytes.Buffer
	c.Stdout, c.Stderr = &stdout, &stderr
	code := 0
	if err := c.Run(); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			e.t.Fatalf("pawn-worker: %v", err)
		}
		code = ee.ExitCode()
	}
	var res missionhost.WorkerResult
	_ = json.Unmarshal(stdout.Bytes(), &res)
	return code, res, stdout.String() + stderr.String()
}

// ---- helper process ----

// n30Buf is safe to read while a child process is still writing.
type n30Buf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (x *n30Buf) Write(p []byte) (int, error) { x.mu.Lock(); defer x.mu.Unlock(); return x.b.Write(p) }
func (x *n30Buf) String() string              { x.mu.Lock(); defer x.mu.Unlock(); return x.b.String() }

type n30Proc struct {
	t    *testing.T
	cmd  *exec.Cmd
	dir  string
	done chan struct{}
	out  n30Buf
	err  n30Buf
	code int
}

func (e *n30Env) helper(id, layout string, plan []n30Fault, steps int, follow, pace time.Duration, policy string) *n30Proc {
	e.t.Helper()
	dir, err := os.MkdirTemp(e.sync, "h")
	if err != nil {
		e.t.Fatal(err)
	}
	raw, _ := json.Marshal(plan)
	c := exec.Command(e.exe, "-test.run=^TestNight30StressHelper$", "-test.timeout=5m")
	c.Env = append(e.base,
		n30EnvHelper+"=1", n30EnvDB+"="+e.db, n30EnvID+"="+id, n30EnvLayout+"="+layout,
		n30EnvPlan+"="+string(raw), n30EnvDir+"="+dir, fmt.Sprintf("%s=%d", n30EnvSteps, steps),
		n30EnvFollow+"="+follow.String(), n30EnvPace+"="+pace.String(), n30EnvPolicy+"="+policy, n30EnvMode+"=worker")
	c.Dir = e.root
	p := &n30Proc{t: e.t, cmd: c, dir: dir, done: make(chan struct{})}
	c.Stdout, c.Stderr = &p.out, &p.err
	if err := c.Start(); err != nil {
		e.t.Fatalf("helper start: %v", err)
	}
	go func() {
		_ = c.Wait()
		p.code = c.ProcessState.ExitCode()
		close(p.done)
	}()
	return p
}

// wait blocks until the helper exits; it fails the test on a timeout.
func (p *n30Proc) wait(d time.Duration) (int, string, string) {
	p.t.Helper()
	deadline := time.Now().Add(d)
	select {
	case <-p.done:
		return p.code, p.out.String(), p.err.String()
	default:
	}
	for {
		select {
		case <-p.done:
			return p.code, p.out.String(), p.err.String()
		default:
		}
		if time.Now().After(deadline) {
			_ = p.cmd.Process.Kill()
			p.t.Fatalf("helper did not exit within %s; stderr:\n%s", d, p.err.String())
		}
		time.Sleep(n30Poll)
	}
}

func (p *n30Proc) signal(sig syscall.Signal) {
	p.t.Helper()
	if err := p.cmd.Process.Signal(sig); err != nil {
		p.t.Fatalf("signal %v: %v", sig, err)
	}
}

// reached waits for the helper to report that it has reached a hang point.
func (p *n30Proc) reached() n30Reached {
	p.t.Helper()
	path := filepath.Join(p.dir, "reached")
	deadline := time.Now().Add(n30ReachWait)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil && len(b) > 0 {
			var r n30Reached
			if json.Unmarshal(b, &r) == nil {
				return r
			}
		}
		select {
		case <-p.done:
			p.t.Fatalf("helper exited (%d) before reaching the hang point; stderr:\n%s", p.code, p.err.String())
		default:
		}
		time.Sleep(n30Poll)
	}
	p.t.Fatalf("helper did not reach the hang point within %s; stderr:\n%s", n30ReachWait, p.err.String())
	return n30Reached{}
}

// release lets a hanging helper continue.
func (p *n30Proc) release() {
	p.t.Helper()
	if err := os.WriteFile(filepath.Join(p.dir, "go"), []byte("go"), 0o600); err != nil {
		p.t.Fatal(err)
	}
}

func (p *n30Proc) report() n30Report {
	p.t.Helper()
	var r n30Report
	b, err := os.ReadFile(filepath.Join(p.dir, "report"))
	if err == nil {
		_ = json.Unmarshal(b, &r)
	}
	return r
}

// ---- ledger access (parent side): every read and clock jump is one helper run ----

// runHelper runs the helper binary in a non-worker mode and returns its exit
// code and stdout.
func (e *n30Env) runHelper(mode string, id string) (int, string) {
	e.t.Helper()
	c := exec.Command(e.exe, "-test.run=^TestNight30StressHelper$", "-test.timeout=2m")
	c.Env = append(e.base, n30EnvHelper+"=1", n30EnvMode+"="+mode, n30EnvCtl+"="+mode, n30EnvDB+"="+e.db, n30EnvID+"="+id, n30EnvDir+"="+e.sync)
	var out, errb bytes.Buffer
	c.Stdout, c.Stderr = &out, &errb
	err := c.Run()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			e.t.Fatalf("helper %s: %v", mode, err)
		}
		code = ee.ExitCode()
	}
	return code, out.String() + errb.String()
}

// expireLease makes a crashed worker's step lease look expired to the store's
// wall clock (equivalent to two minutes passing).
func (e *n30Env) expireLease(id string) {
	e.t.Helper()
	if code, out := e.runHelper("expirelease", id); code != 0 {
		e.t.Fatalf("expirelease: %d %s", code, out)
	}
}

// passDeadline moves the mission deadline into the past (the clock passed it).
func (e *n30Env) passDeadline(id string) {
	e.t.Helper()
	if code, out := e.runHelper("passdeadline", id); code != 0 {
		e.t.Fatalf("passdeadline: %d %s", code, out)
	}
}

type n30MissionRow struct {
	ID, State, Reason                        string
	Steps, Spent, MaxSteps, MaxSpend, Cursor int
	Progress, Pending, History, Lease        string
}

type n30WorldLog struct {
	Action, RoomKey, State, At string
}

// n30WorldState is the synthetic world's persisted state (missionhost_synth).
type n30WorldState struct {
	Room  int    `json:"room"`
	Gold  int    `json:"gold"`
	Bread int    `json:"bread"`
	Skin  string `json:"skin"`
	Quote int    `json:"quote"`
}

// n30LogState reads the world's own log rows (the observation after each action).
type n30LogState struct {
	Gold, Bread int
	Skin        string
}

// n30Dump is the helper's JSON snapshot of the real database: the private
// ledger (with room keys), the mission row, the world state and the world log.
type n30Dump struct {
	Row    n30MissionRow   `json:"row"`
	Events []mission.Event `json:"events"`
	World  n30WorldState   `json:"world"`
	Log    []n30WorldLog   `json:"log"`
}

func (e *n30Env) dump(id string) n30Dump {
	e.t.Helper()
	code, out := e.runHelper("dump", id)
	var d n30Dump
	if code != 0 || json.Unmarshal([]byte(out), &d) != nil || d.Events == nil {
		e.t.Fatalf("ledger dump: exit %d %.200s", code, out)
	}
	return d
}

func (e *n30Env) row(id string) n30MissionRow {
	e.t.Helper()
	return e.dump(id).Row
}

// world returns the synthetic world's own ground truth: its current state and
// its per-action log (the world, not the store, is the witness for spends).
func (e *n30Env) world(id string) (n30WorldState, []n30WorldLog) {
	e.t.Helper()
	d := e.dump(id)
	return d.World, d.Log
}

// audit reads the internal event ledger (private view, with room keys).
func (e *n30Env) audit(id string) []mission.Event {
	e.t.Helper()
	return e.dump(id).Events
}

func (e *n30Env) trail(id string) string {
	e.t.Helper()
	d := e.dump(id)
	var b strings.Builder
	for _, ev := range d.Events {
		obs := ""
		if ev.Observation != nil {
			obs = fmt.Sprintf(" g=%d b=%d skin=%s p=%d room=%s", ev.Observation.Gold, ev.Observation.Bread, ev.Observation.Skin, ev.Observation.Price, ev.Observation.RoomKey)
		}
		fmt.Fprintf(&b, "%3d %-8s %-18s %s%s\n", ev.Seq, ev.Kind, ev.Action, ev.Reason, obs)
	}
	r := d.Row
	fmt.Fprintf(&b, "ROW state=%s reason=%q steps=%d spent=%d progress=%s pending=%s lease=%q\n", r.State, r.Reason, r.Steps, r.Spent, r.Progress, r.Pending, r.Lease)
	for _, l := range d.Log {
		st := n30LogState{}
		_ = json.Unmarshal([]byte(l.State), &st)
		fmt.Fprintf(&b, "WORLD %-18s gold=%d bread=%d skin=%s room=%s\n", l.Action, st.Gold, st.Bread, st.Skin, l.RoomKey)
	}
	return b.String()
}

// clientView returns every byte a client can get from the real CLI for this mission.
func (e *n30Env) clientView(id string) string {
	e.t.Helper()
	_, st := e.cli("mission.status", map[string]any{"id": id})
	_, evs := e.cli("mission.events", map[string]any{"id": id, "limit": 500})
	return st + evs
}

func n30Count(evs []mission.Event, kind, action string) int {
	n := 0
	for _, ev := range evs {
		if ev.Kind == kind && (action == "" || ev.Action == action) {
			n++
		}
	}
	return n
}

func n30HasReason(evs []mission.Event, kind, substr string) bool {
	for _, ev := range evs {
		if ev.Kind == kind && strings.Contains(ev.Reason, substr) {
			return true
		}
	}
	return false
}

// n30Summary is the cross-checked ledger of one finished (or parked) mission.
type n30Summary struct {
	row        n30MissionRow
	events     []mission.Event
	world      n30WorldState
	worldBuys  int // purchases the world actually applied
	worldDebit int // coins the world actually took
	roomKeys   []string
}

// inspect reads the store ledger and the world's own log in one snapshot.
func (e *n30Env) inspect(id string) n30Summary {
	e.t.Helper()
	d := e.dump(id)
	s := n30Summary{row: d.Row, events: d.Events}
	prev := -1
	first := -1
	for _, l := range d.Log {
		var st n30LogState
		_ = json.Unmarshal([]byte(l.State), &st)
		if first < 0 {
			first = st.Gold
		}
		if l.Action == mission.OptBuy && st.Bread == prev+1 {
			s.worldBuys++
		}
		prev = st.Bread
		s.roomKeys = append(s.roomKeys, l.RoomKey)
	}
	s.world = d.World
	if first >= 0 {
		s.worldDebit = first - d.World.Gold
	}
	return s
}

// invariants holds for every schedule, whatever the faults. rep is the helper's
// report when one ran. Returns violations; never fixes anything.
func (e *n30Env) invariants(id string, rep *n30Report) []string {
	e.t.Helper()
	s := e.inspect(id)
	var v []string
	fail := func(format string, a ...any) { v = append(v, fmt.Sprintf(format, a...)) }
	// 1. Contiguous sequence 1..cursor.
	for i, ev := range s.events {
		if ev.Seq != int64(i+1) {
			fail("event sequence gap at %d (seq %d)", i, ev.Seq)
			break
		}
	}
	if len(s.events) != s.row.Cursor {
		fail("cursor %d != %d events", s.row.Cursor, len(s.events))
	}
	// 2. Charged proposals equal Steps; budgets never exceeded.
	charged := 0
	state := "active"
	for _, ev := range s.events {
		switch ev.Kind {
		case "control":
			switch ev.Action {
			case "pause":
				state = "paused"
			case "takeover":
				state = "takeover"
			case "stop":
				state = "stopped"
			case "resume":
				state = "active"
			}
		case "terminal":
			state = "terminal"
		case "proposed":
			if !strings.HasPrefix(ev.Reason, "withheld") {
				charged++
				if state != "active" {
					fail("charged proposal seq %d while %s", ev.Seq, state)
				}
			}
		case "dispatch":
			if state != "active" {
				fail("dispatch %q seq %d while %s", ev.Action, ev.Seq, state)
			}
		}
	}
	if charged != s.row.Steps {
		fail("charged proposals %d != steps %d", charged, s.row.Steps)
	}
	if s.row.Steps > s.row.MaxSteps || s.row.Spent > s.row.MaxSpend || s.row.Spent < 0 {
		fail("budget exceeded: steps %d/%d spent %d/%d", s.row.Steps, s.row.MaxSteps, s.row.Spent, s.row.MaxSpend)
	}
	// 3. At most one purchase ever reached the world; bread never exceeds one.
	if s.worldBuys > 1 || s.world.Bread > 1 {
		fail("world applied %d purchases (bread %d)", s.worldBuys, s.world.Bread)
	}
	// 4. A completed mission is verified by the world, not by the store's word.
	if s.row.State == "completed" {
		if s.world.Bread != 1 || s.world.Skin != "full" || s.world.Room != 0 {
			fail("completed but world shows bread=%d skin=%s room=%d", s.world.Bread, s.world.Skin, s.world.Room)
		}
		if !strings.Contains(s.row.Progress, `"bought":true`) && !strings.Contains(s.row.Progress, `"external_bread":1`) {
			fail("completed without a verified or acknowledged purchase: %s", s.row.Progress)
		}
	}
	// 5. The ledger never under-reports what the world was charged.
	if !e.allowUnderreport && s.row.Spent < s.worldDebit {
		fail("ledger spent %d < world debit %d", s.row.Spent, s.worldDebit)
	}
	// 6. No private room key reaches a client or a policy prompt.
	if len(s.roomKeys) > 0 {
		view := e.clientView(id)
		for _, k := range s.roomKeys {
			if strings.Contains(view, k) {
				fail("room key %q leaked to a client", k)
			}
		}
		if strings.Contains(view, "rk-") || strings.Contains(view, `"reply"`) || strings.Contains(view, `"roomkey"`) {
			fail("client view carries a private field")
		}
	}
	if rep != nil && rep.LeakedKeys > 0 {
		fail("policy request carried a room key %d times", rep.LeakedKeys)
	}
	return v
}

func (e *n30Env) checkInvariants(id string, rep *n30Report) n30Summary {
	e.t.Helper()
	s := e.inspect(id)
	if v := e.invariants(id, rep); len(v) > 0 {
		e.t.Fatalf("invariants violated:\n  %s\nevents:\n%s", strings.Join(v, "\n  "), e.trail(id))
	}
	return s
}

// ---- helper process body ----

type n30Helper struct {
	dir     string
	mu      sync.Mutex
	plan    []n30Fault
	rep     n30Report
	acts    map[string]int
	choices map[string]int
	actsAll int
	obs     int
	sdb     *sql.DB
	id      string
}

func (h *n30Helper) flush() {
	h.mu.Lock()
	defer h.mu.Unlock()
	b, _ := json.Marshal(h.rep)
	_ = os.WriteFile(filepath.Join(h.dir, "report"), b, 0o600)
}

// match finds the plan entry for this occurrence. Without an Action, N counts
// every occurrence of the hook (the k-th decision); with an Action, N counts
// the occurrences of that action (the k-th purchase).
func (h *n30Helper) match(at, action string, n, na int) *n30Fault {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.plan {
		f := &h.plan[i]
		if f.At != at {
			continue
		}
		if f.Action != "" && (action == "" || f.Action != action || f.N != 0 && f.N != na) {
			continue
		}
		if f.Action == "" && f.N != 0 && f.N != n {
			continue
		}
		return f
	}
	return nil
}

func (h *n30Helper) note(tag string) {
	h.mu.Lock()
	h.rep.Reached = append(h.rep.Reached, tag)
	h.mu.Unlock()
	h.flush()
}

// hang reports where the helper is and waits for the parent's release, the
// context's end (SIGTERM in the real worker) or the hang limit.
func (h *n30Helper) hang(ctx context.Context, r n30Reached) context.Context {
	b, _ := json.Marshal(r)
	_ = os.WriteFile(filepath.Join(h.dir, "reached"), b, 0o600)
	h.note(r.Tag)
	deadline := time.Now().Add(n30HangWait)
	for {
		if _, err := os.Stat(filepath.Join(h.dir, "go")); err == nil {
			return ctx
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			c, cancel := context.WithCancel(context.Background())
			cancel()
			return c
		}
		time.Sleep(n30Poll)
	}
}

type n30World struct {
	*missionhost.SynthWorld
	h *n30Helper
}

var errN30Session = errors.New("synthetic: session closed by the server")

func (w *n30World) Observe(ctx context.Context) (mission.Observation, error) {
	w.h.mu.Lock()
	w.h.obs++
	n := w.h.obs
	w.h.mu.Unlock()
	f := w.h.match("observe", "", n, n)
	if f != nil && f.Then == "error" {
		w.h.note(fmt.Sprintf("observe:%d:error", n))
		return mission.Observation{}, errN30Session
	}
	obs, err := w.SynthWorld.Observe(ctx)
	if err != nil || f == nil {
		return obs, err
	}
	w.h.note(fmt.Sprintf("observe:%d:%s", n, f.Then))
	switch f.Then {
	case "nokey":
		obs.RoomKey = ""
	case "noroom":
		obs.Room = ""
	case "skinhalf":
		obs.Skin = "half"
	case "neggold":
		obs.Gold = -1
	case "negprice":
		obs.Price = -1
	case "dupeexit":
		obs.Exits = append(obs.Exits, obs.Exits[0])
	case "bread1":
		obs.Bread++
	case "skinfull":
		obs.Skin = "full"
	case "roomjump":
		obs.RoomKey = "rk-elsewhere-without-moving"
	case "price0":
		obs.Price = 0
	case "priceup":
		if obs.Price > 0 {
			obs.Price += 3
		}
	case "goldminus1":
		obs.Gold--
	case "breadminus":
		if obs.Bread > 0 {
			obs.Bread--
		}
	case "control":
		obs.Room += "\x1b[31m"
	}
	return obs, nil
}

func (w *n30World) Act(ctx context.Context, action string) (mission.Observation, error) {
	w.h.mu.Lock()
	if w.h.acts == nil {
		w.h.acts = map[string]int{}
	}
	w.h.acts[action]++
	n, na := w.h.actsAll, w.h.acts[action]
	w.h.actsAll++
	w.h.rep.Acts = append(w.h.rep.Acts, action)
	w.h.mu.Unlock()
	w.h.flush()
	f := w.h.match("act", action, n, na)
	if f == nil {
		return w.SynthWorld.Act(ctx, action)
	}
	tag := fmt.Sprintf("act:%s:%s", action, f.Then)
	switch f.Then {
	case "notsent":
		w.h.note(tag)
		return mission.Observation{}, mission.NotSentError("synthetic: connection closed before send")
	case "uncertain":
		w.h.note(tag)
		return mission.Observation{}, errors.New("synthetic: connection reset during send")
	case "coded-denied":
		// A refusal in the harness "code: message" convention, without NotSent.
		w.h.note(tag)
		return mission.Observation{}, errors.New("denied: not logged in")
	case "hang_before":
		ctx = w.h.hang(ctx, n30Reached{Tag: tag, Action: action})
		if ctx.Err() != nil {
			return mission.Observation{}, ctx.Err()
		}
		return w.SynthWorld.Act(ctx, action)
	case "apply_exit":
		if _, err := w.SynthWorld.Act(ctx, action); err != nil {
			return mission.Observation{}, err
		}
		w.h.note(tag)
		os.Exit(9) // the process dies after the effect and before the store records it
	case "hang_after":
		obs, err := w.SynthWorld.Act(ctx, action)
		ctx = w.h.hang(ctx, n30Reached{Tag: tag, Action: action})
		return obs, err
	case "apply_error":
		if _, err := w.SynthWorld.Act(ctx, action); err != nil {
			return mission.Observation{}, err
		}
		w.h.note(tag)
		return mission.Observation{}, errors.New("synthetic: reply lost after send")
	case "apply_notsent_lie":
		if _, err := w.SynthWorld.Act(ctx, action); err != nil {
			return mission.Observation{}, err
		}
		w.h.note(tag)
		return mission.Observation{}, mission.NotSentError("synthetic: adapter wrongly reports not sent")
	case "deny":
		// The world refuses the command but answers: a valid reply, nothing changed.
		w.h.note(tag)
		return w.SynthWorld.Act(ctx, "look")
	case "pricedrift":
		obs, err := w.SynthWorld.Act(ctx, action)
		if err != nil {
			return obs, err
		}
		// The shop took two coins more than it listed.
		if _, err := w.h.sdb.Exec(`UPDATE missionhost_synth SET state = json_set(state, '$.gold', json_extract(state, '$.gold') - 2) WHERE mission_id = ?`, w.h.id); err != nil {
			return mission.Observation{}, err
		}
		w.h.note(tag)
		obs.Gold -= 2
		return obs, nil
	}
	return w.SynthWorld.Act(ctx, action)
}

// n30Policy wraps any mission.Policy (the layout oracle or the real memento
// policy) with choose-time faults. It also proves the store never hands a
// private room key to a policy.
type n30Policy struct {
	inner mission.Policy
	h     *n30Helper
}

func (p *n30Policy) Choose(ctx context.Context, req mission.Request) (string, error) {
	p.h.mu.Lock()
	p.h.rep.Chooses++
	n := p.h.rep.Chooses
	if req.Current.RoomKey != "" || req.Start.RoomKey != "" {
		p.h.rep.LeakedKeys++
	}
	p.h.mu.Unlock()
	choice, err := p.inner.Choose(ctx, req)
	if err != nil {
		return "", err
	}
	p.h.mu.Lock()
	if p.h.choices == nil {
		p.h.choices = map[string]int{}
	}
	p.h.choices[choice]++
	na := p.h.choices[choice]
	p.h.mu.Unlock()
	f := p.h.match("choose", choice, n, na)
	if f == nil {
		return choice, nil
	}
	tag := fmt.Sprintf("choose:%d:%s:%s", n, choice, f.Then)
	switch f.Then {
	case "hang":
		ctx = p.h.hang(ctx, n30Reached{Tag: tag, Action: choice, Steps: req.Steps, Spent: req.Spent})
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
	case "exit":
		p.h.note(tag)
		os.Exit(9)
	case "error":
		p.h.note(tag)
		return "", errors.New("synthetic: model unavailable")
	case "invalid":
		p.h.note(tag)
		return "teleport home", nil
	default:
		if strings.HasPrefix(f.Then, "propose:") {
			// A policy that insists on another offered option this time.
			p.h.note(tag)
			return strings.TrimPrefix(f.Then, "propose:"), nil
		}
	}
	return choice, nil
}

// TestNight30StressHelper is the body of the helper process. In a normal run it
// has nothing to do; it is not a test case and is never counted.
func TestNight30StressHelper(t *testing.T) {
	if os.Getenv(n30EnvHelper) != "1" {
		return
	}
	dir := os.Getenv(n30EnvDir)
	var plan []n30Fault
	_ = json.Unmarshal([]byte(os.Getenv(n30EnvPlan)), &plan)
	h := &n30Helper{dir: dir, plan: plan, id: os.Getenv(n30EnvID)}
	defer h.flush()

	switch os.Getenv(n30EnvMode) {
	case "dump":
		n30HelperDump(os.Getenv(n30EnvDB), os.Getenv(n30EnvID))
		os.Exit(0) // nothing else may reach stdout
	case "expirelease", "passdeadline":
		n30HelperClockJump(os.Getenv(n30EnvDB), os.Getenv(n30EnvID), os.Getenv(n30EnvMode))
		os.Exit(0)
	}
	st, err := mission.Open(os.Getenv(n30EnvDB))
	if err != nil {
		fmt.Fprintln(os.Stderr, "helper: open store:", err)
		os.Exit(10)
	}
	defer st.Close()
	sdb, err := missionhost.OpenSynthDB(os.Getenv(n30EnvDB))
	if err != nil {
		fmt.Fprintln(os.Stderr, "helper: open synth:", err)
		os.Exit(11)
	}
	defer sdb.Close()
	h.sdb = sdb
	layout := os.Getenv(n30EnvLayout)
	sw, err := missionhost.NewSynthWorld(sdb, h.id, layout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "helper: world:", err)
		os.Exit(12)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	atoi := func(s string) int { n, _ := strconv.Atoi(s); return n }
	follow, _ := time.ParseDuration(os.Getenv(n30EnvFollow))
	pace, _ := time.ParseDuration(os.Getenv(n30EnvPace))
	opt := missionhost.WorkerOptions{MaxSteps: atoi(os.Getenv(n30EnvSteps)), Progress: os.Stderr, Follow: follow, Pace: pace}

	w := &n30World{SynthWorld: sw, h: h}
	var inner mission.Policy = missionhost.OraclePolicy{Layout: missionhost.SynthLayouts()[layout]}
	if os.Getenv(n30EnvPolicy) == "memento" {
		// The real character-scoped memory policy around its offline chooser.
		inner = missionhost.NewMementoSynth(os.Getenv(n30EnvDB), sw)
	}
	p := &n30Policy{inner: inner, h: h}
	host := missionhost.New(st, nil)
	res, err := missionhost.RunWorker(ctx, host.Engine(), h.id, w, p, opt)
	h.flush()
	b, _ := json.Marshal(res)
	os.Stdout.Write(append(b, '\n'))
	if err != nil {
		fmt.Fprintln(os.Stderr, "helper:", err)
		os.Exit(harness.ExitCode(err))
	}
	os.Exit(0)
}

// n30HelperClockJump rewrites one stored timestamp into the past in the real
// database: the lease expiry (a crashed worker's lease runs out) or the
// mission deadline (the clock passes it).
func n30HelperClockJump(dbPath, id, mode string) {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		os.Exit(20)
	}
	defer db.Close()
	col := "lease_expires"
	if mode == "passdeadline" {
		col = "deadline"
	}
	if _, err := db.Exec(`UPDATE missions SET `+col+` = '2000-01-01T00:00:00Z' WHERE id = ?`, id); err != nil {
		fmt.Fprintln(os.Stderr, "helper: clock jump:", err)
		os.Exit(21)
	}
}

// n30HelperDump prints the private ledger, the mission row, the world state and
// the world log as one JSON document.
func n30HelperDump(dbPath, id string) {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		os.Exit(20)
	}
	defer db.Close()
	d := n30Dump{Events: []mission.Event{}, Log: []n30WorldLog{}}
	err = db.QueryRow(`SELECT id, state, reason, steps, spent, max_steps, max_spend, cursor, progress_json, pending_json, history_json,
		COALESCE(lease_token,'') FROM missions WHERE id = ?`, id).
		Scan(&d.Row.ID, &d.Row.State, &d.Row.Reason, &d.Row.Steps, &d.Row.Spent, &d.Row.MaxSteps, &d.Row.MaxSpend, &d.Row.Cursor,
			&d.Row.Progress, &d.Row.Pending, &d.Row.History, &d.Row.Lease)
	if errors.Is(err, sql.ErrNoRows) {
		fmt.Fprintln(os.Stderr, "helper: no such mission")
		os.Exit(22)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "helper: row:", err)
		os.Exit(23)
	}
	rows, err := db.Query(`SELECT seq, kind, action, reason, step, at, observation_json FROM mission_events WHERE mission_id = ? ORDER BY seq`, id)
	if err != nil {
		fmt.Fprintln(os.Stderr, "helper: events:", err)
		os.Exit(24)
	}
	for rows.Next() {
		var ev mission.Event
		var at, obs string
		if err := rows.Scan(&ev.Seq, &ev.Kind, &ev.Action, &ev.Reason, &ev.Step, &at, &obs); err != nil {
			fmt.Fprintln(os.Stderr, "helper: event:", err)
			os.Exit(25)
		}
		ev.ID = id
		if ev.At, err = time.Parse(time.RFC3339Nano, at); err != nil {
			fmt.Fprintln(os.Stderr, "helper: at:", err)
			os.Exit(26)
		}
		if obs != "" {
			o := mission.Observation{}
			if err := json.Unmarshal([]byte(obs), &o); err != nil {
				fmt.Fprintln(os.Stderr, "helper: observation:", err)
				os.Exit(27)
			}
			ev.Observation = &o
		}
		d.Events = append(d.Events, ev)
	}
	if err := rows.Err(); err != nil {
		fmt.Fprintln(os.Stderr, "helper: events:", err)
		os.Exit(28)
	}
	rows.Close()
	// The world tables exist once a worker has opened the synthetic world.
	var n int
	if err := db.QueryRow(`SELECT COUNT(1) FROM sqlite_master WHERE type = 'table' AND name IN ('missionhost_synth', 'missionhost_synth_log')`).Scan(&n); err != nil || n != 2 {
		_ = json.NewEncoder(os.Stdout).Encode(d)
		return
	}
	var raw string
	if err := db.QueryRow(`SELECT state FROM missionhost_synth WHERE mission_id = ?`, id).Scan(&raw); err == nil {
		_ = json.Unmarshal([]byte(raw), &d.World)
	} else if !errors.Is(err, sql.ErrNoRows) {
		fmt.Fprintln(os.Stderr, "helper: world:", err)
		os.Exit(29)
	}
	rows, err = db.Query(`SELECT action, room_key, state, at FROM missionhost_synth_log WHERE mission_id = ? ORDER BY id`, id)
	if err != nil {
		fmt.Fprintln(os.Stderr, "helper: world log:", err)
		os.Exit(30)
	}
	defer rows.Close()
	for rows.Next() {
		var l n30WorldLog
		if err := rows.Scan(&l.Action, &l.RoomKey, &l.State, &l.At); err != nil {
			fmt.Fprintln(os.Stderr, "helper: world log:", err)
			os.Exit(31)
		}
		d.Log = append(d.Log, l)
	}
	_ = json.NewEncoder(os.Stdout).Encode(d)
}
