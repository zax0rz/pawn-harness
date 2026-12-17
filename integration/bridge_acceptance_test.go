package integration

// Bridge acceptance tests for milestone S3a: a session-bound bread purchase
// through the real Dark Pawns adapter, executed by the local persistent worker.
//
// Scope and rules (see HANDOFF.md):
//   - Wire protocol plus process behaviour only. Every request goes through the
//     real `pawn` binary or the real `pawn-mcp` stdio server (official MCP Go
//     SDK), reusing the S1 helpers and TestMain in session_acceptance_test.go
//     and the S2 worker process helpers in worker_acceptance_test.go.
//   - No new production symbols and no import of internal packages. The fake
//     game is this test binary re-executed as a child process speaking MCP over
//     stdio (the same technique as internal/darkpawns tests); the fake model is
//     a loopback HTTP server. Everything is expressed in JSON, files, signals
//     and exit statuses, so this file compiles against the archived baseline
//     and the S3a behaviour tests fail there because session.shop is absent.
//   - Hermetic: one private SQLite file per test inside t.TempDir(), a fake
//     dp-play-mcp executable that never opens a network connection, a fake
//     loopback model, synthetic credentials only.
//   - Bounded: every wait polls with a deadline; every child process is killed
//     and reaped by t.Cleanup.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	_ "modernc.org/sqlite"
)

const (
	opSessionShop = "session.shop"

	evShopQueued          = "shop.queued"
	evShopClaimed         = "shop.claimed"
	evShopPurchasePending = "shop.purchase_pending"
	evShopSucceeded       = "shop.succeeded"
	evShopBlocked         = "shop.blocked"
	evShopUnknown         = "shop.unknown"

	// Operator environment from docs/darkpawns.md plus the S3a worker opt-in.
	envDPWorker   = "PAWN_DP_WORKER"
	envDPMCP      = "PAWN_DP_MCP"
	envDPCharName = "DP_CHAR_NAME"
	envDPCharPass = "DP_CHAR_PASS"
	envDPHost     = "DP_HOST"
	envDPPort     = "DP_PORT"

	// Synthetic values only. Nothing here is a real account or credential.
	bridgeChar    = "bridge-scout"
	bridgePass    = "br1dge-fake-pass-NOT-A-REAL-SECRET"
	bridgeModelID = "bridge-fake-model"
	bridgePort    = "7777"

	// Raw game and model text that must never reach persistent state or wire output.
	canaryRoom     = "CANARY_ROOM_PROSE_9c1f"
	canaryList     = "CANARY_SHOP_LIST_9c1f"
	canaryBuy      = "CANARY_BUY_PROSE_9c1f"
	canaryModelRaw = "CANARY_MODEL_RAW_9c1f"
	canaryChildErr = "CANARY_CHILD_ERR_9c1f"

	helperTestName = "TestBridgeAcceptanceHelperProcess"

	nothingWindow = 3 * idleWindow
	shopBound     = firstObservationBound
	closeBound    = 10 * time.Second
	holdBound     = 2 * time.Minute

	// The adapter's fixed, bounded command sequence between login and logout.
	fullGameSequence = "connect,look#1,list,look#2,buy bread,inventory,score,disconnect#quit"
)

// ---------------------------------------------------------------------------
// Fake game: game.json script, per-process JSONL logs, release files for holds
// ---------------------------------------------------------------------------

// gameScript is read by the fake dp-play-mcp at startup, so the test can change
// the game between attempts without touching the executable.
type gameScript struct {
	Gold    int      `json:"gold"`
	Price   int      `json:"price"`
	Bread   int      `json:"bread"`
	Buy     string   `json:"buy"`      // "" | receipt | no_receipt | tool_error | wrong_change
	NoBread bool     `json:"no_bread"` // the shop lists no bread
	Holds   []string `json:"holds"`    // points that wait for release/<point>
}

// fakeCall is one tool call the fake received, logged before any hold.
type fakeCall struct {
	PID     int    `json:"pid"`
	Tool    string `json:"tool"`
	Command string `json:"command,omitempty"`
	Point   string `json:"point,omitempty"`
	At      int64  `json:"at"`
}

// TestBridgeAcceptanceHelperProcess is the hermetic fake dp-play-mcp. Invoked
// by the wrapper script (or directly with role "parent") it runs an MCP stdio
// server and never returns; invoked as an ordinary test it does nothing.
func TestBridgeAcceptanceHelperProcess(t *testing.T) {
	dir, role := helperArgs()
	switch role {
	case "":
		return
	case "game":
		runFakeGame(dir)
	case "parent":
		runFakeParent(dir)
	}
	os.Exit(0)
}

func helperArgs() (dir, role string) {
	for i, a := range os.Args {
		if a == "--" && i+2 < len(os.Args) {
			return os.Args[i+1], os.Args[i+2]
		}
	}
	return "", ""
}

func helperBinary() string {
	if p, err := os.Executable(); err == nil {
		return p
	}
	return os.Args[0]
}

// wrapperPath is the executable the worker launches as dp-play-mcp.
func wrapperPath(dir string) string {
	return filepath.Join(dir, "dp-play-mcp")
}

func writeBridgeWrapper(t *testing.T, dir string) string {
	t.Helper()
	script := fmt.Sprintf("#!/bin/sh\nexec '%s' -test.run='^%s$' -- '%s' 'game'\n", helperBinary(), helperTestName, dir)
	if err := os.WriteFile(wrapperPath(dir), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return wrapperPath(dir)
}

func gamePayload(seq int64, text string, gold int, goldFresh bool, bread int, invKnown, invFresh bool) *mcp.CallToolResult {
	status := object{"known": true, "fresh": goldFresh, "seq": seq, "value": object{"gold": gold, "name": "Bridge" + canaryRoom}}
	room := object{"known": true, "fresh": true, "seq": seq, "value": object{"num": 8036, "name": "The Village " + canaryRoom}}
	inv := object{"known": invKnown, "fresh": invFresh, "seq": seq}
	if invKnown {
		items := []any{object{"name": "a leather pouch", "vnum": 1001}}
		for i := 0; i < bread; i++ {
			items = append(items, object{"name": "a loaf of bread", "vnum": 8010})
		}
		inv["value"] = items
	}
	return &mcp.CallToolResult{StructuredContent: object{
		"session_id":      "default",
		"seq":             seq,
		"text":            text,
		"prompt_received": true,
		"state":           object{"connected": true, "gmcp_enabled": true, "status": status, "room": room, "inventory": inv},
	}}
}

func shopList(price int, hasBread bool) string {
	list := " ##   Available   Item                                               Cost\n" + canaryList + "\n" +
		"-------------------------------------------------------------------------\n" +
		"  1)  Unlimited   A skin of water                                       5\n"
	if hasBread {
		list += fmt.Sprintf("  2)  Unlimited   A loaf of bread  %d\n", price)
	}
	return list + "  3)  4           A sweet roll                                          4\n"
}

func runFakeGame(dir string) {
	var g gameScript
	if b, err := os.ReadFile(filepath.Join(dir, "game.json")); err == nil {
		_ = json.Unmarshal(b, &g)
	}
	logDir := filepath.Join(dir, "log")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		os.Exit(1)
	}
	pid, ppid := os.Getpid(), os.Getppid()
	logf, err := os.OpenFile(filepath.Join(logDir, fmt.Sprintf("%d.jsonl", pid)), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		os.Exit(1)
	}
	defer logf.Close()
	envJSON, _ := json.Marshal(map[string]any{"pid": pid, "env": os.Environ()})
	_ = os.WriteFile(filepath.Join(logDir, fmt.Sprintf("%d.env.json", pid)), envJSON, 0o644)
	_ = os.WriteFile(filepath.Join(logDir, "latest.pid"), []byte(strconv.Itoa(pid)), 0o644)

	log := func(tool, command, point string) {
		b, _ := json.Marshal(fakeCall{PID: pid, Tool: tool, Command: command, Point: point, At: time.Now().UnixNano()})
		_, _ = logf.Write(append(b, '\n'))
		_ = logf.Sync()
	}
	// hold blocks a tool call until the test creates release/<point>. An orphaned
	// fake (its spawner died) exits instead of lingering.
	hold := func(ctx context.Context, point string) {
		if !slices.Contains(g.Holds, point) {
			return
		}
		release := filepath.Join(dir, "release", point)
		for deadline := time.Now().Add(holdBound); ; {
			if _, err := os.Stat(release); err == nil || ctx.Err() != nil || time.Now().After(deadline) {
				return
			}
			if os.Getppid() != ppid {
				os.Exit(0)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	bought := func() bool { return g.Buy == "" || g.Buy == "receipt" || g.Buy == "wrong_change" }

	var seq int64
	seen := map[string]int{}
	fresh := func(text string, bread int) *mcp.CallToolResult {
		return gamePayload(seq, text, g.Gold, true, bread, true, true)
	}
	schema := map[string]any{"type": "object"}
	srv := mcp.NewServer(&mcp.Implementation{Name: "fake-dp-play-mcp", Version: "1"}, nil)
	srv.AddTool(&mcp.Tool{Name: "connect", Description: "connect", InputSchema: schema}, func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		log("connect", "", "connect")
		hold(ctx, "connect")
		seq++
		return fresh("Welcome to "+canaryRoom+", Bridge.", g.Bread), nil
	})
	srv.AddTool(&mcp.Tool{Name: "send_command", Description: "send", InputSchema: schema}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args map[string]any
		_ = json.Unmarshal(req.Params.Arguments, &args)
		cmd, _ := args["command"].(string)
		seen[cmd]++
		point := cmd
		if cmd == "look" {
			point = fmt.Sprintf("look#%d", seen[cmd])
		}
		seq++
		log("send_command", cmd, point)
		hold(ctx, point)
		switch cmd {
		case "look":
			return fresh(canaryRoom+" The Village Bakery smells of fresh "+canaryRoom+".", g.Bread), nil
		case "list":
			return fresh(shopList(g.Price, !g.NoBread), g.Bread), nil
		case "buy bread":
			if g.Buy == "tool_error" {
				return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: canaryChildErr}}}, nil
			}
			text := canaryBuy + " The shopkeeper shrugs."
			if bought() {
				text = "You now have a loaf of bread. " + canaryBuy
			}
			return gamePayload(seq, text, g.Gold, false, g.Bread, true, false), nil
		case "inventory":
			bread := g.Bread
			if bought() {
				bread++
			}
			return gamePayload(seq, "You are carrying "+strconv.Itoa(bread)+" loaves.", g.Gold, false, bread, true, true), nil
		case "score":
			gold := g.Gold
			if g.Buy == "" || g.Buy == "receipt" {
				gold -= g.Price
			}
			return gamePayload(seq, "Gold: "+strconv.Itoa(gold), gold, true, g.Bread, true, false), nil
		}
		return nil, fmt.Errorf("unexpected command %q", cmd)
	})
	srv.AddTool(&mcp.Tool{Name: "disconnect", Description: "disconnect", InputSchema: schema}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args map[string]any
		_ = json.Unmarshal(req.Params.Arguments, &args)
		point := "disconnect"
		if args["quit"] == true {
			point = "disconnect#quit"
		}
		log("disconnect", "", point)
		hold(ctx, "disconnect")
		return &mcp.CallToolResult{StructuredContent: map[string]any{"ok": true}}, nil
	})
	_ = srv.Run(context.Background(), &mcp.StdioTransport{})
}

