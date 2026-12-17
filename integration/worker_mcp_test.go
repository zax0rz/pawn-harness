package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const dpSampleShopList = ` ##   Available   Item                                               Cost
-------------------------------------------------------------------------
  1)  Unlimited   A skin of water                                       5
  2)  Unlimited   A loaf of bread                                       3
  3)  4           A sweet roll                                          4
`

const (
	secretRawGameText  = "SECRET_GAME_TEXT_DO_NOT_PERSIST_991"
	secretRawModelText = "SECRET_MODEL_RAW_DO_NOT_PERSIST_882"
	secretCharPass     = "SECRET_CHAR_PASS_DO_NOT_PERSIST_773"
)

type fakeDPRecord struct {
	PID              int      `json:"pid"`
	Env              []string `json:"env"`
	Commands         []string `json:"commands"`
	BuyCount         int      `json:"buy_count"`
	DisconnectedQuit bool     `json:"disconnected_quit"`
}

func makeFakeDPPayload(seq uint64, text string, gold int, goldFresh bool, room int, bread int, invFresh bool) *mcp.CallToolResult {
	items := make([]any, 0, bread+1)
	items = append(items, map[string]any{"name": "a leather pouch", "vnum": json.Number("1001")})
	for i := 0; i < bread; i++ {
		items = append(items, map[string]any{"name": "a loaf of bread", "vnum": json.Number("8010")})
	}
	return &mcp.CallToolResult{
		StructuredContent: map[string]any{
			"session_id":      "default",
			"seq":             json.Number(strconv.FormatUint(seq, 10)),
			"text":            text,
			"prompt_received": true,
			"state": map[string]any{
				"connected":    true,
				"gmcp_enabled": true,
				"status": map[string]any{
					"known": true,
					"fresh": goldFresh,
					"seq":   json.Number(strconv.FormatUint(seq, 10)),
					"value": map[string]any{
						"gold": json.Number(strconv.Itoa(gold)),
						"name": "Scout",
					},
				},
				"room": map[string]any{
					"known": true,
					"fresh": true,
					"seq":   json.Number(strconv.FormatUint(seq, 10)),
					"value": map[string]any{
						"num":  json.Number(strconv.Itoa(room)),
						"name": "The Village Bakery",
					},
				},
				"inventory": map[string]any{
					"known": true,
					"fresh": invFresh,
					"seq":   json.Number(strconv.FormatUint(seq, 10)),
					"value": items,
				},
			},
		},
	}
}

