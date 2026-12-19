package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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

func TestCLIModelPolicyAndRejectsModelURLArgs(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"pawn-0.9r","choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"buy_bread"}}]}`))
	}))
	defer ts.Close()

	dbPath := filepath.Join(t.TempDir(), "cli-model.db")
	svc := harness.NewService(dbPath)
	defer func() { _ = svc.Close() }()

	// Client MUST NOT be allowed to pass model_url or model_id in assign JSON.
	code, out, _ := runCLI(t, svc, []string{"assign", "--json"}, `{"request_id":"bad-url","character_id":"scout","objective":"buy bread","policy":"model","model_url":"http://127.0.0.1:8080/v1/chat/completions"}`)
	if code != 2 || !strings.Contains(out, `"invalid"`) {
		t.Fatalf("expected exit 2 rejecting model_url arg, got code=%d out=%s", code, out)
	}

	// Invalid policy name -> exit 2.
	code, out, _ = runCLI(t, svc, []string{"assign", "--json"}, `{"request_id":"bad-pol","character_id":"scout","objective":"buy bread","policy":"other"}`)
	if code != 2 || !strings.Contains(out, `"invalid"`) {
		t.Fatalf("expected exit 2 rejecting invalid policy, got code=%d out=%s", code, out)
	}

	// Unconfigured model env -> exit 5 unavailable.
	t.Setenv("PAWN_MODEL_URL", "")
	t.Setenv("PAWN_MODEL_ID", "")
	code, out, _ = runCLI(t, svc, []string{"assign", "--json"}, `{"request_id":"unconf","character_id":"scout","objective":"buy bread","policy":"model"}`)
	if code != 5 || !strings.Contains(out, `"unavailable"`) {
		t.Fatalf("expected exit 5 when model unconfigured, got code=%d out=%s", code, out)
	}

	// Configured via operator env -> full assign + intervene + review works cleanly without leaking URL.
	t.Setenv("PAWN_MODEL_URL", ts.URL+"/v1/chat/completions")
	t.Setenv("PAWN_MODEL_ID", "pawn-0.9r")

	code, out, _ = runCLI(t, svc, []string{"capabilities", "--json"}, `{}`)
	if code != 0 || !strings.Contains(out, `"configured":true`) || strings.Contains(out, "127.0.0.1") {
		t.Fatalf("unexpected capabilities output: code=%d out=%s", code, out)
	}

	code, out, _ = runCLI(t, svc, []string{"assign", "--json"}, `{"request_id":"cm1","character_id":"scout","objective":"buy bread","policy":"model"}`)
	if code != 0 {
		t.Fatalf("model assign failed: code=%d out=%s", code, out)
	}
	var assigned harness.RunState
	if err := json.Unmarshal([]byte(out), &assigned); err != nil {
		t.Fatalf("unmarshal assign: %v", err)
	}
	if assigned.Policy != harness.PolicyModel || assigned.ModelID != "pawn-0.9r" || assigned.Status != harness.StatusBlocked || assigned.Reason != harness.ReasonUnknownGold {
		t.Fatalf("unexpected model assign state: %+v", assigned)
	}

	code, out, _ = runCLI(t, svc, []string{"intervene", "--json"}, `{"run_id":"`+assigned.RunID+`","request_id":"cm2","expected_revision":1,"gold":5}`)
	if code != 0 {
		t.Fatalf("model intervene failed: code=%d out=%s", code, out)
	}
	var done harness.RunState
	if err := json.Unmarshal([]byte(out), &done); err != nil {
		t.Fatalf("unmarshal intervene: %v", err)
	}
	if done.Status != harness.StatusSucceeded || done.Commands != 1 || done.State.Bread != 1 {
		t.Fatalf("unexpected model done state: %+v", done)
	}

	code, out, _ = runCLI(t, svc, []string{"review", "--json"}, `{"run_id":"`+assigned.RunID+`"}`)
	if code != 0 || !strings.Contains(out, `"model.attempt"`) || strings.Contains(out, "127.0.0.1") {
		t.Fatalf("unexpected model review output: code=%d out=%s", code, out)
	}
}