// runFakeParent behaves like a worker that dies mid-attempt: it launches the
// fake game over stdio, calls connect (which the script may hold) and blocks
// until the test kills it.
func runFakeParent(dir string) {
	client := mcp.NewClient(&mcp.Implementation{Name: "fake-parent", Version: "1"}, nil)
	sess, err := client.Connect(context.Background(), &mcp.CommandTransport{Command: exec.Command(wrapperPath(dir))}, nil)
	if err != nil {
		os.Exit(1)
	}
	go func() {
		_, _ = sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "connect", Arguments: object{}})
	}()
	for {
		time.Sleep(time.Hour)
	}
}

func processAlive(pid int) bool {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return runtime.GOOS != "linux" && syscall.Kill(pid, 0) == nil
	}
	if i := bytes.LastIndexByte(data, ')'); i >= 0 && i+2 < len(data) {
		return data[i+2] != 'Z' // a reaped-pending zombie holds no pipes
	}
	return true
}

func killLeftoverFakes(dir string) {
	entries, _ := os.ReadDir(filepath.Join(dir, "log"))
	for _, en := range entries {
		if !strings.HasSuffix(en.Name(), ".jsonl") {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSuffix(en.Name(), ".jsonl"))
		if err != nil || !processAlive(pid) {
			continue
		}
		if cmd, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); err == nil && bytes.Contains(cmd, []byte(helperTestName)) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

// ---------------------------------------------------------------------------
// Fake model: loopback chat-completions endpoint
// ---------------------------------------------------------------------------

type fakeModel struct {
	server *httptest.Server
	mu     sync.Mutex
	bodies []string
	reply  string
	fail   bool
}

func startFakeBridgeModel(t *testing.T) *fakeModel {
	t.Helper()
	m := &fakeModel{reply: "action: buy_bread\n" + canaryModelRaw}
	m.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		m.mu.Lock()
		m.bodies = append(m.bodies, string(body))
		reply, fail := m.reply, m.fail
		m.mu.Unlock()
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("provider error secret details"))
			return
		}
		var req struct{ Model string }
		_ = json.Unmarshal(body, &req)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": req.Model,
			"choices": []any{map[string]any{
				"index": 0, "finish_reason": "stop",
				"message": map[string]any{"role": "assistant", "content": reply},
			}},
		})
	}))
	t.Cleanup(m.server.Close)
	t.Setenv("PAWN_MODEL_URL", m.server.URL+"/v1/chat/completions")
	t.Setenv("PAWN_MODEL_ID", bridgeModelID)
	return m
}

func (m *fakeModel) configure(reply string, fail bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reply, m.fail = reply, fail
}

func (m *fakeModel) requests() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.bodies)
}

// ---------------------------------------------------------------------------
// Environment
// ---------------------------------------------------------------------------

type bridgeEnv struct {
	*sessionEnv
	gameDir string
	model   *fakeModel
}

func newBridgeEnv(t *testing.T) *bridgeEnv {
	t.Helper()
	e := &bridgeEnv{sessionEnv: newSessionEnv(t), gameDir: filepath.Join(t.TempDir(), "fake-game")}
	if err := os.MkdirAll(e.gameDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envDPMCP, writeBridgeWrapper(t, e.gameDir))
	t.Setenv(envDPCharName, bridgeChar)
	t.Setenv(envDPCharPass, bridgePass)
	t.Setenv(envDPHost, "127.0.0.1")
	t.Setenv(envDPPort, bridgePort)
	// The SQLite store replaces the process journal: this path must not need PAWN_DP_RUN.
	t.Setenv("PAWN_DP_RUN", "")
	e.model = startFakeBridgeModel(t)
	e.setOptIn("1")
	e.script(gameScript{})
	// Restart the server so both transports see one identical environment.
	e.restart()
	t.Cleanup(func() { killLeftoverFakes(e.gameDir) })
	return e
}

// setOptIn sets PAWN_DP_WORKER; "" unsets it. The previous value is restored at cleanup.
func (e *bridgeEnv) setOptIn(value string) {
	t := e.t
	if prev, ok := os.LookupEnv(envDPWorker); ok {
		t.Cleanup(func() { _ = os.Setenv(envDPWorker, prev) })
	} else {
		t.Cleanup(func() { _ = os.Unsetenv(envDPWorker) })
	}
	if value == "" {
		_ = os.Unsetenv(envDPWorker)
		return
	}
	_ = os.Setenv(envDPWorker, value)
}

func (e *bridgeEnv) script(g gameScript) {
	e.t.Helper()
	if g.Price <= 0 {
		g.Price = 3
	}
	if g.Gold <= 0 {
		g.Gold = 28
	}
	if g.Buy == "receipt" {
		g.Buy = ""
	}
	b, err := json.Marshal(g)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.gameDir, "game.json"), b, 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *bridgeEnv) release(point string) {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Join(e.gameDir, "release"), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.gameDir, "release", point), []byte("go"), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *bridgeEnv) clearReleases() {
	e.t.Helper()
	if err := os.RemoveAll(filepath.Join(e.gameDir, "release")); err != nil {
		e.t.Fatal(err)
	}
}

// fakeProcesses returns the logged calls of every fake game process, in start order.
func (e *bridgeEnv) fakeProcesses() [][]fakeCall {
	entries, _ := os.ReadDir(filepath.Join(e.gameDir, "log"))
	byPID := map[int][]fakeCall{}
	for _, en := range entries {
		if !strings.HasSuffix(en.Name(), ".jsonl") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(e.gameDir, "log", en.Name()))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			var c fakeCall
			if json.Unmarshal([]byte(line), &c) == nil {
				byPID[c.PID] = append(byPID[c.PID], c)
			}
		}
	}
	pids := make([]int, 0, len(byPID))
	for pid, calls := range byPID {
		if len(calls) > 0 {
			pids = append(pids, pid)
		}
	}
	slices.SortFunc(pids, func(a, b int) int { return int(byPID[a][0].At - byPID[b][0].At) })
	out := make([][]fakeCall, 0, len(pids))
	for _, pid := range pids {
		out = append(out, byPID[pid])
	}
	return out
}

