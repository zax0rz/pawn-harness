package integration

// Night 30 replay: independent black-box review of the compound-mission supervisor
// journey and memory reuse across logins.
//
// Wire protocol only: real `pawn` CLI processes, real `pawn-mcp` stdio servers driven
// by the official MCP Go SDK, and one detached `pawn-worker` process. No model, game
// server or credential is used. Independent ground truth comes from read-only SQLite
// queries against the synthetic world's own log (missionhost_synth_log), never from
// the client projection under test.
//
// When PAWN_REPLAY_RECORD_DIR is set, the complete recorded journey (commands,
// MCP pages, worker stderr, private world log for audit) is written there as JSON
// for the offline HTML demo recorder.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	_ "modernc.org/sqlite"
)

var buildNight30ReplayBins = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "pawn-night30-replay-")
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	for _, name := range []string{"pawn", "pawn-mcp", "pawn-worker"} {
		cmd := exec.CommandContext(ctx, "go", "build", "-o", filepath.Join(dir, name), "../cmd/"+name)
		if out, err := cmd.CombinedOutput(); err != nil {
			_ = os.RemoveAll(dir)
			return "", fmt.Errorf("build %s: %v\n%s", name, err, out)
		}
	}
	return dir, nil
})

type night30ReplayRecord struct {
	StartedAt      time.Time       `json:"started_at"`
	BaseRevision   string          `json:"base_revision"`
	DiffSHA256     string          `json:"diff_sha256"`
	Checks         []night30Check  `json:"checks"`
	Commands       []string        `json:"commands"`
	Mission1Events json.RawMessage `json:"mission1_events"`
	Mission1World  json.RawMessage `json:"mission1_world_private"`
	Mission1Worker string          `json:"mission1_worker_stderr"`
	Mission2Worker string          `json:"mission2_worker_stderr"`
	OtherWorker    string          `json:"other_workers_stderr"`
	PrivateKeys    []string        `json:"private_keys_for_leak_audit_only"`
	Gaps           []string        `json:"gaps"`
	LeakHits       int             `json:"leak_hits"`
}

type night30Check struct {
	Name   string `json:"name"`
	Pass   bool   `json:"pass"`
	Detail string `json:"detail"`
}

type night30ReplayEnv struct {
	t       *testing.T
	bin     string
	db      string
	dir     string
	env     []string
	rec     *night30ReplayRecord
	rawSeen []string
	keys    []string
}

func newNight30ReplayEnv(t *testing.T) *night30ReplayEnv {
	t.Helper()
	bin, err := buildNight30ReplayBins()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	db := filepath.Join(dir, "pawn.db")
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + filepath.Join(dir, "home"),
		"GOEXPERIMENT=nojsonv2",
	}
	// Deliberately do not inherit DP_*, PAWN_*, GEMINI_* or proxy variables.
	rev := strings.TrimSpace(night30Git(t, "rev-parse", "HEAD"))
	diffSHA := strings.TrimSpace(night30Git(t, "diff", "HEAD"))
	rec := &night30ReplayRecord{StartedAt: time.Now().UTC(), BaseRevision: rev}
	if diffSHA != "" {
		rec.DiffSHA256 = diffSHA
	}
	e := &night30ReplayEnv{t: t, bin: bin, db: db, dir: dir, env: env, rec: rec}
	t.Cleanup(func() {
		if out := os.Getenv("PAWN_REPLAY_RECORD_DIR"); out != "" {
			e.rec.PrivateKeys = e.keys
			if err := os.MkdirAll(out, 0o700); err != nil {
				t.Logf("record dir: %v", err)
				return
			}
			b, _ := json.MarshalIndent(e.rec, "", "  ")
			_ = os.WriteFile(filepath.Join(out, "supervisor-journey.json"), b, 0o600)
		}
	})
	return e
}

