package integration

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"
)

// Two independent clients can observe the same revision. At most one
// observation may advance it, even when both processes start together.
func TestConcurrentSupervisors(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PAWN_DB", filepath.Join(dir, "shared.db"))
	bin := filepath.Join(dir, "pawn")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "../cmd/pawn").CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	run := func(op string, req object) *exec.Cmd {
		b, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		c := exec.CommandContext(t.Context(), bin, op, "--json")
		c.Stdin = bytes.NewReader(b)
		return c
	}
	read := func(op string, req object) object {
		b, err := run(op, req).Output()
		if err != nil {
			t.Fatalf("%s: %v %s", op, err, b)
		}
		var got object
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	state := read("assign", object{"request_id": "start", "character_id": "runner", "objective": "buy bread"})
	var cmds []*exec.Cmd
	for i := 0; i < 6; i++ {
		cmd := run("intervene", object{"request_id": fmt.Sprintf("client-%d", i), "expected_revision": state["revision"], "run_id": state["run_id"], "gold": 2})
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds = append(cmds, cmd)
	}
	winners := 0
	for _, cmd := range cmds {
		err := cmd.Wait()
		if err == nil {
			winners++
			continue
		}
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 4 {
			t.Errorf("expected conflict, got %v", err)
		}
	}
	review := read("review", object{"run_id": state["run_id"]})
	sends := 0
	for _, item := range review["events"].([]any) {
		if item.(object)["type"] == "command.sent" {
			sends++
		}
	}
	if winners != 1 || sends != 1 {
		t.Fatalf("got %d successful processes, %d sends", winners, sends)
	}
}
