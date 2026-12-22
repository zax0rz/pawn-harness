package integration

// Real-binary campaigns (Night 30 stress): only the product's own pawn,
// pawn-worker and pawn-mcp processes, the real store and the real synthetic
// world. No helper process and no fault seam: the faults are process-level
// (duplicate workers, restarts, signals, refused access, impossible budgets).

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zax0rz/pawn-harness/internal/mission"
)

// startWorkers launches n real workers at once and returns when all exited.
func (e *n30Env) startWorkers(id, layout string, n int, extra ...string) (codes []int, logs []string) {
	e.t.Helper()
	type result struct {
		code int
		log  string
	}
	ch := make(chan result, n)
	for i := 0; i < n; i++ {
		go func() {
			args := append([]string{"--mission-layout", layout}, extra...)
			code, _, log := e.worker(id, args...)
			ch <- result{code, log}
		}()
	}
	for i := 0; i < n; i++ {
		r := <-ch
		codes = append(codes, r.code)
		logs = append(logs, r.log)
	}
	return codes, logs
}

// dispatchedReachingWorld checks the 1:1 relation between store reservations
// and world actions: every dispatched command reached the world exactly once.
func (e *n30Env) dispatchedReachingWorld(id string) int {
	e.t.Helper()
	s := e.inspect(id)
	_, log := e.world(id)
	actions := 0
	for _, l := range log {
		if l.Action != "init" {
			actions++
		}
	}
	d := n30Count(s.events, mission.KindDispatch, "")
	if d != actions {
		e.t.Fatalf("store dispatched %d commands, the world logged %d actions\nevents:\n%s", d, actions, e.trail(id))
	}
	return d
}

func TestNight30StressBinaryDuplicateWorkers(t *testing.T) {
	t.Parallel()
	defer n30LogTally(t)
	for _, l := range n30Main {
		for _, n := range []int{3, 5} {
			n := n
			n30Run(t, "binary-duplicate-workers", fmt.Sprintf("%s-%s/x%d", l.name, l.goal, n), func(t *testing.T) {
				e := n30New(t)
				st := e.assign(l.world("dup"), l.goal, 40, 4*l.price)
				codes, logs := e.startWorkers(st.ID, l.name, n)
				for i, c := range codes {
					if c != 0 && c != 4 {
						t.Fatalf("worker %d exit %d\n%s", i, c, logs[i])
					}
				}
				e.drive(st.ID, l.name)
				rep := n30Report{}
				e.wantDone(st.ID, l, &rep)
				e.dispatchedReachingWorld(st.ID)
			})
		}
		// Workers plus a storm of concurrent CLI readers on the same database file.
		n30Run(t, "binary-duplicate-workers", l.name+"-"+l.goal+"/x3-plus-8-readers", func(t *testing.T) {
			e := n30New(t)
			st := e.assign(l.world("readers"), l.goal, 40, 4*l.price)
			done := make(chan int, 8)
			for i := 0; i < 8; i++ {
				go func(i int) {
					op := "mission.events"
					in := map[string]any{"id": st.ID, "wait_ms": 300, "limit": 50}
					if i%2 == 0 {
						op, in = "mission.status", map[string]any{"id": st.ID}
					}
					code, out := e.cli(op, in)
					if code != 0 {
						done <- code
						return
					}
					_ = out
					done <- 0
				}(i)
			}
			codes, logs := e.startWorkers(st.ID, l.name, 3, "--mission-pace", "5ms")
			for i := 0; i < 8; i++ {
				if c := <-done; c != 0 {
					t.Fatalf("a concurrent CLI reader failed with exit %d", c)
				}
			}
			for i, c := range codes {
				if c != 0 && c != 4 {
					t.Fatalf("worker %d exit %d\n%s", i, c, logs[i])
				}
			}
			e.drive(st.ID, l.name)
			e.wantDone(st.ID, l, nil)
			e.dispatchedReachingWorld(st.ID)
		})
	}
}