func points(calls []fakeCall) []string {
	out := make([]string, 0, len(calls))
	for _, c := range calls {
		out = append(out, c.Point)
	}
	return out
}

func (e *bridgeEnv) fakeCount() int { return len(e.fakeProcesses()) }

func (e *bridgeEnv) countCommand(command string) int {
	n := 0
	for _, proc := range e.fakeProcesses() {
		for _, c := range proc {
			if c.Command == command {
				n++
			}
		}
	}
	return n
}

// waitForFakeIn blocks until the n-th fake process (0-based) has logged the point.
func (e *bridgeEnv) waitForFakeIn(n int, point string) {
	e.t.Helper()
	e.pollUntil(func() bool {
		procs := e.fakeProcesses()
		return len(procs) > n && slices.Contains(points(procs[n]), point)
	}, shopBound, fmt.Sprintf("see the fake game receive %s", point))
}

func (e *bridgeEnv) latestFakePID() int {
	e.t.Helper()
	b, err := os.ReadFile(filepath.Join(e.gameDir, "log", "latest.pid"))
	if err != nil {
		e.t.Fatalf("no fake game has started: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		e.t.Fatalf("invalid fake pid file %q", b)
	}
	return pid
}

// awaitFakeGone requires the fake to exit once the process that spawned it is gone.
func (e *bridgeEnv) awaitFakeGone(pid int) {
	e.t.Helper()
	deadline := time.Now().Add(closeBound)
	for processAlive(pid) {
		if time.Now().After(deadline) {
			e.t.Fatalf("fake dp-play-mcp %d is still running after its spawner exited (orphan)", pid)
		}
		time.Sleep(pollEvery)
	}
}

func (e *bridgeEnv) fakeEnv(pid int) map[string]string {
	e.t.Helper()
	b, err := os.ReadFile(filepath.Join(e.gameDir, "log", fmt.Sprintf("%d.env.json", pid)))
	if err != nil {
		e.t.Fatalf("fake game %d did not record its environment: %v", pid, err)
	}
	var rec struct {
		Env []string `json:"env"`
	}
	if err := json.Unmarshal(b, &rec); err != nil {
		e.t.Fatal(err)
	}
	out := map[string]string{}
	for _, kv := range rec.Env {
		k, v, _ := strings.Cut(kv, "=")
		out[k] = v
	}
	return out
}

// ---------------------------------------------------------------------------
// Worker processes
// ---------------------------------------------------------------------------

// startOnce runs `pawn-worker --once` in the background so the test can kill it.
func (e *bridgeEnv) startOnce() *workerProc {
	t := e.t
	t.Helper()
	cmd := exec.Command(workerBinary(t), "--once")
	out := &workerOutput{}
	cmd.Stdout, cmd.Stderr = &out.stdout, &out.stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start pawn-worker --once: %v", err)
	}
	p := &workerProc{t: t, cmd: cmd, out: out, done: make(chan error, 1)}
	go func() { p.done <- cmd.Wait() }()
	t.Cleanup(p.reap)
	return p
}

func (p *workerProc) awaitExit(what string) {
	t := p.t
	t.Helper()
	var err error
	select {
	case err = <-p.done:
	case <-time.After(shopBound):
		t.Fatalf("pawn-worker --once (%s) did not exit; output tail:\n%s", what, tail(p.out.String()))
	}
	p.reaped = true
	if err != nil || p.cmd.ProcessState.ExitCode() != 0 {
		t.Fatalf("pawn-worker --once (%s) exited with %v (want status 0); output tail:\n%s", what, err, tail(p.out.String()))
	}
}

// kill simulates a crash: SIGKILL, no cleanup, no exit status.
func (p *workerProc) kill() {
	p.t.Helper()
	_ = p.cmd.Process.Kill()
	select {
	case <-p.done:
	case <-time.After(closeBound):
		p.t.Fatalf("pawn-worker --once survived SIGKILL; output tail:\n%s", tail(p.out.String()))
	}
	p.reaped = true
}

// runOnceCaptured is workerOnce with the complete output retained for leak scans.
func (e *bridgeEnv) runOnceCaptured(what string) string {
	t := e.t
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), workerOnceBound)
	defer cancel()
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, workerBinary(t), "--once")
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("pawn-worker --once (%s) did not exit within %v", what, workerOnceBound)
	}
	if err != nil || cmd.ProcessState.ExitCode() != 0 {
		t.Fatalf("pawn-worker --once (%s) exited with %v (want status 0); output:\n%s", what, err, tail(out.String()))
	}
	return out.String()
}

// ---------------------------------------------------------------------------
// Shop helpers
// ---------------------------------------------------------------------------

func shopReq(s sessionSnapshot, requestID string) object {
	return object{"session_id": s.id, "request_id": requestID, "expected_revision": s.rev}
}

// shop issues session.shop and verifies the queueing contract: the active
// snapshot with its run, exactly one shop.queued event, no inline game I/O and
// an idempotent original response through the other transport.
func (e *bridgeEnv) shop(w *sessionWire, s sessionSnapshot, requestID string) sessionSnapshot {
	t := e.t
	t.Helper()
	priorGames := e.fakeCount()
	req := shopReq(s, requestID)
	got := parseSnapshot(t, e.ok(w, opSessionShop, req))
	if got.id != s.id || got.char != s.char || got.status != statusActive || got.runID == "" || got.run == nil {
		t.Fatalf("session.shop must return the active snapshot with its run: %s", reqString(got.raw))
	}
	if got.rev <= s.rev || got.cursor <= s.cursor {
		t.Fatalf("session.shop must advance the session: %s -> %s", reqString(s.raw), reqString(got.raw))
	}
	if got.run["status"] == runSucceeded || got.run["commands"] != float64(0) {
		t.Fatalf("session.shop must not run the shop inline: %s", reqString(got.raw))
	}
	if evs := shopEvents(e.events(w, s.id, 0), got.runID); !slices.Equal(evs, []string{evShopQueued}) {
		t.Fatalf("session.shop must only queue the job, got shop events %v", evs)
	}
	if pids := e.fakeCount(); pids != priorGames {
		t.Fatalf("session.shop spawned a game process inline (%d new fake process(es))", pids-priorGames)
	}
	if e.mcp != nil {
		sameJSON(t, "session.shop exact retry", got.raw, e.ok(e.other(w), opSessionShop, req))
		if e.fakeCount() != priorGames {
			t.Fatalf("a session.shop retry spawned a game process")
		}
	}
	return got
}

// shopOrReject is shop for requests the brief lets the service refuse up front
// (a mismatched character, an unresolved uncertainty in the database).
func (e *bridgeEnv) shopOrReject(w *sessionWire, s sessionSnapshot, requestID string) (sessionSnapshot, string) {
	e.t.Helper()
	got, werr := w.send(opSessionShop, shopReq(s, requestID))
	if werr == nil {
		return parseSnapshot(e.t, got), ""
	}
	if werr.code == codeProtocol || !slices.Contains(stateRejection, werr.code) {
		e.t.Fatalf("session.shop %s: unexpected rejection %s", requestID, werr.String())
	}
	e.t.Logf("session.shop %s was refused up front with %s", requestID, werr.code)
	return sessionSnapshot{}, werr.code
}

func shopEvents(evs []object, runID string) []string {
	var out []string
	for _, ev := range evs {
		if typ, _ := ev["type"].(string); strings.HasPrefix(typ, "shop.") && eventRunID(ev) == runID {
			out = append(out, typ)
		}
	}
	return out
}

func terminalShopEvent(evs []string) string {
	for _, ev := range evs {
		switch ev {
		case evShopSucceeded, evShopBlocked, evShopUnknown:
			return ev
		}
	}
	return ""
}

func (e *bridgeEnv) awaitShopTerminal(w *sessionWire, id, runID string) string {
	e.t.Helper()
	var terminal string
	e.pollUntil(func() bool {
		terminal = terminalShopEvent(shopEvents(e.events(w, id, 0), runID))
		return terminal != ""
	}, shopBound, "reach a terminal shop event for "+runID)
	return terminal
}

