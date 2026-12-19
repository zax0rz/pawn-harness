package integration

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zax0rz/pawn-harness/internal/navworld"
)

func runObjectiveWorker(t *testing.T, ctx context.Context, workerBin, dbPath, worldPath string, extra ...string) {
	t.Helper()
	cmd := exec.CommandContext(ctx, workerBin, append([]string{"--once"}, extra...)...)
	cmd.Env = append(os.Environ(), "PAWN_DB="+dbPath, "PAWN_OBJECTIVE_WORLD="+worldPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pawn-worker %v: %v\n%s", extra, err, out)
	}
}

func TestObjectiveAcrossWorkerProcessesAndMCPAttach(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	dir := t.TempDir()
	pawnBin, mcpBin, workerBin := buildWorkerTestBinaries(t, ctx, dir)
	dbPath := filepath.Join(dir, "objectives.db")
	worldPath := filepath.Join(dir, "world.json")

	sess := runCLICmd(t, ctx, pawnBin, dbPath, "session.start", object{"request_id": "oc-s", "character_id": "walker"})
	sid := sess["session_id"].(string)
	started := runCLICmd(t, ctx, pawnBin, dbPath, "objective.start", object{
		"session_id": sid, "request_id": "oc-o", "expected_session_revision": 1,
		"legs": []object{
			{"label": "Clock Tower", "target": object{"room_id": navworld.ClockTowerID, "room_name": navworld.ClockTowerName}},
			{"label": "Fish Market", "target": object{"room_id": navworld.FishMarketID, "room_name": navworld.FishMarketName}},
			{"label": "Cottage", "target": object{"room_id": navworld.HomeID, "room_name": navworld.HomeName}},
		},
		"budget": object{"max_steps": 200, "max_commands": 200},
	})
	objID := started["objective_id"].(string)
	if started["status"] != "active" || started["session_status"] != "active" {
		t.Fatalf("unexpected start: %v", started)
	}

	// Invalid flag usage exits 2 before touching anything.
	bad := exec.CommandContext(ctx, workerBin, "--once", "--objective-steps", "0")
	bad.Env = append(os.Environ(), "PAWN_DB="+dbPath, "PAWN_OBJECTIVE_WORLD="+worldPath)
	if err := bad.Run(); err == nil || bad.ProcessState.ExitCode() != 2 {
		t.Fatalf("--objective-steps 0 should exit 2, got %v", err)
	}

	// First worker stops partway.
	runObjectiveWorker(t, ctx, workerBin, dbPath, worldPath, "--objective-steps", "3")
	mid := runCLICmd(t, ctx, pawnBin, dbPath, "objective.attach", object{"objective_id": objID})
	used := mid["used"].(map[string]any)
	if mid["status"] != "active" || used["steps"].(float64) != 3 {
		t.Fatalf("expected partway objective after 3 steps, got status=%v used=%v", mid["status"], used)
	}
	if mid["current_leg"].(float64) >= 3 {
		t.Fatalf("objective should not be done after 3 steps: %v", mid)
	}

	// New worker processes continue until the objective completes.
	for i := 0; i < 40; i++ {
		cur := runCLICmd(t, ctx, pawnBin, dbPath, "objective.attach", object{"objective_id": objID})
		if cur["status"] == "completed" {
			break
		}
		runObjectiveWorker(t, ctx, workerBin, dbPath, worldPath, "--objective-steps", "5")
	}

	// A separate MCP client process attaches to the same objective.
	mcpSess, call := connectMCPClient(t, ctx, mcpBin, dbPath)
	defer func() { _ = mcpSess.Close() }()
	got := call("objective.attach", object{"objective_id": objID})
	if got["objective_id"] != objID || got["status"] != "completed" || got["session_status"] != "idle" {
		t.Fatalf("mcp attach: %v", got)
	}

	world, err := navworld.Open(worldPath, navworld.Town())
	if err != nil {
		t.Fatalf("open world: %v", err)
	}
	obsBySeq := map[uint64]string{}
	for _, o := range world.Observations() {
		obsBySeq[o.Seq] = o.RoomID
	}
	wantRooms := []string{navworld.ClockTowerID, navworld.FishMarketID, navworld.HomeID}
	legs := got["legs"].([]any)
	if len(legs) != 3 {
		t.Fatalf("legs = %v", legs)
	}
	var lastSeq float64
	for i, l := range legs {
		ev, ok := l.(map[string]any)["evidence"].(map[string]any)
		if !ok {
			t.Fatalf("leg %d has no evidence: %v", i, l)
		}
		seq := ev["observation_seq"].(float64)
		if seq <= lastSeq {
			t.Fatalf("leg %d evidence seq %v not after %v", i, seq, lastSeq)
		}
		lastSeq = seq
		if ev["room_id"] != wantRooms[i] || obsBySeq[uint64(seq)] != wantRooms[i] {
			t.Fatalf("leg %d evidence %v not backed by world observation (world saw %q)", i, ev, obsBySeq[uint64(seq)])
		}
	}

	// No command repeated at the same step boundary: every sent command moved the
	// character, so the number of commands equals the number of observed room changes.
	obs := world.Observations()
	changes := 0
	for i := 1; i < len(obs); i++ {
		if obs[i].Seq <= obs[i-1].Seq {
			t.Fatalf("world observation seq not strictly increasing: %v", obs)
		}
		if obs[i].RoomID != obs[i-1].RoomID {
			changes++
		}
	}
	cmds := world.Commands()
	if len(cmds) != changes {
		t.Fatalf("commands=%d room changes=%d; a duplicate or lost command at a step boundary\ncommands=%v", len(cmds), changes, strings.Join(cmds, ","))
	}
	if used := got["used"].(map[string]any); int(used["commands"].(float64)) != len(cmds) {
		t.Fatalf("ledger commands %v != world commands %d", used["commands"], len(cmds))
	}
}
