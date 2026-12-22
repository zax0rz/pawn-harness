package main

import (
	"bytes"
	"encoding/json"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/darkpawns/combat"
	"github.com/zax0rz/pawn-harness/internal/darkpawns/combat/replay"
)

// makeDeltaJSONL builds synthetic WireSnapshots via replay.WireSession and
// encodes them either as direct JSONL or as dp-play-mcp JSON-RPC 2.0 stdout.
func makeDeltaSnapshots(t *testing.T, sessionID string, gmcp, eor bool, script []replay.DeltaStep) []replay.WireSnapshot {
	t.Helper()
	sess := replay.NewWireSession(sessionID, gmcp, eor)
	out := make([]replay.WireSnapshot, 0, len(script))
	for _, st := range script {
		out = append(out, sess.ApplyStep(st))
	}
	return out
}

func encodeTrajectoryJSONL(t *testing.T, snaps []replay.WireSnapshot) string {
	t.Helper()
	var b strings.Builder
	for _, s := range snaps {
		row := map[string]any{
			"session_id":      s.SessionID,
			"mode":            "benchmark",
			"seq":             s.Seq,
			"action":          s.Action,
			"command":         s.Command,
			"text":            s.Text,
			"state_before":    map[string]any{"connected": true, "gmcp_enabled": true},
			"state_after":     s.State,
			"events":          s.Events,
			"prompt_received": s.PromptReceived,
		}
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatalf("marshal trajectory row: %v", err)
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	return b.String()
}

func encodeMCPStdout(t *testing.T, snaps []replay.WireSnapshot) string {
	t.Helper()
	var b strings.Builder
	// Non-snapshot MCP protocol frames that dp-play-mcp emits on stdout.
	b.WriteString(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{"tools":{}},"serverInfo":{"name":"darkpawns-play","version":"0.1.0"}}}` + "\n")
	b.WriteString(`{"jsonrpc":"2.0","id":2,"result":{"tools":[{"name":"observe"},{"name":"send_command"}]}}` + "\n")
	b.WriteString(`{"jsonrpc":"2.0","method":"notifications/message","params":{"data":"SECRET_NOTIFICATION_PARAM"}}` + "\n")
	b.WriteString(`{"jsonrpc":"2.0","id":3,"error":{"code":-32602,"message":"SECRET_RPC_ERROR_DETAIL"}}` + "\n")
	b.WriteString(`{"jsonrpc":"2.0","id":4,"result":{"content":[{"type":"text","text":"SECRET_TOOL_ERROR_TEXT"}],"isError":true}}` + "\n")

	id := 10
	for _, s := range snaps {
		scBytes, err := json.Marshal(s)
		if err != nil {
			t.Fatalf("marshal snapshot: %v", err)
		}
		frame := map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"result": map[string]any{
				"content":           []map[string]any{{"type": "text", "text": string(scBytes)}},
				"structuredContent": json.RawMessage(scBytes),
			},
		}
		id++
		raw, err := json.Marshal(frame)
		if err != nil {
			t.Fatalf("marshal mcp frame: %v", err)
		}
		b.Write(raw)
		b.WriteByte('\n')
	}

	// Disconnect tool result at end of session (non-snapshot structuredContent).
	b.WriteString(`{"jsonrpc":"2.0","id":99,"result":{"content":[{"type":"text","text":"{\"session_id\":\"pilot-1\",\"closed\":true}"}],"structuredContent":{"session_id":"pilot-1","closed":true}}}` + "\n")
	return b.String()
}

func loginStep() replay.DeltaStep {
	return replay.DeltaStep{
		Action: "observe",
		Events: []replay.DeltaEvent{
			{Kind: replay.DeltaGMCP, Package: "Char.Vitals", Payload: `{"hp":100,"maxhp":100,"mp":50,"maxmp":50,"mv":100,"maxmv":100}`},
			{Kind: replay.DeltaGMCP, Package: "Char.Status", Payload: `{"name":"PilotSecretName","level":1,"race":"Human","class":"Warrior","gold":5}`},
			{Kind: replay.DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":0,"tnl":1000,"bank_gold":0,"alignment":0,"position":"standing","fighting":false}`},
			{Kind: replay.DeltaGMCP, Package: "Char.Affects", Payload: `{"affects":[]}`},
			{Kind: replay.DeltaGMCP, Package: "Char.Combat", Payload: `{"fighting":false}`},
			{Kind: replay.DeltaGMCP, Package: "Char.Items.Inv", Payload: `[{"name":"a secret waterskin","vnum":77320}]`},
			{Kind: replay.DeltaGMCP, Package: "Char.Items.Eq", Payload: `{"wield":{"name":"a secret training sword","vnum":77319}}`},
			{Kind: replay.DeltaGMCP, Package: "Room.Info", Payload: `{"num":88421,"name":"A Quiet Courtyard","area":"Training Yard","environment":"City","exits":{"n":88422}}`},
			{Kind: replay.DeltaGMCP, Package: "Room.Entities", Payload: `{"num":88421,"players":[{"name":"OtherPlayerSecret","position":"standing","fighting":false}],"mobs":[{"name":"a brown rat","target":"rat","fighting":false}],"items":[{"name":"a secret floor fountain","target":"fountain"}]}`},
			{Kind: replay.DeltaText, Text: "RAW_TRANSCRIPT_BANNER_SECRET\r\n<100hp 50m 100mv> "},
			{Kind: replay.DeltaChannel, Channel: "tell", Talker: "SecretFriend", Text: "PRIVATE_TELL_SECRET_BODY"},
			{Kind: replay.DeltaPrompt},
		},
	}
}

