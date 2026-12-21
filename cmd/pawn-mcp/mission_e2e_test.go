package main

// Cross-process mission acceptance: the CLI assigns and exits, an explicitly launched
// pawn-worker advances the synthetic mission in separate processes, and fresh pawn-mcp
// processes reattach by cursor, pause, resume and observe completion. It requires the
// real mission Store; against the throwaway stub it skips with an explicit reason.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zax0rz/pawn-harness/internal/mission"
	"github.com/zax0rz/pawn-harness/internal/missionhost"
)

var missionBinDir string

func TestMain(m *testing.M) {
	code := m.Run()
	if missionBinDir != "" {
		_ = os.RemoveAll(missionBinDir)
	}
	os.Exit(code)
}

var buildMissionBins = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "pawn-mission-e2e-")
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	for _, name := range []string{"pawn", "pawn-mcp", "pawn-worker"} {
		cmd := exec.CommandContext(ctx, "go", "build", "-o", filepath.Join(dir, name), "../"+name)
		if out, err := cmd.CombinedOutput(); err != nil {
			_ = os.RemoveAll(dir)
			return "", fmt.Errorf("build %s: %v\n%s", name, err, out)
		}
	}
	missionBinDir = dir
	return dir, nil
})

type missionE2E struct {
	t   *testing.T
	bin string
	env []string
}

func newMissionE2E(t *testing.T) *missionE2E {
	t.Helper()
	if testing.Short() {
		t.Skip("builds binaries")
	}
	// Skip only for the throwaway stub store; any other Open failure is a failure.
	if st, err := mission.Open(filepath.Join(t.TempDir(), "probe.db")); err != nil {
		if strings.Contains(err.Error(), "pending integration") {
			t.Skip("mission Store not integrated in this tree (stub.go); cross-process acceptance needs the real store")
		}
		t.Fatalf("mission.Open: %v", err)
	} else if st != nil {
		_ = st.Close()
	}
	dir, err := buildMissionBins()
	if err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(t.TempDir(), "pawn.db")
	return &missionE2E{t: t, bin: dir, env: []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "PAWN_MISSION=1", "PAWN_DB=" + db,
	}}
}

func (e *missionE2E) cli(op string, in any) (int, []byte) {
	e.t.Helper()
	b, _ := json.Marshal(in)
	cmd := exec.Command(filepath.Join(e.bin, "pawn"), op, "--json")
	cmd.Env = e.env
	cmd.Stdin = bytes.NewReader(b)
	out, _ := cmd.Output()
	return cmd.ProcessState.ExitCode(), out
}

func (e *missionE2E) worker(args ...string) (int, missionhost.WorkerResult, string) {
	e.t.Helper()
	cmd := exec.Command(filepath.Join(e.bin, "pawn-worker"), args...)
	cmd.Env = e.env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	_ = cmd.Run()
	var res missionhost.WorkerResult
	_ = json.Unmarshal(stdout.Bytes(), &res)
	return cmd.ProcessState.ExitCode(), res, stdout.String() + stderr.String()
}