// assertShopSucceeded verifies the exposed success: idle session, run.status
// succeeded with exactly one recorded purchase, the brief's event sequence once,
// and (with a client attached) identical snapshots on both transports.
func (e *bridgeEnv) assertShopSucceeded(w *sessionWire, s sessionSnapshot, runID string) {
	t := e.t
	t.Helper()
	snap := e.attach(w, s.id)
	if snap.status != statusIdle || snap.runID != runID {
		t.Fatalf("a verified purchase must leave the session idle with its run: %s", reqString(snap.raw))
	}
	run := e.observe(w, runID)
	if !reflect.DeepEqual(run, snap.run) {
		t.Fatalf("observe differs from the session snapshot: %s vs %s", reqString(run), reqString(snap.raw))
	}
	if run["status"] != runSucceeded || run["commands"] != float64(1) {
		t.Fatalf("verified success must be exposed as run.status succeeded with one purchase: %s", reqString(run))
	}
	if state, ok := run["state"].(object); ok {
		if bread, ok := state["bread"].(float64); ok && bread != 1 {
			t.Fatalf("expected exactly one recorded loaf, got %v: %s", state["bread"], reqString(run))
		}
	}
	review := e.ok(w, "review", object{"run_id": runID})
	if !reflect.DeepEqual(review["run"], run) {
		t.Fatalf("review.run differs from observe: %s vs %s", reqString(review["run"]), reqString(run))
	}
	evs := e.events(w, s.id, 0)
	got := shopEvents(evs, runID)
	if !slices.Equal(got, []string{evShopQueued, evShopClaimed, evShopPurchasePending, evShopSucceeded}) {
		t.Fatalf("shop events for a verified purchase must be queued, claimed, purchase_pending, succeeded once each, got %v", got)
	}
	for _, ev := range evs {
		if typ, _ := ev["type"].(string); strings.HasPrefix(typ, "shop.") && eventRunID(ev) == runID {
			want := "worker"
			if typ == evShopQueued {
				want = actorSupervisor // The supervisor queues the task before the worker claims it.
			}
			if ev["actor"] != want {
				t.Fatalf("%s actor = %v, want %s", typ, ev["actor"], want)
			}
		}
	}
	if e.mcp != nil {
		e.assertConsistent(snap)
	}
}

// assertGameSequence requires the n-th fake process to have run exactly the
// expected points, ending with a logged-out game session.
func (e *bridgeEnv) assertGameSequence(n int, want []string) {
	t := e.t
	t.Helper()
	e.pollUntil(func() bool {
		procs := e.fakeProcesses()
		return len(procs) > n && slices.Contains(points(procs[n]), "disconnect#quit")
	}, closeBound, "see the worker close the game session")
	procs := e.fakeProcesses()
	if got := points(procs[n]); !slices.Equal(got, want) {
		t.Fatalf("fake game process #%d saw %v, want %v (all processes: %v)", n, got, want, procs)
	}
}

func splitPoints(s string) []string { return strings.Split(s, ",") }

// assertAttempts requires the total number of game processes (any when
// negative) and buy commands.
func (e *bridgeEnv) assertAttempts(procs, buys int) {
	e.t.Helper()
	if got := e.fakeCount(); procs >= 0 && got != procs {
		e.t.Errorf("got %d game process(es), want %d: %v", got, procs, e.fakeProcesses())
	}
	if got := e.countCommand("buy bread"); got != buys {
		e.t.Errorf("got %d buy bread command(s), want %d", got, buys)
	}
}

// assertModelRequest requires the n-th model request to carry numeric shop
// inputs only: the observed gold and the listed price, never game prose.
func (e *bridgeEnv) assertModelRequest(n, gold, price int) {
	t := e.t
	t.Helper()
	reqs := e.model.requests()
	if len(reqs) != n {
		t.Fatalf("got %d model request(s), want %d", len(reqs), n)
	}
	for i, body := range reqs {
		for _, want := range []string{fmt.Sprintf("%d gold", gold), fmt.Sprintf("Bread costs %d gold", price), bridgeModelID} {
			if !strings.Contains(body, want) {
				t.Errorf("model request %d lacks %q: %s", i, want, body)
			}
		}
		e.assertNoSecrets(fmt.Sprintf("model request %d", i), body)
	}
}

var bridgeSecrets = []string{bridgePass, canaryRoom, canaryList, canaryBuy, canaryModelRaw, canaryChildErr, "The Village Bakery"}

func (e *bridgeEnv) assertNoSecrets(where, text string) {
	t := e.t
	t.Helper()
	for _, secret := range bridgeSecrets {
		if strings.Contains(text, secret) {
			t.Errorf("%s leaks %q", where, secret)
		}
	}
}

// assertDBHasNoSecrets scans every file of the private database (including WAL
// and journal files) plus a row dump of every table.
func (e *bridgeEnv) assertDBHasNoSecrets() {
	t := e.t
	t.Helper()
	dbPath := os.Getenv("PAWN_DB")
	entries, _ := os.ReadDir(filepath.Dir(dbPath))
	for _, en := range entries {
		if en.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(filepath.Dir(dbPath), en.Name()))
		if err != nil {
			continue
		}
		e.assertNoSecrets("database file "+en.Name(), string(b))
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tables, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for tables.Next() {
		var name string
		if err := tables.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if err := tables.Err(); err != nil {
		t.Fatal(err)
	}
	if len(names) == 0 {
		t.Fatalf("no tables found in %s", dbPath)
	}
	for _, name := range names {
		rows, err := db.Query(`SELECT * FROM "` + strings.ReplaceAll(name, `"`, `""`) + `"`)
		if err != nil {
			t.Fatal(err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			e.assertNoSecrets("table "+name, fmt.Sprint(vals...))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
	}
}

// ---------------------------------------------------------------------------
// Mechanics (green on the baseline)
// ---------------------------------------------------------------------------

// The fake game speaks MCP over real stdio with the official SDK, honours
// holds, exits when its client closes and when the process that spawned it
// dies mid-call; and the fake model drives the existing fixture model policy
// through the real CLI. This validates the test mechanics independently of S3a.
func TestBridgeAcceptanceMechanicsFakeGameAndModelAreHermetic(t *testing.T) {
	e := newBridgeEnv(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	// Official SDK client against the wrapper the worker will launch.
	e.script(gameScript{Holds: []string{"look#1"}})
	client := mcp.NewClient(&mcp.Implementation{Name: "bridge-mechanics", Version: "1"}, nil)
	sess, err := client.Connect(ctx, &mcp.CommandTransport{Command: exec.CommandContext(ctx, wrapperPath(e.gameDir))}, nil)
	if err != nil {
		t.Fatalf("connect to the fake game: %v", err)
	}
	res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "connect", Arguments: object{}})
	if err != nil || res.IsError {
		t.Fatalf("fake connect: %v %+v", err, res)
	}
	var payload object
	b, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(b, &payload); err != nil || payload["session_id"] != "default" {
		t.Fatalf("bad connect payload: %s", b)
	}
	if state, _ := payload["state"].(object); state["connected"] != true {
		t.Fatalf("fake game did not report a connection: %s", b)
	}
	held := make(chan *mcp.CallToolResult, 1)
	go func() {
		r, _ := sess.CallTool(ctx, &mcp.CallToolParams{Name: "send_command", Arguments: object{"command": "look"}})
		held <- r
	}()
	e.waitForFakeIn(0, "look#1")
	select {
	case <-held:
		t.Fatal("the fake game answered a held command")
	case <-time.After(500 * time.Millisecond):
	}
	e.release("look#1")
	select {
	case r := <-held:
		if r == nil || r.IsError || !strings.Contains(fmt.Sprint(r.StructuredContent), canaryRoom) {
			t.Fatalf("held look did not complete after release: %+v", r)
		}
	case <-time.After(closeBound):
		t.Fatal("held look never completed after release")
	}
	pid := e.latestFakePID()
	if err := sess.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	e.awaitFakeGone(pid)

	// Parent death while a call is held: the fake must not linger as an orphan.
	e.clearReleases()
	e.script(gameScript{Holds: []string{"connect"}})
	parent := exec.CommandContext(ctx, helperBinary(), "-test.run=^"+helperTestName+"$", "--", e.gameDir, "parent")
	t.Cleanup(func() {
		if parent.ProcessState == nil {
			_ = parent.Process.Kill()
			_ = parent.Wait()
		}
	})
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	e.waitForFakeIn(1, "connect")
	procs := e.fakeProcesses()
	pid = procs[1][0].PID
	if !processAlive(pid) {
		t.Fatalf("fake game %d should be alive while held in connect", pid)
	}
	_ = parent.Process.Kill()
	_ = parent.Wait()
	e.awaitFakeGone(pid)

	// The fake model serves the existing fixture `policy: model` path.
	run := e.ok(e.cli, "assign", object{"request_id": "mech-assign", "character_id": "solo", "objective": objectiveBuyBread, "policy": "model"})
	if run["status"] != runBlocked || run["reason"] != reasonUnknownGold || len(e.model.requests()) != 0 {
		t.Fatalf("a model fixture run must hold on unknown gold before inference: %s", reqString(run))
	}
	done := e.ok(e.cli, "intervene", object{"run_id": run["run_id"], "request_id": "mech-gold", "expected_revision": run["revision"], "gold": 5})
	if done["status"] != runSucceeded || done["commands"] != float64(1) {
		t.Fatalf("the fake model did not drive a fixture purchase: %s", reqString(done))
	}
	e.assertModelRequest(1, 5, 2)
	if n := e.fakeCount(); n != 2 {
		t.Fatalf("a fixture model run must not spawn the game (got %d fake processes)", n)
	}

	// The real adapter (Connect/Shop/Close) against the fake game and the fake
	// model, through the existing interactive tools of a real pawn-mcp process.
	// This is the code the S3a worker reuses; its payload parsing, fixed command
	// sequence and receipt verification must accept the fake.
	e.script(gameScript{})
	e.clearReleases()
	srv := exec.CommandContext(ctx, e.serverBin)
	srv.Env = append(os.Environ(), "PAWN_DP_RUN="+filepath.Join(t.TempDir(), "run.jsonl"))
	player := mcp.NewClient(&mcp.Implementation{Name: "bridge-mechanics-player", Version: "1"}, nil)
	game, err := player.Connect(ctx, &mcp.CommandTransport{Command: srv}, nil)
	if err != nil {
		t.Fatalf("connect to pawn-mcp: %v", err)
	}
	call := func(name string) object {
		t.Helper()
		res, err := game.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: object{}})
		if err != nil || res.IsError {
			t.Fatalf("%s: %v %+v", name, err, res)
		}
		var got object
		b, _ := json.Marshal(res.StructuredContent)
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatalf("%s: structured content is not an object: %s", name, b)
		}
		return got
	}
	if c := call("dp_connect"); c["connected"] != true {
		t.Fatalf("dp_connect did not log in: %s", reqString(c))
	}
	bought := call("dp_shop")
	if bought["status"] != "succeeded" || bought["buy_sent"] != true || bought["gold_after"] != float64(25) || bought["bread_after"] != float64(1) {
		t.Fatalf("the real adapter did not verify the fake receipt: %s", reqString(bought))
	}
	sameJSON(t, "dp_shop cached replay", bought, call("dp_shop"))
	call("dp_disconnect")
	if err := game.Close(); err != nil {
		t.Fatalf("close pawn-mcp: %v", err)
	}
	e.assertGameSequence(2, splitPoints(fullGameSequence))
	reqs := e.model.requests()
	if len(reqs) != 2 || !strings.Contains(reqs[1], "28 gold") || !strings.Contains(reqs[1], "Bread costs 3 gold") {
		t.Fatalf("the real adapter must send the fake model numeric shop inputs only: %v", reqs)
	}
	if n := e.fakeCount(); n != 3 {
		t.Fatalf("got %d fake process(es), want 3", n)
	}
}