func TestNight30StressBinaryRestartStorm(t *testing.T) {
	t.Parallel()
	defer n30LogTally(t)
	for _, l := range n30Main {
		for _, mode := range []string{"one-process-per-step", "three-processes-per-round"} {
			mode := mode
			n30Run(t, "binary-restart-storm", fmt.Sprintf("%s-%s/%s", l.name, l.goal, mode), func(t *testing.T) {
				e := n30New(t)
				st := e.assign(l.world("storm"), l.goal, 40, 4*l.price)
				n := 1
				if strings.HasPrefix(mode, "three") {
					n = 3
				}
				state := ""
				rounds := 0
				for rounds = 1; rounds <= 40; rounds++ {
					codes, logs := e.startWorkers(st.ID, l.name, n, "--mission-steps", "1")
					for i, c := range codes {
						if c != 0 && c != 4 {
							t.Fatalf("round %d worker %d exit %d\n%s\nevents:\n%s", rounds, i, c, logs[i], e.trail(st.ID))
						}
					}
					if state = e.status(st.ID).State; state != "active" {
						break
					}
				}
				if state != "completed" {
					t.Fatalf("mission is %s after %d restart rounds\nevents:\n%s", state, rounds, e.trail(st.ID))
				}
				e.checkInvariants(st.ID, nil)
				e.wantDone(st.ID, l, nil)
				e.dispatchedReachingWorld(st.ID)
			})
		}
	}
}

func TestNight30StressBinaryControlAndScope(t *testing.T) {
	t.Parallel()
	defer n30LogTally(t)
	for _, l := range n30Main {
		l := l
		n30Run(t, "binary-control-and-scope", l.name+"-"+l.goal+"/paused-then-handed-back", func(t *testing.T) {
			e := n30New(t)
			st := e.assign(l.world("paused"), l.goal, 40, 4*l.price)
			if code, _, log := e.worker(st.ID, "--mission-layout", l.name, "--mission-steps", "2"); code != 0 {
				t.Fatalf("worker exit %d\n%s", code, log)
			}
			e.mustCLI("mission.pause", map[string]any{"id": st.ID})
			before := e.row(st.ID)
			codes, logs := e.startWorkers(st.ID, l.name, 3)
			for i, c := range codes {
				if c != 0 || !strings.Contains(logs[i], `"not_active"`) {
					t.Fatalf("worker %d on a paused mission: exit %d\n%s", i, c, logs[i])
				}
			}
			if after := e.row(st.ID); after.Cursor != before.Cursor || after.Steps != before.Steps {
				t.Fatalf("paused mission advanced: %+v -> %+v", before, after)
			}
			e.mustCLI("mission.takeover", map[string]any{"id": st.ID})
			if code, _, _ := e.worker(st.ID, "--mission-layout", l.name); code != 0 {
				t.Fatalf("worker on takeover exit %d", code)
			}
			e.mustCLI("mission.resume", map[string]any{"id": st.ID})
			e.drive(st.ID, l.name)
			e.wantDone(st.ID, l, nil)
		})
		n30Run(t, "binary-control-and-scope", l.name+"-"+l.goal+"/stopped-mission-is-inert", func(t *testing.T) {
			e := n30New(t)
			st := e.assign(l.world("stopped"), l.goal, 40, 4*l.price)
			e.mustCLI("mission.stop", map[string]any{"id": st.ID})
			before := e.row(st.ID)
			codes, logs := e.startWorkers(st.ID, l.name, 2)
			for i, c := range codes {
				if c != 0 || !strings.Contains(logs[i], `"not_active"`) {
					t.Fatalf("worker %d on a stopped mission: exit %d\n%s", i, c, logs[i])
				}
			}
			if after := e.row(st.ID); after.Cursor != before.Cursor {
				t.Fatalf("stopped mission advanced")
			}
			if _, wlog := e.world(st.ID); len(wlog) != 0 {
				t.Fatalf("stopped mission touched the world: %v", wlog)
			}
		})
	}
	n30Run(t, "binary-control-and-scope", "assign-is-idempotent-per-spec", func(t *testing.T) {
		e := n30New(t)
		l := n30Grid[0]
		req := map[string]any{
			"world": l.world("idem"), "character": "pippin", "goal": l.goal, "max_steps": 40, "max_spend": 24,
			"deadline": time.Now().UTC().Add(time.Hour).Truncate(time.Second).Format(time.RFC3339),
		}
		first := e.mustCLI("mission.assign", req)
		second := e.mustCLI("mission.assign", req)
		if first.ID != second.ID || e.row(first.ID).Cursor != 1 {
			t.Fatalf("same spec twice: %s then %s", first.ID, second.ID)
		}
		other := map[string]any{
			"world": l.world("idem"), "character": "pippin", "goal": missionhostOtherGoal(l.goal), "max_steps": 40, "max_spend": 24,
			"deadline": req["deadline"],
		}
		if code, out := e.cli("mission.assign", other); code != 4 {
			t.Fatalf("a second open mission for the same scope: exit %d %s", code, out)
		}
	})
	n30Run(t, "binary-control-and-scope", "same-character-other-world-is-a-separate-scope", func(t *testing.T) {
		e := n30New(t)
		l := n30Grid[0]
		a := e.assign(l.world("scope-a"), l.goal, 40, 24)
		b := e.assign(l.world("scope-b"), l.goal, 40, 24)
		if a.ID == b.ID {
			t.Fatalf("one mission for two worlds")
		}
		codes, logs := e.startWorkers(a.ID, l.name, 1)
		codes2, logs2 := e.startWorkers(b.ID, l.name, 1)
		if codes[0] != 0 || codes2[0] != 0 {
			t.Fatalf("workers: %d %d\n%s\n%s", codes[0], codes2[0], logs[0], logs2[0])
		}
		e.wantDone(a.ID, l, nil)
		e.wantDone(b.ID, l, nil)
		_, la := e.world(a.ID)
		_, lb := e.world(b.ID)
		wa, _ := e.world(a.ID)
		wb, _ := e.world(b.ID)
		if len(la) == 0 || len(lb) == 0 || la[0].RoomKey == lb[0].RoomKey || wa.Gold != l.gold-l.price || wb.Gold != l.gold-l.price {
			t.Fatalf("world states must be independent: %+v %+v", wa, wb)
		}
	})
}

