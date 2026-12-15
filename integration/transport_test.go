// Package integration exercises both public transports against one private store.
package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type object = map[string]any

func TestSharedRun(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	dir := t.TempDir()
	t.Setenv("PAWN_DB", filepath.Join(dir, "test.db"))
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
			t.Fatalf("invalid output %q: %v", b, err)
		}
		return got
	}
	cli := func(name string, input object) object {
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
			t.Fatalf("%s: %v %s %s", name, err, stderr.String(), out)
		}
		return decode(out)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "transport-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: exec.CommandContext(ctx, filepath.Join(dir, "pawn-mcp"))}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	call := func(name string, args object) object {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		if result.IsError {
			t.Fatalf("%s: %+v", name, result.Content)
		}
		b, err := json.Marshal(result.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		return decode(b)
	}
	same := func(a, b object) {
		t.Helper()
		if a == nil || !reflect.DeepEqual(a, b) {
			t.Fatalf("responses differ: %#v vs %#v", a, b)
		}
	}
	same(cli("capabilities", object{}), call("capabilities", object{}))
	assignment := object{"request_id": "assign-01", "character_id": "scout", "objective": "buy bread", "max_decisions": 3}
	blocked := cli("assign", assignment)
	if blocked["status"] != "blocked" || blocked["commands"] != float64(0) {
		t.Fatalf("expected a hold: %v", blocked)
	}
	id, ok := blocked["run_id"].(string)
	if !ok || id == "" {
		t.Fatal("missing run_id")
	}
	query := object{"run_id": id}
	same(blocked, call("observe", query))
	update := object{"run_id": id, "request_id": "fund-01", "expected_revision": blocked["revision"], "gold": 5}
	done := call("intervene", update)
	if done["status"] != "succeeded" || done["commands"] != float64(1) {
		t.Fatalf("expected one purchase: %v", done)
	}
	same(done, cli("observe", query))
	before := cli("review", query)
	same(blocked, call("assign", assignment))
	same(done, cli("intervene", update))
	same(before, call("review", query))
	cursor := object{"run_id": id, "after": 0}
	events := call("events", cursor)
	same(events, cli("events", cursor))
	b, err := json.Marshal(events)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"run.blocked", "run.completed"} {
		if !bytes.Contains(b, []byte(kind)) {
			t.Errorf("missing %s in %s", kind, b)
		}
	}

	// An exhausted cursor returns an empty array, including over the SDK schema.
	page := call("events", object{"run_id": id, "after": 0, "limit": 1})
	if page["has_more"] != true || len(page["events"].([]any)) != 1 {
		t.Fatalf("bad first page: %v", page)
	}
	end := object{"run_id": id, "after": events["next_cursor"]}
	empty := call("events", end)
	same(empty, cli("events", end))
	if !reflect.DeepEqual(empty["events"], []any{}) || empty["has_more"] != false {
		t.Fatalf("bad end page: %v", empty)
	}

	// A real zero is a known balance. A missing value must not spend a decision.
	assignment["request_id"] = "assign-02"
	second := call("assign", assignment)
	id2 := second["run_id"]
	zero := object{"request_id": "zero", "run_id": id2, "expected_revision": second["revision"]}
	bad, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "intervene", Arguments: zero})
	if err == nil && !bad.IsError {
		t.Fatal("missing gold accepted")
	}
	same(second, cli("observe", object{"run_id": id2}))
	zero["gold"] = 0
	short := call("intervene", zero)
	if short["reason"] != "insufficient_gold" || short["commands"] != float64(0) || short["state"].(map[string]any)["gold"] != float64(0) {
		t.Fatalf("zero not preserved: %v", short)
	}
}