// TestHelperWorkerDPServer is a hermetic fake stdio dp-play-mcp executable invoked
// by real pawn-worker -> internal/darkpawns CommandTransport tests.
func TestHelperWorkerDPServer(t *testing.T) {
	mode := ""
	stateDir := ""
	for i := 0; i < len(os.Args); i++ {
		if os.Args[i] == "--" && i+2 < len(os.Args) {
			mode = os.Args[i+1]
			stateDir = os.Args[i+2]
			break
		}
	}
	if mode == "" || stateDir == "" {
		return
	}

	if mode == "ignore_term" {
		signal.Ignore(syscall.SIGTERM)
	}

	recPath := filepath.Join(stateDir, fmt.Sprintf("rec-%d.json", os.Getpid()))
	rec := fakeDPRecord{
		PID: os.Getpid(),
		Env: os.Environ(),
	}
	saveRec := func() {
		b, _ := json.Marshal(rec)
		_ = os.WriteFile(recPath, b, 0o600)
	}
	saveRec()

	waitForGate := func(gateName string) {
		gatePath := filepath.Join(stateDir, gateName)
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(gatePath); err == nil {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
	}

	srv := mcp.NewServer(&mcp.Implementation{Name: "fake-worker-dp-mcp", Version: "1"}, nil)
	var seq uint64 = 1
	lookCount := 0
	gold := 28
	if mode == "insufficient_gold" {
		gold = 1
	}

	objSchema := map[string]any{"type": "object"}
	srv.AddTool(&mcp.Tool{Name: "connect", Description: "connect", InputSchema: objSchema}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return makeFakeDPPayload(seq, "Welcome "+secretRawGameText, gold, true, 8036, 0, true), nil
	})

	srv.AddTool(&mcp.Tool{Name: "send_command", Description: "send_command", InputSchema: objSchema}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args map[string]any
		_ = json.Unmarshal(req.Params.Arguments, &args)
		cmd, _ := args["command"].(string)
		rec.Commands = append(rec.Commands, cmd)
		seq++
		switch cmd {
		case "look":
			lookCount++
			saveRec()
			if mode == "pause_before_buy" && lookCount == 2 {
				_ = os.WriteFile(filepath.Join(stateDir, "before_buy.ready"), []byte("1"), 0o600)
				waitForGate("before_buy.go")
			}
			return makeFakeDPPayload(seq, "Bakery "+secretRawGameText, gold, true, 8036, 0, true), nil
		case "list":
			saveRec()
			return makeFakeDPPayload(seq, dpSampleShopList+"\n"+secretRawGameText, gold, true, 8036, 0, true), nil
		case "buy bread":
			rec.BuyCount++
			saveRec()
			if mode == "hold_during_buy" {
				_ = os.WriteFile(filepath.Join(stateDir, "during_buy.ready"), []byte("1"), 0o600)
				waitForGate("during_buy.go")
			}
			if mode == "ambiguous_buy" {
				return makeFakeDPPayload(seq, "The shopkeeper mutters something unclear.", gold, false, 8036, 0, false), nil
			}
			return makeFakeDPPayload(seq, "You now have a loaf of bread. "+secretRawGameText, gold, false, 8036, 0, false), nil
		case "inventory":
			saveRec()
			return makeFakeDPPayload(seq, "a loaf of bread "+secretRawGameText, gold, false, 8036, 1, true), nil
		case "score":
			saveRec()
			return makeFakeDPPayload(seq, fmt.Sprintf("Gold: %d %s", gold-3, secretRawGameText), gold-3, true, 8036, 1, false), nil
		default:
			return nil, fmt.Errorf("unexpected cmd %q", cmd)
		}
	})

	srv.AddTool(&mcp.Tool{Name: "disconnect", Description: "disconnect", InputSchema: objSchema}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args map[string]any
		_ = json.Unmarshal(req.Params.Arguments, &args)
		if args["session_id"] == "default" && args["quit"] == true {
			rec.DisconnectedQuit = true
			saveRec()
		}
		if mode == "ignore_term" {
			time.Sleep(30 * time.Second)
		}
		return &mcp.CallToolResult{StructuredContent: map[string]any{"ok": true}}, nil
	})

	_ = srv.Run(context.Background(), &mcp.StdioTransport{})
	if mode == "ignore_term" {
		time.Sleep(30 * time.Second)
	}
	os.Exit(0)
}

func writeFakeDPExecutable(t *testing.T, mode string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "dp-state")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(dir, "fake-dp-play-mcp")
	script := fmt.Sprintf("#!/bin/sh\nexec '%s' -test.run='^TestHelperWorkerDPServer$' -- '%s' '%s'\n", os.Args[0], mode, stateDir)
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return wrapper, stateDir
}

func readFakeDPRecords(t *testing.T, stateDir string) []fakeDPRecord {
	t.Helper()
	entries, err := os.ReadDir(stateDir)
	if err != nil {
		t.Fatalf("readdir %s: %v", stateDir, err)
	}
	var out []fakeDPRecord
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "rec-") || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(stateDir, e.Name()))
		if err != nil {
			continue
		}
		var r fakeDPRecord
		if json.Unmarshal(b, &r) == nil {
			out = append(out, r)
		}
	}
	return out
}

func waitFileExists(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for file %s", path)
}

func waitPIDGone(t *testing.T, pid int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("child process %d still alive after %v", pid, timeout)
}

func startHermeticModelServer(t *testing.T, modelID, reply string) (string, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": modelID,
			"choices": []map[string]any{
				{
					"finish_reason": "stop",
					"message": map[string]any{
						"role":    "assistant",
						"content": reply,
					},
				},
			},
		})
	}))
	t.Cleanup(ts.Close)
	return ts.URL + "/v1/chat/completions", &calls
}

func makeShopWorkerEnv(dbPath, dpMCPPath, charName, modelURL, modelID string, optIn bool) []string {
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.Getenv("HOME"),
		"PAWN_DB=" + dbPath,
	}
	if optIn {
		env = append(env, "PAWN_DP_WORKER=1")
	}
	if dpMCPPath != "" {
		env = append(env, "PAWN_DP_MCP="+dpMCPPath)
	}
	if charName != "" {
		env = append(env, "DP_CHAR_NAME="+charName)
	}
	env = append(env,
		"DP_CHAR_PASS="+secretCharPass,
		"DP_HOST=127.0.0.1",
		"DP_PORT=4000",
	)
	if modelURL != "" {
		env = append(env, "PAWN_MODEL_URL="+modelURL)
	}
	if modelID != "" {
		env = append(env, "PAWN_MODEL_ID="+modelID)
	}
	return env
}