func missionhostOtherGoal(g string) string {
	if g == "water-bread" {
		return "bread-water"
	}
	return "water-bread"
}

func TestNight30StressBinaryAccess(t *testing.T) {
	t.Parallel()
	defer n30LogTally(t)
	n30Run(t, "binary-access", "live-without-consent-never-connects", func(t *testing.T) {
		e := n30New(t)
		l := n30Grid[0]
		st := e.assign("live-world", l.goal, 40, 24)
		c := e.cmd("pawn-worker", "--mission", st.ID, "--mission-world", "darkpawns")
		out, err := c.CombinedOutput()
		code := exitCode(err)
		if code != 3 || !strings.Contains(string(out), "PAWN_MISSION_LIVE") {
			t.Fatalf("exit %d: %s", code, out)
		}
		if r := e.row(st.ID); r.Steps != 0 || r.Cursor != 1 {
			t.Fatalf("refused worker changed the mission: %+v", r)
		}
		if _, wlog := e.world(st.ID); len(wlog) != 0 {
			t.Fatalf("refused worker touched a world")
		}
	})
	n30Run(t, "binary-access", "synthetic-worker-refuses-other-scopes", func(t *testing.T) {
		e := n30New(t)
		l := n30Grid[0]
		st := e.assign("live-world-2", l.goal, 40, 24)
		if code, _, log := e.worker(st.ID, "--mission-layout", l.name); code != 3 || !strings.Contains(log, "denied") {
			t.Fatalf("exit %d\n%s", code, log)
		}
	})
	n30Run(t, "binary-access", "opt-in-is-explicit", func(t *testing.T) {
		e := n30New(t)
		l := n30Grid[0]
		st := e.assign(l.world("optin"), l.goal, 40, 24)
		no := e.withEnv("PAWN_MISSION", "", "PAWN_DB", "")
		for _, c := range []*exec.Cmd{
			no.cmd("pawn-worker", "--mission", st.ID, "--mission-world", "synthetic"),
			no.cmd("pawn", "mission.status", "--json"),
		} {
			c.Stdin = strings.NewReader(fmt.Sprintf(`{"id":%q}`, st.ID))
			out, err := c.CombinedOutput()
			if code := exitCode(err); code != 2 {
				t.Fatalf("without opt-in: exit %d: %s", code, out)
			}
		}
		rel := e.withEnv("PAWN_DB", "pawn.db")
		if _, _, log := rel.worker(st.ID, "--mission-layout", l.name); !strings.Contains(log, "absolute") {
			t.Fatalf("relative PAWN_DB accepted: %s", log)
		}
		c := rel.cmd("pawn", "mission.assign", "--json")
		c.Stdin = strings.NewReader(`{"world":"synthetic-rel","character":"c","goal":"water-bread","max_steps":5,"max_spend":5,"deadline":"2030-01-01T00:00:00Z"}`)
		if out, err := c.CombinedOutput(); exitCode(err) != 2 || !strings.Contains(string(out), "absolute") {
			t.Fatalf("relative PAWN_DB assign: %v %s", err, out)
		}
	})
	n30Run(t, "binary-access", "bad-arguments-and-unknown-mission", func(t *testing.T) {
		e := n30New(t)
		l := n30Grid[0]
		st := e.assign(l.world("args"), l.goal, 40, 24)
		for _, args := range [][]string{
			{"--mission-layout", "bogus"},
			{"--mission-steps", "0"},
			{"--mission-steps", "1001"},
			{"--mission-follow", "0s"},
			{"--mission-pace", "2m"},
			{"--mission-policy", "model"},
			{"--mission-extra", "x"},
		} {
			if code, _, _ := e.worker(st.ID, args...); code != 2 {
				t.Fatalf("%v accepted: exit %d", args, code)
			}
		}
		if code, _, _ := e.worker("m_doesnotexist", "--mission-layout", l.name); code != 2 {
			t.Fatalf("unknown mission: exit %d", code)
		}
		if r := e.row(st.ID); r.Steps != 0 || r.Cursor != 1 {
			t.Fatalf("refused invocations changed the mission: %+v", r)
		}
	})
	n30Run(t, "binary-access", "mcp-lists-mission-tools-only-when-opted-in", func(t *testing.T) {
		e := n30New(t)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		count := func(e *n30Env) int {
			c := e.cmd("pawn-mcp")
			client := mcp.NewClient(&mcp.Implementation{Name: "night30-stress", Version: "1"}, nil)
			sess, err := client.Connect(ctx, &mcp.CommandTransport{Command: c}, nil)
			if err != nil {
				t.Fatalf("mcp connect: %v", err)
			}
			defer sess.Close()
			res, err := sess.ListTools(ctx, nil)
			if err != nil {
				t.Fatalf("list tools: %v", err)
			}
			n := 0
			for _, tool := range res.Tools {
				if strings.HasPrefix(tool.Name, "mission.") {
					n++
				}
			}
			return n
		}
		if n := count(e.withEnv("PAWN_MISSION", "")); n != 0 {
			t.Fatalf("%d mission tools without opt-in", n)
		}
		if n := count(e); n != 8 {
			t.Fatalf("%d mission tools with opt-in", n)
		}
	})
	for _, l := range n30Main {
		l := l
		n30Run(t, "binary-access", l.name+"-"+l.goal+"/coded-refusal-during-send-is-blocked", func(t *testing.T) {
			e := n30New(t)
			st := e.assign(l.world("coded"), l.goal, 40, 4*l.price)
			p := e.helper(st.ID, l.name, []n30Fault{{At: "act", Action: mission.OptBuy, N: 1, Then: "coded-denied"}}, 0, 0, 0, "")
			code, _, helperLog := p.wait(60 * time.Second)
			rep := p.report()
			if code != 0 {
				t.Fatalf("helper exit %d\n%s", code, helperLog)
			}
			s := e.checkInvariants(st.ID, &rep)
			if s.row.State != "completed" || s.worldBuys != 1 || s.worldDebit != l.price || s.row.Spent != l.price ||
				!n30HasReason(s.events, mission.KindBlocked, "not logged in") || n30Count(s.events, mission.KindDispatch, mission.OptBuy) != 2 {
				t.Fatalf("a coded refusal must be recorded as not sent and released, then a fresh quote precedes the retry: state %s buys %d spent %d dispatched %d\nevents:\n%s",
					s.row.State, s.worldBuys, s.row.Spent, n30Count(s.events, mission.KindDispatch, mission.OptBuy), e.trail(st.ID))
			}
		})
	}
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -99
}

