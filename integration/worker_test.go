package integration

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	_ "modernc.org/sqlite"
)

func buildWorkerTestBinaries(t *testing.T, ctx context.Context, dir string) (pawnBin, mcpBin, workerBin string) {
	t.Helper()
	for _, name := range []string{"pawn", "pawn-mcp", "pawn-worker"} {
		cmd := exec.CommandContext(ctx, "go", "build", "-o", filepath.Join(dir, name), "../cmd/"+name)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", name, err, out)
		}
	}
	return filepath.Join(dir, "pawn"), filepath.Join(dir, "pawn-mcp"), filepath.Join(dir, "pawn-worker")
}

func runCLICmd(t *testing.T, ctx context.Context, bin, dbPath, op string, input object) object {
	t.Helper()
	b, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, bin, op, "--json")
	cmd.Env = append(os.Environ(), "PAWN_DB="+dbPath, "PAWN_MODEL_URL=", "PAWN_MODEL_ID=")
	cmd.Stdin = bytes.NewReader(b)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("cli %s: %v stderr=%s out=%s", op, err, stderr.String(), out)
	}
	var got object
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("cli %s invalid JSON %q: %v", op, out, err)
	}
	return got
}

func connectMCPClient(t *testing.T, ctx context.Context, mcpBin, dbPath string) (*mcp.ClientSession, func(string, object) object) {
	t.Helper()
	cmd := exec.CommandContext(ctx, mcpBin)
	cmd.Env = append(os.Environ(), "PAWN_DB="+dbPath, "PAWN_MODEL_URL=", "PAWN_MODEL_ID=")
	client := mcp.NewClient(&mcp.Implementation{Name: "worker-integration", Version: "1"}, nil)
	sess, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("mcp connect: %v", err)
	}
	call := func(name string, args object) object {
		t.Helper()
		res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("mcp %s: %v", name, err)
		}
		if res.IsError {
			t.Fatalf("mcp %s error: %+v", name, res.Content)
		}
		b, err := json.Marshal(res.StructuredContent)
		if err != nil {
			t.Fatalf("marshal structured content: %v", err)
		}
		var got object
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatalf("unmarshal structured content: %v", err)
		}
		return got
	}
	return sess, call
}