func runWorkerOnceWithEnv(ctx context.Context, workerBin string, env []string) (int, string, string) {
	cmd := exec.CommandContext(ctx, workerBin, "--once")
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if ok := errorAsExit(err, &exitErr); ok {
			code = exitErr.ExitCode()
		} else {
			code = -1
		}
	}
	return code, stdout.String(), stderr.String()
}

func errorAsExit(err error, target **exec.ExitError) bool {
	if ee, ok := err.(*exec.ExitError); ok {
		*target = ee
		return true
	}
	return false
}

func TestWorkerMCPEndToEndOnceAndContinuousWithCLIAndMCP(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	dir, err := buildSessionBinaries()
	if err != nil {
		t.Fatalf("buildSessionBinaries: %v", err)
	}
	pawnBin := filepath.Join(dir, "pawn")
	mcpBin := filepath.Join(dir, "pawn-mcp")
	workerBin := workerBinary(t)

	dbPath := filepath.Join(t.TempDir(), "s3a-e2e.db")
	dpBin, stateDir := writeFakeDPExecutable(t, "success")
	modelURL, modelCalls := startHermeticModelServer(t, "hermetic-model-1", "buy_bread")

	// Start session via CLI, queue shop via MCP, then disconnect MCP (zero clients attached!).
	started := runCLICmd(t, ctx, pawnBin, dbPath, "session.start", object{
		"request_id":   "e2e-start",
		"character_id": "Scout",
	})
	sid := started["session_id"].(string)

	mcpSess, callMCP := connectMCPClient(t, ctx, mcpBin, dbPath)
	queued := callMCP("session.shop", object{
		"session_id":        sid,
		"request_id":        "e2e-shop-1",
		"expected_revision": 1,
	})
	_ = mcpSess.Close()

	if queued["status"] != "active" || queued["run_id"] == "" {
		t.Fatalf("unexpected queued snapshot: %#v", queued)
	}
	runID := queued["run_id"].(string)

	// 1. Missing PAWN_DP_WORKER=1 MUST NEVER execute a shop (even when DP_* env is present!).
	code, _, stderr := runWorkerOnceWithEnv(ctx, workerBin, makeShopWorkerEnv(dbPath, dpBin, "Scout", modelURL, "hermetic-model-1", false))
	if code != 0 {
		t.Fatalf("worker --once without opt-in failed: code=%d stderr=%s", code, stderr)
	}
	if recs := readFakeDPRecords(t, stateDir); len(recs) != 0 {
		t.Fatalf("missing opt-in launched fake dp-play-mcp: %+v", recs)
	}

	// 2. PAWN_DP_WORKER=1 with missing PAWN_DP_MCP fails closed without claiming job!
	code, _, stderr = runWorkerOnceWithEnv(ctx, workerBin, makeShopWorkerEnv(dbPath, "", "Scout", modelURL, "hermetic-model-1", true))
	if code == 0 {
		t.Fatalf("expected non-zero exit when PAWN_DP_WORKER=1 lacks PAWN_DP_MCP")
	}
	if strings.Contains(stderr, secretCharPass) || strings.Contains(stderr, modelURL) {
		t.Fatalf("worker startup error leaked secret/URL: %s", stderr)
	}

	// 3. Run real pawn-worker --once WITH PAWN_DP_WORKER=1 (and NO PAWN_DP_RUN!) -> succeeds!
	code, _, stderr = runWorkerOnceWithEnv(ctx, workerBin, makeShopWorkerEnv(dbPath, dpBin, "Scout", modelURL, "hermetic-model-1", true))
	if code != 0 {
		t.Fatalf("worker --once failed: code=%d stderr=%s", code, stderr)
	}

	recs := readFakeDPRecords(t, stateDir)
	if len(recs) != 1 || recs[0].BuyCount != 1 || !recs[0].DisconnectedQuit {
		t.Fatalf("unexpected fake dp record after --once: %+v", recs)
	}
	wantCmds := []string{"look", "list", "look", "buy bread", "inventory", "score"}
	if !reflect.DeepEqual(recs[0].Commands, wantCmds) {
		t.Fatalf("commands = %v, want %v", recs[0].Commands, wantCmds)
	}
	waitPIDGone(t, recs[0].PID, 3*time.Second)

	// Verify via CLI and MCP that session is idle, run succeeded with 1 purchase.
	attCLI := runCLICmd(t, ctx, pawnBin, dbPath, "session.attach", object{"session_id": sid})
	mcpSess2, callMCP2 := connectMCPClient(t, ctx, mcpBin, dbPath)
	attMCP := callMCP2("session.attach", object{"session_id": sid})
	_ = mcpSess2.Close()
	if !reflect.DeepEqual(attCLI, attMCP) {
		t.Fatalf("CLI vs MCP attach mismatch:\nCLI=%#v\nMCP=%#v", attCLI, attMCP)
	}
	if attCLI["status"] != "idle" || attCLI["run_id"] != runID {
		t.Fatalf("expected idle session with run_id %s: %#v", runID, attCLI)
	}
	runObj := attCLI["run"].(map[string]any)
	if runObj["status"] != "succeeded" || runObj["commands"] != float64(1) {
		t.Fatalf("unexpected succeeded run: %#v", runObj)
	}
	stateObj := runObj["state"].(map[string]any)
	if stateObj["bread"] != float64(1) || stateObj["gold"] != float64(25) || stateObj["bread_price"] != float64(3) {
		t.Fatalf("unexpected shop state: %#v", stateObj)
	}

	// Verify exact session event sequence.
	evs := runCLICmd(t, ctx, pawnBin, dbPath, "session.events", object{"session_id": sid, "after": 0})
	rawEvs := evs["events"].([]any)
	var evTypes []string
	for _, item := range rawEvs {
		evTypes = append(evTypes, item.(map[string]any)["type"].(string))
	}
	wantEvs := []string{"session.started", "shop.queued", "shop.claimed", "shop.purchase_pending", "shop.succeeded", "session.idle"}
	if !reflect.DeepEqual(evTypes, wantEvs) {
		t.Fatalf("session event types = %v, want %v", evTypes, wantEvs)
	}

	// Verify ZERO secrets, raw game text, or raw model output exist anywhere in SQLite files!
	for _, suffix := range []string{"", "-wal", "-shm"} {
		data, err := os.ReadFile(dbPath + suffix)
		if err != nil {
			continue
		}
		for _, forbidden := range []string{secretCharPass, secretRawGameText, secretRawModelText, dpBin, modelURL} {
			if bytes.Contains(data, []byte(forbidden)) {
				t.Fatalf("SQLite file %s%s persisted forbidden secret/raw text %q", dbPath, suffix, forbidden)
			}
		}
	}

	// 4. Continuous worker mode (no --once): start worker, queue shop 2 via CLI, wait for idle, stop with SIGTERM.
	contCmd := exec.Command(workerBin)
	contCmd.Env = makeShopWorkerEnv(dbPath, dpBin, "Scout", modelURL, "hermetic-model-1", true)
	var contStderr bytes.Buffer
	contCmd.Stderr = &contStderr
	if err := contCmd.Start(); err != nil {
		t.Fatalf("start continuous worker: %v", err)
	}
	t.Cleanup(func() {
		if contCmd.Process != nil {
			_ = contCmd.Process.Kill()
			_, _ = contCmd.Process.Wait()
		}
	})

	queued2 := runCLICmd(t, ctx, pawnBin, dbPath, "session.shop", object{
		"session_id":        sid,
		"request_id":        "e2e-shop-2",
		"expected_revision": attCLI["revision"],
	})
	runID2 := queued2["run_id"].(string)

	deadline := time.Now().Add(20 * time.Second)
	for {
		cur := runCLICmd(t, ctx, pawnBin, dbPath, "session.attach", object{"session_id": sid})
		if cur["status"] == "idle" && cur["run_id"] == runID2 {
			curRun := cur["run"].(map[string]any)
			if curRun["status"] != "succeeded" || curRun["commands"] != float64(1) {
				t.Fatalf("unexpected continuous shop run: %#v", curRun)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for continuous worker; last=%#v stderr=%s", cur, contStderr.String())
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Stop continuous worker cleanly via SIGTERM -> exit 0.
	if err := contCmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("signal continuous worker: %v", err)
	}
	if err := contCmd.Wait(); err != nil {
		t.Fatalf("continuous worker did not exit cleanly on SIGTERM: %v stderr=%s", err, contStderr.String())
	}

	recs2 := readFakeDPRecords(t, stateDir)
	if len(recs2) != 2 {
		t.Fatalf("expected 2 total fake dp runs (once + continuous), got %d", len(recs2))
	}
	for _, r := range recs2 {
		waitPIDGone(t, r.PID, 3*time.Second)
	}
	if modelCalls.Load() != 2 {
		t.Fatalf("expected 2 model calls, got %d", modelCalls.Load())
	}
}

func TestWorkerMCPCharacterMismatchNeverLogsIn(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	dir, err := buildSessionBinaries()
	if err != nil {
		t.Fatal(err)
	}
	pawnBin := filepath.Join(dir, "pawn")
	workerBin := workerBinary(t)

	dbPath := filepath.Join(t.TempDir(), "mismatch.db")
	dpBin, stateDir := writeFakeDPExecutable(t, "success")
	modelURL, modelCalls := startHermeticModelServer(t, "m1", "buy_bread")

	started := runCLICmd(t, ctx, pawnBin, dbPath, "session.start", object{
		"request_id":   "mm-start",
		"character_id": "Alice",
	})
	sid := started["session_id"].(string)
	runCLICmd(t, ctx, pawnBin, dbPath, "session.shop", object{
		"session_id":        sid,
		"request_id":        "mm-shop",
		"expected_revision": 1,
	})

	// Worker configured for DP_CHAR_NAME=Scout != Alice -> MUST NOT spawn dp-play-mcp!
	code, _, stderr := runWorkerOnceWithEnv(ctx, workerBin, makeShopWorkerEnv(dbPath, dpBin, "Scout", modelURL, "m1", true))
	if code != 0 {
		t.Fatalf("worker --once failed: code=%d stderr=%s", code, stderr)
	}
	if recs := readFakeDPRecords(t, stateDir); len(recs) != 0 {
		t.Fatalf("character mismatch spawned dp-play-mcp: %+v", recs)
	}
	if modelCalls.Load() != 0 {
		t.Fatalf("character mismatch called model %d times", modelCalls.Load())
	}
	att := runCLICmd(t, ctx, pawnBin, dbPath, "session.attach", object{"session_id": sid})
	runObj := att["run"].(map[string]any)
	if att["status"] != "idle" || runObj["status"] != "blocked" || runObj["reason"] != "character_mismatch" {
		t.Fatalf("unexpected mismatch state: %#v", att)
	}
}

func TestWorkerMCPRacingProcessesSingleExecution(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	dir, err := buildSessionBinaries()
	if err != nil {
		t.Fatal(err)
	}
	pawnBin := filepath.Join(dir, "pawn")
	workerBin := workerBinary(t)

	dbPath := filepath.Join(t.TempDir(), "race.db")
	dpBin, stateDir := writeFakeDPExecutable(t, "success")
	modelURL, modelCalls := startHermeticModelServer(t, "m-race", "buy_bread")

	started := runCLICmd(t, ctx, pawnBin, dbPath, "session.start", object{
		"request_id":   "rc-start",
		"character_id": "Scout",
	})
	sid := started["session_id"].(string)
	runCLICmd(t, ctx, pawnBin, dbPath, "session.shop", object{
		"session_id":        sid,
		"request_id":        "rc-shop",
		"expected_revision": 1,
	})

	const nWorkers = 4
	env := makeShopWorkerEnv(dbPath, dpBin, "Scout", modelURL, "m-race", true)
	startGate := make(chan struct{})
	var wg sync.WaitGroup
	codes := make([]int, nWorkers)
	stderrs := make([]string, nWorkers)
	for i := 0; i < nWorkers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startGate
			codes[idx], _, stderrs[idx] = runWorkerOnceWithEnv(ctx, workerBin, env)
		}(i)
	}
	close(startGate)
	wg.Wait()

	for i := 0; i < nWorkers; i++ {
		if codes[i] != 0 {
			t.Fatalf("racing worker %d failed: code=%d stderr=%s", i, codes[i], stderrs[i])
		}
	}

	recs := readFakeDPRecords(t, stateDir)
	if len(recs) != 1 || recs[0].BuyCount != 1 {
		t.Fatalf("racing workers executed shop more than once: %+v", recs)
	}
	waitPIDGone(t, recs[0].PID, 3*time.Second)
	if modelCalls.Load() != 1 {
		t.Fatalf("expected 1 model call across racing workers, got %d", modelCalls.Load())
	}
}