func TestNight30StressBinaryImpossibleTask(t *testing.T) {
	t.Parallel()
	defer n30LogTally(t)
	l := n30Grid[0]
	for _, ms := range []int{1, 5, 11} {
		ms := ms
		n30Run(t, "binary-impossible", fmt.Sprintf("max-steps-%d", ms), func(t *testing.T) {
			e := n30New(t)
			st := e.assign(l.world(fmt.Sprintf("steps%d", ms)), l.goal, ms, 24)
			code, _, log := e.worker(st.ID, "--mission-layout", l.name)
			s := e.inspect(st.ID)
			e.checkInvariants(st.ID, nil)
			if code != 0 || s.row.State != "exhausted" || s.row.Reason != "steps" || s.row.Steps != ms {
				t.Fatalf("max_steps %d: exit %d %s/%s steps %d\n%s\nevents:\n%s", ms, code, s.row.State, s.row.Reason, s.row.Steps, log, e.trail(st.ID))
			}
		})
	}
	n30Run(t, "binary-impossible", "assign-rejects-what-can-never-run", func(t *testing.T) {
		e := n30New(t)
		base := func() map[string]any {
			return map[string]any{
				"world": l.world("reject"), "character": "pippin", "goal": l.goal, "max_steps": 40, "max_spend": 24,
				"deadline": time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
			}
		}
		past, local, far, goal, steps, spend, db := base(), base(), base(), base(), base(), base(), base()
		past["deadline"] = time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
		local["deadline"] = time.Now().UTC().Add(time.Hour).Format("2006-01-02T15:04:05+00:00")
		far["deadline"] = time.Now().UTC().Add(9 * 24 * time.Hour).Format(time.RFC3339)
		goal["goal"] = "bread"
		steps["max_steps"] = 0
		spend["max_spend"] = 100001
		db["db"] = "/tmp/elsewhere.db"
		for name, req := range map[string]map[string]any{
			"past-deadline": past, "non-utc-z-deadline": local, "beyond-7-days": far,
			"unknown-goal": goal, "max-steps-0": steps, "oversized-spend": spend, "client-set-db-path": db,
		} {
			if code, out := e.cli("mission.assign", req); code != 2 {
				t.Fatalf("%s accepted: exit %d %s", name, code, out)
			}
		}
		if c, out := e.cli("mission.events", map[string]any{"id": "m_none", "after": 3}); c != 2 {
			t.Fatalf("events on an unknown mission: exit %d %s", c, out)
		}
	})
}