func happyCombatScript() []replay.DeltaStep {
	return []replay.DeltaStep{
		loginStep(),
		{
			Action:  "command",
			Command: "tell SecretFriend MY_PRIVATE_COMMAND_SECRET",
			Events: []replay.DeltaEvent{
				{Kind: replay.DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":0,"tnl":1000,"bank_gold":0,"alignment":0,"position":"fighting","fighting":true}`},
				{Kind: replay.DeltaGMCP, Package: "Char.Combat", Payload: `{"fighting":true,"target":"a brown rat","condition":"is in excellent condition"}`},
				{Kind: replay.DeltaText, Text: "RAW_COMBAT_ROUND_SECRET\r\n"},
				{Kind: replay.DeltaPrompt},
			},
		},
		{
			Action: "wait",
			Events: []replay.DeltaEvent{
				{Kind: replay.DeltaGMCP, Package: "Char.Vitals", Payload: `{"hp":80,"maxhp":100,"mp":50,"maxmp":50,"mv":100,"maxmv":100}`},
				{Kind: replay.DeltaGMCP, Package: "Char.Combat", Payload: `{"fighting":true,"target":"a brown rat","condition":"has a few scratches","health_bucket":2}`},
				{Kind: replay.DeltaText, Text: "A brown rat scratches you.\r\n"},
				{Kind: replay.DeltaPrompt},
			},
		},
		{
			Action: "wait",
			Events: []replay.DeltaEvent{
				{Kind: replay.DeltaGMCP, Package: "Char.Status", Payload: `{"name":"PilotSecretName","level":2,"race":"Human","class":"Warrior","gold":10}`},
				{Kind: replay.DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":1000,"tnl":2000,"bank_gold":0,"alignment":0,"position":"standing","fighting":false}`},
				{Kind: replay.DeltaGMCP, Package: "Char.Combat", Payload: `{"fighting":false}`},
				{Kind: replay.DeltaText, Text: "A brown rat is dead!  R.I.P.\r\nYou raise a level!!\r\n"},
				{Kind: replay.DeltaPrompt},
			},
		},
	}
}

func assertNoSecretLeaks(t *testing.T, output string) {
	t.Helper()
	forbidden := []string{
		"RAW_TRANSCRIPT_BANNER_SECRET",
		"RAW_COMBAT_ROUND_SECRET",
		"PRIVATE_TELL_SECRET_BODY",
		"SecretFriend",
		"MY_PRIVATE_COMMAND_SECRET",
		"PilotSecretName",
		"OtherPlayerSecret",
		"a secret floor fountain",
		"a secret waterskin",
		"a secret training sword",
		"SECRET_NOTIFICATION_PARAM",
		"SECRET_RPC_ERROR_DETAIL",
		"SECRET_TOOL_ERROR_TEXT",
		"SECRET_SESSION_ALIAS",
		"88421",
		"88422",
		"77319",
		"77320",
	}
	for _, tok := range forbidden {
		if strings.Contains(output, tok) {
			t.Errorf("output leaked forbidden token %q:\n%s", tok, output)
		}
	}
}

func TestReplayTrajectoryJSONLObserveAndSafeModesNoLeaks(t *testing.T) {
	snaps := makeDeltaSnapshots(t, "SECRET_SESSION_ALIAS", true, true, happyCombatScript())
	jsonl := encodeTrajectoryJSONL(t, snaps)

	// 1. Default observe mode, JSON output with -steps.
	var stdout, stderr bytes.Buffer
	code := run([]string{"-safe-targets", "rat", "-output", "json", "-steps"}, strings.NewReader(jsonl), &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("exit code %d, stderr=%s", code, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("unexpected stderr: %s", stderr.String())
	}
	assertNoSecretLeaks(t, stdout.String())

	var rep OperatorReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal report: %v\n%s", err, stdout.String())
	}
	if rep.Input.Format != formatJSONL || rep.Input.SnapshotsReplayed != 4 || rep.Input.RecordsRead != 4 {
		t.Fatalf("unexpected input summary: %+v", rep.Input)
	}
	if rep.Summary.PolicyMode != policyObserve || rep.Summary.AcceptedObservations != 4 || rep.Summary.RejectedObservations != 0 {
		t.Fatalf("unexpected replay summary: %+v", rep.Summary)
	}
	if rep.LastState.Report.Phase != combat.PhaseHalted || rep.LastState.Report.HaltReason != combat.ReasonLevelReached {
		t.Fatalf("expected level_reached halt, got: %+v", rep.LastState.Report)
	}
	if rep.LastState.Report.Kills != 1 || rep.LastState.Report.Level != 2 {
		t.Fatalf("expected 1 kill and level 2, got: %+v", rep.LastState.Report)
	}
	if !rep.Diagnostics.HasSchemaGaps {
		t.Fatalf("expected schema gap diagnostics (health_bucket omitted + entities older than combat), got: %+v", rep.Diagnostics)
	}
	if rep.Diagnostics.Counts[replay.DiagCombatHealthBucketOmitted] != 1 {
		t.Fatalf("expected combat_health_bucket_omitted=1, got %+v", rep.Diagnostics.Counts)
	}
	if rep.Diagnostics.Counts[replay.DiagEntitiesOlderThanCombat] != 2 {
		t.Fatalf("expected entities_older_than_combat=2, got %+v", rep.Diagnostics.Counts)
	}
	if rep.LastState.LastObserved == nil || rep.LastState.LastObserved.VisiblePlayers != 1 || rep.LastState.LastObserved.VisibleMobs != 1 {
		t.Fatalf("unexpected last_observed: %+v", rep.LastState.LastObserved)
	}
	if len(rep.Steps) != 4 {
		t.Fatalf("expected 4 steps, got %d", len(rep.Steps))
	}

	// 2. Text output mode + safe what-if policy from file path.
	tmp := filepath.Join(t.TempDir(), "traj.jsonl")
	if err := os.WriteFile(tmp, []byte(jsonl), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"-safe-targets", "rat", "-policy", "safe", "-steps", tmp}, strings.NewReader(""), &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("safe mode exit code %d, stderr=%s", code, stderr.String())
	}
	textOut := stdout.String()
	assertNoSecretLeaks(t, textOut)
	for _, want := range []string{"SUMMARY", "DIAGNOSTICS", "LAST STATE", "STEPS", "phase: halted (halt_reason=level_reached)", `approved="kill rat"`} {
		if !strings.Contains(textOut, want) {
			t.Errorf("text output missing %q:\n%s", want, textOut)
		}
	}
}

func TestReplayMCPStdoutStreamSkipsProtocolAndErrorsNoLeaks(t *testing.T) {
	snaps := makeDeltaSnapshots(t, "SECRET_SESSION_ALIAS", true, true, happyCombatScript())
	mcpStream := encodeMCPStdout(t, snaps)

	var stdout, stderr bytes.Buffer
	code := run([]string{"-safe-targets", "rat", "-format", "mcp-stdout", "-output", "json", "-steps"}, strings.NewReader(mcpStream), &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("exit code %d, stderr=%s", code, stderr.String())
	}
	assertNoSecretLeaks(t, stdout.String())
	assertNoSecretLeaks(t, stderr.String())

	var rep OperatorReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal report: %v", err)
	}
	// 5 preamble frames (init, tools/list, notification, rpc error, isError) + 4 snapshots + 1 disconnect = 10 records.
	if rep.Input.Format != formatMCPStdout {
		t.Fatalf("format=%q want %q", rep.Input.Format, formatMCPStdout)
	}
	if rep.Input.RecordsRead != 10 || rep.Input.SnapshotsReplayed != 4 || rep.Input.SkippedNonSnapshot != 4 || rep.Input.SkippedToolErrors != 2 {
		t.Fatalf("unexpected mcp input stats: %+v", rep.Input)
	}
	if rep.LastState.Report.HaltReason != combat.ReasonLevelReached {
		t.Fatalf("expected level_reached, got %+v", rep.LastState.Report)
	}
}