func waitForRunStatus(t *testing.T, dbPath, runID, want string, timeout time.Duration) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite observer: %v", err)
	}
	defer func() { _ = db.Close() }()
	_, _ = db.Exec(`PRAGMA busy_timeout = 5000;`)

	deadline := time.Now().Add(timeout)
	for {
		var status string
		err := db.QueryRow(`SELECT status FROM runs WHERE run_id = ?`, runID).Scan(&status)
		if err == nil && status == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for run %s status=%q (last status=%q err=%v)", runID, want, status, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestBackgroundWorkerAutonomousClientsClosedAndMCPReattach proves actual automatic
// background execution with zero attached clients, MCP reattachment, attribution,
// graceful SIGTERM shutdown, and review after restart.
func TestBackgroundWorkerAutonomousClientsClosedAndMCPReattach(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bg-acceptance.db")
	pawnBin, mcpBin, workerBin := buildWorkerTestBinaries(t, ctx, dir)

	// 1. CLI starts session and assigns with opt-in background observation, then all clients are closed.
	started := runCLICmd(t, ctx, pawnBin, dbPath, "session.start", object{
		"request_id":   "acc-s1",
		"character_id": "scout",
	})
	sid := started["session_id"].(string)

	assigned := runCLICmd(t, ctx, pawnBin, dbPath, "assign", object{
		"request_id":                "acc-a1",
		"character_id":              "scout",
		"objective":                 "buy bread",
		"session_id":                sid,
		"expected_session_revision": 1,
		"background":                object{"fixture_gold": 5},
	})
	runID := assigned["run_id"].(string)
	if assigned["status"] != "blocked" || assigned["reason"] != "unknown_gold" || assigned["commands"] != float64(0) || assigned["decisions"] != float64(1) {
		t.Fatalf("assign must return blocked unknown_gold without running inline: %v", assigned)
	}

	// 2. All clients are closed. Start foreground pawn-worker alone with zero clients!
	workerCmd := exec.CommandContext(ctx, workerBin)
	workerCmd.Env = append(os.Environ(), "PAWN_DB="+dbPath, "PAWN_MODEL_URL=", "PAWN_MODEL_ID=")
	var workerStdout, workerStderr bytes.Buffer
	workerCmd.Stdout = &workerStdout
	workerCmd.Stderr = &workerStderr
	if err := workerCmd.Start(); err != nil {
		t.Fatalf("start pawn-worker: %v", err)
	}

	// Wait until the standalone worker commits the run with zero CLI or MCP clients open.
	waitForRunStatus(t, dbPath, runID, "succeeded", 5*time.Second)

	// Gracefully stop the continuous worker with SIGTERM and verify clean exit 0!
	if err := workerCmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM to worker: %v", err)
	}
	if err := workerCmd.Wait(); err != nil {
		t.Fatalf("worker did not exit cleanly on SIGTERM: %v stderr=%q stdout=%q", err, workerStderr.String(), workerStdout.String())
	}
	if workerStdout.Len() != 0 || workerStderr.Len() != 0 {
		t.Fatalf("worker logged unexpected output: stdout=%q stderr=%q", workerStdout.String(), workerStderr.String())
	}

	// 3. Reattach via brand-new MCP server process and verify one verified purchase,
	// one command, one worker.observation, and idle session!
	mcp1, call1 := connectMCPClient(t, ctx, mcpBin, dbPath)

	// Verify CLI and MCP capabilities match identically and advertise background.v1.
	cliCaps := runCLICmd(t, ctx, pawnBin, dbPath, "capabilities", object{})
	mcpCaps := call1("capabilities", object{})
	if !reflect.DeepEqual(cliCaps, mcpCaps) {
		t.Fatalf("capabilities differ:\nCLI: %#v\nMCP: %#v", cliCaps, mcpCaps)
	}
	bgCaps, ok := mcpCaps["background"].(object)
	if !ok || bgCaps["version"] != "background.v1" {
		t.Fatalf("capabilities missing background.v1: %v", mcpCaps)
	}

	att := call1("session.attach", object{"session_id": sid})
	if att["status"] != "idle" || att["run_id"] != runID {
		t.Fatalf("expected idle session with completed run: %v", att)
	}
	runSnap := att["run"].(object)
	if runSnap["status"] != "succeeded" || runSnap["commands"] != float64(1) || runSnap["decisions"] != float64(2) {
		t.Fatalf("expected one verified purchase: %v", runSnap)
	}
	shopState := runSnap["state"].(object)
	if shopState["bread"] != float64(1) || shopState["gold"] != float64(3) || shopState["gold_known"] != true {
		t.Fatalf("unexpected final shop state: %v", shopState)
	}

	rev := call1("review", object{"run_id": runID})
	revEvents := rev["events"].([]any)
	cmdSent, supObs, workerObs, runCompleted := 0, 0, 0, 0
	for _, raw := range revEvents {
		ev := raw.(object)
		switch ev["type"] {
		case "command.sent":
			cmdSent++
		case "supervisor.observed":
			supObs++
		case "worker.observation":
			workerObs++
			if ev["actor"] != "worker" {
				t.Fatalf("worker.observation actor = %v, want worker", ev["actor"])
			}
		case "run.completed":
			runCompleted++
		}
	}
	if cmdSent != 1 || supObs != 0 || workerObs != 1 || runCompleted != 1 {
		t.Fatalf("unexpected review counts: cmdSent=%d supObs=%d workerObs=%d runCompleted=%d", cmdSent, supObs, workerObs, runCompleted)
	}

	sEvs := call1("session.events", object{"session_id": sid, "after": 0})
	sessEvents := sEvs["events"].([]any)
	sessWorkerObs, sessSupObs, sessIdle := 0, 0, 0
	for i, raw := range sessEvents {
		ev := raw.(object)
		if ev["seq"] != float64(i+1) {
			t.Fatalf("session event[%d] seq=%v want %d", i, ev["seq"], i+1)
		}
		switch ev["type"] {
		case "worker.observation":
			sessWorkerObs++
			if ev["run_id"] != runID || ev["actor"] != "worker" {
				t.Fatalf("bad session worker.observation: %v", ev)
			}
		case "supervisor.observed":
			sessSupObs++
		case "session.idle":
			sessIdle++
		}
	}
	if sessWorkerObs != 1 || sessSupObs != 0 || sessIdle != 1 {
		t.Fatalf("unexpected session event counts: workerObs=%d supObs=%d idle=%d", sessWorkerObs, sessSupObs, sessIdle)
	}

	// 4. Close MCP client, restart worker (--once), and reattach fresh MCP client to verify
	// no reapplication after restart and full prior session reviewability!
	if err := mcp1.Close(); err != nil {
		t.Fatalf("close mcp1: %v", err)
	}

	onceCmd := exec.CommandContext(ctx, workerBin, "--once")
	onceCmd.Env = append(os.Environ(), "PAWN_DB="+dbPath)
	if out, err := onceCmd.CombinedOutput(); err != nil {
		t.Fatalf("pawn-worker --once after commit: %v out=%s", err, out)
	}

	mcp2, call2 := connectMCPClient(t, ctx, mcpBin, dbPath)
	defer mcp2.Close()

	attAfterRestart := call2("session.attach", object{"session_id": sid})
	if !reflect.DeepEqual(attAfterRestart, att) {
		t.Fatalf("session mutated across restart:\nafter:  %#v\nbefore: %#v", attAfterRestart, att)
	}
	revAfterRestart := call2("review", object{"run_id": runID})
	if !reflect.DeepEqual(revAfterRestart, rev) {
		t.Fatalf("review mutated across restart")
	}
	evsAfterRestart := call2("session.events", object{"session_id": sid, "after": 0})
	if !reflect.DeepEqual(evsAfterRestart, sEvs) {
		t.Fatalf("session.events mutated across restart")
	}
}