// ---------------------------------------------------------------------------
// Public contract
// ---------------------------------------------------------------------------

// session.shop is advertised on both transports, validated like every other
// mutation, queues one bounded task without touching the game, returns a
// stable run, replays its original response and only accepts an idle session.
// Requests cannot carry credentials, paths, model settings or commands.
func TestBridgeAcceptanceSessionShopContractQueuesWithoutGameIO(t *testing.T) {
	e := newBridgeEnv(t)

	for _, w := range []*sessionWire{e.cli, e.mcp} {
		caps := e.ok(w, "capabilities", object{})
		if ops := stringFields(t, caps["operations"]); !slices.Contains(ops, opSessionShop) {
			e.t.Fatalf("capabilities via %s must advertise %q (S3a missing?): %v", w.name, opSessionShop, ops)
		}
	}
	tools := e.toolNames()
	for _, name := range slices.Concat(standaloneTools, sessionTools, []string{opSessionShop, "dp_connect", "dp_shop", "dp_disconnect"}) {
		if !slices.Contains(tools, name) {
			t.Fatalf("MCP server does not list tool %q: %v", name, tools)
		}
	}

	s := e.start(e.cli, "start-scout", bridgeChar)
	base := shopReq(s, "x")
	e.reject(opSessionShop, with(base, object{"request_id": "stale", "expected_revision": s.rev + 5}), codeConflict)
	e.reject(opSessionShop, with(base, object{"request_id": "zero", "expected_revision": 0}), codeInvalid)
	e.reject(opSessionShop, with(base, object{"request_id": "missing-rev", "expected_revision": nil}), codeInvalid)
	e.reject(opSessionShop, with(base, object{"request_id": nil}), codeInvalid)
	e.reject(opSessionShop, with(base, object{"request_id": "nosess", "session_id": "nope"}), codeInvalid)
	for name, extra := range map[string]object{
		"command":       object{"command": "buy sword"},
		"commands":      object{"commands": []any{"buy bread"}},
		"char_pass":     object{"char_pass": "x"},
		"dp_char_pass":  object{"dp_char_pass": "x"},
		"password":      object{"password": "x"},
		"mcp_path":      object{"mcp_path": "/bin/sh"},
		"model_url":     object{"model_url": "http://127.0.0.1:1/v1/chat/completions"},
		"model_id":      object{"model_id": "x"},
		"policy":        object{"policy": "model"},
		"gold":          object{"gold": 5},
		"background":    object{"background": object{"fixture_gold": 5}},
		"character_id":  object{"character_id": bridgeChar},
		"objective":     object{"objective": objectiveBuyBread},
		"max_decisions": object{"max_decisions": 9},
	} {
		e.reject(opSessionShop, with(base, with(extra, object{"request_id": "extra-" + name})), codeInvalid)
	}
	e.assertConsistent(s)

	// Accepted: one queued task, no inline game I/O, stable run, idempotent.
	s1 := e.shop(e.cli, s, "shop-1")
	runID := s1.runID
	e.reject(opSessionShop, with(shopReq(s, "shop-1"), object{"expected_revision": s.rev + 1}), codeConflict)
	e.reject(opSessionShop, shopReq(s1, "shop-2"), stateRejection...)
	e.assertConsistent(s1)
	sameJSON(t, "review.run before any work", s1.run, e.ok(e.cli, "review", object{"run_id": runID})["run"])
	if fakes := e.fakeCount(); fakes != 0 {
		t.Fatalf("rejected and retried requests spawned %d game process(es)", fakes)
	}

	// Only an idle session accepts a shop: paused is not idle.
	paused := e.command(e.cli, opSessionPause, "pause-1", s1)
	e.reject(opSessionShop, shopReq(paused, "shop-3"), stateRejection...)
	resumed := e.command(e.mcp, opSessionResume, "resume-1", paused)
	e.reject(opSessionShop, shopReq(resumed, "shop-4"), stateRejection...)
	e.assertConsistent(resumed)

	// The worker completes it; the original response still replays afterwards.
	e.workerOnce("first loaf")
	e.assertShopSucceeded(e.mcp, s, runID)
	e.assertGameSequence(0, splitPoints(fullGameSequence))
	e.assertAttempts(1, 1)
	e.assertModelRequest(1, 28, 3)
	sameJSON(t, "session.shop retry after completion", s1.raw, e.ok(e.mcp, opSessionShop, shopReq(s, "shop-1")))

	// A later shop is a new job with its own stable run id.
	s2 := e.attach(e.cli, s.id)
	s3 := e.shop(e.mcp, s2, "shop-5")
	if s3.runID == runID {
		t.Fatalf("a second shop must have its own run id")
	}
	e.command(e.cli, opSessionStop, "stop-1", s3)
	e.workerOnce("queued job on a stopped session")
	e.assertAttempts(1, 1)
}