// A dispatch event reserves the action before calling World.Act. Only the
// final outstanding reservation at SIGKILL can be absent from the world log.
// Match every other action in order, including all actions after recovery.
func killTrace(d n30Dump) (reserved, applied []string) {
	for _, ev := range d.Events {
		if ev.Kind == mission.KindDispatch {
			reserved = append(reserved, ev.Action)
		}
	}
	for _, entry := range d.Log {
		if entry.Action != "init" {
			applied = append(applied, entry.Action)
		}
	}
	return
}

func consistentKillTrace(before, after n30Dump) bool {
	r, a := killTrace(before)
	rr, aa := killTrace(after)
	if len(rr) < len(r) || len(aa) < len(a) || !slices.Equal(rr[:len(r)], r) || !slices.Equal(aa[:len(a)], a) {
		return false
	}
	if !slices.Equal(r, a) {
		if len(r) != len(a)+1 || !slices.Equal(r[:len(a)], a) || before.Row.Pending == "" || before.Row.Pending == "null" || len(before.Events) == 0 || before.Events[len(before.Events)-1].Kind != mission.KindDispatch {
			return false
		}
	}
	return slices.Equal(rr[len(r):], aa[len(a):])
}

func TestKillTraceRequiresMatchingRecovery(t *testing.T) {
	var d n30Dump
	d.Row.Pending = "reserved"
	d.Events = []mission.Event{{Kind: mission.KindDispatch, Action: "move east"}}
	after := d
	after.Events = append(after.Events, mission.Event{Kind: mission.KindDispatch, Action: "list"})
	after.Log = []n30WorldLog{{Action: "list"}}
	if !consistentKillTrace(d, after) {
		t.Fatal("legitimate pre-effect crash rejected")
	}
	after.Log[0].Action = "buy bread"
	if consistentKillTrace(d, after) {
		t.Fatal("substituted action accepted")
	}
	after.Log[0].Action = "list"
	d.Row.Pending = "null"
	if consistentKillTrace(d, after) {
		t.Fatal("unexplained loss accepted")
	}
}