func TestCLISessionLifecycleAndExitCodes(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "cli-sessions.db")
	svc := harness.NewService(dbPath)
	defer func() { _ = svc.Close() }()

	// capabilities advertises sessions.v1
	code, out, _ := runCLI(t, svc, []string{"capabilities", "--json"}, `{}`)
	if code != 0 || !strings.Contains(out, `"sessions.v1"`) {
		t.Fatalf("capabilities missing sessions.v1: code=%d out=%s", code, out)
	}

	// session.start -> idle
	code, out, _ = runCLI(t, svc, []string{"session.start", "--json"}, `{"request_id":"cs-1","character_id":"scout"}`)
	if code != 0 {
		t.Fatalf("session.start code=%d out=%s", code, out)
	}
	var started harness.SessionSnapshot
	if err := json.Unmarshal([]byte(out), &started); err != nil {
		t.Fatalf("unmarshal start: %v", err)
	}
	if started.Status != harness.SessionStatusIdle || started.Revision != 1 || started.Cursor != 1 {
		t.Fatalf("unexpected start snapshot: %+v", started)
	}

	// session-bound assign with model policy -> exit 3 denied
	code, out, _ = runCLI(t, svc, []string{"assign", "--json"}, `{"request_id":"cs-bad-pol","character_id":"scout","objective":"buy bread","policy":"model","session_id":"`+started.SessionID+`","expected_session_revision":1}`)
	if code != 3 || !strings.Contains(out, `"denied"`) {
		t.Fatalf("expected exit 3 denied for session model policy, got code=%d out=%s", code, out)
	}

	// session-bound assign -> RunState
	code, out, _ = runCLI(t, svc, []string{"assign", "--json"}, `{"request_id":"cs-a1","character_id":"scout","objective":"buy bread","session_id":"`+started.SessionID+`","expected_session_revision":1}`)
	if code != 0 {
		t.Fatalf("session assign code=%d out=%s", code, out)
	}
	var run1 harness.RunState
	if err := json.Unmarshal([]byte(out), &run1); err != nil {
		t.Fatalf("unmarshal assign: %v", err)
	}

	// session.pause -> paused
	code, out, _ = runCLI(t, svc, []string{"session.pause", "--json"}, `{"session_id":"`+started.SessionID+`","request_id":"cs-p1","expected_revision":2}`)
	if code != 0 {
		t.Fatalf("session.pause code=%d out=%s", code, out)
	}

	// intervene while paused -> exit 4 conflict
	code, out, _ = runCLI(t, svc, []string{"intervene", "--json"}, `{"run_id":"`+run1.RunID+`","request_id":"cs-i-paused","expected_revision":1,"gold":5}`)
	if code != 4 || !strings.Contains(out, `"conflict"`) {
		t.Fatalf("expected exit 4 conflict on paused intervene, got code=%d out=%s", code, out)
	}

	// session.resume -> active
	code, out, _ = runCLI(t, svc, []string{"session.resume", "--json"}, `{"session_id":"`+started.SessionID+`","request_id":"cs-r1","expected_revision":3}`)
	if code != 0 {
		t.Fatalf("session.resume code=%d out=%s", code, out)
	}

	// intervene -> succeeded, session returns to idle
	code, out, _ = runCLI(t, svc, []string{"intervene", "--json"}, `{"run_id":"`+run1.RunID+`","request_id":"cs-i1","expected_revision":1,"gold":5}`)
	if code != 0 {
		t.Fatalf("intervene code=%d out=%s", code, out)
	}

	// session.attach -> idle with last run
	code, out, _ = runCLI(t, svc, []string{"session.attach", "--json"}, `{"session_id":"`+started.SessionID+`"}`)
	if code != 0 {
		t.Fatalf("session.attach code=%d out=%s", code, out)
	}
	var attached harness.SessionSnapshot
	if err := json.Unmarshal([]byte(out), &attached); err != nil {
		t.Fatalf("unmarshal attach: %v", err)
	}
	if attached.Status != harness.SessionStatusIdle || attached.RunID != run1.RunID || attached.Run == nil || attached.Run.Status != harness.StatusSucceeded {
		t.Fatalf("unexpected attached snapshot: %+v", attached)
	}

	// session.stop -> stopped
	code, out, _ = runCLI(t, svc, []string{"session.stop", "--json"}, `{"session_id":"`+started.SessionID+`","request_id":"cs-stop","expected_revision":5}`)
	if code != 0 {
		t.Fatalf("session.stop code=%d out=%s", code, out)
	}

	// session.list {} -> includes stopped
	code, out, _ = runCLI(t, svc, []string{"session.list", "--json"}, `{}`)
	if code != 0 {
		t.Fatalf("session.list code=%d out=%s", code, out)
	}
	var listed harness.SessionListResult
	if err := json.Unmarshal([]byte(out), &listed); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if len(listed.Sessions) != 1 || listed.Sessions[0].Status != harness.SessionStatusStopped {
		t.Fatalf("unexpected list result: %+v", listed)
	}

	// session.events -> future cursor exit 2 invalid
	code, out, _ = runCLI(t, svc, []string{"session.events", "--json"}, `{"session_id":"`+started.SessionID+`","after":999}`)
	if code != 2 || !strings.Contains(out, `"invalid"`) {
		t.Fatalf("expected exit 2 for future cursor, got code=%d out=%s", code, out)
	}

	// session.events after=0 -> exit 0
	code, out, _ = runCLI(t, svc, []string{"session.events", "--json"}, `{"session_id":"`+started.SessionID+`","after":0}`)
	if code != 0 || !strings.Contains(out, `"session.started"`) || !strings.Contains(out, `"session.stopped"`) {
		t.Fatalf("unexpected session.events: code=%d out=%s", code, out)
	}
}