// A session-bound shop run cannot be advanced by the fixture intervene, and
// the standalone fixture stays usable and isolated in the same database.
func TestBridgeAcceptanceSessionShopRunCannotBeAdvancedByFixtureIntervene(t *testing.T) {
	e := newBridgeEnv(t)

	s := e.start(e.cli, "start-fenced", bridgeChar)
	s1 := e.shop(e.mcp, s, "shop-fenced")
	runID := s1.runID
	before := len(e.events(e.cli, s.id, 0))

	// A fixture observation must neither fund nor finish the shop run.
	for _, gold := range []int{5, 0} {
		req := object{"run_id": runID, "request_id": fmt.Sprintf("gold-%d", gold), "expected_revision": s1.run["revision"], "gold": gold}
		if got, werr := e.cli.send("intervene", req); werr == nil {
			if !reflect.DeepEqual(got, s1.run) {
				t.Fatalf("intervene advanced the shop run: %s", reqString(got))
			}
			t.Logf("intervene with gold %d was accepted as a no-op", gold)
		} else if !slices.Contains([]string{codeConflict, codeDenied, codeInvalid}, werr.code) {
			t.Fatalf("intervene with gold %d: unexpected rejection %s", gold, werr.String())
		}
	}
	e.reject("assign", object{"request_id": "assign-cross", "character_id": bridgeChar, "objective": objectiveBuyBread, "session_id": s.id, "expected_session_revision": s1.rev}, stateRejection...)
	if after := len(e.events(e.cli, s.id, 0)); after != before {
		t.Fatalf("fixture requests appended %d session event(s)", after-before)
	}
	sameJSON(t, "shop run untouched by fixture requests", s1.raw, e.attach(e.cli, s.id).raw)

	// The standalone fixture still works and never spawns the game.
	solo := e.ok(e.cli, "assign", object{"request_id": "solo-1", "character_id": "solo", "objective": objectiveBuyBread})
	if done := e.intervene(e.cli, "solo-gold", solo, 5); done["status"] != runSucceeded || done["commands"] != float64(1) {
		t.Fatalf("standalone fixture changed: %s", reqString(done))
	}
	if n := e.fakeCount(); n != 0 {
		t.Fatalf("the fixture spawned %d game process(es)", n)
	}

	// The queued shop is untouched by all of the above and still runs exactly once.
	e.workerOnce("fenced job")
	e.assertShopSucceeded(e.mcp, s, runID)
	e.assertAttempts(1, 1)
}

// Without PAWN_DP_WORKER=1 (or with it set to 0) no worker ever logs in, the
// queued job stays untouched, the fixture stays usable, and opting in later is
// enough for the same queued job to run exactly once.
func TestBridgeAcceptanceMissingOptInNeverExecutesAShop(t *testing.T) {
	for _, tc := range []struct{ name, opt string }{{"unset", ""}, {"zero", "0"}} {
		t.Run(tc.name, func(t *testing.T) {
			e := newBridgeEnv(t)
			e.setOptIn(tc.opt)
			s := e.start(e.cli, "start-"+tc.name, bridgeChar)
			s1 := e.shop(e.cli, s, "shop-"+tc.name)

			solo := e.ok(e.cli, "assign", object{"request_id": "solo-" + tc.name, "character_id": "solo", "objective": objectiveBuyBread})
			if done := e.intervene(e.cli, "solo-gold-"+tc.name, solo, 5); done["status"] != runSucceeded {
				t.Fatalf("the fixture must stay usable without the opt-in: %s", reqString(done))
			}
			e.workerOnce("no opt-in")
			e.workerWindow(nothingWindow)
			e.assertUnchanged(e.cli, s1, s1.run, 0, "worker without opt-in")
			e.assertAttempts(0, 0)
			if n := len(e.model.requests()); n != 0 {
				t.Fatalf("a worker without opt-in made %d model request(s)", n)
			}

			e.setOptIn("1")
			e.workerOnce("opted in afterwards")
			e.assertShopSucceeded(e.cli, s, s1.runID)
			e.assertAttempts(1, 1)
		})
	}
}

// A session whose character is not the configured DP_CHAR_NAME never logs in:
// the job is refused up front or ends as a definitive no-spend without a game
// process, and the configured character still works in the same database.
func TestBridgeAcceptanceCharacterMismatchNeverLogsIn(t *testing.T) {
	e := newBridgeEnv(t)

	// Control: the configured character succeeds first, so the mismatch phase
	// cannot pass vacuously on a baseline without session.shop.
	ok0 := e.start(e.cli, "start-real", bridgeChar)
	ok1 := e.shop(e.cli, ok0, "shop-real")
	e.workerOnce("matching character")
	e.assertShopSucceeded(e.cli, ok0, ok1.runID)
	e.assertAttempts(1, 1)

	other := e.start(e.mcp, "start-other", "somebody-else")
	queued, code := e.shopOrReject(e.cli, other, "shop-other")
	if code != "" {
		e.reject(opSessionShop, shopReq(other, "shop-other"), code)
	} else {
		sameJSON(t, "mismatched session.shop retry via mcp", queued.raw, e.ok(e.mcp, opSessionShop, shopReq(other, "shop-other")))
	}
	e.workerOnce("mismatched character")
	e.workerWindow(nothingWindow)
	if n := e.fakeCount(); n != 1 {
		t.Fatalf("a mismatched character logged in: %d game process(es) in total", n)
	}
	if n := len(e.model.requests()); n != 1 {
		t.Fatalf("a mismatched character caused %d model request(s) in total", n)
	}
	if code == "" {
		evs := shopEvents(e.events(e.cli, other.id, 0), queued.runID)
		if (slices.Contains(evs, evShopClaimed) && terminalShopEvent(evs) != evShopBlocked) || slices.Contains(evs, evShopPurchasePending) || slices.Contains(evs, evShopSucceeded) || slices.Contains(evs, evShopUnknown) {
			t.Fatalf("a mismatched character must never be left claimed, reserved, bought or left uncertain: %v", evs)
		}
		if term := terminalShopEvent(evs); term != "" && term != evShopBlocked {
			t.Fatalf("a mismatched character must end blocked or stay queued for review, got %q", term)
		}
	}
	if _, listed := e.listing(e.cli)[other.id]; !listed {
		t.Fatalf("the mismatched session must remain reviewable")
	}
}

// The acceptance narrative: every client exits, a `--once` worker buys one
// loaf through the fake game and the fake model, a reattached MCP client sees
// one verified purchase, later workers never redo it, and a continuous worker
// with zero clients buys the next loaf.
func TestBridgeAcceptanceOnceAndContinuousWorkersBuyOneLoafWithZeroClients(t *testing.T) {
	e := newBridgeEnv(t)
	e.closeMCP(true)
	if e.mcp != nil {
		t.Fatalf("MCP client still attached")
	}

	s0 := e.startAlone(e.cli, "start-scout", bridgeChar)
	s1 := e.shop(e.cli, s0, "shop-1")
	e.workerOnce("first loaf")
	e.assertShopSucceeded(e.cli, s0, s1.runID)
	e.assertGameSequence(0, splitPoints(fullGameSequence))
	e.assertAttempts(1, 1)
	e.assertModelRequest(1, 28, 3)

	// A fresh MCP server process attaches to the same database and sees it.
	e.connect()
	e.assertShopSucceeded(e.mcp, s0, s1.runID)
	sameJSON(t, "session.shop retry after completion via mcp", s1.raw, e.ok(e.mcp, opSessionShop, shopReq(s0, "shop-1")))
	before := e.attach(e.cli, s0.id)
	e.workerOnce("after completion")
	sameJSON(t, "a later worker must not redo the purchase", before.raw, e.attach(e.cli, s0.id).raw)
	e.assertAttempts(1, 1)

	// Continuous mode, zero attached clients, second job.
	e.closeMCP(true)
	s2 := e.attach(e.cli, s0.id)
	s3 := e.shop(e.cli, s2, "shop-2")
	w := e.startWorker()
	e.pollUntil(func() bool { return e.attach(e.cli, s0.id).status == statusIdle }, shopBound, "buy the second loaf")
	if !w.running() {
		t.Fatalf("a continuous worker must stay alive with zero attached clients")
	}
	w.stop(syscall.SIGTERM)
	e.assertShopSucceeded(e.cli, s0, s3.runID)
	e.assertGameSequence(1, splitPoints(fullGameSequence))
	e.assertAttempts(2, 2)
	e.assertModelRequest(2, 28, 3)
	e.workerWindow(nothingWindow)
	e.assertAttempts(2, 2)

	e.connect()
	e.assertConsistent(e.attach(e.mcp, s0.id))
}

// Three `--once` and two continuous workers started together over one queued
// job produce one login, one buy, one claim and one verified purchase.
func TestBridgeAcceptanceConcurrentWorkersClaimOnce(t *testing.T) {
	e := newBridgeEnv(t)
	e.closeMCP(true)

	s0 := e.startAlone(e.cli, "start-pair", bridgeChar)
	s1 := e.shop(e.cli, s0, "shop-pair")
	once := []*workerProc{e.startOnce(), e.startOnce(), e.startOnce()}
	long := []*workerProc{e.startWorker(), e.startWorker()}
	e.pollUntil(func() bool { return e.attach(e.cli, s0.id).status == statusIdle }, shopBound, "buy under five workers")
	for _, p := range long {
		p.stop(syscall.SIGTERM)
	}
	for i, p := range once {
		p.awaitExit(fmt.Sprintf("#%d", i))
	}
	e.assertShopSucceeded(e.cli, s0, s1.runID)
	e.assertGameSequence(0, splitPoints(fullGameSequence))
	e.assertAttempts(1, 1)
	e.assertModelRequest(1, 28, 3)
	e.connect()
	e.assertConsistent(e.attach(e.mcp, s0.id))
}