func TestReplayUnwrappedCallToolResultAndSinglePrettyJSONAndArray(t *testing.T) {
	snaps := makeDeltaSnapshots(t, "pilot-1", true, true, []replay.DeltaStep{loginStep()})
	scBytes, err := json.Marshal(snaps[0])
	if err != nil {
		t.Fatal(err)
	}

	// Single pretty-printed unwrapped CallToolResult.
	callTool := map[string]any{
		"content":           []map[string]any{{"type": "text", "text": string(scBytes)}},
		"structuredContent": json.RawMessage(scBytes),
	}
	pretty, err := json.MarshalIndent(callTool, "", "  ")
	if err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := run([]string{"-safe-targets", "rat", "-output", "json"}, bytes.NewReader(pretty), &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("pretty CallToolResult failed: code=%d stderr=%s", code, stderr.String())
	}
	var rep OperatorReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Input.SnapshotsReplayed != 1 || rep.LastState.Report.Phase != combat.PhaseIdle {
		t.Fatalf("unexpected report: %+v", rep)
	}

	// JSON array of direct snapshots.
	arrBytes, err := json.Marshal(snaps)
	if err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"-safe-targets", "rat", "-format", "jsonl", "-output", "json"}, bytes.NewReader(arrBytes), &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("array input failed: code=%d stderr=%s", code, stderr.String())
	}
}