func TestCLIBackgroundCapabilitiesAndAssignContract(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "cli-bg.db")
	svc := harness.NewService(dbPath)
	defer func() { _ = svc.Close() }()

	// capabilities advertises background.v1 additively.
	code, out, _ := runCLI(t, svc, []string{"capabilities", "--json"}, `{}`)
	if code != 0 || !strings.Contains(out, `"background.v1"`) {
		t.Fatalf("capabilities missing background.v1: code=%d out=%s", code, out)
	}

	// Start a session.
	code, out, _ = runCLI(t, svc, []string{"session.start", "--json"}, `{"request_id":"cbg-s1","character_id":"scout"}`)
	if code != 0 {
		t.Fatalf("session.start code=%d out=%s", code, out)
	}
	var sess harness.SessionSnapshot
	if err := json.Unmarshal([]byte(out), &sess); err != nil {
		t.Fatalf("unmarshal start: %v", err)
	}

	// Invalid background payloads -> exit 2 invalid.
	for _, tc := range []struct {
		name string
		body string
	}{
		{"missing_gold", `{"request_id":"cbg-e1","character_id":"scout","objective":"buy bread","session_id":"` + sess.SessionID + `","expected_session_revision":1,"background":{}}`},
		{"neg_gold", `{"request_id":"cbg-e2","character_id":"scout","objective":"buy bread","session_id":"` + sess.SessionID + `","expected_session_revision":1,"background":{"fixture_gold":-1}}`},
		{"over_gold", `{"request_id":"cbg-e3","character_id":"scout","objective":"buy bread","session_id":"` + sess.SessionID + `","expected_session_revision":1,"background":{"fixture_gold":1000001}}`},
		{"float_gold", `{"request_id":"cbg-e4","character_id":"scout","objective":"buy bread","session_id":"` + sess.SessionID + `","expected_session_revision":1,"background":{"fixture_gold":5.5}}`},
		{"unknown_bg_field", `{"request_id":"cbg-e5","character_id":"scout","objective":"buy bread","session_id":"` + sess.SessionID + `","expected_session_revision":1,"background":{"fixture_gold":5,"extra":1}}`},
		{"standalone", `{"request_id":"cbg-e6","character_id":"scout","objective":"buy bread","background":{"fixture_gold":5}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out, _ := runCLI(t, svc, []string{"assign", "--json"}, tc.body)
			if code != 2 || !strings.Contains(out, `"invalid"`) {
				t.Fatalf("case %s: code=%d out=%s, want exit 2 invalid", tc.name, code, out)
			}
		})
	}

	// Model policy with background -> exit 3 denied.
	code, out, _ = runCLI(t, svc, []string{"assign", "--json"}, `{"request_id":"cbg-model","character_id":"scout","objective":"buy bread","policy":"model","session_id":"`+sess.SessionID+`","expected_session_revision":1,"background":{"fixture_gold":5}}`)
	if code != 3 || !strings.Contains(out, `"denied"`) {
		t.Fatalf("model background: code=%d out=%s, want exit 3 denied", code, out)
	}

	// Valid background assign with fixture_gold=5 -> blocked unknown_gold (not run inline).
	code, out, _ = runCLI(t, svc, []string{"assign", "--json"}, `{"request_id":"cbg-a1","character_id":"scout","objective":"buy bread","session_id":"`+sess.SessionID+`","expected_session_revision":1,"background":{"fixture_gold":5}}`)
	if code != 0 {
		t.Fatalf("assign bg code=%d out=%s", code, out)
	}
	var run harness.RunState
	if err := json.Unmarshal([]byte(out), &run); err != nil {
		t.Fatalf("unmarshal assign: %v", err)
	}
	if run.Status != harness.StatusBlocked || run.Reason != harness.ReasonUnknownGold || run.Commands != 0 || run.Decisions != 1 {
		t.Fatalf("unexpected assign bg state: %+v", run)
	}
}

func TestCLISessionShopContractRejectsExtraFieldsAndIntervene(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "cli-shop.db")
	svc := harness.NewService(dbPath)
	defer func() { _ = svc.Close() }()

	code, out, _ := runCLI(t, svc, []string{"session.start", "--json"}, `{"request_id":"csh-s1","character_id":"scout"}`)
	if code != 0 {
		t.Fatalf("session.start code=%d out=%s", code, out)
	}
	var started harness.SessionSnapshot
	if err := json.Unmarshal([]byte(out), &started); err != nil {
		t.Fatalf("unmarshal start: %v", err)
	}

	// Reject credentials, paths, model URLs, or commands in session.shop requests (exit 2 invalid).
	for _, tc := range []struct {
		name string
		body string
	}{
		{"extra_password", `{"session_id":"` + started.SessionID + `","request_id":"e1","expected_revision":1,"password":"secret"}`},
		{"extra_mcp_path", `{"session_id":"` + started.SessionID + `","request_id":"e2","expected_revision":1,"mcp_path":"/tmp/mcp"}`},
		{"extra_model_url", `{"session_id":"` + started.SessionID + `","request_id":"e3","expected_revision":1,"model_url":"http://127.0.0.1:8080/v1/chat/completions"}`},
		{"extra_command", `{"session_id":"` + started.SessionID + `","request_id":"e4","expected_revision":1,"command":"buy bread"}`},
		{"missing_rev", `{"session_id":"` + started.SessionID + `","request_id":"e5"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out, _ := runCLI(t, svc, []string{"session.shop", "--json"}, tc.body)
			if code != 2 || !strings.Contains(out, `"invalid"`) {
				t.Fatalf("case %s: code=%d out=%s, want exit 2 invalid", tc.name, code, out)
			}
		})
	}

	// Valid session.shop returns active SessionSnapshot with run_id and no inline game I/O.
	code, shopOut, _ := runCLI(t, svc, []string{"session.shop", "--json"}, `{"session_id":"`+started.SessionID+`","request_id":"csh-1","expected_revision":1}`)
	if code != 0 {
		t.Fatalf("session.shop code=%d out=%s", code, shopOut)
	}
	var snap harness.SessionSnapshot
	if err := json.Unmarshal([]byte(shopOut), &snap); err != nil {
		t.Fatalf("unmarshal shop snap: %v", err)
	}
	if snap.Status != harness.SessionStatusActive || snap.RunID == "" || snap.Run == nil || snap.Run.Status != harness.StatusQueued {
		t.Fatalf("unexpected session.shop snapshot: %+v", snap)
	}

	// Fixture intervene on session-bound shop run MUST fail with exit 4 conflict.
	code, intOut, _ := runCLI(t, svc, []string{"intervene", "--json"}, `{"run_id":"`+snap.RunID+`","request_id":"csh-int","expected_revision":1,"gold":10}`)
	if code != 4 || !strings.Contains(intOut, `"conflict"`) {
		t.Fatalf("intervene on shop run: code=%d out=%s, want exit 4 conflict", code, intOut)
	}

	// Exact retry returns original snapshot.
	code, out2, _ := runCLI(t, svc, []string{"session.shop", "--json"}, `{"session_id":"`+started.SessionID+`","request_id":"csh-1","expected_revision":1}`)
	if code != 0 || out2 != shopOut {
		t.Fatalf("idempotent retry mismatch: code=%d out2=%s want=%s", code, out2, shopOut)
	}
}