func night30Git(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	if args[0] == "diff" {
		// Hash the diff to avoid storing the entire product diff in the artifact.
		h := sha256Hex(out)
		return h
	}
	return string(out)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (e *night30ReplayEnv) check(name string, ok bool, detail string) {
	e.t.Helper()
	e.rec.Checks = append(e.rec.Checks, night30Check{Name: name, Pass: ok, Detail: detail})
	if !ok {
		e.t.Fatalf("FAIL %s: %s", name, detail)
	}
}

func (e *night30ReplayEnv) missionEnv() []string {
	return append(slices.Clone(e.env), "PAWN_MISSION=1", "PAWN_DB="+e.db)
}

func (e *night30ReplayEnv) runCLI(env []string, op string, req any) (int, string, string) {
	e.t.Helper()
	var input string
	if req != nil {
		b, err := json.Marshal(req)
		if err != nil {
			e.t.Fatal(err)
		}
		input = string(b)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(e.bin, "pawn"), op, "--json")
	cmd.Env = env
	cmd.Stdin = strings.NewReader(input)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	code := 0
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			code = ee.ExitCode()
		} else {
			code = -1
		}
	}
	e.rec.Commands = append(e.rec.Commands, fmt.Sprintf("echo '%s' | pawn %s --json -> exit %d", input, op, code))
	e.rawSeen = append(e.rawSeen, stdout.String(), stderr.String())
	return code, strings.TrimSpace(stdout.String()), strings.TrimSpace(stderr.String())
}

func (e *night30ReplayEnv) mustCLI(op string, req any, out any) {
	e.t.Helper()
	code, stdout, stderr := e.runCLI(e.missionEnv(), op, req)
	if code != 0 || json.Unmarshal([]byte(stdout), out) != nil {
		e.t.Fatalf("cli %s: exit %d stdout=%s stderr=%s", op, code, stdout, stderr)
	}
}

type night30MCP struct {
	t    *testing.T
	sess *mcp.ClientSession
	cmd  *exec.Cmd
}

func (e *night30ReplayEnv) connectMCP(env []string) *night30MCP {
	e.t.Helper()
	cmd := exec.Command(filepath.Join(e.bin, "pawn-mcp"))
	cmd.Env = env
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	sess, err := mcp.NewClient(&mcp.Implementation{Name: "night30-replay", Version: "1"}, nil).
		Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	cancel()
	if err != nil {
		_ = cmd.Process.Kill()
		e.t.Fatalf("mcp connect: %v", err)
	}
	m := &night30MCP{t: e.t, sess: sess, cmd: cmd}
	e.t.Cleanup(func() { _ = sess.Close() })
	return m
}

func (m *night30MCP) call(tool string, args map[string]any) (string, string, bool) {
	m.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := m.sess.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		m.t.Fatalf("mcp %s: %v", tool, err)
	}
	text := ""
	if len(res.Content) > 0 {
		if tc, ok := res.Content[0].(*mcp.TextContent); ok {
			text = tc.Text
		}
	}
	raw := text
	if b, err := json.Marshal(res.StructuredContent); err == nil && res.StructuredContent != nil {
		raw += "\n" + string(b)
	}
	return text, raw, res.IsError
}

func (m *night30MCP) mustJSON(tool string, args map[string]any, out any) string {
	m.t.Helper()
	text, raw, isErr := m.call(tool, args)
	if isErr || json.Unmarshal([]byte(text), out) != nil {
		m.t.Fatalf("mcp %s: isErr=%v text=%s", tool, isErr, text)
	}
	return raw
}

func (e *night30ReplayEnv) worldLog(missionID string) []map[string]any {
	e.t.Helper()
	db, err := sql.Open("sqlite", e.db)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.Query(`SELECT action, room_key, state, at FROM missionhost_synth_log WHERE mission_id = ? ORDER BY id ASC`, missionID)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []map[string]any
	for rows.Next() {
		var action, rk, st, at string
		if err := rows.Scan(&action, &rk, &st, &at); err != nil {
			e.t.Fatal(err)
		}
		var state map[string]any
		if err := json.Unmarshal([]byte(st), &state); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, map[string]any{"action": action, "room_key": rk, "state": state, "at": at})
		if !slices.Contains(e.keys, rk) {
			e.keys = append(e.keys, rk)
		}
	}
	if err := rows.Err(); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *night30ReplayEnv) rawEvents(missionID string, after int64) []map[string]any {
	e.t.Helper()
	var page struct {
		Events []map[string]any `json:"events"`
	}
	e.mustCLI("mission.events", map[string]any{"id": missionID, "after": after, "limit": 500}, &page)
	return page.Events
}