func (e *missionE2E) mcp() *mcp.ClientSession {
	e.t.Helper()
	cmd := exec.Command(filepath.Join(e.bin, "pawn-mcp"))
	cmd.Env = e.env
	client := mcp.NewClient(&mcp.Implementation{Name: "mission-e2e", Version: "1"}, nil)
	sess, err := client.Connect(e.t.Context(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		e.t.Fatalf("mcp connect: %v", err)
	}
	return sess
}

func callTool[T any](t *testing.T, s *mcp.ClientSession, name string, args any) (T, string) {
	t.Helper()
	res, err := s.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var out T
	text := ""
	if len(res.Content) > 0 {
		if tc, ok := res.Content[0].(*mcp.TextContent); ok {
			text = tc.Text
		}
	}
	if res.IsError {
		t.Fatalf("%s error: %s", name, text)
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("%s decode: %v %s", name, err, text)
	}
	return out, text
}

func (e *missionE2E) assign(world, goal string) missionhost.PublicStatus {
	e.t.Helper()
	code, out := e.cli("mission.assign", map[string]any{
		"world": world, "character": "e2e", "goal": goal, "max_steps": 40, "max_spend": 10,
		"deadline": time.Now().UTC().Add(time.Hour).Truncate(time.Second).Format(time.RFC3339),
	})
	var st missionhost.PublicStatus
	if code != 0 || json.Unmarshal(out, &st) != nil || st.State != "active" {
		e.t.Fatalf("assign: %d %s", code, out)
	}
	return st
}

func TestMissionCrossProcessReattach(t *testing.T) {
	e := newMissionE2E(t)
	for _, goal := range []string{missionhost.GoalWaterBread, missionhost.GoalBreadWater} {
		t.Run(goal, func(t *testing.T) {
			e.t = t
			st := e.assign("synthetic-"+goal, goal) // the CLI process has exited

			// Worker process 1 makes bounded progress and exits.
			code, res, log := e.worker("--mission", st.ID, "--mission-world", "synthetic", "--mission-steps", "3")
			if code != 0 || res.Exit != "step_limit" || res.Status.Steps == 0 || res.Status.State != "active" {
				t.Fatalf("worker 1: %d %+v\n%s", code, res, log)
			}

			// MCP process A attaches, reads the feed, pauses and disconnects.
			a := e.mcp()
			status, _ := callTool[missionhost.PublicStatus](t, a, "mission.status", map[string]any{"id": st.ID})
			if status.Steps != res.Status.Steps || status.Cursor != res.Status.Cursor {
				t.Fatalf("status mismatch: %+v vs %+v", status, res.Status)
			}
			page, _ := callTool[missionhost.EventsResult](t, a, "mission.events", map[string]any{"id": st.ID})
			if page.NextCursor != status.Cursor || len(page.Events) == 0 {
				t.Fatalf("events: next %d cursor %d n %d", page.NextCursor, status.Cursor, len(page.Events))
			}
			cursor := page.NextCursor
			paused, _ := callTool[missionhost.PublicStatus](t, a, "mission.pause", map[string]any{"id": st.ID})
			_ = a.Close()

			// Worker process 2 must not dispatch while paused.
			code, res, log = e.worker("--mission", st.ID, "--mission-world", "synthetic")
			if code != 0 || res.Calls != 0 || res.Status.State != "paused" || res.Status.Cursor != paused.Cursor || res.Status.Steps != paused.Steps {
				t.Fatalf("paused worker: %d %+v\n%s", code, res, log)
			}

			// CLI resumes; worker process 3 finishes.
			if code, out := e.cli("mission.resume", map[string]any{"id": st.ID}); code != 0 {
				t.Fatalf("resume: %d %s", code, out)
			}
			code, res, log = e.worker("--mission", st.ID, "--mission-world", "synthetic")
			if code != 0 || res.Status.State != "completed" {
				t.Fatalf("worker 3: %d %+v\n%s", code, res, log)
			}

			// MCP process B reattaches from the saved cursor.
			b := e.mcp()
			defer func() { _ = b.Close() }()
			rest, raw := callTool[missionhost.EventsResult](t, b, "mission.events", map[string]any{"id": st.ID, "after": cursor})
			if len(rest.Events) == 0 || rest.Events[0].Seq != cursor+1 || !rest.Terminal || rest.State != "completed" {
				t.Fatalf("reattach feed: %s", raw)
			}
			var sawPause, sawResume, sawTerminal bool
			first := ""
			for _, ev := range rest.Events {
				sawPause = sawPause || (ev.Kind == "control" && ev.Action == "pause")
				sawResume = sawResume || (ev.Kind == "control" && ev.Action == "resume")
				sawTerminal = sawTerminal || ev.Kind == "terminal"
			}
			all, rawAll := callTool[missionhost.EventsResult](t, b, "mission.events", map[string]any{"id": st.ID, "limit": 500})
			for _, ev := range all.Events {
				if ev.Kind == "dispatch" && (ev.Action == "buy bread" || ev.Action == "fill skin fountain") {
					first = ev.Action
					break
				}
			}
			want := map[string]string{missionhost.GoalWaterBread: "fill skin fountain", missionhost.GoalBreadWater: "buy bread"}[goal]
			if !sawPause || !sawResume || !sawTerminal || first != want {
				t.Fatalf("pause=%v resume=%v terminal=%v first=%q", sawPause, sawResume, sawTerminal, first)
			}
			final, rawStatus := callTool[missionhost.PublicStatus](t, b, "mission.status", map[string]any{"id": st.ID})
			if final.Current == nil || final.Current.Bread != 1 || final.Current.Skin != "full" || final.Spent != 6 || final.Current.Gold != 14 {
				t.Fatalf("final: %s", rawStatus)
			}
			for _, leak := range []string{"rk-", "You walk", "You buy", "room_key", "RoomKey"} {
				if strings.Contains(rawAll+rawStatus, leak) {
					t.Fatalf("leak %q in client output", leak)
				}
			}
		})
	}
}

// Two worker processes race on one mission: the store must serialize them so the
// purchase happens exactly once.
func TestMissionCompetingWorkers(t *testing.T) {
	e := newMissionE2E(t)
	st := e.assign("synthetic-race", missionhost.GoalBreadWater)
	var wg sync.WaitGroup
	codes := make([]int, 2)
	logs := make([]string, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i], _, logs[i] = e.worker("--mission", st.ID, "--mission-world", "synthetic")
		}()
	}
	wg.Wait()
	// A loser may exit conflict (busy lease); then run once more to finish.
	code, res, log := e.worker("--mission", st.ID, "--mission-world", "synthetic")
	if code != 0 || res.Status.State != "completed" {
		t.Fatalf("final worker: %d %+v\n%s\n%v %v", code, res, log, codes, logs)
	}
	for i, c := range codes {
		if c != 0 && c != 4 {
			t.Fatalf("worker %d exit %d: %s", i, c, logs[i])
		}
	}
	_, out := e.cli("mission.events", map[string]any{"id": st.ID, "limit": 500})
	var evs missionhost.EventsResult
	_ = json.Unmarshal(out, &evs)
	buys := 0
	for _, ev := range evs.Events {
		if ev.Kind == "dispatch" && ev.Action == "buy bread" {
			buys++
		}
	}
	if buys != 1 || res.Status.Spent != 6 || res.Status.Current.Bread != 1 {
		t.Fatalf("buys=%d spent=%d bread=%d", buys, res.Status.Spent, res.Status.Current.Bread)
	}
}