// Paused jobs are skipped until resumed; a stopped session never claims its
// job; a pause or stop that lands after the claim but before the spend is
// fenced: no buy leaves the harness and the outcome is a definitive no-spend.
func TestBridgeAcceptancePauseStopBeforeClaimAndFenceBeforeSpend(t *testing.T) {
	e := newBridgeEnv(t)

	// Pause before the claim: skipped, then eligible again after resume.
	s0 := e.start(e.cli, "start-pauser", bridgeChar)
	s1 := e.shop(e.cli, s0, "shop-pauser")
	paused := e.command(e.mcp, opSessionPause, "pause-pauser", s1)
	e.workerOnce("paused job")
	e.assertUnchanged(e.cli, paused, s1.run, 0, "paused job")
	e.assertAttempts(0, 0)
	e.command(e.cli, opSessionResume, "resume-pauser", paused)
	e.workerOnce("resumed job")
	e.assertShopSucceeded(e.mcp, s0, s1.runID)
	e.assertAttempts(1, 1)

	// Stop before the claim: permanently suppressed.
	idle := e.attach(e.cli, s0.id)
	stJob := e.shop(e.mcp, idle, "shop-stopper")
	stopped := e.command(e.cli, opSessionStop, "stop-stopper", e.attach(e.cli, s0.id))
	if stopped.status != statusStopped {
		t.Fatalf("stop must yield stopped: %s", reqString(stopped.raw))
	}
	e.workerOnce("stopped job")
	e.workerWindow(nothingWindow)
	if evs := shopEvents(e.events(e.cli, s0.id, 0), stJob.runID); slices.Contains(evs, evShopClaimed) || terminalShopEvent(evs) == evShopSucceeded || terminalShopEvent(evs) == evShopUnknown {
		t.Fatalf("a stopped session's job must never be claimed or spent: %v", evs)
	}
	sameJSON(t, "stopped session after workers", stopped.raw, e.attach(e.cli, s0.id).raw)
	e.assertAttempts(1, 1)

	buysBeforeFence := e.countCommand("buy bread")
	// Fence before the spend: pause lands after the claim, before the buy.
	e.script(gameScript{Holds: []string{"look#2"}})
	e.clearReleases()
	f1 := e.start(e.cli, "start-fence-pause", bridgeChar)
	fj1 := e.shop(e.cli, f1, "shop-fence-pause")
	p := e.startOnce()
	e.waitForFakeIn(1, "look#2")
	e.command(e.cli, opSessionPause, "pause-fence", e.attach(e.cli, f1.id))
	e.release("look#2")
	p.awaitExit("fenced by pause")
	if buys := e.countCommand("buy bread"); buys != buysBeforeFence {
		t.Fatalf("a pause before the spend was not fenced: %d additional buy command(s) reached the game", buys-buysBeforeFence)
	}
	if term := e.awaitShopTerminal(e.cli, f1.id, fj1.runID); term != evShopBlocked {
		t.Fatalf("a job fenced before the spend must end %s, got %q", evShopBlocked, term)
	}
	e.expectStatus(e.cli, f1.id, statusIdle)
	e.command(e.cli, opSessionStop, "stop-fence-pause", e.attach(e.cli, f1.id))

	// Fence before the spend: stop lands after the claim, before the buy.
	e.clearReleases()
	f2 := e.start(e.cli, "start-fence-stop", bridgeChar)
	fj2 := e.shop(e.mcp, f2, "shop-fence-stop")
	p = e.startOnce()
	e.waitForFakeIn(2, "look#2")
	fst := e.command(e.cli, opSessionStop, "stop-fence", e.attach(e.cli, f2.id))
	e.release("look#2")
	p.awaitExit("fenced by stop")
	if buys := e.countCommand("buy bread"); buys != buysBeforeFence {
		t.Fatalf("a stop before the spend was not fenced: %d additional buy command(s) reached the game", buys-buysBeforeFence)
	}
	if term := e.awaitShopTerminal(e.cli, f2.id, fj2.runID); term != evShopBlocked {
		t.Fatalf("a job fenced before the spend must end %s, got %q", evShopBlocked, term)
	}
	// Recording the blocked decision advances the journal without reopening the session.
	final := e.attach(e.cli, f2.id)
	if fst.status != statusStopped || final.status != statusStopped || final.runID != fj2.runID ||
		final.rev <= fst.rev || final.cursor <= fst.cursor || final.run["status"] != "blocked" ||
		final.run["commands"] != float64(0) || slices.Contains(shopEvents(e.events(e.cli, f2.id, 0), fj2.runID), evShopPurchasePending) {
		t.Fatalf("stopped job must record a block without reserving a purchase: %s", reqString(final.raw))
	}
	e.assertAttempts(3, 1) // only the resumed job bought
	e.workerWindow(nothingWindow)
	e.assertAttempts(3, 1)
}

// A manual stop that lands after the reservation (shop.purchase_pending) keeps
// the uncertainty: the outcome is shop.unknown, never a fabricated success or
// a rewritten no-spend, nothing is retried blindly, and the unresolved claim
// blocks new automatic spending in the same database.
func TestBridgeAcceptanceStopAfterReservationPreservesUncertainty(t *testing.T) {
	e := newBridgeEnv(t)
	e.closeMCP(true)

	s0 := e.startAlone(e.cli, "start-reserve", bridgeChar)
	s1 := e.shop(e.cli, s0, "shop-reserve")
	runID := s1.runID
	e.script(gameScript{Buy: "no_receipt", Holds: []string{"buy bread"}})
	p := e.startOnce()
	// Durable reservation before the spend: the pending intent is committed
	// before the buy command reached the game.
	e.waitForFakeIn(0, "buy bread")
	if evs := shopEvents(e.events(e.cli, s0.id, 0), runID); !slices.Contains(evs, evShopPurchasePending) || evs[len(evs)-1] != evShopPurchasePending {
		t.Fatalf("shop.purchase_pending must be recorded before the buy leaves the harness, got %v", evs)
	}
	cur := e.attach(e.cli, s0.id)
	stopped := parseSnapshot(t, e.ok(e.cli, opSessionStop, object{"session_id": s0.id, "request_id": "stop-reserve", "expected_revision": cur.rev}))
	if stopped.status != statusStopped {
		t.Fatalf("stop must yield stopped: %s", reqString(stopped.raw))
	}
	e.release("buy bread")
	p.awaitExit("after the stop")
	if term := e.awaitShopTerminal(e.cli, s0.id, runID); term != evShopUnknown {
		t.Fatalf("a manual stop after the reservation must preserve uncertainty (%s), got %q", evShopUnknown, term)
	}
	if evs := shopEvents(e.events(e.cli, s0.id, 0), runID); !slices.Equal(evs, []string{evShopQueued, evShopClaimed, evShopPurchasePending, evShopUnknown}) {
		t.Fatalf("unexpected shop history for the stopped job: %v", evs)
	}
	run := e.observe(e.cli, runID)
	if run["status"] == runSucceeded || (run["commands"] != float64(1) && run["commands"] != float64(0)) {
		t.Fatalf("an unverified purchase must not be exposed as success: %s", reqString(run))
	}
	review := e.ok(e.cli, "review", object{"run_id": runID})
	history := e.events(e.cli, s0.id, 0)

	// No blind retry: further workers never touch the game, the history stays reviewable.
	e.workerOnce("after the unknown outcome")
	e.workerWindow(nothingWindow)
	e.assertAttempts(1, 1)
	sameJSON(t, "review after further workers", review, e.ok(e.cli, "review", object{"run_id": runID}))
	sameJSON(t, "session events after further workers", history, e.events(e.cli, s0.id, 0))

	// Uncertainty blocks new automatic spending in this database.
	s2 := e.startAlone(e.cli, "start-again", bridgeChar)
	s3, code := e.shopOrReject(e.cli, s2, "shop-again")
	e.workerOnce("new job after an unresolved claim")
	e.workerWindow(nothingWindow)
	e.workerOnce("new job, second pass")
	if code == "" {
		evs := shopEvents(e.events(e.cli, s2.id, 0), s3.runID)
		if slices.Contains(evs, evShopPurchasePending) || slices.Contains(evs, evShopSucceeded) {
			t.Fatalf("a new job must not reserve or spend while a claim is unresolved: %v", evs)
		}
		if slices.Contains(evs, evShopClaimed) && terminalShopEvent(evs) == "" {
			t.Logf("the new job was claimed and left unresolved: %v", evs)
		}
		if term := terminalShopEvent(evs); term != "" && term != evShopBlocked {
			t.Fatalf("a new job after an unresolved claim must end blocked or stay pending, got %q", term)
		}
	}
	e.assertAttempts(-1, 1) // exactly one buy in the whole database, whatever was logged in
	sameJSON(t, "the unresolved claim stays reviewable", review, e.ok(e.cli, "review", object{"run_id": runID}))
	e.connect()
	e.assertConsistent(parseSnapshot(t, e.ok(e.mcp, opSessionAttach, object{"session_id": s0.id})))
}