func TestWorkerMCPFenceBeforeSpendAndStopAfterReservation(t *testing.T) {
	dir, err := buildSessionBinaries()
	if err != nil {
		t.Fatal(err)
	}
	pawnBin := filepath.Join(dir, "pawn")
	workerBin := workerBinary(t)

	t.Run("pause_before_spend_fences_without_buy", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()

		dbPath := filepath.Join(t.TempDir(), "fence-pause.db")
		dpBin, stateDir := writeFakeDPExecutable(t, "pause_before_buy")
		modelURL, _ := startHermeticModelServer(t, "m-fence", "buy_bread")

		started := runCLICmd(t, ctx, pawnBin, dbPath, "session.start", object{
			"request_id":   "fp-start",
			"character_id": "Scout",
		})
		sid := started["session_id"].(string)
		runCLICmd(t, ctx, pawnBin, dbPath, "session.shop", object{
			"session_id":        sid,
			"request_id":        "fp-shop",
			"expected_revision": 1,
		})

		done := make(chan int, 1)
		go func() {
			code, _, _ := runWorkerOnceWithEnv(ctx, workerBin, makeShopWorkerEnv(dbPath, dpBin, "Scout", modelURL, "m-fence", true))
			done <- code
		}()

		// Wait until worker is right before beforeBuy (after 2nd look).
		waitFileExists(t, filepath.Join(stateDir, "before_buy.ready"), 15*time.Second)
		att := runCLICmd(t, ctx, pawnBin, dbPath, "session.attach", object{"session_id": sid})
		runCLICmd(t, ctx, pawnBin, dbPath, "session.pause", object{
			"session_id":        sid,
			"request_id":        "fp-pause",
			"expected_revision": att["revision"],
		})
		_ = os.WriteFile(filepath.Join(stateDir, "before_buy.go"), []byte("1"), 0o600)

		if code := <-done; code != 0 {
			t.Fatalf("worker --once exited %d", code)
		}

		recs := readFakeDPRecords(t, stateDir)
		if len(recs) != 1 || recs[0].BuyCount != 0 {
			t.Fatalf("fenced pause must send 0 buy commands: %+v", recs)
		}
		waitPIDGone(t, recs[0].PID, 3*time.Second)

		finalAtt := runCLICmd(t, ctx, pawnBin, dbPath, "session.attach", object{"session_id": sid})
		runObj := finalAtt["run"].(map[string]any)
		if finalAtt["status"] != "idle" || runObj["status"] != "blocked" || runObj["reason"] != "session_paused" {
			t.Fatalf("unexpected fenced pause final state: %#v", finalAtt)
		}
	})

	t.Run("manual_stop_after_purchase_pending_preserves_uncertainty", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()

		dbPath := filepath.Join(t.TempDir(), "stop-after-pending.db")
		dpBin, stateDir := writeFakeDPExecutable(t, "hold_during_buy")
		modelURL, _ := startHermeticModelServer(t, "m-stop", "buy_bread")

		started := runCLICmd(t, ctx, pawnBin, dbPath, "session.start", object{
			"request_id":   "sp-start",
			"character_id": "Scout",
		})
		sid := started["session_id"].(string)
		runCLICmd(t, ctx, pawnBin, dbPath, "session.shop", object{
			"session_id":        sid,
			"request_id":        "sp-shop",
			"expected_revision": 1,
		})

		done := make(chan int, 1)
		go func() {
			code, _, _ := runWorkerOnceWithEnv(ctx, workerBin, makeShopWorkerEnv(dbPath, dpBin, "Scout", modelURL, "m-stop", true))
			done <- code
		}()

		// Wait until buy bread has arrived at fake dp-play-mcp (meaning shop.purchase_pending ALREADY committed!).
		waitFileExists(t, filepath.Join(stateDir, "during_buy.ready"), 15*time.Second)
		att := runCLICmd(t, ctx, pawnBin, dbPath, "session.attach", object{"session_id": sid})
		if att["run"].(map[string]any)["status"] != "purchase_pending" {
			t.Fatalf("expected purchase_pending before stop: %#v", att)
		}

		stopped := runCLICmd(t, ctx, pawnBin, dbPath, "session.stop", object{
			"session_id":        sid,
			"request_id":        "sp-stop",
			"expected_revision": att["revision"],
		})
		if stopped["status"] != "stopped" || stopped["run"].(map[string]any)["status"] != "unknown" {
			t.Fatalf("manual stop after reservation MUST preserve uncertainty: %#v", stopped)
		}

		_ = os.WriteFile(filepath.Join(stateDir, "during_buy.go"), []byte("1"), 0o600)
		<-done

		recs := readFakeDPRecords(t, stateDir)
		if len(recs) != 1 {
			t.Fatalf("expected 1 dp record, got %+v", recs)
		}
		waitPIDGone(t, recs[0].PID, 3*time.Second)

		// Uncertainty MUST remain preserved and block new automatic spending in a new session!
		after := runCLICmd(t, ctx, pawnBin, dbPath, "session.attach", object{"session_id": sid})
		if after["run"].(map[string]any)["status"] != "unknown" {
			t.Fatalf("uncertainty was not preserved after worker exit: %#v", after)
		}
		s2 := runCLICmd(t, ctx, pawnBin, dbPath, "session.start", object{
			"request_id":   "sp-start-2",
			"character_id": "Scout",
		})
		code, out := runCLICmdRaw(t, ctx, pawnBin, dbPath, "session.shop", object{
			"session_id":        s2["session_id"],
			"request_id":        "sp-shop-2",
			"expected_revision": 1,
		})
		if code != 4 || !strings.Contains(out, `"conflict"`) {
			t.Fatalf("expected exit 4 conflict blocking new automatic spending after uncertainty, got code=%d out=%s", code, out)
		}
	})
}