func TestMissionWorkerRefusesWrongScope(t *testing.T) {
	e := newMissionE2E(t)
	st := e.assign("live-world", missionhost.GoalWaterBread)
	code, _, log := e.worker("--mission", st.ID, "--mission-world", "synthetic")
	if code != 3 || !strings.Contains(log, "denied") {
		t.Fatalf("synthetic worker on non-synthetic scope: %d %s", code, log)
	}
	// Live mode without consent never logs in.
	code, _, log = e.worker("--mission", st.ID, "--mission-world", "darkpawns")
	if code != 3 || !strings.Contains(log, "PAWN_MISSION_LIVE") {
		t.Fatalf("live without consent: %d %s", code, log)
	}
	// Consent given but the owner-bound character differs: denied before Connect
	// (PAWN_DP_MCP is unset, so reaching Connect would fail invalid, not denied).
	base := e.env
	e.env = append(append([]string(nil), base...), "PAWN_MISSION_LIVE=1", "PAWN_MISSION_WORLD=live-world",
		"DP_CHAR_NAME=someone-else", "PAWN_MISSION_MEMORY="+filepath.Join(t.TempDir(), "mem.db"), "PAWN_GEMINI_API_KEY=k-test")
	code, _, log = e.worker("--mission", st.ID, "--mission-world", "darkpawns")
	if code != 3 || !strings.Contains(log, "scope") {
		t.Fatalf("live scope mismatch: %d %s", code, log)
	}
	e.env = append(e.env[:len(base):len(base)], "PAWN_MISSION_LIVE=1", "PAWN_MISSION_WORLD=synthetic-x",
		"DP_CHAR_NAME=e2e", "PAWN_MISSION_MEMORY=/tmp/m.db", "PAWN_GEMINI_API_KEY=k-test")
	if code, _, log = e.worker("--mission", st.ID, "--mission-world", "darkpawns"); code != 2 {
		t.Fatalf("live synthetic world name: %d %s", code, log)
	}
	e.env = base
	if code, out := e.cli("mission.status", map[string]any{"id": st.ID}); code != 0 || !strings.Contains(string(out), `"steps":0`) {
		t.Fatalf("refused worker changed mission: %s", out)
	}
}

// One detached worker process stays attached across a pause issued from MCP and a
// resume issued from the CLI, and finishes the mission.
func TestMissionDetachedFollowWorker(t *testing.T) {
	e := newMissionE2E(t)
	st := e.assign("synthetic-follow", missionhost.GoalWaterBread)
	cmd := exec.Command(filepath.Join(e.bin, "pawn-worker"), "--mission", st.ID, "--mission-world", "synthetic",
		"--mission-follow", "60s", "--mission-pace", "150ms")
	cmd.Env = e.env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })

	status := func() missionhost.PublicStatus {
		_, out := e.cli("mission.status", map[string]any{"id": st.ID})
		var s missionhost.PublicStatus
		_ = json.Unmarshal(out, &s)
		return s
	}
	deadline := time.Now().Add(20 * time.Second)
	for status().Steps < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("worker made no progress: %s", stderr.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	m := e.mcp()
	paused, _ := callTool[missionhost.PublicStatus](t, m, "mission.pause", map[string]any{"id": st.ID})
	_ = m.Close()
	// Allow one in-flight step, then the mission must stay still for many pace intervals.
	time.Sleep(400 * time.Millisecond)
	a := status()
	time.Sleep(900 * time.Millisecond)
	b := status()
	if a.Steps != b.Steps || a.Cursor != b.Cursor || b.State != "paused" || b.Steps > paused.Steps+1 {
		t.Fatalf("progress while paused: paused=%d a=%d/%d b=%d/%d %s", paused.Steps, a.Steps, a.Cursor, b.Steps, b.Cursor, b.State)
	}
	select {
	case err := <-done:
		t.Fatalf("follow worker exited while paused: %v %s", err, stdout.String())
	default:
	}
	if code, out := e.cli("mission.resume", map[string]any{"id": st.ID}); code != 0 {
		t.Fatalf("resume: %s", out)
	}
	select {
	case err := <-done:
		var res missionhost.WorkerResult
		if err != nil || json.Unmarshal(stdout.Bytes(), &res) != nil || res.Status.State != "completed" {
			t.Fatalf("follow worker: %v %s %s", err, stdout.String(), stderr.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("follow worker did not finish after resume")
	}
	_, out := e.cli("mission.events", map[string]any{"id": st.ID, "after": paused.Cursor - 1, "limit": 500})
	var evs missionhost.EventsResult
	_ = json.Unmarshal(out, &evs)
	if len(evs.Events) == 0 || evs.Events[0].Kind != "control" || evs.Events[0].Action != "pause" || !evs.Terminal {
		t.Fatalf("events after pause: %s", out)
	}
}