// TestBackgroundWorkerConcurrentProcessesRetriesPauseStopAndShortfall verifies:
// - Worker binary env/flag validation & graceful SIGINT shutdown on empty DB
// - Multiple concurrent pawn-worker processes + retries never duplicate decisions/events/commands
// - Queued job survives worker restart when paused, then runs once after resume
// - Known shortfall (gold=0), exhaustion, manual gold=0 suppression, stop suppression, and untouched normal runs
func TestBackgroundWorkerConcurrentProcessesRetriesPauseStopAndShortfall(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bg-multi.db")
	pawnBin, _, workerBin := buildWorkerTestBinaries(t, ctx, dir)

	// 1. Worker requires PAWN_DB, rejects bad flags, sanitizes unavailable storage.
	noEnvCmd := exec.CommandContext(ctx, workerBin, "--once")
	noEnvCmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	if out, err := noEnvCmd.CombinedOutput(); err == nil {
		t.Fatalf("expected failure when PAWN_DB is unset, got success: %s", out)
	} else {
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 2 {
			t.Fatalf("expected exit 2 for missing PAWN_DB, got %v out=%s", err, out)
		}
	}

	badFlagCmd := exec.CommandContext(ctx, workerBin, "--bogus")
	badFlagCmd.Env = append(os.Environ(), "PAWN_DB="+dbPath)
	if out, err := badFlagCmd.CombinedOutput(); err == nil {
		t.Fatalf("expected failure for bad flag, got success: %s", out)
	} else {
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 2 {
			t.Fatalf("expected exit 2 for bad flag, got %v out=%s", err, out)
		}
	}

	badDir := t.TempDir()
	unavailCmd := exec.CommandContext(ctx, workerBin, "--once")
	unavailCmd.Env = append(os.Environ(), "PAWN_DB="+badDir)
	if out, err := unavailCmd.CombinedOutput(); err == nil {
		t.Fatalf("expected unavailable error when PAWN_DB is a directory")
	} else {
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 5 {
			t.Fatalf("expected exit 5 for unavailable storage, got %v out=%s", err, out)
		}
		if strings.Contains(string(out), badDir) || strings.Contains(strings.ToLower(string(out)), "sqlite") {
			t.Fatalf("worker leaked sensitive storage path/details: %s", out)
		}
	}

	// 2. --once on empty DB exits 0; continuous mode on empty DB stays alive and exits 0 on SIGINT.
	emptyOnce := exec.CommandContext(ctx, workerBin, "--once")
	emptyOnce.Env = append(os.Environ(), "PAWN_DB="+dbPath)
	if out, err := emptyOnce.CombinedOutput(); err != nil {
		t.Fatalf("pawn-worker --once on empty DB: %v out=%s", err, out)
	}

	idleWorker := exec.CommandContext(ctx, workerBin)
	idleWorker.Env = append(os.Environ(), "PAWN_DB="+dbPath)
	if err := idleWorker.Start(); err != nil {
		t.Fatalf("start idle worker: %v", err)
	}
	time.Sleep(120 * time.Millisecond)
	if err := idleWorker.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("send SIGINT to idle worker: %v", err)
	}
	if err := idleWorker.Wait(); err != nil {
		t.Fatalf("idle worker did not exit cleanly on SIGINT: %v", err)
	}

	// 3. Concurrent workers racing on one queued job + assign retry -> exactly 1 command & 1 worker.observation.
	sRace := runCLICmd(t, ctx, pawnBin, dbPath, "session.start", object{"request_id": "m-sr", "character_id": "race-char"})
	sidRace := sRace["session_id"].(string)
	raceAssignReq := object{
		"request_id":                "m-ar",
		"character_id":              "race-char",
		"objective":                 "buy bread",
		"session_id":                sidRace,
		"expected_session_revision": 1,
		"background":                object{"fixture_gold": 5},
	}
	rRace := runCLICmd(t, ctx, pawnBin, dbPath, "assign", raceAssignReq)
	runRaceID := rRace["run_id"].(string)

	const numWorkers = 6
	var wg sync.WaitGroup
	for i := 0; i < numWorkers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			cmd := exec.CommandContext(ctx, workerBin, "--once")
			cmd.Env = append(os.Environ(), "PAWN_DB="+dbPath)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("concurrent worker %d failed: %v out=%s", idx, err, out)
			}
		}(i)
	}
	wg.Wait()

	// Idempotent retry of assign after concurrent workers ran must not re-queue.
	retryRace := runCLICmd(t, ctx, pawnBin, dbPath, "assign", raceAssignReq)
	if !reflect.DeepEqual(retryRace, rRace) {
		t.Fatalf("assign retry mismatch: %v vs %v", retryRace, rRace)
	}
	againCmd := exec.CommandContext(ctx, workerBin, "--once")
	againCmd.Env = append(os.Environ(), "PAWN_DB="+dbPath)
	if out, err := againCmd.CombinedOutput(); err != nil {
		t.Fatalf("post-retry --once failed: %v out=%s", err, out)
	}

	revRace := runCLICmd(t, ctx, pawnBin, dbPath, "review", object{"run_id": runRaceID})
	raceCmds, raceObs := 0, 0
	for _, raw := range revRace["events"].([]any) {
		ev := raw.(object)
		if ev["type"] == "command.sent" {
			raceCmds++
		}
		if ev["type"] == "worker.observation" {
			raceObs++
		}
	}
	if raceCmds != 1 || raceObs != 1 {
		t.Fatalf("concurrent workers duplicated work: cmds=%d obs=%d", raceCmds, raceObs)
	}

	// 4. Pause/resume across worker restart + shortfall (0) + exhaustion + manual 0 suppression + stop suppression + normal untouched.
	startAndAssign := func(reqPrefix, char string, maxDec int, bg object) (string, string) {
		s := runCLICmd(t, ctx, pawnBin, dbPath, "session.start", object{"request_id": reqPrefix + "-s", "character_id": char})
		sid := s["session_id"].(string)
		req := object{
			"request_id":                reqPrefix + "-a",
			"character_id":              char,
			"objective":                 "buy bread",
			"max_decisions":             maxDec,
			"session_id":                sid,
			"expected_session_revision": 1,
		}
		if bg != nil {
			req["background"] = bg
		}
		r := runCLICmd(t, ctx, pawnBin, dbPath, "assign", req)
		return sid, r["run_id"].(string)
	}

	sidPaused, runPaused := startAndAssign("p", "paused-char", 3, object{"fixture_gold": 5})
	runCLICmd(t, ctx, pawnBin, dbPath, "session.pause", object{"session_id": sidPaused, "request_id": "p-pause", "expected_revision": 2})

	// Worker --once with ONLY paused pending job exits 0 and leaves it pending across restart!
	pausedOnce := exec.CommandContext(ctx, workerBin, "--once")
	pausedOnce.Env = append(os.Environ(), "PAWN_DB="+dbPath)
	if out, err := pausedOnce.CombinedOutput(); err != nil {
		t.Fatalf("paused-only --once failed: %v out=%s", err, out)
	}
	if obs := runCLICmd(t, ctx, pawnBin, dbPath, "observe", object{"run_id": runPaused}); obs["status"] != "blocked" || obs["reason"] != "unknown_gold" {
		t.Fatalf("paused run was modified: %v", obs)
	}

	sidZero, runZero := startAndAssign("z", "zero-char", 3, object{"fixture_gold": 0})
	sidExh, runExh := startAndAssign("e", "exh-char", 2, object{"fixture_gold": 1})
	sidMan0, runMan0 := startAndAssign("m0", "man0-char", 3, object{"fixture_gold": 5})
	sidStop, runStop := startAndAssign("st", "stop-char", 3, object{"fixture_gold": 5})
	sidNorm, runNorm := startAndAssign("nm", "norm-char", 3, nil)

	// Manual gold=0 before worker runs; stop before worker runs; resume paused session.
	runCLICmd(t, ctx, pawnBin, dbPath, "intervene", object{"run_id": runMan0, "request_id": "m0-int", "expected_revision": 1, "gold": 0})
	runCLICmd(t, ctx, pawnBin, dbPath, "session.stop", object{"session_id": sidStop, "request_id": "st-stop", "expected_revision": 2})
	runCLICmd(t, ctx, pawnBin, dbPath, "session.resume", object{"session_id": sidPaused, "request_id": "p-resume", "expected_revision": 3})

	// Run pawn-worker --once twice (second time must be a no-op!).
	for pass := 0; pass < 2; pass++ {
		cmd := exec.CommandContext(ctx, workerBin, "--once")
		cmd.Env = append(os.Environ(), "PAWN_DB="+dbPath)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("worker --once pass %d failed: %v out=%s", pass, err, out)
		}
	}

	// Verify resumed session succeeded and returned to idle.
	attPaused := runCLICmd(t, ctx, pawnBin, dbPath, "session.attach", object{"session_id": sidPaused})
	if attPaused["status"] != "idle" || attPaused["run"].(object)["status"] != "succeeded" || attPaused["run"].(object)["commands"] != float64(1) {
		t.Fatalf("resumed session did not succeed: %v", attPaused)
	}

	// Verify fixture_gold=0 blocked with insufficient_gold, 0 commands, active, NOT retried on pass 2.
	attZero := runCLICmd(t, ctx, pawnBin, dbPath, "session.attach", object{"session_id": sidZero})
	if attZero["status"] != "active" || attZero["run"].(object)["status"] != "blocked" || attZero["run"].(object)["reason"] != "insufficient_gold" || attZero["run"].(object)["decisions"] != float64(2) || attZero["run"].(object)["commands"] != float64(0) {
		t.Fatalf("unexpected zero shortfall state: %v", attZero)
	}

	// Verify exhaustion left session idle with 0 commands.
	attExh := runCLICmd(t, ctx, pawnBin, dbPath, "session.attach", object{"session_id": sidExh})
	if attExh["status"] != "idle" || attExh["run"].(object)["status"] != "exhausted" || attExh["run"].(object)["commands"] != float64(0) {
		t.Fatalf("unexpected exhausted state: %v", attExh)
	}

	// Verify manual gold=0 suppressed queued fixture_gold=5 permanently.
	obsMan0 := runCLICmd(t, ctx, pawnBin, dbPath, "observe", object{"run_id": runMan0})
	if obsMan0["status"] != "blocked" || obsMan0["revision"] != float64(2) || obsMan0["commands"] != float64(0) || obsMan0["state"].(object)["gold"] != float64(0) {
		t.Fatalf("manual gold=0 was not respected: %v", obsMan0)
	}
	evsMan0 := runCLICmd(t, ctx, pawnBin, dbPath, "session.events", object{"session_id": sidMan0, "after": 0})
	for _, raw := range evsMan0["events"].([]any) {
		if raw.(object)["type"] == "worker.observation" {
			t.Fatalf("manual gold=0 must permanently suppress worker.observation")
		}
	}

	// Verify stop suppressed queued fixture_gold=5 permanently.
	obsStop := runCLICmd(t, ctx, pawnBin, dbPath, "observe", object{"run_id": runStop})
	if obsStop["status"] != "cancelled" || obsStop["commands"] != float64(0) {
		t.Fatalf("stopped run was mutated by worker: %v", obsStop)
	}

	// Verify normal non-opted-in run untouched.
	obsNorm := runCLICmd(t, ctx, pawnBin, dbPath, "observe", object{"run_id": runNorm})
	if obsNorm["status"] != "blocked" || obsNorm["reason"] != "unknown_gold" || obsNorm["decisions"] != float64(1) || obsNorm["commands"] != float64(0) {
		t.Fatalf("normal non-opted-in run was mutated: %v", obsNorm)
	}
	_ = sidNorm
	_ = runZero
	_ = runExh
}