func TestWorkerMCPAmbiguityRealCrashAndChildCleanup(t *testing.T) {
	dir, err := buildSessionBinaries()
	if err != nil {
		t.Fatal(err)
	}
	pawnBin := filepath.Join(dir, "pawn")
	workerBin := workerBinary(t)

	t.Run("ambiguous_receipt_records_unknown_and_blocks_retries", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()

		dbPath := filepath.Join(t.TempDir(), "ambig.db")
		dpBin, stateDir := writeFakeDPExecutable(t, "ambiguous_buy")
		modelURL, _ := startHermeticModelServer(t, "m-amb", "buy_bread")

		started := runCLICmd(t, ctx, pawnBin, dbPath, "session.start", object{"request_id": "am-s1", "character_id": "Scout"})
		sid := started["session_id"].(string)
		runCLICmd(t, ctx, pawnBin, dbPath, "session.shop", object{"session_id": sid, "request_id": "am-shop", "expected_revision": 1})

		env := makeShopWorkerEnv(dbPath, dpBin, "Scout", modelURL, "m-amb", true)
		code, _, stderr := runWorkerOnceWithEnv(ctx, workerBin, env)
		if code != 0 {
			t.Fatalf("worker --once failed: code=%d stderr=%s", code, stderr)
		}

		att := runCLICmd(t, ctx, pawnBin, dbPath, "session.attach", object{"session_id": sid})
		runObj := att["run"].(map[string]any)
		if att["status"] != "active" || runObj["status"] != "unknown" || runObj["state"].(map[string]any)["bread"] != float64(0) {
			t.Fatalf("unexpected ambiguous state: %#v", att)
		}

		// Restarting worker MUST NOT retry.
		code, _, stderr = runWorkerOnceWithEnv(ctx, workerBin, env)
		if code != 0 {
			t.Fatalf("worker --once retry check failed: code=%d stderr=%s", code, stderr)
		}
		recs := readFakeDPRecords(t, stateDir)
		if len(recs) != 1 || recs[0].BuyCount != 1 {
			t.Fatalf("worker retried after ambiguous outcome: %+v", recs)
		}
		waitPIDGone(t, recs[0].PID, 3*time.Second)
	})

	t.Run("sigkill_after_purchase_pending_no_auto_retry", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()

		dbPath := filepath.Join(t.TempDir(), "sigkill.db")
		dpBin, stateDir := writeFakeDPExecutable(t, "hold_during_buy")
		modelURL, _ := startHermeticModelServer(t, "m-kill", "buy_bread")

		started := runCLICmd(t, ctx, pawnBin, dbPath, "session.start", object{"request_id": "sk-s1", "character_id": "Scout"})
		sid := started["session_id"].(string)
		runCLICmd(t, ctx, pawnBin, dbPath, "session.shop", object{"session_id": sid, "request_id": "sk-shop", "expected_revision": 1})

		env := makeShopWorkerEnv(dbPath, dpBin, "Scout", modelURL, "m-kill", true)
		cmd := exec.Command(workerBin, "--once")
		cmd.Env = env
		if err := cmd.Start(); err != nil {
			t.Fatalf("start worker: %v", err)
		}

		waitFileExists(t, filepath.Join(stateDir, "during_buy.ready"), 15*time.Second)
		// Simulate abrupt worker crash via SIGKILL right after purchase_pending!
		if err := cmd.Process.Kill(); err != nil {
			t.Fatalf("kill worker: %v", err)
		}
		_ = cmd.Wait()
		// Release fake child so it exits cleanly on broken stdin pipe.
		_ = os.WriteFile(filepath.Join(stateDir, "during_buy.go"), []byte("1"), 0o600)

		recs := readFakeDPRecords(t, stateDir)
		if len(recs) != 1 {
			t.Fatalf("expected 1 child record, got %+v", recs)
		}
		waitPIDGone(t, recs[0].PID, 3*time.Second)

		// Unresolved purchase_pending is visible and reviewable.
		att := runCLICmd(t, ctx, pawnBin, dbPath, "session.attach", object{"session_id": sid})
		if att["status"] != "active" || att["run"].(map[string]any)["status"] != "purchase_pending" {
			t.Fatalf("expected visible unresolved purchase_pending: %#v", att)
		}

		// Restarted worker MUST NOT retry!
		code, _, stderr := runWorkerOnceWithEnv(ctx, workerBin, env)
		if code != 0 {
			t.Fatalf("restarted worker failed: code=%d stderr=%s", code, stderr)
		}
		if recsAfter := readFakeDPRecords(t, stateDir); len(recsAfter) != 1 {
			t.Fatalf("restarted worker retried crashed purchase_pending: %+v", recsAfter)
		}
	})

	t.Run("invalid_model_output_blocks_and_never_persists_raw_text", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()

		dbPath := filepath.Join(t.TempDir(), "raw-model.db")
		dpBin, stateDir := writeFakeDPExecutable(t, "success")
		modelURL, _ := startHermeticModelServer(t, "m-raw", "nonsense "+secretRawModelText)

		started := runCLICmd(t, ctx, pawnBin, dbPath, "session.start", object{"request_id": "rm-s1", "character_id": "Scout"})
		sid := started["session_id"].(string)
		runCLICmd(t, ctx, pawnBin, dbPath, "session.shop", object{"session_id": sid, "request_id": "rm-shop", "expected_revision": 1})

		code, _, stderr := runWorkerOnceWithEnv(ctx, workerBin, makeShopWorkerEnv(dbPath, dpBin, "Scout", modelURL, "m-raw", true))
		if code != 0 {
			t.Fatalf("worker --once failed: code=%d stderr=%s", code, stderr)
		}
		att := runCLICmd(t, ctx, pawnBin, dbPath, "session.attach", object{"session_id": sid})
		runObj := att["run"].(map[string]any)
		if att["status"] != "idle" || runObj["status"] != "blocked" || runObj["reason"] != "model_invalid_output" {
			t.Fatalf("expected blocked/model_invalid_output, got %#v", att)
		}
		recs := readFakeDPRecords(t, stateDir)
		if len(recs) != 1 || recs[0].BuyCount != 0 {
			t.Fatalf("expected 0 buys on invalid model output: %+v", recs)
		}
		waitPIDGone(t, recs[0].PID, 3*time.Second)
		for _, suffix := range []string{"", "-wal", "-shm"} {
			data, err := os.ReadFile(dbPath + suffix)
			if err != nil {
				continue
			}
			for _, forbidden := range []string{secretCharPass, secretRawGameText, secretRawModelText, dpBin, modelURL} {
				if bytes.Contains(data, []byte(forbidden)) {
					t.Fatalf("SQLite file %s%s persisted forbidden secret/raw text %q", dbPath, suffix, forbidden)
				}
			}
		}
	})

	t.Run("unresponsive_child_bounded_cleanup", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()

		dbPath := filepath.Join(t.TempDir(), "cleanup.db")
		dpBin, stateDir := writeFakeDPExecutable(t, "ignore_term")
		modelURL, _ := startHermeticModelServer(t, "m-clean", "buy_bread")

		started := runCLICmd(t, ctx, pawnBin, dbPath, "session.start", object{"request_id": "cl-s1", "character_id": "Scout"})
		sid := started["session_id"].(string)
		runCLICmd(t, ctx, pawnBin, dbPath, "session.shop", object{"session_id": sid, "request_id": "cl-shop", "expected_revision": 1})

		start := time.Now()
		code, _, stderr := runWorkerOnceWithEnv(ctx, workerBin, makeShopWorkerEnv(dbPath, dpBin, "Scout", modelURL, "m-clean", true))
		elapsed := time.Since(start)
		if code != 0 {
			t.Fatalf("worker --once failed: code=%d stderr=%s", code, stderr)
		}
		if elapsed > 20*time.Second {
			t.Fatalf("unresponsive child cleanup took too long: %v", elapsed)
		}

		recs := readFakeDPRecords(t, stateDir)
		if len(recs) != 1 || recs[0].BuyCount != 1 {
			t.Fatalf("unexpected child record: %+v", recs)
		}
		waitPIDGone(t, recs[0].PID, 3*time.Second)
	})
}

func runCLICmdRaw(t *testing.T, ctx context.Context, pawnBin, dbPath, op string, body object) (int, string) {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, pawnBin, op, "--json")
	cmd.Env = append(os.Environ(), "PAWN_DB="+dbPath)
	cmd.Stdin = bytes.NewReader(b)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errorAsExit(err, &exitErr) {
			code = exitErr.ExitCode()
		} else {
			t.Fatalf("exec %s: %v stderr=%s", op, err, stderr.String())
		}
	}
	return code, strings.TrimSpace(stdout.String())
}