const objLegs = `[{"label":"Start","target":{"room_id":"r1"}},{"label":"End","target":{"room_id":"r2","room_name":"Hall"}}]`

func TestCLIObjectiveOperationsAndExitCodes(t *testing.T) {
	svc := harness.NewService(filepath.Join(t.TempDir(), "cli-obj.db"))
	defer func() { _ = svc.Close() }()

	code, out, _ := runCLI(t, svc, []string{"capabilities", "--json"}, `{}`)
	if code != 0 || !strings.Contains(out, `"objectives":`) && !strings.Contains(out, `"objective.start"`) {
		t.Fatalf("capabilities missing objective operations: code=%d out=%s", code, out)
	}

	code, out, _ = runCLI(t, svc, []string{"session.start", "--json"}, `{"request_id":"co-s","character_id":"scout"}`)
	if code != 0 {
		t.Fatalf("session.start code=%d out=%s", code, out)
	}
	var sess harness.SessionSnapshot
	if err := json.Unmarshal([]byte(out), &sess); err != nil {
		t.Fatal(err)
	}

	startBody := `{"session_id":"` + sess.SessionID + `","request_id":"co-1","expected_session_revision":1,"legs":` + objLegs + `,"budget":{"max_steps":10,"max_commands":5}}`
	code, out, _ = runCLI(t, svc, []string{"objective.start", "--json"}, startBody)
	if code != 0 {
		t.Fatalf("objective.start code=%d out=%s", code, out)
	}
	var snap harness.ObjectiveSnapshot
	if err := json.Unmarshal([]byte(out), &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Status != harness.ObjectiveStatusActive || snap.Revision != 1 || snap.SessionStatus != harness.SessionStatusActive || len(snap.Legs) != 2 {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}

	// Exact retry returns the original result.
	code, out2, _ := runCLI(t, svc, []string{"objective.start", "--json"}, startBody)
	if code != 0 || out2 != out {
		t.Fatalf("retry code=%d differs:\n%s\n%s", code, out, out2)
	}
	// Changed payload under the same request_id conflicts.
	changed := strings.Replace(startBody, `"max_steps":10`, `"max_steps":11`, 1)
	if code, out, _ = runCLI(t, svc, []string{"objective.start", "--json"}, changed); code != 4 {
		t.Fatalf("changed payload code=%d out=%s", code, out)
	}
	// Unknown field is invalid.
	unk := strings.Replace(startBody, `"request_id":"co-1"`, `"request_id":"co-2","bogus":1`, 1)
	if code, out, _ = runCLI(t, svc, []string{"objective.start", "--json"}, unk); code != 2 {
		t.Fatalf("unknown field code=%d out=%s", code, out)
	}

	ctl := func(op, reqID string, rev int) (int, string) {
		c, o, _ := runCLI(t, svc, []string{op, "--json"}, fmt.Sprintf(`{"objective_id":%q,"request_id":%q,"expected_revision":%d}`, snap.ObjectiveID, reqID, rev))
		return c, o
	}
	code, out = ctl("objective.pause", "co-p", 1)
	if code != 0 || !strings.Contains(out, `"status":"paused"`) {
		t.Fatalf("pause code=%d out=%s", code, out)
	}
	// Stale revision conflicts.
	if code, out = ctl("objective.resume", "co-r-stale", 1); code != 4 {
		t.Fatalf("stale resume code=%d out=%s", code, out)
	}
	code, out = ctl("objective.resume", "co-r", 2)
	if code != 0 || !strings.Contains(out, `"status":"active"`) {
		t.Fatalf("resume code=%d out=%s", code, out)
	}
	// Finish before any evidence is rejected but not an error; objective stays open.
	code, out = ctl("objective.finish", "co-f", 3)
	if code != 0 || !strings.Contains(out, `"status":"active"`) || !strings.Contains(out, `"rejected":1`) {
		t.Fatalf("finish code=%d out=%s", code, out)
	}
	code, out, _ = runCLI(t, svc, []string{"objective.attach", "--json"}, `{"objective_id":"`+snap.ObjectiveID+`"}`)
	if code != 0 || !strings.Contains(out, `"revision":4`) {
		t.Fatalf("attach code=%d out=%s", code, out)
	}
	if code, out, _ = runCLI(t, svc, []string{"objective.attach", "--json"}, `{"objective_id":"`+snap.ObjectiveID+`","x":1}`); code != 2 {
		t.Fatalf("attach unknown field code=%d out=%s", code, out)
	}
	code, out = ctl("objective.stop", "co-x", 4)
	if code != 0 || !strings.Contains(out, `"status":"stopped"`) || !strings.Contains(out, `"session_status":"idle"`) {
		t.Fatalf("stop code=%d out=%s", code, out)
	}
}