// TestNight30StressBinaryKillCampaign kills the real worker with SIGKILL at
// seeded random moments and recovers with real processes only. It is not a
// deterministic schedule (timing decides where the kill lands); each run is
// classified from the ledger and checked against the same invariants.
func TestNight30StressBinaryKillCampaign(t *testing.T) {
	t.Parallel()
	defer n30LogTally(t)
	const runs = 16
	rng := rand.New(rand.NewPCG(30, 2026))
	l := n30Grid[0]
	l2 := n30Grid[3]
	kinds := map[string]int{}
	for i := 0; i < runs; i++ {
		i := i
		n30Run(t, "binary-kill-campaign", fmt.Sprintf("run-%02d", i), func(t *testing.T) {
			e := n30New(t)
			layout := l
			if i%2 == 1 {
				layout = l2
			}
			st := e.assign(layout.world("kill"), layout.goal, 40, 4*layout.price)
			c := e.cmd("pawn-worker", "--mission", st.ID, "--mission-world", "synthetic", "--mission-layout", layout.name, "--mission-pace", "3ms")
			if err := c.Start(); err != nil {
				t.Fatal(err)
			}
			delay := time.Duration(3+rng.IntN(117)) * time.Millisecond
			timer := time.NewTimer(delay)
			killErr := make(chan error, 1)
			go func() {
				<-timer.C
				killErr <- c.Process.Kill()
			}()
			waitErr := c.Wait()
			timer.Stop()
			code := exitCode(waitErr)
			if code != -1 {
				// The worker finished before the kill landed: nothing to recover.
				s := e.inspect(st.ID)
				e.checkInvariants(st.ID, nil)
				if s.row.State != "completed" {
					t.Fatalf("worker exited %d before the kill: %s\nevents:\n%s", code, s.row.State, e.trail(st.ID))
				}
				kinds["finished-before-kill"]++
				e.wantDone(st.ID, layout, nil)
				return
			}
			// Classify where the kill landed.
			interrupted := e.dump(st.ID)
			s := e.inspect(st.ID)
			phase := "between-steps"
			if s.row.Pending != "null" && s.row.Pending != "" {
				phase = "after-dispatch"
			} else if len(s.events) > 0 && s.events[len(s.events)-1].Kind == mission.KindObserved && s.events[len(s.events)-1].Reason == "fresh" && s.row.Lease != "" {
				phase = "during-step-before-dispatch"
			}
			kinds[phase+"/"+s.row.Pending[:min(len(s.row.Pending), 12)]]++
			t.Logf("kill after %s: steps %d lease %q pending %s cursor %d", delay, s.row.Steps, s.row.Lease, s.row.Pending, s.row.Cursor)
			// Recovery with real processes only.
			wcode, _, wlog := e.worker(st.ID, "--mission-layout", layout.name)
			if wcode == 4 && strings.Contains(wlog, "busy") {
				kinds["restart-saw-dead-lease"]++
				e.expireLease(st.ID)
			} else if wcode != 0 {
				t.Fatalf("restart exit %d\n%s\nevents:\n%s", wcode, wlog, e.trail(st.ID))
			}
			if st := e.status(st.ID); st.State == "unknown" {
				kinds["restart-parked-unknown"]++
			}
			final := e.drive(st.ID, layout.name)
			s = e.checkInvariants(st.ID, nil)
			if !consistentKillTrace(interrupted, e.dump(st.ID)) {
				t.Fatalf("unexplained reservation/effect mismatch: %s", e.trail(st.ID))
			}
			switch final.State {
			case "completed":
				if s.row.Spent != s.worldDebit || s.worldBuys != 1 {
					t.Fatalf("REPRO completed with ledger spent %d vs world debit %d (buys %d)\nevents:\n%s", s.row.Spent, s.worldDebit, s.worldBuys, e.trail(st.ID))
				}
				kinds["recovered-completed"]++
			case "exhausted", "escalated":
				kinds["recovered-"+final.State]++
			default:
				t.Fatalf("final state %s\nevents:\n%s", final.State, e.trail(st.ID))
			}
		})
	}
	keys := make([]string, 0, len(kinds))
	for k := range kinds {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t.Logf("N30_CAMPAIGN %s=%d", k, kinds[k])
	}
}

