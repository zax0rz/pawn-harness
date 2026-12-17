package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestTwoClientDurableSession exercises one local durable session across separate
// CLI and MCP stdio processes sharing a private SQLite store, including client
// disconnect/reconnect, pause/resume/stop, sequential independent runs, and
// identical CLI/MCP structured responses.
func TestTwoClientDurableSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()

	dir := t.TempDir()
	t.Setenv("PAWN_DB", filepath.Join(dir, "sessions.db"))
	for _, name := range []string{"pawn", "pawn-mcp"} {
		cmd := exec.CommandContext(ctx, "go", "build", "-o", filepath.Join(dir, name), "../cmd/"+name)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", name, err, out)
		}
	}

	decode := func(b []byte) object {
		t.Helper()
		var got object
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatalf("invalid JSON %q: %v", b, err)
		}
		return got
	}
	cliOK := func(name string, input object) object {
		t.Helper()
		b, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, filepath.Join(dir, "pawn"), name, "--json")
		cmd.Stdin = bytes.NewReader(b)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("cli %s: %v %s %s", name, err, stderr.String(), out)
		}
		return decode(out)
	}
	cliErr := func(name string, input object, wantExit int) object {
		t.Helper()
		b, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, filepath.Join(dir, "pawn"), name, "--json")
		cmd.Stdin = bytes.NewReader(b)
		out, err := cmd.Output()
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != wantExit {
			t.Fatalf("cli %s: got err=%v out=%s, want exit %d", name, err, out, wantExit)
		}
		return decode(out)
	}

	connectMCP := func() (*mcp.ClientSession, func(string, object) object, func(string, object) *mcp.CallToolResult) {
		t.Helper()
		client := mcp.NewClient(&mcp.Implementation{Name: "session-integration", Version: "1"}, nil)
		sess, err := client.Connect(ctx, &mcp.CommandTransport{Command: exec.CommandContext(ctx, filepath.Join(dir, "pawn-mcp"))}, nil)
		if err != nil {
			t.Fatalf("mcp connect: %v", err)
		}
		callOK := func(name string, args object) object {
			t.Helper()
			res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
			if err != nil {
				t.Fatalf("mcp %s: %v", name, err)
			}
			if res.IsError {
				t.Fatalf("mcp %s unexpected error: %+v", name, res.Content)
			}
			b, err := json.Marshal(res.StructuredContent)
			if err != nil {
				t.Fatalf("marshal structured content: %v", err)
			}
			return decode(b)
		}
		callRaw := func(name string, args object) *mcp.CallToolResult {
			t.Helper()
			res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
			if err != nil {
				t.Fatalf("mcp %s: %v", name, err)
			}
			return res
		}
		return sess, callOK, callRaw
	}

	same := func(a, b object) {
		t.Helper()
		if a == nil || !reflect.DeepEqual(a, b) {
			t.Fatalf("CLI and MCP responses differ:\nCLI: %#v\nMCP: %#v", a, b)
		}
	}

	// Client 1 (MCP) verifies additive sessions.v1 matches CLI.
	mcp1, call1, raw1 := connectMCP()
	same(cliOK("capabilities", object{}), call1("capabilities", object{}))

	// Client 2 (CLI) starts a session; Client 1 (MCP) attaches and sees exact same snapshot.
	started := cliOK("session.start", object{"request_id": "it-s1", "character_id": "scout"})
	sid := started["session_id"].(string)
	same(started, call1("session.attach", object{"session_id": sid}))

	// Client 1 (MCP) assigns Run 1 to the session.
	run1 := call1("assign", object{
		"request_id":                "it-a1",
		"character_id":              "scout",
		"objective":                 "buy bread",
		"session_id":                sid,
		"expected_session_revision": 1,
	})
	run1ID := run1["run_id"].(string)
	if run1ID == sid {
		t.Fatalf("session_id and run_id must be distinct")
	}

	// Close MCP client 1 completely! Session MUST stay active in SQLite.
	if err := mcp1.Close(); err != nil {
		t.Fatalf("close mcp1: %v", err)
	}

	// Reconnect a brand new MCP client 2 process and verify active session survived disconnect.
	mcp2, call2, raw2 := connectMCP()
	defer mcp2.Close()

	attachedActive := cliOK("session.attach", object{"session_id": sid})
	same(attachedActive, call2("session.attach", object{"session_id": sid}))
	if attachedActive["status"] != "active" || attachedActive["run_id"] != run1ID {
		t.Fatalf("session did not remain active across client disconnect: %v", attachedActive)
	}

	// CLI pauses session; MCP intervene is rejected (no standalone bypass of pause!).
	paused := cliOK("session.pause", object{"session_id": sid, "request_id": "it-p1", "expected_revision": attachedActive["revision"]})
	if paused["status"] != "paused" {
		t.Fatalf("expected paused, got %v", paused)
	}
	if res := raw2("intervene", object{"run_id": run1ID, "request_id": "it-bypass-pause", "expected_revision": 1, "gold": 5}); !res.IsError {
		t.Fatalf("expected MCP intervene to fail while session paused")
	}

	// MCP resumes session (no new commands), then CLI intervenes to complete Run 1 -> session returns to idle.
	resumed := call2("session.resume", object{"session_id": sid, "request_id": "it-r1", "expected_revision": paused["revision"]})
	if resumed["status"] != "active" || resumed["run"].(object)["commands"] != float64(0) {
		t.Fatalf("resume must not issue commands: %v", resumed)
	}
	done1 := cliOK("intervene", object{"run_id": run1ID, "request_id": "it-i1", "expected_revision": 1, "gold": 5})
	if done1["status"] != "succeeded" || done1["commands"] != float64(1) {
		t.Fatalf("expected run1 succeeded, got %v", done1)
	}
	idleSnap := call2("session.attach", object{"session_id": sid})
	same(idleSnap, cliOK("session.attach", object{"session_id": sid}))
	if idleSnap["status"] != "idle" || idleSnap["run_id"] != run1ID {
		t.Fatalf("expected idle session retaining last run1: %v", idleSnap)
	}

	// CLI assigns a second independent fixture run (Run 2) to the same session.
	run2 := cliOK("assign", object{
		"request_id":                "it-a2",
		"character_id":              "scout",
		"objective":                 "buy bread",
		"session_id":                sid,
		"expected_session_revision": idleSnap["revision"],
	})
	run2ID := run2["run_id"].(string)
	if run2ID == run1ID || run2["state"].(object)["bread"] != float64(0) || run2["state"].(object)["gold_known"] != false {
		t.Fatalf("expected fresh independent run2 without carryover: %v", run2)
	}

	// MCP stops the active session -> cancels pending Run 2.
	active2 := call2("session.attach", object{"session_id": sid})
	stopped := call2("session.stop", object{"session_id": sid, "request_id": "it-stop", "expected_revision": active2["revision"]})
	same(stopped, cliOK("session.attach", object{"session_id": sid}))
	if stopped["status"] != "stopped" || stopped["run"].(object)["status"] != "cancelled" {
		t.Fatalf("expected stopped session with cancelled run2: %v", stopped)
	}

	// CLI verify standalone bypass on cancelled Run 2 fails with exit 4 conflict.
	cliErr("intervene", object{"run_id": run2ID, "request_id": "it-bypass-stop", "expected_revision": stopped["run"].(object)["revision"], "gold": 5}, 4)

	// CLI and MCP session.list and session.events match identically, including stopped session and both runs.
	same(cliOK("session.list", object{}), call2("session.list", object{}))
	evs := call2("session.events", object{"session_id": sid, "after": 0})
	same(evs, cliOK("session.events", object{"session_id": sid, "after": 0}))

	eventsSlice := evs["events"].([]any)
	seenRun1, seenRun2 := false, false
	for i, item := range eventsSlice {
		m := item.(object)
		if m["seq"] != float64(i+1) {
			t.Fatalf("event[%d] seq=%v want %d", i, m["seq"], i+1)
		}
		if m["run_id"] == run1ID {
			seenRun1 = true
		}
		if m["run_id"] == run2ID {
			seenRun2 = true
		}
	}
	if !seenRun1 || !seenRun2 {
		t.Fatalf("session.events must preserve references to both runs: run1=%v run2=%v", seenRun1, seenRun2)
	}

	// Future cursor rejected on both CLI (exit 2) and MCP (IsError).
	futureAfter := evs["next_cursor"].(float64) + 1
	cliErr("session.events", object{"session_id": sid, "after": futureAfter}, 2)
	if res := raw2("session.events", object{"session_id": sid, "after": futureAfter}); !res.IsError {
		t.Fatalf("expected MCP session.events future cursor error")
	}

	// Unused raw1 helper check (keep compiler clean).
	_ = raw1
}