// A worker killed after its durable claim but before login is never retried,
// in either mode: the claim stays visible and unresolved, the game sees one
// login and no buy, and the orphaned fake exits.
func TestBridgeAcceptanceCrashAfterClaimIsNeverRetried(t *testing.T) {
	e := newBridgeEnv(t)
	e.closeMCP(true)

	s0 := e.startAlone(e.cli, "start-crash", bridgeChar)
	s1 := e.shop(e.cli, s0, "shop-crash")
	runID := s1.runID
	e.script(gameScript{Holds: []string{"connect"}})
	p := e.startOnce()
	e.waitForFakeIn(0, "connect")
	pid := e.latestFakePID()
	// Durable claim before login: shop.claimed is visible while the game has not answered.
	if evs := shopEvents(e.events(e.cli, s0.id, 0), runID); !slices.Contains(evs, evShopClaimed) {
		t.Fatalf("shop.claimed must be durable before login, got %v", evs)
	}
	p.kill()
	e.awaitFakeGone(pid)
	crashed := e.attach(e.cli, s0.id)
	history := e.events(e.cli, s0.id, 0)

	e.workerOnce("after the crash")
	e.workerWindow(nothingWindow)
	e.assertAttempts(1, 0)
	evs := shopEvents(history, runID)
	for _, forbidden := range []string{evShopPurchasePending, evShopSucceeded} {
		if slices.Contains(evs, forbidden) {
			t.Fatalf("a crashed job must never be retried up to %s: %v", forbidden, evs)
		}
	}
	if len(evs) < 2 || evs[0] != evShopQueued || evs[1] != evShopClaimed {
		t.Fatalf("the claim must stay visible for review: %v", evs)
	}
	// Nothing moved after the crash: no retry, no reconciliation, no new events.
	sameJSON(t, "session after further workers", crashed.raw, e.attach(e.cli, s0.id).raw)
	sameJSON(t, "session events after further workers", history, e.events(e.cli, s0.id, 0))
	e.connect()
	sameJSON(t, "review via mcp after the crash", e.ok(e.cli, "review", object{"run_id": runID}), e.ok(e.mcp, "review", object{"run_id": runID}))
	e.workerOnce("after the reattach")
	e.assertAttempts(1, 0)
}

// Only a verified receipt is a success. Every definitive no-spend is
// shop.blocked without a buy; every ambiguous spend is shop.unknown, sent
// once and never retried. A blocked job does not poison the database: the
// next job for the same character still buys.
func TestBridgeAcceptanceOnlyVerifiedReceiptsSucceedAndNothingIsRetried(t *testing.T) {
	cases := []struct {
		name     string
		script   gameScript
		reply    string
		fail     bool
		terminal string
		sequence string
	}{
		{"model declines", gameScript{}, "action: wait", false, evShopBlocked, "connect,look#1,list,disconnect#quit"},
		{"provider error", gameScript{}, "", true, evShopBlocked, "connect,look#1,list,disconnect#quit"},
		{"guard withholds insufficient gold", gameScript{Gold: 1}, "", false, evShopBlocked, "connect,look#1,list,disconnect#quit"},
		{"character already owns bread", gameScript{Bread: 1}, "", false, evShopBlocked, "connect,look#1,disconnect#quit"},
		{"shop lists no bread", gameScript{NoBread: true}, "", false, evShopBlocked, "connect,look#1,list,disconnect#quit"},
		{"buy answered without receipt", gameScript{Buy: "no_receipt"}, "", false, evShopUnknown, "connect,look#1,list,look#2,buy bread,disconnect#quit"},
		{"buy tool error", gameScript{Buy: "tool_error"}, "", false, evShopUnknown, "connect,look#1,list,look#2,buy bread,disconnect#quit"},
		{"receipt does not balance", gameScript{Buy: "wrong_change"}, "", false, evShopUnknown, "connect,look#1,list,look#2,buy bread,inventory,score,disconnect#quit"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newBridgeEnv(t)
			e.script(tc.script)
			if tc.reply != "" || tc.fail {
				e.model.configure(tc.reply, tc.fail)
			}
			s0 := e.start(e.cli, "start-case", bridgeChar)
			s1 := e.shop(e.cli, s0, "shop-case")
			e.workerOnce(tc.name)
			if term := e.awaitShopTerminal(e.cli, s0.id, s1.runID); term != tc.terminal {
				t.Fatalf("terminal shop event %q, want %q", term, tc.terminal)
			}
			if run := e.observe(e.cli, s1.runID); run["status"] == runSucceeded {
				t.Fatalf("an unverified outcome must not be exposed as success: %s", reqString(run))
			}
			if buys := e.countCommand("buy bread"); (buys == 1) != strings.Contains(tc.sequence, "buy bread") {
				t.Fatalf("buy sent %d time(s)", buys)
			}
			e.assertGameSequence(0, splitPoints(tc.sequence))
			history := e.events(e.cli, s0.id, 0)
			e.workerOnce("after the outcome")
			e.workerWindow(nothingWindow)
			sameJSON(t, "history after further workers", history, e.events(e.cli, s0.id, 0))
			e.assertAttempts(1, strings.Count(tc.sequence, "buy bread"))

			if tc.terminal == evShopBlocked {
				// Certainty does not block: the next job for the character still buys.
				e.script(gameScript{})
				e.model.configure("action: buy_bread\n"+canaryModelRaw, false)
				cur := e.attach(e.cli, s0.id)
				if cur.status != statusIdle {
					// The brief leaves the status after a blocked job open; release the character.
					e.command(e.cli, opSessionStop, "stop-after-block", cur)
					s0 = e.start(e.cli, "start-after-block", bridgeChar)
				}
				next := e.shop(e.cli, e.attach(e.cli, s0.id), "shop-next")
				e.workerOnce("job after a blocked outcome")
				e.assertShopSucceeded(e.cli, s0, next.runID)
				e.assertAttempts(2, 1)
			}
		})
	}
}

// Neither persistent state nor wire output nor worker output carries the
// credential, raw game text or raw model text; the game child receives only
// the documented environment; the model receives numeric shop inputs only.
func TestBridgeAcceptanceNoSecretsOrRawTextInStateOrOutput(t *testing.T) {
	e := newBridgeEnv(t)

	s0 := e.start(e.cli, "start-leak", bridgeChar)
	s1 := e.shop(e.mcp, s0, "shop-leak")
	out := e.runOnceCaptured("leak check")
	e.assertShopSucceeded(e.cli, s0, s1.runID)
	e.assertGameSequence(0, splitPoints(fullGameSequence))

	for _, text := range []string{
		reqString(e.ok(e.cli, "capabilities", object{})),
		reqString(e.listing(e.cli)),
		reqString(e.attach(e.cli, s0.id).raw),
		reqString(e.events(e.cli, s0.id, 0)),
		reqString(e.observe(e.cli, s1.runID)),
		reqString(e.ok(e.cli, "review", object{"run_id": s1.runID})),
		reqString(e.ok(e.cli, "events", object{"run_id": s1.runID, "after": 0})),
		reqString(e.ok(e.mcp, "review", object{"run_id": s1.runID})),
	} {
		e.assertNoSecrets("wire response", text)
	}
	e.assertNoSecrets("pawn-worker output", out)
	e.assertDBHasNoSecrets()

	env := e.fakeEnv(e.fakeProcesses()[0][0].PID)
	for key, want := range map[string]string{envDPCharName: bridgeChar, envDPCharPass: bridgePass, envDPHost: "127.0.0.1", envDPPort: bridgePort} {
		if env[key] != want {
			t.Errorf("game child env %s=%q, want %q", key, env[key], want)
		}
	}
	for _, forbidden := range []string{"PAWN_DB", "PAWN_MODEL_URL", "PAWN_MODEL_ID", envDPWorker, envDPMCP, "PAWN_DP_RUN", "HOME"} {
		if _, exists := env[forbidden]; exists {
			t.Errorf("game child inherited %s", forbidden)
		}
	}
	e.assertModelRequest(1, 28, 3)
}