func TestReplaySchemaGapsDeathNegativeHPAndFailedFleeAndAsyncSkew(t *testing.T) {
	// Exercise Gap 2 (async skew), Gap 3 (failed flee stale room), and Gap 1a/1b (negative HP + death to menu without GMCP update).
	script := []replay.DeltaStep{
		loginStep(),
		// Gap 2: async combat damage skew (gmcpVitals omits Char.Progression, no prompt yet).
		{
			Action: "wait",
			Events: []replay.DeltaEvent{
				{Kind: replay.DeltaGMCP, Package: "Char.Vitals", Payload: `{"hp":60,"maxhp":100,"mp":50,"maxmp":50,"mv":100,"maxmv":100}`},
				{Kind: replay.DeltaGMCP, Package: "Char.Combat", Payload: `{"fighting":true,"target":"a brown rat","condition":"is in excellent condition"}`},
			},
		},
		// Reconciled combat prompt.
		{
			Action: "wait",
			Events: []replay.DeltaEvent{
				{Kind: replay.DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":0,"tnl":1000,"bank_gold":0,"alignment":0,"position":"fighting","fighting":true}`},
				{Kind: replay.DeltaPrompt},
			},
		},
		// Gap 3: failed flee leaves Room and Entities stale.
		{
			Action:  "command",
			Command: "flee",
			Events: []replay.DeltaEvent{
				{Kind: replay.DeltaText, Text: "PANIC!  You couldn't escape!\r\n"},
				{Kind: replay.DeltaPrompt},
			},
		},
		// Gap 1a + 1b: lethal hit emits negative HP and moves player to menu without Char.Progression update or prompt.
		{
			Action: "wait",
			Events: []replay.DeltaEvent{
				{Kind: replay.DeltaGMCP, Package: "Char.Vitals", Payload: `{"hp":-14,"maxhp":100,"mp":50,"maxmp":50,"mv":100,"maxmv":100}`},
				{Kind: replay.DeltaGMCP, Package: "Char.Combat", Payload: `{"fighting":false}`},
				{Kind: replay.DeltaText, Text: "You are dead!  R.I.P.\r\nMake your choice: 1) Enter the game\r\n"},
			},
		},
	}

	snaps := makeDeltaSnapshots(t, "pilot-1", true, true, script)
	jsonl := encodeTrajectoryJSONL(t, snaps)

	var stdout, stderr bytes.Buffer
	code := run([]string{"-safe-targets", "rat", "-output", "json"}, strings.NewReader(jsonl), &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("exit code %d, stderr=%s", code, stderr.String())
	}
	assertNoSecretLeaks(t, stdout.String())
	if strings.Contains(stdout.String(), "Make your choice") || strings.Contains(stdout.String(), "PANIC!") {
		t.Fatalf("raw game text leaked into report:\n%s", stdout.String())
	}

	var rep OperatorReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Summary.AcceptedObservations != 2 || rep.Summary.RejectedObservations != 3 {
		t.Fatalf("expected 2 accepted / 3 rejected, got %+v", rep.Summary)
	}
	wantDiags := []replay.Diagnostic{
		replay.DiagAsyncCombatSkew,
		replay.DiagNoPrompt,
		replay.DiagRoomStale,
		replay.DiagEntitiesStale,
		replay.DiagFleeFailedTextObserved,
		replay.DiagNegativeHP,
		replay.DiagSchemaGapNegativeHPDowned,
		replay.DiagDeathWithoutGMCPUpdate,
		replay.DiagDeathTextObserved,
		replay.DiagMenuTextObserved,
	}
	for _, d := range wantDiags {
		if rep.Diagnostics.Counts[d] == 0 {
			t.Errorf("missing expected diagnostic %q in %+v", d, rep.Diagnostics.Counts)
		}
	}
	if rep.Diagnostics.TextCueCounts.DeathText != 1 || rep.Diagnostics.TextCueCounts.MenuText != 1 || rep.Diagnostics.TextCueCounts.FleeFailed != 1 {
		t.Fatalf("unexpected text cues: %+v", rep.Diagnostics.TextCueCounts)
	}
	if rep.LastState.LastObserveAccepted {
		t.Fatalf("expected final death-to-menu snapshot to fail closed")
	}
	// Operator still sees the raw negative HP on LastObserved even though the reducer rejected it.
	if rep.LastState.LastObserved == nil || rep.LastState.LastObserved.Vitals == nil || rep.LastState.LastObserved.Vitals.HP != -14 {
		t.Fatalf("expected last_observed hp=-14, got %+v", rep.LastState.LastObserved)
	}
	if rep.LastState.LastObserved.Fresh {
		t.Fatalf("expected last_observed fresh=false")
	}
}

func TestReplayServerEscapeAndSessionFilter(t *testing.T) {
	script := []replay.DeltaStep{
		loginStep(),
		{
			Action:  "command",
			Command: "kill rat",
			Events: []replay.DeltaEvent{
				{Kind: replay.DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":0,"tnl":1000,"position":"fighting","fighting":true}`},
				{Kind: replay.DeltaGMCP, Package: "Char.Combat", Payload: `{"fighting":true,"target":"a brown rat","condition":"excellent","health_bucket":0}`},
				{Kind: replay.DeltaPrompt},
			},
		},
		{
			Action: "wait",
			Events: []replay.DeltaEvent{
				{Kind: replay.DeltaText, Text: "You wimp out, and attempt to flee!\r\n"},
				{Kind: replay.DeltaGMCP, Package: "Char.Vitals", Payload: `{"hp":10,"maxhp":100,"mp":50,"maxmp":50,"mv":90,"maxmv":100}`},
				{Kind: replay.DeltaGMCP, Package: "Char.Combat", Payload: `{"fighting":false}`},
				{Kind: replay.DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":0,"tnl":1000,"position":"standing","fighting":false}`},
				{Kind: replay.DeltaText, Text: "You flee head over heels.\r\n"},
				{Kind: replay.DeltaGMCP, Package: "Room.Info", Payload: `{"num":102,"name":"Safe Lane","exits":{}}`},
				{Kind: replay.DeltaGMCP, Package: "Room.Entities", Payload: `{"num":102,"players":[],"mobs":[],"items":[]}`},
				{Kind: replay.DeltaPrompt},
			},
		},
	}
	snapsA := makeDeltaSnapshots(t, "sess-a", true, true, script)
	snapsB := makeDeltaSnapshots(t, "sess-b", true, true, []replay.DeltaStep{loginStep()})
	mixed := append(append([]replay.WireSnapshot(nil), snapsA...), snapsB...)
	jsonl := encodeTrajectoryJSONL(t, mixed)

	var stdout, stderr bytes.Buffer
	code := run([]string{"-safe-targets", "rat", "-session", "sess-a", "-output", "json"}, strings.NewReader(jsonl), &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("exit code %d stderr=%s", code, stderr.String())
	}
	var rep OperatorReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Input.SkippedOtherSess != 1 || rep.Input.SnapshotsReplayed != 3 {
		t.Fatalf("session filter mismatch: %+v", rep.Input)
	}
	if rep.LastState.Report.ServerEscapes != 1 || !rep.LastState.Report.RoomChangedAfterFlee {
		t.Fatalf("expected server escape, got %+v", rep.LastState.Report)
	}
	if rep.LastState.LastObserved == nil || !rep.LastState.LastObserved.ServerEscape || rep.LastState.LastObserved.RoomName != "Safe Lane" {
		t.Fatalf("unexpected last observed: %+v", rep.LastState.LastObserved)
	}
}

func TestSanitizedDecodeErrorsNeverEchoSecrets(t *testing.T) {
	cases := []struct {
		name   string
		format string
		input  string
		secret string
	}{
		{
			name:   "bad seq token",
			format: "auto",
			input:  `{"seq":"SECRET_SEQ_TOKEN_999","prompt_received":true,"state":{"connected":true,"gmcp_enabled":true}}`,
			secret: "SECRET_SEQ_TOKEN_999",
		},
		{
			name:   "bad vitals hp token",
			format: "auto",
			input:  `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"vitals":{"known":true,"fresh":true,"value":{"hp":"SECRET_HP_TOKEN","maxhp":100,"mp":10,"maxmp":10,"mv":10,"maxmv":10}}}}`,
			secret: "SECRET_HP_TOKEN",
		},
		{
			name:   "invalid json syntax with secret",
			format: "auto",
			input:  `{SECRET_RAW_LINE_GARBAGE`,
			secret: "SECRET_RAW_LINE_GARBAGE",
		},
		{
			name:   "bad jsonrpc version with secret",
			format: "mcp-stdout",
			input:  `{"jsonrpc":"SECRET_VER","id":1,"result":{}}`,
			secret: "SECRET_VER",
		},
		{
			name:   "malformed structuredContent inside mcp frame",
			format: "mcp-stdout",
			input:  `{"jsonrpc":"2.0","id":1,"result":{"structuredContent":{"seq":"SECRET_INNER_SEQ","prompt_received":true,"state":{"connected":true,"gmcp_enabled":true}}}}`,
			secret: "SECRET_INNER_SEQ",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run([]string{"-safe-targets", "rat", "-format", tc.format}, strings.NewReader(tc.input), &stdout, &stderr)
			if code != exitError {
				t.Fatalf("expected exitError (1), got %d (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
			}
			if stdout.Len() != 0 {
				t.Fatalf("expected empty stdout on error, got %q", stdout.String())
			}
			if strings.Contains(stderr.String(), tc.secret) {
				t.Fatalf("stderr leaked secret %q: %s", tc.secret, stderr.String())
			}
		})
	}
}

func TestCLIValidationAndFormatRejection(t *testing.T) {
	validSnap := encodeTrajectoryJSONL(t, makeDeltaSnapshots(t, "p", true, true, []replay.DeltaStep{loginStep()}))
	mcpOnlyNoSnap := `{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26"}}` + "\n"

	cases := []struct {
		name     string
		args     []string
		input    string
		wantCode int
	}{
		{"missing safe targets", []string{}, validSnap, exitInvalid},
		{"invalid safe target prefix", []string{"-safe-targets", "2.rat"}, validSnap, exitInvalid},
		{"uppercase safe target", []string{"-safe-targets", "Rat"}, validSnap, exitInvalid},
		{"empty safe target entry", []string{"-safe-targets", "rat,"}, validSnap, exitInvalid},
		{"bad format", []string{"-safe-targets", "rat", "-format", "xml"}, validSnap, exitInvalid},
		{"bad output", []string{"-safe-targets", "rat", "-output", "yaml"}, validSnap, exitInvalid},
		{"bad policy", []string{"-safe-targets", "rat", "-policy", "llm"}, validSnap, exitInvalid},
		{"bad goal level", []string{"-safe-targets", "rat", "-goal-level", "1"}, validSnap, exitInvalid},
		{"recover <= flee", []string{"-safe-targets", "rat", "-flee-below-pct", "50", "-recover-to-pct", "50"}, validSnap, exitInvalid},
		{"too many positional args", []string{"-safe-targets", "rat", "a.jsonl", "b.jsonl"}, "", exitInvalid},
		{"both input flag and positional", []string{"-safe-targets", "rat", "-input", "a.jsonl", "b.jsonl"}, "", exitInvalid},
		{"unknown flag", []string{"-safe-targets", "rat", "-does-not-exist"}, validSnap, exitInvalid},
		{"empty input", []string{"-safe-targets", "rat"}, "   \n\t ", exitError},
		{"no snapshots in mcp stream", []string{"-safe-targets", "rat", "-format", "mcp-stdout"}, mcpOnlyNoSnap, exitError},
		{"mcp-stdout rejects direct jsonl", []string{"-safe-targets", "rat", "-format", "mcp-stdout"}, validSnap, exitError},
		{"jsonl rejects mcp envelope", []string{"-safe-targets", "rat", "-format", "jsonl"}, mcpOnlyNoSnap, exitError},
		{"missing file", []string{"-safe-targets", "rat", "-input", filepath.Join(t.TempDir(), "missing.jsonl")}, "", exitError},
		{"help returns 0", []string{"-h"}, "", exitOK},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(tc.args, strings.NewReader(tc.input), &stdout, &stderr)
			if code != tc.wantCode {
				t.Fatalf("got exit code %d, want %d (stdout=%q stderr=%q)", code, tc.wantCode, stdout.String(), stderr.String())
			}
		})
	}
}

func TestNoNetworkOrExecImports(t *testing.T) {
	forbiddenPrefixes := []string{
		"net",
		"os/exec",
		"syscall",
		"plugin",
		"google.golang.org/",
		"github.com/modelcontextprotocol/",
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, ent := range entries {
		name := ent.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		checked++
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			for _, bad := range forbiddenPrefixes {
				if p == bad || strings.HasPrefix(p, bad+"/") || (strings.HasSuffix(bad, "/") && strings.HasPrefix(p, bad)) {
					t.Errorf("%s imports forbidden package %q", name, p)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("expected to inspect at least one non-test Go file")
	}
}

func TestReplayConflictingDupSeqHeldProposalAndLabelSanitization(t *testing.T) {
	// Step 1: idle without weapon (equipment = {}) and room name containing ANSI + control chars.
	base := makeDeltaSnapshots(t, "p1", true, true, []replay.DeltaStep{
		{
			Action: "observe",
			Events: []replay.DeltaEvent{
				{Kind: replay.DeltaGMCP, Package: "Char.Vitals", Payload: `{"hp":100,"maxhp":100,"mp":50,"maxmp":50,"mv":100,"maxmv":100}`},
				{Kind: replay.DeltaGMCP, Package: "Char.Status", Payload: `{"name":"Pilot","level":1,"race":"Human","class":"Warrior","gold":0}`},
				{Kind: replay.DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":0,"tnl":1000,"position":"standing","fighting":false}`},
				{Kind: replay.DeltaGMCP, Package: "Char.Combat", Payload: `{"fighting":false}`},
				{Kind: replay.DeltaGMCP, Package: "Char.Items.Eq", Payload: `{}`},
				{Kind: replay.DeltaGMCP, Package: "Room.Info", Payload: `{"num":101,"name":"\u001b[31mCourtyard\u001b[0m\r\nHall","area":"Yard","environment":"City","exits":{}}`},
				{Kind: replay.DeltaGMCP, Package: "Room.Entities", Payload: `{"num":101,"players":[],"mobs":[{"name":"a brown rat","target":"rat","fighting":false}],"items":[]}`},
				{Kind: replay.DeltaPrompt},
			},
		},
	})
	// Step 2: conflicting duplicate Seq (same Seq as step 1, altered HP).
	dup := base[0]
	alteredVitals := *dup.State.Vitals.Value
	alteredVitals.HP = 50
	dup.State.Vitals.Value = &alteredVitals

	jsonl := encodeTrajectoryJSONL(t, []replay.WireSnapshot{base[0], dup})

	var stdout, stderr bytes.Buffer
	code := run([]string{"-safe-targets", "rat", "-policy", "safe", "-output", "json", "-steps", "-input", "-"}, strings.NewReader(jsonl), &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("exit code %d stderr=%s", code, stderr.String())
	}

	var rep OperatorReport
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	// Step 1 proposes kill rat, which combat.Guard holds for missing_weapon.
	// Step 2 has conflicting_duplicate_seq, so replay suppresses proposals completely.
	if rep.Summary.ProposedCount != 1 || rep.Summary.HeldProposals != 1 || rep.Summary.HoldReasonCounts[combat.ReasonMissingWeapon] != 1 {
		t.Fatalf("expected 1 held missing_weapon proposal, got %+v", rep.Summary)
	}
	if rep.Diagnostics.Counts[replay.DiagConflictingDuplicateSeq] != 1 {
		t.Fatalf("expected conflicting_duplicate_seq=1, got %+v", rep.Diagnostics.Counts)
	}
	if rep.LastState.LastObserved == nil || rep.LastState.LastObserved.RoomName != "Courtyard  Hall" {
		t.Fatalf("expected ANSI/control chars scrubbed from RoomName, got %+v", rep.LastState.LastObserved)
	}

	// Text output also formats hold_reasons cleanly.
	stdout.Reset()
	stderr.Reset()
	code = run([]string{"-safe-targets", "rat", "-policy", "safe", "-steps"}, strings.NewReader(jsonl), &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("text mode exit code %d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "hold_reasons: missing_weapon=1") || !strings.Contains(stdout.String(), "held=missing_weapon") {
		t.Fatalf("text output missing hold reason:\n%s", stdout.String())
	}
}

func TestJSONRPCMutualExclusionAndDisconnectGuard(t *testing.T) {
	both := `{"jsonrpc":"2.0","id":1,"result":{},"error":{"code":-1,"message":"SECRET_ERR"}}`
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-safe-targets", "rat", "-format", "mcp-stdout"}, strings.NewReader(both), &stdout, &stderr); code != exitError {
		t.Fatalf("expected exitError for result+error frame, got %d", code)
	}
	if strings.Contains(stderr.String(), "SECRET_ERR") {
		t.Fatalf("stderr leaked error message: %s", stderr.String())
	}

	// Malformed disconnect carrying "state" must NOT be silently skipped.
	badDisc := `{"jsonrpc":"2.0","id":2,"result":{"structuredContent":{"closed":true,"state":{"connected":true,"gmcp_enabled":true}}}}`
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"-safe-targets", "rat", "-format", "mcp-stdout"}, strings.NewReader(badDisc), &stdout, &stderr); code != exitError {
		t.Fatalf("expected exitError for malformed disconnect-with-state, got %d", code)
	}
}

func TestSanitizeSafeLabelUTF8Truncation(t *testing.T) {
	// 50 multi-byte runes (3 bytes each = 150 bytes > maxSafeLabelBytes=120).
	long := strings.Repeat("★", 50)
	got := sanitizeSafeLabel(long)
	if len(got) > maxSafeLabelBytes {
		t.Fatalf("expected <= %d bytes, got %d", maxSafeLabelBytes, len(got))
	}
	if !strings.HasPrefix(long, got) || len(got) == 0 {
		t.Fatalf("unexpected truncated label %q", got)
	}
}

func TestProgressRequiresFreshLevelEvidence(t *testing.T) {
	snaps := makeDeltaSnapshots(t, "test", true, true, []replay.DeltaStep{loginStep(), loginStep(), loginStep()})
	snaps[1].State.Progression.Value.Exp = 20
	snaps[1].State.Progression.Value.TNL = 980
	snaps[2].State.Progression.Value.Exp = 3
	snaps[2].State.Progression.Value.TNL = 997
	if r := gradeProgress(2, snaps); r.NetXP != 3 || r.LossXP != 17 || r.Reached {
		t.Fatal(r)
	}
	snaps[2].State.Status.Value.Level = 2
	snaps[2].State.Progression.Value.Exp = 1000
	snaps[2].State.Progression.Value.TNL = 1500
	if r := gradeProgress(2, snaps); !r.Reached {
		t.Fatal(r)
	}
	snaps[2].State.Status.Fresh = false
	if r := gradeProgress(2, snaps); r.Reached || r.NetXP != 20 {
		t.Fatal(r)
	}
}

func TestSeparateRecoveryList(t *testing.T) {
	data := encodeTrajectoryJSONL(t, makeDeltaSnapshots(t, "test", true, true, []replay.DeltaStep{loginStep()}))
	for _, tc := range []struct {
		list string
		want int
	}{{"rat,clerk", exitOK}, {"rat,,clerk", exitInvalid}, {"2.clerk", exitInvalid}} {
		var out, err bytes.Buffer
		if got := run([]string{"-safe-targets", "rat", "-rest-near", tc.list}, strings.NewReader(data), &out, &err); got != tc.want {
			t.Fatalf("%s: %d, %s", tc.list, got, err.String())
		}
	}
}