// startDetachedWorker launches one owner-approved worker in its own process group.
func (e *night30ReplayEnv) startDetachedWorker(missionID, layout string) (*exec.Cmd, *bytes.Buffer, *bytes.Buffer, chan error) {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	cmd := exec.CommandContext(ctx, filepath.Join(e.bin, "pawn-worker"),
		"--mission", missionID, "--mission-world", "synthetic", "--mission-layout", layout,
		"--mission-policy", "memento", "--mission-follow", "30s", "--mission-pace", "150ms")
	cmd.Env = e.missionEnv()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		cancel()
		e.t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
		cancel()
	}()
	e.t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		cancel()
	})
	return cmd, &stdout, &stderr, done
}

func waitNight30Status(t *testing.T, e *night30ReplayEnv, id string, pred func(missionStatusJSON) bool) missionStatusJSON {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var st missionStatusJSON
		e.mustCLI("mission.status", map[string]any{"id": id}, &st)
		if pred(st) {
			return st
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for mission condition on %s", id)
	return missionStatusJSON{}
}

type missionStatusJSON struct {
	ID       string `json:"id"`
	State    string `json:"state"`
	Terminal bool   `json:"terminal"`
	Steps    int    `json:"steps"`
	Spent    int    `json:"spent"`
	Cursor   int64  `json:"cursor"`
	MaxSteps int    `json:"max_steps"`
	MaxSpend int    `json:"max_spend"`
	Goal     string `json:"goal"`
	Start    *struct {
		Room    string `json:"room"`
		AtStart *bool  `json:"at_start"`
	} `json:"start"`
	Current *struct {
		Room     string `json:"room"`
		Gold     int    `json:"gold"`
		Bread    int    `json:"bread"`
		Skin     string `json:"skin"`
		Price    int    `json:"price"`
		Fountain bool   `json:"fountain"`
		AtStart  *bool  `json:"at_start"`
	} `json:"current"`
}

func assertNoPrivateLeak(t *testing.T, keys []string, blobs ...string) int {
	t.Helper()
	hits := 0
	for _, blob := range blobs {
		for _, k := range keys {
			if k != "" && strings.Contains(blob, k) {
				hits++
			}
		}
		for _, forbidden := range []string{`"room_key"`, `"RoomKey"`, `"roomkey"`} {
			if strings.Contains(blob, forbidden) {
				hits++
			}
		}
	}
	if hits > 0 {
		t.Fatalf("private room key or key field leaked into client/worker output (%d hits)", hits)
	}
	return hits
}

func TestNight30ReplayFreshInstallAndSupervisorJourney(t *testing.T) {
	if testing.Short() {
		t.Skip("cross-process binary acceptance")
	}
	e := newNight30ReplayEnv(t)
	ctx := context.Background()
	_ = ctx

	// 1. Documented fresh install without game or key: capabilities + README quickstart.
	code, out, stderr := e.runCLI(e.env, "capabilities", map[string]any{})
	e.check("clean install capabilities offline", code == 0 && strings.Contains(out, `"version"`), fmt.Sprintf("exit=%d out=%s stderr=%s", code, out, stderr))
	code, out, _ = e.runCLI(e.env, "assign", map[string]any{
		"request_id": "start", "character_id": "scout", "objective": "buy bread", "max_decisions": 3,
	})
	var run struct {
		Status   string `json:"status"`
		Commands int    `json:"commands"`
	}
	e.check("README quickstart blocks unknown balance", code == 0 && json.Unmarshal([]byte(out), &run) == nil && run.Status == "blocked" && run.Commands == 0, out)
	code, out, stderr = e.runCLI(append(slices.Clone(e.env), "PAWN_MISSION=1"), "mission.status", map[string]any{"id": "m_missing"})
	e.check("PAWN_DB required for missions", code == 2 && strings.Contains(out+stderr, "PAWN_DB"), fmt.Sprintf("exit=%d out=%s", code, out))

	// Without opt-in, mission.* is invisible on both CLI and MCP.
	codeNoOpt, outNoOpt, _ := e.runCLI(e.env, "mission.status", map[string]any{"id": "m_missing"})
	e.check("CLI mission.status rejected without PAWN_MISSION=1", codeNoOpt == 2 && strings.Contains(outNoOpt, "unknown operation"), outNoOpt)
	plainMCP := e.connectMCP(e.env)
	res, err := plainMCP.sess.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	missionTools := 0
	for _, tl := range res.Tools {
		if strings.HasPrefix(tl.Name, "mission.") {
			missionTools++
		}
	}
	e.check("MCP hides mission tools without PAWN_MISSION=1", missionTools == 0, fmt.Sprintf("total_tools=%d mission_tools=%d", len(res.Tools), missionTools))
	_ = plainMCP.sess.Close()

	// 2. CLI assigns mission 1 and exits; no worker is started by the client.
	dl := time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339)
	var st1 missionStatusJSON
	e.mustCLI("mission.assign", map[string]any{
		"world": "synthetic-night30", "character": "pippin", "goal": "water-bread",
		"max_steps": 40, "max_spend": 10, "deadline": dl,
	}, &st1)
	e.check("CLI assign is durable and active", st1.ID != "" && st1.State == "active" && st1.Steps == 0, fmt.Sprintf("%+v", st1))

	// 3. One detached worker progresses with zero attached clients.
	wcmd, wout, werr, wdone := e.startDetachedWorker(st1.ID, "town")
	_ = wcmd
	waitNight30Status(t, e, st1.ID, func(s missionStatusJSON) bool { return s.Steps >= 3 })

	// 4. Fresh MCP SDK client A: status, paged + duplicate cursor reads, invalid cursor, pause.
	mcpA := e.connectMCP(e.missionEnv())
	var listedTools []string
	tl, err := mcpA.sess.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tl.Tools {
		if strings.HasPrefix(tool.Name, "mission.") {
			listedTools = append(listedTools, tool.Name)
		}
	}
	slices.Sort(listedTools)
	e.check("MCP lists 7 mission tools", len(listedTools) == 7, strings.Join(listedTools, ","))

	var mcpStatus missionStatusJSON
	rawStatus1 := mcpA.mustJSON("mission.status", map[string]any{"id": st1.ID}, &mcpStatus)
	rawStatus2 := mcpA.mustJSON("mission.status", map[string]any{"id": st1.ID}, &missionStatusJSON{})
	e.check("MCP status matches across duplicate reads", rawStatus1 == rawStatus2, "")

	var page1 struct {
		Events     []map[string]any `json:"events"`
		NextCursor int64            `json:"next_cursor"`
		More       bool             `json:"more"`
	}
	rawPage1 := mcpA.mustJSON("mission.events", map[string]any{"id": st1.ID, "after": 0, "limit": 5}, &page1)
	rawPage1Dup := mcpA.mustJSON("mission.events", map[string]any{"id": st1.ID, "after": 0, "limit": 5}, &struct {
		Events     []map[string]any `json:"events"`
		NextCursor int64            `json:"next_cursor"`
		More       bool             `json:"more"`
	}{})
	e.check("cursor page has more and duplicate read is byte-identical", page1.More && len(page1.Events) == 5 && rawPage1 == rawPage1Dup, fmt.Sprintf("n=%d next=%d", len(page1.Events), page1.NextCursor))
	_, rawFuture, isErr := mcpA.call("mission.events", map[string]any{"id": st1.ID, "after": mcpStatus.Cursor + 100})
	e.check("future cursor rejected as invalid", isErr && strings.Contains(rawFuture, `"invalid"`), rawFuture)

	var paused missionStatusJSON
	mcpA.mustJSON("mission.pause", map[string]any{"id": st1.ID}, &paused)
	savedCursor := paused.Cursor
	_ = mcpA.sess.Close()

	// Allow one in-flight step to settle, then prove the detached worker stays idle.
	time.Sleep(450 * time.Millisecond)
	stillA := waitNight30Status(t, e, st1.ID, func(s missionStatusJSON) bool { return s.State == "paused" })
	actsA := len(e.worldLog(st1.ID))
	time.Sleep(1200 * time.Millisecond)
	stillB := waitNight30Status(t, e, st1.ID, func(s missionStatusJSON) bool { return s.State == "paused" })
	actsB := len(e.worldLog(st1.ID))
	workerAlive := true
	select {
	case err := <-wdone:
		workerAlive = false
		t.Logf("worker exited early: %v %s", err, werr.String())
	default:
	}
	e.check("paused mission frozen while detached worker stays alive",
		workerAlive && stillA.Steps == stillB.Steps && stillA.Cursor == stillB.Cursor && actsA == actsB && stillB.Steps <= paused.Steps+1,
		fmt.Sprintf("paused=%d still=%d/%d world=%d/%d alive=%v", paused.Steps, stillA.Steps, stillB.Steps, actsA, actsB, workerAlive))

	// 5. Takeover via CLI, verify frozen, then hand back via MCP B resume.
	var taken missionStatusJSON
	e.mustCLI("mission.takeover", map[string]any{"id": st1.ID}, &taken)
	time.Sleep(500 * time.Millisecond)
	tkA := waitNight30Status(t, e, st1.ID, func(s missionStatusJSON) bool { return s.State == "takeover" })
	time.Sleep(500 * time.Millisecond)
	tkB := waitNight30Status(t, e, st1.ID, func(s missionStatusJSON) bool { return s.State == "takeover" })
	e.check("takeover blocks dispatch", tkA.Steps == tkB.Steps && tkA.Cursor == tkB.Cursor && taken.State == "takeover", fmt.Sprintf("%d -> %d", tkA.Steps, tkB.Steps))
	e.mustCLI("mission.resume", map[string]any{"id": st1.ID}, &taken)

	// 6. Same detached worker completes mission 1 (water-bread, town price 6).
	var wres struct {
		Status missionStatusJSON `json:"status"`
		Exit   string            `json:"exit"`
		Calls  int               `json:"step_calls"`
	}
	select {
	case err := <-wdone:
		if err != nil || json.Unmarshal(wout.Bytes(), &wres) != nil || wres.Status.State != "completed" {
			t.Fatalf("detached worker finish: err=%v stdout=%s stderr=%s", err, wout.String(), werr.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("detached worker did not complete: %s", werr.String())
	}
	e.rec.Mission1Worker = werr.String()

	// 7. Fresh MCP SDK client B reattaches from saved cursor: contiguous, duplicate reads, terminal.
	mcpB := e.connectMCP(e.missionEnv())
	defer func() { _ = mcpB.sess.Close() }()
	var tail1, tail1Dup struct {
		Events     []map[string]any `json:"events"`
		NextCursor int64            `json:"next_cursor"`
		More       bool             `json:"more"`
		State      string           `json:"state"`
		Terminal   bool             `json:"terminal"`
	}
	rawTail := mcpB.mustJSON("mission.events", map[string]any{"id": st1.ID, "after": savedCursor, "limit": 500}, &tail1)
	rawTailDup := mcpB.mustJSON("mission.events", map[string]any{"id": st1.ID, "after": savedCursor, "limit": 500}, &tail1Dup)
	e.check("reattach after detach is contiguous and duplicate-safe",
		tail1.Terminal && tail1.State == "completed" && !tail1.More && len(tail1.Events) > 0 && int64(tail1.Events[0]["seq"].(float64)) == savedCursor+1 && rawTail == rawTailDup,
		fmt.Sprintf("first=%v saved=%d n=%d", tail1.Events[0]["seq"], savedCursor, len(tail1.Events)))
	var controlVerbs []string
	for _, ev := range tail1.Events {
		if ev["kind"] == "control" {
			controlVerbs = append(controlVerbs, fmt.Sprint(ev["action"]))
		}
	}
	e.check("reattach feed after saved cursor contains takeover and resume (pause preceded cursor)", !slices.Contains(controlVerbs, "pause") && slices.Contains(controlVerbs, "takeover") && slices.Contains(controlVerbs, "resume"), fmt.Sprint(controlVerbs))
	var prePage struct {
		Events []map[string]any `json:"events"`
	}
	mcpB.mustJSON("mission.events", map[string]any{"id": st1.ID, "after": 0, "limit": 500}, &prePage)
	var sawPause bool
	for _, ev := range prePage.Events {
		if ev["kind"] == "control" && ev["action"] == "pause" {
			sawPause = true
		}
	}
	e.check("full feed from 0 still includes the earlier pause", sawPause, fmt.Sprintf("events=%d", len(prePage.Events)))

	// 8. Verified finish against the world's own log.
	wlog1 := e.worldLog(st1.ID)
	buys, fills := 0, 0
	waterIdx, breadIdx := -1, -1
	for i, row := range wlog1 {
		switch row["action"] {
		case "buy bread":
			buys++
			breadIdx = i
		case "fill skin fountain":
			fills++
			waterIdx = i
		case "finish", "escalate", "wait":
			t.Fatalf("controller action %s reached world", row["action"])
		}
	}
	finalObs := wlog1[len(wlog1)-1]
	e.check("water-bread verified from world ground truth",
		wres.Status.State == "completed" && buys == 1 && fills == 1 && waterIdx < breadIdx && waterIdx >= 0 &&
			wres.Status.Spent == 6 && wres.Status.Current != nil && wres.Status.Current.Gold == 14 &&
			wres.Status.Current.Bread == 1 && wres.Status.Current.Skin == "full" &&
			finalObs["room_key"] == wlog1[0]["room_key"],
		fmt.Sprintf("buys=%d fills=%d order=%d<%d spent=%d world=%v", buys, fills, waterIdx, breadIdx, wres.Status.Spent, finalObs["state"]))
	// A supervisor need not infer home from room names: the store derives
	// at_start from the private room key and the host projects only the boolean.
	e.check("status reports current.at_start=true and start.at_start=true after the verified return home (no room key exposed)",
		wres.Status.Current.AtStart != nil && *wres.Status.Current.AtStart &&
			wres.Status.Start != nil && wres.Status.Start.AtStart != nil && *wres.Status.Start.AtStart,
		fmt.Sprintf("current.at_start=%s start.at_start=%s", fmt.Sprint(wres.Status.Current.AtStart != nil && *wres.Status.Current.AtStart), fmt.Sprint(wres.Status.Start != nil && wres.Status.Start.AtStart != nil && *wres.Status.Start.AtStart)))

	// Privacy scan across every byte returned by CLI, MCP and worker.
	allEvents1, _ := json.Marshal(tail1.Events)
	ev1JSON, _ := json.Marshal(map[string]any{"id": st1.ID, "events": tail1.Events})
	e.rec.Mission1Events = ev1JSON
	wlogJSON, _ := json.Marshal(wlog1)
	e.rec.Mission1World = wlogJSON
	e.rec.LeakHits += assertNoPrivateLeak(t, e.keys, append([]string{string(allEvents1), string(wout.Bytes()), werr.String()}, e.rawSeenString()...)...)

	// 9. Second login (same scope, opposite goal, same town layout): warm route recall + fresh list.
	var st2 missionStatusJSON
	e.mustCLI("mission.assign", map[string]any{
		"world": "synthetic-night30", "character": "pippin", "goal": "bread-water",
		"max_steps": 40, "max_spend": 10, "deadline": dl,
	}, &st2)
	c2, o2, s2 := runNight30Worker(t, e, st2.ID, "town")
	e.rec.Mission2Worker = o2 + "\n" + s2
	var st2Final missionStatusJSON
	e.mustCLI("mission.status", map[string]any{"id": st2.ID}, &st2Final)
	e.check("second login warm bread-water completes after fresh list",
		c2 == 0 && st2Final.State == "completed" && st2Final.Spent == 6 && st2Final.Current.Bread == 1 && st2Final.Current.Skin == "full",
		fmt.Sprintf("exit=%d state=%s spent=%d", c2, st2Final.State, st2Final.Spent))
	var stats2 struct {
		Prompts        int `json:"prompts"`
		MemoryGuided   int `json:"memory_guided"`
		OracleFallback int `json:"oracle_fallback"`
		LeakRefusals   int `json:"leak_refusals"`
	}
	if idx := strings.Index(s2, "mission_memento "); idx >= 0 {
		_ = json.Unmarshal([]byte(s2[idx+len("mission_memento "):]), &stats2)
	}
	e.check("second login uses persisted learned routes with zero leaks",
		stats2.MemoryGuided > 0 && stats2.LeakRefusals == 0 && stats2.MemoryGuided <= stats2.Prompts,
		fmt.Sprintf("%+v", stats2))

	// 10. Third login: different character in same world + same character in another world.
	var stOther missionStatusJSON
	e.mustCLI("mission.assign", map[string]any{
		"world": "synthetic-night30", "character": "stranger", "goal": "bread-water",
		"max_steps": 40, "max_spend": 10, "deadline": dl,
	}, &stOther)
	co, oo, so := runNight30Worker(t, e, stOther.ID, "town")
	var stWorld missionStatusJSON
	e.mustCLI("mission.assign", map[string]any{
		"world": "synthetic-elsewhere", "character": "pippin", "goal": "water-bread",
		"max_steps": 40, "max_spend": 10, "deadline": dl,
	}, &stWorld)
	cw, ow, sw := runNight30Worker(t, e, stWorld.ID, "town")
	e.rec.OtherWorker = oo + so + ow + sw
	guidedCold := func(s string) int {
		idx := strings.LastIndex(s, "mission_memento ")
		if idx < 0 {
			return -1
		}
		var m struct {
			MemoryGuided int `json:"memory_guided"`
			LeakRefusals int `json:"leak_refusals"`
		}
		_ = json.Unmarshal([]byte(s[idx+len("mission_memento "):]), &m)
		if m.LeakRefusals != 0 {
			return -100
		}
		return m.MemoryGuided
	}
	e.check("different character and different world stay cold",
		co == 0 && cw == 0 && guidedCold(so) == 0 && guidedCold(sw) == 0,
		fmt.Sprintf("stranger=%d other-world=%d", guidedCold(so), guidedCold(sw)))

	// 11. Changed rights / scope refusals never touch the world.
	var stLive missionStatusJSON
	e.mustCLI("mission.assign", map[string]any{
		"world": "dp-live-review", "character": "pippin", "goal": "water-bread",
		"max_steps": 10, "max_spend": 5, "deadline": dl,
	}, &stLive)
	synthWrong := exec.Command(filepath.Join(e.bin, "pawn-worker"), "--mission", stLive.ID, "--mission-world", "synthetic")
	synthWrong.Env = e.missionEnv()
	var swOut, swErr bytes.Buffer
	synthWrong.Stdout, synthWrong.Stderr = &swOut, &swErr
	err = synthWrong.Run()
	e.check("synthetic worker refuses non-synthetic world", err != nil && synthWrong.ProcessState.ExitCode() == 3, swErr.String())
	liveNoConsent := exec.Command(filepath.Join(e.bin, "pawn-worker"), "--mission", stLive.ID, "--mission-world", "darkpawns")
	liveNoConsent.Env = append(e.missionEnv(), "PAWN_MISSION_LIVE=0")
	var lcOut, lcErr bytes.Buffer
	liveNoConsent.Stdout, liveNoConsent.Stderr = &lcOut, &lcErr
	err = liveNoConsent.Run()
	e.check("live worker refuses without owner consent before login", err != nil && liveNoConsent.ProcessState.ExitCode() == 3, lcErr.String())

	allFinal := append(e.rawSeenString(), oo, so, ow, sw)
	e.rec.LeakHits += assertNoPrivateLeak(t, e.keys, allFinal...)
	e.check("zero private room keys in any client/worker output", e.rec.LeakHits == 0, fmt.Sprintf("hits=%d keys=%d", e.rec.LeakHits, len(e.keys)))

	if outDir := os.Getenv("PAWN_REPLAY_RECORD_DIR"); outDir != "" {
		b, _ := json.MarshalIndent(e.rec, "", "  ")
		if err := os.WriteFile(filepath.Join(outDir, "supervisor-journey.json"), b, 0o600); err == nil {
			t.Logf("wrote private replay record to %s", outDir)
		}
	}
}

func (e *night30ReplayEnv) rawSeenString() []string { return e.rawSeen }

func runNight30Worker(t *testing.T, e *night30ReplayEnv, id, layout string) (int, string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(e.bin, "pawn-worker"),
		"--mission", id, "--mission-world", "synthetic", "--mission-layout", layout, "--mission-policy", "memento")
	cmd.Env = e.missionEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	_ = cmd.Run()
	e.rawSeen = append(e.rawSeen, stdout.String(), stderr.String())
	return cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()
}
