package missionhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zax0rz/pawn-harness/internal/gemini"
	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/mission"
	"github.com/zax0rz/pawn-harness/internal/missionhost/missiontest"
)

var fixedNow = time.Date(2026, 12, 21, 3, 0, 0, 0, time.UTC)

func assignReq(goal string) AssignRequest {
	return AssignRequest{World: "synthetic-w1", Character: "tester", Goal: goal, MaxSteps: 40, MaxSpend: 10, Deadline: "2026-12-21T05:00:00Z"}
}

func newSynth(t *testing.T, id, layout string) *SynthWorld {
	t.Helper()
	db, err := OpenSynthDB(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	w, err := NewSynthWorld(db, id, layout)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestAssignValidation(t *testing.T) {
	h := New(missiontest.New(), func() time.Time { return fixedNow })
	cases := map[string]func(*AssignRequest){
		"goal":          func(r *AssignRequest) { r.Goal = "bread" },
		"non-utc":       func(r *AssignRequest) { r.Deadline = "2026-12-21T05:00:00+01:00" },
		"past":          func(r *AssignRequest) { r.Deadline = "2026-12-21T02:59:59Z" },
		"far":           func(r *AssignRequest) { r.Deadline = "2027-01-01T00:00:00Z" },
		"steps":         func(r *AssignRequest) { r.MaxSteps = 0 },
		"spend":         func(r *AssignRequest) { r.MaxSpend = -1 },
		"world-control": func(r *AssignRequest) { r.World = "w\x1b[31m" },
		"char-space":    func(r *AssignRequest) { r.Character = " c" },
		"empty-world":   func(r *AssignRequest) { r.World = "" },
	}
	for name, mut := range cases {
		r := assignReq(GoalWaterBread)
		mut(&r)
		if _, err := h.Assign(context.Background(), r); harness.ExitCode(err) != 2 {
			t.Errorf("%s: want invalid, got %v", name, err)
		}
	}
	st, err := h.Assign(context.Background(), assignReq(GoalBreadWater))
	if err != nil || st.State != "active" || st.Goal != GoalBreadWater || st.Deadline != "2026-12-21T05:00:00Z" {
		t.Fatalf("assign: %+v %v", st, err)
	}
}

// TestSyntheticBothOrders runs the oracle fixture through the worker for both goal
// orders on both layouts and verifies the world outcome independently of state.
func TestSyntheticBothOrders(t *testing.T) {
	for _, layout := range []string{"town", "loop"} {
		for _, goal := range []string{GoalWaterBread, GoalBreadWater} {
			t.Run(layout+"/"+goal, func(t *testing.T) {
				eng := missiontest.New()
				h := New(eng, func() time.Time { return fixedNow })
				st, err := h.Assign(context.Background(), assignReq(goal))
				if err != nil {
					t.Fatal(err)
				}
				w := newSynth(t, st.ID, layout)
				var progress bytes.Buffer
				res, err := RunWorker(context.Background(), eng, st.ID, w, OraclePolicy{Layout: SynthLayouts()[layout]}, WorkerOptions{Progress: &progress})
				if err != nil || res.Status.State != "completed" || res.Exit != "not_active" {
					t.Fatalf("worker: %+v %v", res, err)
				}
				final, _ := w.Observe(context.Background())
				if final.Bread != 1 || final.Skin != "full" || final.Room != SynthLayouts()[layout].Rooms[0].Name {
					t.Fatalf("world outcome: %+v", final)
				}
				// Order: the first effect observed must match the goal order.
				evs, _ := h.Events(context.Background(), EventsRequest{ID: st.ID})
				first := ""
				for _, ev := range evs.Events {
					if ev.Kind == "dispatch" && (ev.Action == "buy bread" || ev.Action == "fill skin fountain") {
						first = ev.Action
						break
					}
				}
				want := map[string]string{GoalWaterBread: "fill skin fountain", GoalBreadWater: "buy bread"}[goal]
				if first != want {
					t.Fatalf("first effect %q, want %q", first, want)
				}
				if n := strings.Count(progress.String(), "\n"); n != res.Calls {
					t.Fatalf("progress lines %d calls %d", n, res.Calls)
				}
			})
		}
	}
}

func TestNoRoomKeyOrReplyLeaks(t *testing.T) {
	eng := missiontest.New()
	h := New(eng, func() time.Time { return fixedNow })
	st, _ := h.Assign(context.Background(), assignReq(GoalWaterBread))
	w := newSynth(t, st.ID, "town")
	if _, err := RunWorker(context.Background(), eng, st.ID, w, OraclePolicy{Layout: SynthLayouts()["town"]}, WorkerOptions{}); err != nil {
		t.Fatal(err)
	}
	// Inject a key into a reason to prove redaction of store-provided text too.
	eng.SetReason(st.ID, "ended in "+w.roomKey(0)+"\x1b[31m red\x07")
	stat, _ := h.Status(context.Background(), IDRequest{ID: st.ID})
	evs, _ := h.Events(context.Background(), EventsRequest{ID: st.ID})
	blob, _ := json.Marshal([]any{stat, evs})
	for i := range SynthLayouts()["town"].Rooms {
		if bytes.Contains(blob, []byte(w.roomKey(i))) {
			t.Fatalf("room key %d leaked", i)
		}
	}
	for _, reply := range []string{"You walk", "You buy a loaf", "fill your skin"} {
		if bytes.Contains(blob, []byte(reply)) {
			t.Fatalf("raw reply %q leaked", reply)
		}
	}
	if bytes.Contains(blob, []byte("\x1b")) || bytes.Contains(blob, []byte(`\u001b`)) || bytes.Contains(blob, []byte(`\u0007`)) {
		t.Fatal("control characters leaked")
	}
	if !strings.Contains(stat.Reason, "[private]") || stat.Current.AtStart == nil || !*stat.Current.AtStart || stat.Start == nil || !*stat.Start.AtStart {
		t.Fatalf("status projection: %+v", stat)
	}
}

func TestEventCursorSemantics(t *testing.T) {
	eng := missiontest.New()
	h := New(eng, func() time.Time { return fixedNow })
	st, _ := h.Assign(context.Background(), assignReq(GoalWaterBread))
	w := newSynth(t, st.ID, "town")
	if _, err := RunWorker(context.Background(), eng, st.ID, w, OraclePolicy{Layout: SynthLayouts()["town"]}, WorkerOptions{MaxSteps: 3}); err != nil {
		t.Fatal(err)
	}
	var all []PublicEvent
	cursor := int64(0)
	for {
		page, err := h.Events(context.Background(), EventsRequest{ID: st.ID, After: cursor, Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Events) > 2 {
			t.Fatal("limit ignored")
		}
		for _, ev := range page.Events {
			if ev.Seq <= cursor {
				t.Fatalf("non-increasing seq %d after %d", ev.Seq, cursor)
			}
			cursor = ev.Seq
		}
		if page.NextCursor != cursor {
			t.Fatalf("next cursor %d want %d", page.NextCursor, cursor)
		}
		all = append(all, page.Events...)
		if !page.More {
			break
		}
	}
	stat, _ := h.Status(context.Background(), IDRequest{ID: st.ID})
	if cursor != stat.Cursor || int64(len(all)) != stat.Cursor {
		t.Fatalf("drained %d events to %d; status cursor %d", len(all), cursor, stat.Cursor)
	}
	empty, _ := h.Events(context.Background(), EventsRequest{ID: st.ID, After: cursor})
	if len(empty.Events) != 0 || empty.NextCursor != cursor || empty.More {
		t.Fatalf("empty page: %+v", empty)
	}
	for _, bad := range []EventsRequest{{ID: st.ID, After: -1}, {ID: st.ID, Limit: 501}, {ID: ""}, {ID: st.ID, After: cursor + 1}} {
		if _, err := h.Events(context.Background(), bad); harness.ExitCode(err) != 2 {
			t.Fatalf("%+v: want invalid, got %v", bad, err)
		}
	}
	if _, err := h.Events(context.Background(), EventsRequest{ID: "nope"}); harness.ExitCode(err) != 2 {
		t.Fatalf("unknown id: %v", err)
	}
}

func TestPausedAndTerminalDoNotDispatch(t *testing.T) {
	eng := missiontest.New()
	h := New(eng, func() time.Time { return fixedNow })
	st, _ := h.Assign(context.Background(), assignReq(GoalWaterBread))
	w := newSynth(t, st.ID, "town")
	pol := OraclePolicy{Layout: SynthLayouts()["town"]}
	if _, err := RunWorker(context.Background(), eng, st.ID, w, pol, WorkerOptions{MaxSteps: 2}); err != nil {
		t.Fatal(err)
	}
	acts := w.Actions
	if _, err := h.Pause(context.Background(), IDRequest{ID: st.ID}); err != nil {
		t.Fatal(err)
	}
	res, err := RunWorker(context.Background(), eng, st.ID, w, pol, WorkerOptions{})
	if err != nil || res.Calls != 0 || w.Actions != acts || res.Status.State != "paused" {
		t.Fatalf("paused worker dispatched: %+v %v actions %d->%d", res, err, acts, w.Actions)
	}
	if _, err := h.Pause(context.Background(), IDRequest{ID: st.ID}); harness.ExitCode(err) != 4 {
		t.Fatalf("double pause: %v", err)
	}
	if _, err := h.Resume(context.Background(), IDRequest{ID: st.ID}); err != nil {
		t.Fatal(err)
	}
	if s, err := h.Takeover(context.Background(), IDRequest{ID: st.ID}); err != nil || s.State != "takeover" || s.Terminal {
		t.Fatalf("takeover: %+v %v", s, err)
	}
	res, _ = RunWorker(context.Background(), eng, st.ID, w, pol, WorkerOptions{})
	if res.Calls != 0 || w.Actions != acts {
		t.Fatal("mission under takeover dispatched")
	}
	if s, err := h.Stop(context.Background(), IDRequest{ID: st.ID}); err != nil || !s.Terminal {
		t.Fatalf("stop after takeover: %+v %v", s, err)
	}
	res, _ = RunWorker(context.Background(), eng, st.ID, w, pol, WorkerOptions{})
	if res.Calls != 0 || w.Actions != acts {
		t.Fatal("stopped mission dispatched")
	}
	if _, err := h.Resume(context.Background(), IDRequest{ID: st.ID}); harness.ExitCode(err) != 4 {
		t.Fatalf("resume after stop: %v", err)
	}
}

func TestWorkerStepErrorNotRetried(t *testing.T) {
	eng := missiontest.New()
	h := New(eng, func() time.Time { return fixedNow })
	st, _ := h.Assign(context.Background(), assignReq(GoalWaterBread))
	eng.StepErr = errors.New("ambiguous outcome: lost reply for secret rk-deadbeef")
	w := newSynth(t, st.ID, "town")
	res, err := RunWorker(context.Background(), eng, st.ID, w, OraclePolicy{Layout: SynthLayouts()["town"]}, WorkerOptions{})
	if err == nil || eng.StepCalls != 1 || res.Exit != "step_error" {
		t.Fatalf("want one failed step, got steps=%d %+v %v", eng.StepCalls, res, err)
	}
	if strings.Contains(string(harness.MarshalErrorJSON(err)), "rk-") {
		t.Fatal("store error text leaked")
	}
}

func TestSynthWorldPersistsAndInvalidatesQuote(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "m.db")
	db, err := OpenSynthDB(path)
	if err != nil {
		t.Fatal(err)
	}
	w, _ := NewSynthWorld(db, "m9", "town")
	ctx := context.Background()
	o0, _ := w.Observe(ctx)
	if o0.Bread != 0 || o0.Skin != "empty" || o0.Price != 0 || o0.Gold != 20 {
		t.Fatalf("fresh: %+v", o0)
	}
	for _, a := range []string{"move north", "move north", "list"} {
		if _, err := w.Act(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	if o, _ := w.Observe(ctx); o.Price != 6 || o.Room != "Corner Bakery" {
		t.Fatalf("quote not preserved across passive observe: %+v", o)
	}
	_ = db.Close()
	db2, _ := OpenSynthDB(path)
	defer func() { _ = db2.Close() }()
	w2, _ := NewSynthWorld(db2, "m9", "town")
	o, _ := w2.Observe(ctx)
	if o.Room != "Corner Bakery" || o.Price != 6 || o.RoomKey != o0.RoomKey && o.RoomKey == "" {
		t.Fatalf("restart lost state: %+v", o)
	}
	if o, _ = w2.Act(ctx, "move south"); o.Price != 0 {
		t.Fatal("movement must invalidate quote")
	}
	var n int
	var first string
	_ = db2.QueryRow(`SELECT COUNT(*) FROM missionhost_synth_log WHERE mission_id = 'm9'`).Scan(&n)
	_ = db2.QueryRow(`SELECT action FROM missionhost_synth_log WHERE mission_id = 'm9' ORDER BY id LIMIT 1`).Scan(&first)
	if n != 5 || first != "init" {
		t.Fatalf("world log: %d rows, first %q", n, first)
	}
	if _, err := w2.Act(ctx, "finish"); err == nil {
		t.Fatal("controller action reached world")
	}
	if _, err := w2.Act(ctx, "say hello"); err == nil {
		t.Fatal("arbitrary command accepted")
	}
	if _, err := NewSynthWorld(db2, "m9", "loop"); err != nil {
		t.Fatal(err)
	}
	wl, _ := NewSynthWorld(db2, "m9", "loop")
	if _, err := wl.Observe(ctx); err == nil {
		t.Fatal("layout mismatch accepted")
	}
}

func TestLiveConfigAndChooser(t *testing.T) {
	env := map[string]string{
		EnvLive: "1", EnvLiveWorld: "dp-local", EnvLiveCharacter: "Pip", EnvLiveMemory: "/tmp/mem.db",
		harness.EnvGeminiKey: "k-test", EnvLiveCalls: "2",
	}
	get := func(k string) string { return env[k] }
	cfg, err := LiveConfigFromEnv(get)
	if err != nil || cfg.MaxCalls != 2 {
		t.Fatalf("cfg %+v %v", cfg, err)
	}
	for k, bad := range map[string]string{EnvLive: "yes", EnvLiveWorld: "", EnvLiveMemory: "rel/mem.db", harness.EnvGeminiKey: "", EnvLiveCalls: "0", EnvLiveView: "fancy"} {
		old := env[k]
		env[k] = bad
		if _, err := LiveConfigFromEnv(get); err == nil {
			t.Errorf("%s=%q accepted", k, bad)
		}
		env[k] = old
	}
	env[EnvLiveView] = "detailed"
	if c, err := LiveConfigFromEnv(get); err != nil || !c.Detailed || cfg.Detailed {
		t.Fatalf("view: %+v %v", c, err)
	}
	env[EnvLiveMemory] = ""
	env[EnvDB] = "/tmp/pawn.db"
	if c, err := LiveConfigFromEnv(get); err != nil || c.MemoryPath != "/tmp/pawn.db" {
		t.Fatalf("memory default: %+v %v", c, err)
	}
	env[EnvDB] = ""
	if _, err := LiveConfigFromEnv(get); err == nil {
		t.Fatal("no memory path and no PAWN_DB accepted")
	}
	env[EnvLiveMemory] = "/tmp/mem.db"
	if err := cfg.CheckScope(mission.Spec{Scope: mission.Scope{World: "dp-local", Character: "Other"}}); harness.ExitCode(err) != 3 {
		t.Fatalf("scope mismatch: %v", err)
	}
	if err := cfg.CheckScope(mission.Spec{Scope: mission.Scope{World: "dp-local", Character: "Pip"}}); err != nil {
		t.Fatal(err)
	}

	var gotCriteria map[string]string
	answer := "move north"
	c := NewChooser(cfg, func(_ context.Context, key, input, instr string, crit map[string]string) (gemini.Result, error) {
		if key != "k-test" || instr != LiveInstructions || input == "" {
			t.Errorf("bad call")
		}
		gotCriteria = crit
		return gemini.Result{Choice: answer}, nil
	})
	opts := []string{"move north", "list", "finish"}
	if ch, err := c.Choose(context.Background(), `{"goal":"x"}`, opts); err != nil || ch != "move north" || len(gotCriteria) != 3 {
		t.Fatalf("choose: %q %v %v", ch, err, gotCriteria)
	}
	if _, err := c.Choose(context.Background(), `{}`, []string{"list", "say hi"}); err == nil {
		t.Fatal("non-allowlisted option accepted")
	}
	if _, err := c.Choose(context.Background(), `{}`, []string{"list", "list"}); err == nil {
		t.Fatal("duplicate option accepted")
	}
	answer = "buy bread"
	if _, err := c.Choose(context.Background(), `{}`, opts); err == nil {
		t.Fatal("off-menu answer accepted")
	}
	if _, err := c.Choose(context.Background(), `{}`, opts); err == nil || c.Calls() != 2 {
		t.Fatalf("budget not enforced: calls %d err %v", c.Calls(), err)
	}
	if _, err := c.Choose(context.Background(), strings.Repeat("x", maxPromptBytes+1), opts); err == nil {
		t.Fatal("oversized prompt accepted")
	}
}

func TestClassifyStoreErrors(t *testing.T) {
	for raw, code := range map[string]int{
		"conflict: mission is terminal":        4,
		"denied: scope":                        3,
		"invalid: bad verb":                    2,
		"unavailable: observation unavailable": 5,
		"mission not found":                    2,
		"disk exploded at /home/x/secret":      5,
	} {
		err := classify(errors.New(raw))
		if harness.ExitCode(err) != code || strings.Contains(err.Error(), "/home") {
			t.Errorf("%q -> %v", raw, err)
		}
	}
}

func TestCleanText(t *testing.T) {
	got := cleanText("A\x1b[1;31mred\x1b[0m\nline​ rk-abc", []string{"rk-abc"})
	if got != "Ared line [private]" {
		t.Fatalf("got %q", got)
	}
	if n := len([]rune(cleanText(strings.Repeat("é", 500), nil))); n != maxTextRunes+1 {
		t.Fatalf("bound: %d", n)
	}
}

// A followed worker idles through pause and takeover without dispatching, then
// finishes after resume; the fake clock makes it deterministic.
func TestWorkerFollowsPauseAndResume(t *testing.T) {
	eng := missiontest.New()
	h := New(eng, func() time.Time { return fixedNow })
	st, _ := h.Assign(context.Background(), assignReq(GoalWaterBread))
	w := newSynth(t, st.ID, "town")
	pol := OraclePolicy{Layout: SynthLayouts()["town"]}
	ctx := context.Background()
	var polls, paces int
	var actsAtPause int
	sleep := func(_ context.Context, d time.Duration) error {
		switch d {
		case time.Second: // pace
			paces++
			if paces == 2 {
				_, _ = h.Pause(ctx, IDRequest{ID: st.ID})
				actsAtPause = w.Actions
			}
		case 7 * time.Millisecond: // poll
			polls++
			if w.Actions != actsAtPause {
				t.Errorf("dispatched while paused/takeover")
			}
			switch polls {
			case 3:
				_, _ = h.Takeover(ctx, IDRequest{ID: st.ID})
			case 5:
				_, _ = h.Resume(ctx, IDRequest{ID: st.ID})
			}
		default:
			t.Errorf("unexpected sleep %v", d)
		}
		return nil
	}
	res, err := RunWorker(ctx, eng, st.ID, w, pol, WorkerOptions{Pace: time.Second, Follow: time.Second, Poll: 7 * time.Millisecond, Sleep: sleep})
	if err != nil || res.Status.State != "completed" || polls != 5 {
		t.Fatalf("follow: %+v %v polls=%d", res, err, polls)
	}
	// Idle budget: a paused mission with Follow 21ms gives up after 3 polls.
	st2, _ := h.Assign(ctx, assignReq(GoalBreadWater))
	_, _ = h.Pause(ctx, IDRequest{ID: st2.ID})
	polls = 0
	res, err = RunWorker(ctx, eng, st2.ID, newSynth(t, st2.ID, "town"), pol, WorkerOptions{Follow: 21 * time.Millisecond, Poll: 7 * time.Millisecond, Sleep: func(context.Context, time.Duration) error { polls++; return nil }})
	if err != nil || res.Exit != "not_active" || res.Calls != 0 || polls != 3 {
		t.Fatalf("idle budget: %+v %v polls=%d", res, err, polls)
	}
}

func TestEventsLongPoll(t *testing.T) {
	eng := missiontest.New()
	h := New(eng, func() time.Time { return fixedNow })
	ctx := context.Background()
	st, _ := h.Assign(ctx, assignReq(GoalWaterBread))
	var slept time.Duration
	h.sleep = func(_ context.Context, d time.Duration) error {
		slept += d
		if slept == 750*time.Millisecond {
			_, _ = h.Pause(ctx, IDRequest{ID: st.ID})
		}
		return nil
	}
	page, err := h.Events(ctx, EventsRequest{ID: st.ID, After: 1, WaitMS: 5000})
	if err != nil || len(page.Events) != 1 || page.Events[0].Action != "pause" || slept != 750*time.Millisecond {
		t.Fatalf("long poll: %+v %v slept %v", page, err, slept)
	}
	slept = 0
	page, _ = h.Events(ctx, EventsRequest{ID: st.ID, After: page.NextCursor, WaitMS: 600})
	if len(page.Events) != 0 || slept != 600*time.Millisecond {
		t.Fatalf("timeout: %+v slept %v", page, slept)
	}
	_, _ = h.Stop(ctx, IDRequest{ID: st.ID})
	slept = 0
	page, _ = h.Events(ctx, EventsRequest{ID: st.ID, After: page.NextCursor + 1, WaitMS: 5000})
	if !page.Terminal || slept != 0 {
		t.Fatalf("terminal must not wait: %+v slept %v", page, slept)
	}
	if _, err := h.Events(ctx, EventsRequest{ID: st.ID, WaitMS: 30001}); harness.ExitCode(err) != 2 {
		t.Fatalf("wait bound: %v", err)
	}
}