// TestBackgroundWireContractCLIMCPParity verifies identical CLI and MCP acceptance/rejection
// for opt-in background assign payloads, including fixture_gold=0 and invalid/standalone/model use.
func TestBackgroundWireContractCLIMCPParity(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bg-parity.db")
	pawnBin, mcpBin, workerBin := buildWorkerTestBinaries(t, ctx, dir)

	mcpSess, callMCP := connectMCPClient(t, ctx, mcpBin, dbPath)
	defer mcpSess.Close()

	s := callMCP("session.start", object{"request_id": "par-s1", "character_id": "scout"})
	sid := s["session_id"].(string)

	// Invalid/standalone/model requests must fail on BOTH real CLI and real MCP binaries.
	rejectCases := []struct {
		name     string
		req      object
		wantExit int
		wantCode string
	}{
		{
			name: "missing_fixture_gold",
			req: object{
				"request_id": "par-e1", "character_id": "scout", "objective": "buy bread",
				"session_id": sid, "expected_session_revision": 1, "background": object{},
			},
			wantExit: 2, wantCode: "invalid",
		},
		{
			name: "out_of_range",
			req: object{
				"request_id": "par-e2", "character_id": "scout", "objective": "buy bread",
				"session_id": sid, "expected_session_revision": 1, "background": object{"fixture_gold": 1000001},
			},
			wantExit: 2, wantCode: "invalid",
		},
		{
			name: "standalone",
			req: object{
				"request_id": "par-e3", "character_id": "scout", "objective": "buy bread",
				"background": object{"fixture_gold": 5},
			},
			wantExit: 2, wantCode: "invalid",
		},
		{
			name: "external_model_policy",
			req: object{
				"request_id": "par-e4", "character_id": "scout", "objective": "buy bread",
				"policy": "model", "session_id": sid, "expected_session_revision": 1,
				"background": object{"fixture_gold": 5},
			},
			wantExit: 3, wantCode: "denied",
		},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			b, _ := json.Marshal(tc.req)
			cmd := exec.CommandContext(ctx, pawnBin, "assign", "--json")
			cmd.Env = append(os.Environ(), "PAWN_DB="+dbPath, "PAWN_MODEL_URL=", "PAWN_MODEL_ID=")
			cmd.Stdin = bytes.NewReader(b)
			out, err := cmd.Output()
			var ee *exec.ExitError
			if !errors.As(err, &ee) || ee.ExitCode() != tc.wantExit {
				t.Fatalf("cli %s: err=%v out=%s want exit %d", tc.name, err, out, tc.wantExit)
			}
			if !strings.Contains(string(out), `"`+tc.wantCode+`"`) {
				t.Fatalf("cli %s: out=%s want code %s", tc.name, out, tc.wantCode)
			}

			res, mErr := mcpSess.CallTool(ctx, &mcp.CallToolParams{Name: "assign", Arguments: tc.req})
			if mErr != nil {
				t.Fatalf("mcp %s protocol error: %v", tc.name, mErr)
			}
			if !res.IsError {
				t.Fatalf("mcp %s expected IsError", tc.name)
			}
			if tc.wantCode == "denied" {
				if txt := res.Content[0].(*mcp.TextContent).Text; !strings.Contains(txt, `"denied"`) {
					t.Fatalf("mcp %s: text=%s want denied", tc.name, txt)
				}
			}
		})
	}

	// Valid fixture_gold=0 via MCP, then worker --once, then inspect via CLI.
	assignReq := object{
		"request_id":                "par-a0",
		"character_id":              "scout",
		"objective":                 "buy bread",
		"session_id":                sid,
		"expected_session_revision": 1,
		"background":                object{"fixture_gold": 0},
	}
	runMCP := callMCP("assign", assignReq)
	runCLIRetry := runCLICmd(t, ctx, pawnBin, dbPath, "assign", assignReq)
	if !reflect.DeepEqual(runMCP, runCLIRetry) {
		t.Fatalf("CLI retry and MCP assign differ:\nMCP: %#v\nCLI: %#v", runMCP, runCLIRetry)
	}

	workerCmd := exec.CommandContext(ctx, workerBin, "--once")
	workerCmd.Env = append(os.Environ(), "PAWN_DB="+dbPath)
	if out, err := workerCmd.CombinedOutput(); err != nil {
		t.Fatalf("worker --once failed: %v out=%s", err, out)
	}

	obsCLI := runCLICmd(t, ctx, pawnBin, dbPath, "observe", object{"run_id": runMCP["run_id"]})
	obsMCP := callMCP("observe", object{"run_id": runMCP["run_id"]})
	if !reflect.DeepEqual(obsCLI, obsMCP) {
		t.Fatalf("observe differs across transports")
	}
	if obsCLI["status"] != "blocked" || obsCLI["reason"] != "insufficient_gold" || obsCLI["commands"] != float64(0) || obsCLI["state"].(object)["gold"] != float64(0) {
		t.Fatalf("unexpected fixture_gold=0 result: %v", obsCLI)
	}
}
