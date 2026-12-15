package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/cli"
	"github.com/zax0rz/pawn-harness/internal/harness"
)

func runCLI(t *testing.T, svc *harness.Service, args []string, stdin string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := cli.Run(context.Background(), svc, args, strings.NewReader(stdin), &stdout, &stderr)

	// Guarantee stdout is always exactly one valid JSON line.
	lines := strings.Split(strings.TrimRight(stdout.String(), "\n"), "\n")
	if len(lines) != 1 || !json.Valid([]byte(lines[0])) {
		t.Fatalf("stdout must be a single valid JSON object, got %q", stdout.String())
	}
	return code, lines[0], stderr.String()
}

func TestCLILifecycleAndExitCodes(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "cli.db")
	svc := harness.NewService(dbPath)
	defer func() { _ = svc.Close() }()

	// capabilities {} -> exit 0
	code, out, stderr := runCLI(t, svc, []string{"capabilities", "--json"}, `{}`)
	if code != 0 || stderr != "" {
		t.Fatalf("capabilities code=%d stderr=%q out=%s", code, stderr, out)
	}
	var caps harness.CapabilitiesResult
	if err := json.Unmarshal([]byte(out), &caps); err != nil {
		t.Fatalf("unmarshal capabilities: %v", err)
	}
	if caps.Fixture != harness.FixtureName {
		t.Fatalf("fixture = %q", caps.Fixture)
	}

	// assign -> exit 0, blocked
	code, out, _ = runCLI(t, svc, []string{"assign", "--json"}, `{"request_id":"a1","character_id":"scout","objective":"buy bread","max_decisions":3}`)
	if code != 0 {
		t.Fatalf("assign code=%d out=%s", code, out)
	}
	var assigned harness.RunState
	if err := json.Unmarshal([]byte(out), &assigned); err != nil {
		t.Fatalf("unmarshal assign: %v", err)
	}
	if assigned.Revision != 1 || assigned.Status != harness.StatusBlocked || assigned.Commands != 0 {
		t.Fatalf("unexpected assigned state: %+v", assigned)
	}

	// observe -> identical JSON object
	code, out, _ = runCLI(t, svc, []string{"observe", "--json"}, `{"run_id":"`+assigned.RunID+`"}`)
	if code != 0 {
		t.Fatalf("observe code=%d out=%s", code, out)
	}
	var observed harness.RunState
	if err := json.Unmarshal([]byte(out), &observed); err != nil {
		t.Fatalf("unmarshal observe: %v", err)
	}
	if observed.RunID != assigned.RunID || observed.Revision != assigned.Revision || observed.Status != assigned.Status {
		t.Fatalf("observe mismatch: %+v vs %+v", observed, assigned)
	}

	// intervene missing gold -> exit 2 (invalid)
	code, out, stderr = runCLI(t, svc, []string{"intervene", "--json"}, `{"run_id":"`+assigned.RunID+`","request_id":"a2-miss","expected_revision":1}`)
	if code != 2 || stderr == "" {
		t.Fatalf("missing gold code=%d stderr=%q out=%s", code, stderr, out)
	}

	// intervene gold=0 -> exit 0, blocked
	code, out, _ = runCLI(t, svc, []string{"intervene", "--json"}, `{"run_id":"`+assigned.RunID+`","request_id":"a2-zero","expected_revision":1,"gold":0}`)
	if code != 0 {
		t.Fatalf("intervene gold=0 code=%d out=%s", code, out)
	}

	// intervene gold=5 -> exit 0, succeeded
	code, out, _ = runCLI(t, svc, []string{"intervene", "--json"}, `{"run_id":"`+assigned.RunID+`","request_id":"a3-five","expected_revision":2,"gold":5}`)
	if code != 0 {
		t.Fatalf("intervene gold=5 code=%d out=%s", code, out)
	}
	var done harness.RunState
	if err := json.Unmarshal([]byte(out), &done); err != nil {
		t.Fatalf("unmarshal done: %v", err)
	}
	if done.Status != harness.StatusSucceeded || done.Commands != 1 || done.State.Bread != 1 {
		t.Fatalf("unexpected done state: %+v", done)
	}

	// review -> exit 0
	code, out, _ = runCLI(t, svc, []string{"review", "--json"}, `{"run_id":"`+assigned.RunID+`"}`)
	if code != 0 {
		t.Fatalf("review code=%d out=%s", code, out)
	}

	// events -> exit 0, contains run.completed
	code, out, _ = runCLI(t, svc, []string{"events", "--json"}, `{"run_id":"`+assigned.RunID+`","after":0}`)
	if code != 0 || !strings.Contains(out, `"run.completed"`) {
		t.Fatalf("events code=%d out=%s", code, out)
	}
}