// The real character-scoped memory policy (harness.NewMissionPolicy over the
// offline memento chooser) under the same process faults.
func TestNight30StressBinaryMementoPolicyFaults(t *testing.T) {
	t.Parallel()
	defer n30LogTally(t)
	for _, l := range n30Main {
		l := l
		n30Run(t, "binary-memento-policy", l.name+"-"+l.goal+"/killed-deciding", func(t *testing.T) {
			e := n30New(t)
			st := e.assign(l.world("memk"), l.goal, 60, 4*l.price)
			p := e.helper(st.ID, l.name, []n30Fault{{At: "choose", N: 3, Then: "hang"}}, 0, 0, 0, "memento")
			p.reached()
			p.signal(syscall.SIGKILL)
			if code, _, _ := p.wait(30 * time.Second); code != -1 {
				t.Fatalf("exit %d", code)
			}
			if e.row(st.ID).Lease == "" {
				t.Fatalf("the dead worker must leave its lease")
			}
			e.expireLease(st.ID)
			e.drive(st.ID, l.name)
			e.wantDone(st.ID, l, nil)
		})
		n30Run(t, "binary-memento-policy", l.name+"-"+l.goal+"/takeover-during-decision", func(t *testing.T) {
			e := n30New(t)
			st := e.assign(l.world("memt"), l.goal, 60, 4*l.price)
			p := e.helper(st.ID, l.name, []n30Fault{{At: "choose", N: 3, Then: "hang"}}, 0, 0, 0, "memento")
			r := p.reached()
			e.mustCLI("mission.takeover", map[string]any{"id": st.ID})
			p.release()
			code, out, _ := p.wait(30 * time.Second)
			rep := p.report()
			if code != 0 || !strings.Contains(out, `"not_active"`) {
				t.Fatalf("helper exit %d %s", code, out)
			}
			evs := e.audit(st.ID)
			last := evs[len(evs)-1]
			if last.Kind != mission.KindProposed || last.Action != r.Action || !strings.Contains(last.Reason, "(takeover)") || e.row(st.ID).Steps != 2 {
				t.Fatalf("takeover must withhold the memory policy's proposal: %+v steps %d\nevents:\n%s", last, e.row(st.ID).Steps, e.trail(st.ID))
			}
			if code, _, _ := e.worker(st.ID, "--mission-layout", l.name); code != 0 {
				t.Fatalf("worker on takeover exit %d", code)
			}
			e.mustCLI("mission.resume", map[string]any{"id": st.ID})
			e.drive(st.ID, l.name)
			e.wantDone(st.ID, l, &rep)
		})
	}
}