func TestCLIErrorExitMappingAndInputValidation(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "cli-err.db")
	svc := harness.NewService(dbPath)
	defer func() { _ = svc.Close() }()

	// Exit 2: invalid CLI usage & bad JSON forms
	cases := []struct {
		name  string
		args  []string
		stdin string
	}{
		{"missing_op", []string{"--json"}, `{}`},
		{"missing_json_flag", []string{"capabilities"}, `{}`},
		{"unknown_flag", []string{"capabilities", "--json", "--bogus"}, `{}`},
		{"unknown_op", []string{"nope", "--json"}, `{}`},
		{"trailing_json", []string{"capabilities", "--json"}, `{}{}`},
		{"array_input", []string{"capabilities", "--json"}, `[]`},
		{"null_input", []string{"capabilities", "--json"}, `null`},
		{"unknown_field", []string{"capabilities", "--json"}, `{"extra":1}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, out, _ := runCLI(t, svc, tc.args, tc.stdin)
			if code != 2 {
				t.Fatalf("code=%d, want 2; out=%s", code, out)
			}
			var env harness.ErrorEnvelope
			if err := json.Unmarshal([]byte(out), &env); err != nil || env.Error == nil || env.Error.Code != harness.CodeInvalid {
				t.Fatalf("unexpected error envelope: %s", out)
			}
		})
	}

	// Exit 3: denied objective
	code, out, _ := runCLI(t, svc, []string{"assign", "--json"}, `{"request_id":"d1","character_id":"scout","objective":"drop table runs"}`)
	if code != 3 || !strings.Contains(out, `"denied"`) {
		t.Fatalf("expected exit 3 denied, got code=%d out=%s", code, out)
	}

	// Exit 4: conflict (conflicting request_id reuse)
	code, _, _ = runCLI(t, svc, []string{"assign", "--json"}, `{"request_id":"c1","character_id":"scout","objective":"buy bread"}`)
	if code != 0 {
		t.Fatalf("seed assign failed with %d", code)
	}
	code, out, _ = runCLI(t, svc, []string{"assign", "--json"}, `{"request_id":"c1","character_id":"other","objective":"buy bread"}`)
	if code != 4 || !strings.Contains(out, `"conflict"`) {
		t.Fatalf("expected exit 4 conflict, got code=%d out=%s", code, out)
	}

	// Exit 5: unavailable storage without leaking path or SQL internals
	dirPath := t.TempDir()
	badSvc := harness.NewService(dirPath)
	defer func() { _ = badSvc.Close() }()
	code, out, stderr := runCLI(t, badSvc, []string{"assign", "--json"}, `{"request_id":"u1","character_id":"scout","objective":"buy bread"}`)
	if code != 5 || !strings.Contains(out, `"unavailable"`) {
		t.Fatalf("expected exit 5 unavailable, got code=%d out=%s", code, out)
	}
	if strings.Contains(out, dirPath) || strings.Contains(stderr, dirPath) || strings.Contains(strings.ToLower(out), "sqlite") {
		t.Fatalf("leaked internal storage details: out=%s stderr=%s", out, stderr)
	}
}
