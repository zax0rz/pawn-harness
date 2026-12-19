package mcpserver_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zax0rz/pawn-harness/internal/cli"
	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/mcpserver"
)

func connectTestMCP(t *testing.T, dbPath string) (*mcp.ClientSession, *harness.Service) {
	t.Helper()
	ctx := context.Background()
	svc := harness.NewService(dbPath)
	server := mcpserver.New(svc, nil)
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0.1.0"}, nil)

	t1, t2 := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, t1, nil)
	if err != nil {
		t.Fatalf("server.Connect: %v", err)
	}
	clientSession, err := client.Connect(ctx, t2, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	t.Cleanup(func() {
		_ = clientSession.Close()
		_ = serverSession.Close()
		_ = svc.Close()
	})
	return clientSession, svc
}

func decodeToolResult[T any](t *testing.T, res *mcp.CallToolResult) T {
	t.Helper()
	if res.IsError {
		t.Fatalf("unexpected tool error: %+v", res.Content)
	}
	if len(res.Content) == 0 {
		t.Fatalf("empty tool content")
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("expected TextContent, got %T", res.Content[0])
	}
	var out T
	if err := json.Unmarshal([]byte(tc.Text), &out); err != nil {
		t.Fatalf("unmarshal tool output %q: %v", tc.Text, err)
	}
	return out
}

func TestMCPToolsMatchServiceSchemaAndSemantics(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "mcp.db")
	session, _ := connectTestMCP(t, dbPath)

	// Verify exact 20 registered tools (6 run, 8 session and 6 objective operations).
	listRes, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var names []string
	for _, tool := range listRes.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	wantNames := []string{
		"assign", "capabilities", "events", "intervene", "observe", "review",
		"session.attach", "session.events", "session.list", "session.pause",
		"session.resume", "session.shop", "session.start", "session.stop",
		"objective.attach", "objective.finish", "objective.pause",
		"objective.resume", "objective.start", "objective.stop",
	}
	slices.Sort(wantNames)
	if !reflect.DeepEqual(names, wantNames) {
		t.Fatalf("MCP tool names = %v, want %v", names, wantNames)
	}

	// capabilities
	capRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "capabilities",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("call capabilities: %v", err)
	}
	caps := decodeToolResult[harness.CapabilitiesResult](t, capRes)
	if caps.Fixture != harness.FixtureName || caps.SchemaVersion != 1 {
		t.Fatalf("unexpected capabilities: %+v", caps)
	}

	// assign
	assignRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "assign",
		Arguments: map[string]any{
			"request_id":    "m1",
			"character_id":  "scout",
			"objective":     "buy bread",
			"max_decisions": 3,
		},
	})
	if err != nil {
		t.Fatalf("call assign: %v", err)
	}
	assigned := decodeToolResult[harness.RunState](t, assignRes)
	if assigned.Revision != 1 || assigned.Status != harness.StatusBlocked || assigned.Commands != 0 {
		t.Fatalf("unexpected assign result: %+v", assigned)
	}

	// observe
	obsRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "observe",
		Arguments: map[string]any{"run_id": assigned.RunID},
	})
	if err != nil {
		t.Fatalf("call observe: %v", err)
	}
	observed := decodeToolResult[harness.RunState](t, obsRes)
	if !reflect.DeepEqual(observed, assigned) {
		t.Fatalf("observe mismatch: %+v vs %+v", observed, assigned)
	}

	// intervene with missing gold -> IsError
	missRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "intervene",
		Arguments: map[string]any{
			"run_id":            assigned.RunID,
			"request_id":        "m2-miss",
			"expected_revision": 1,
		},
	})
	if err != nil {
		t.Fatalf("call intervene missing gold: %v", err)
	}
	if !missRes.IsError {
		t.Fatalf("expected IsError for missing gold")
	}

	// intervene with gold=0 -> valid, blocked
	zeroRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "intervene",
		Arguments: map[string]any{
			"run_id":            assigned.RunID,
			"request_id":        "m2-zero",
			"expected_revision": 1,
			"gold":              0,
		},
	})
	if err != nil {
		t.Fatalf("call intervene gold=0: %v", err)
	}
	afterZero := decodeToolResult[harness.RunState](t, zeroRes)
	if afterZero.Revision != 2 || afterZero.Status != harness.StatusBlocked || afterZero.State.Gold == nil || *afterZero.State.Gold != 0 {
		t.Fatalf("unexpected gold=0 state: %+v", afterZero)
	}

	// intervene with gold=5 -> succeeded
	okRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "intervene",
		Arguments: map[string]any{
			"run_id":            assigned.RunID,
			"request_id":        "m3-five",
			"expected_revision": 2,
			"gold":              5,
		},
	})
	if err != nil {
		t.Fatalf("call intervene gold=5: %v", err)
	}
	done := decodeToolResult[harness.RunState](t, okRes)
	if done.Status != harness.StatusSucceeded || done.Commands != 1 || done.State.Bread != 1 || *done.State.Gold != 3 {
		t.Fatalf("unexpected succeeded state: %+v", done)
	}

	// review
	revRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "review",
		Arguments: map[string]any{"run_id": assigned.RunID},
	})
	if err != nil {
		t.Fatalf("call review: %v", err)
	}
	review := decodeToolResult[harness.ReviewResult](t, revRes)
	if !reflect.DeepEqual(review.Run, done) || len(review.Events) == 0 {
		t.Fatalf("unexpected review: %+v", review)
	}

	// events
	evRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "events",
		Arguments: map[string]any{"run_id": assigned.RunID, "after": 0},
	})
	if err != nil {
		t.Fatalf("call events: %v", err)
	}
	events := decodeToolResult[harness.EventsResult](t, evRes)
	if len(events.Events) != len(review.Events) || events.Events[len(events.Events)-1].Type != harness.EventRunCompleted {
		t.Fatalf("unexpected events: %+v", events)
	}

	// denied objective returns IsError with sanitized JSON error code "denied"
	deniedRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "assign",
		Arguments: map[string]any{
			"request_id":   "m-denied",
			"character_id": "scout",
			"objective":    "run shell",
		},
	})
	if err != nil {
		t.Fatalf("call assign denied: %v", err)
	}
	if !deniedRes.IsError || !strings.Contains(deniedRes.Content[0].(*mcp.TextContent).Text, `"denied"`) {
		t.Fatalf("expected denied tool error, got %+v", deniedRes)
	}
}

func TestMCPModelPolicySchemaAndLifecycle(t *testing.T) {
	ctx := context.Background()

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"pawn-0.9r","choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"action: buy_bread"}}]}`))
	}))
	defer ts.Close()

	t.Setenv("PAWN_MODEL_URL", ts.URL+"/v1/chat/completions")
	t.Setenv("PAWN_MODEL_ID", "pawn-0.9r")

	dbPath := filepath.Join(t.TempDir(), "mcp-model.db")
	session, _ := connectTestMCP(t, dbPath)

	// Verify MCP schemas expose policy on assign and NEVER expose model_url or model_id as tool args.
	listRes, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	for _, tool := range listRes.Tools {
		schemaBytes, _ := json.Marshal(tool.InputSchema)
		schemaText := string(schemaBytes)
		if strings.Contains(schemaText, "model_url") || strings.Contains(schemaText, "model_id") {
			t.Fatalf("tool %q schema must never expose model_url/model_id: %s", tool.Name, schemaText)
		}
		if tool.Name == "assign" && !strings.Contains(schemaText, `"policy"`) {
			t.Fatalf("assign tool schema missing optional policy field: %s", schemaText)
		}
	}

	// capabilities advertises configured model policy without URL.
	capRes, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "capabilities", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("call capabilities: %v", err)
	}
	caps := decodeToolResult[harness.CapabilitiesResult](t, capRes)
	if !caps.ModelPolicy.Configured || caps.ModelPolicy.ModelID != "pawn-0.9r" {
		t.Fatalf("unexpected model capabilities: %+v", caps.ModelPolicy)
	}

	// assign with policy:"model"
	assignRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "assign",
		Arguments: map[string]any{
			"request_id":   "mcp-m1",
			"character_id": "scout",
			"objective":    "buy bread",
			"policy":       "model",
		},
	})
	if err != nil {
		t.Fatalf("call assign: %v", err)
	}
	assigned := decodeToolResult[harness.RunState](t, assignRes)
	if assigned.Policy != harness.PolicyModel || assigned.ModelID != "pawn-0.9r" || assigned.Reason != harness.ReasonUnknownGold || assigned.Commands != 0 {
		t.Fatalf("unexpected model assign state: %+v", assigned)
	}

	// intervene with gold=5 -> succeeds via model!
	intRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "intervene",
		Arguments: map[string]any{
			"run_id":            assigned.RunID,
			"request_id":        "mcp-m2",
			"expected_revision": 1,
			"gold":              5,
		},
	})
	if err != nil {
		t.Fatalf("call intervene: %v", err)
	}
	done := decodeToolResult[harness.RunState](t, intRes)
	if done.Status != harness.StatusSucceeded || done.Commands != 1 || done.State.Bread != 1 || *done.State.Gold != 3 {
		t.Fatalf("unexpected model done state: %+v", done)
	}

	// review records model.attempt and never leaks URL.
	revRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "review",
		Arguments: map[string]any{"run_id": assigned.RunID},
	})
	if err != nil {
		t.Fatalf("call review: %v", err)
	}
	rev := decodeToolResult[harness.ReviewResult](t, revRes)
	revJSON, _ := json.Marshal(rev)
	if !strings.Contains(string(revJSON), `"model.attempt"`) || strings.Contains(string(revJSON), "127.0.0.1") {
		t.Fatalf("unexpected review trace: %s", revJSON)
	}
}

func TestMCPSessionToolsLifecycleAndErrors(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "mcp-sessions.db")
	session, _ := connectTestMCP(t, dbPath)

	// capabilities advertises sessions.v1
	capRes, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "capabilities", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("call capabilities: %v", err)
	}
	caps := decodeToolResult[harness.CapabilitiesResult](t, capRes)
	if caps.Sessions.Version != "sessions.v1" {
		t.Fatalf("expected sessions.v1, got %+v", caps.Sessions)
	}

	// session.start
	startRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "session.start",
		Arguments: map[string]any{"request_id": "ms-1", "character_id": "scout"},
	})
	if err != nil {
		t.Fatalf("call session.start: %v", err)
	}
	started := decodeToolResult[harness.SessionSnapshot](t, startRes)
	if started.Status != harness.SessionStatusIdle || started.Revision != 1 || started.Cursor != 1 {
		t.Fatalf("unexpected start snapshot: %+v", started)
	}

	// session-bound assign with model policy -> IsError denied
	deniedRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "assign",
		Arguments: map[string]any{
			"request_id":                "ms-denied",
			"character_id":              "scout",
			"objective":                 "buy bread",
			"policy":                    "model",
			"session_id":                started.SessionID,
			"expected_session_revision": 1,
		},
	})
	if err != nil {
		t.Fatalf("call assign denied: %v", err)
	}
	if !deniedRes.IsError || !strings.Contains(deniedRes.Content[0].(*mcp.TextContent).Text, `"denied"`) {
		t.Fatalf("expected denied error for session model policy, got %+v", deniedRes)
	}

	// session-bound assign -> RunState
	assignRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "assign",
		Arguments: map[string]any{
			"request_id":                "ms-a1",
			"character_id":              "scout",
			"objective":                 "buy bread",
			"session_id":                started.SessionID,
			"expected_session_revision": 1,
		},
	})
	if err != nil {
		t.Fatalf("call assign: %v", err)
	}
	run1 := decodeToolResult[harness.RunState](t, assignRes)
	if run1.Status != harness.StatusBlocked || run1.Commands != 0 {
		t.Fatalf("unexpected run1: %+v", run1)
	}

	// session.pause
	pauseRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "session.pause",
		Arguments: map[string]any{
			"session_id":        started.SessionID,
			"request_id":        "ms-p1",
			"expected_revision": 2,
		},
	})
	if err != nil {
		t.Fatalf("call session.pause: %v", err)
	}
	paused := decodeToolResult[harness.SessionSnapshot](t, pauseRes)
	if paused.Status != harness.SessionStatusPaused || paused.Revision != 3 {
		t.Fatalf("unexpected paused snapshot: %+v", paused)
	}

	// intervene while paused -> IsError conflict
	blockedInt, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "intervene",
		Arguments: map[string]any{
			"run_id":            run1.RunID,
			"request_id":        "ms-int-paused",
			"expected_revision": 1,
			"gold":              5,
		},
	})
	if err != nil {
		t.Fatalf("call intervene paused: %v", err)
	}
	if !blockedInt.IsError || !strings.Contains(blockedInt.Content[0].(*mcp.TextContent).Text, `"conflict"`) {
		t.Fatalf("expected conflict error while paused, got %+v", blockedInt)
	}

	// session.resume -> active without new commands
	resumeRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "session.resume",
		Arguments: map[string]any{
			"session_id":        started.SessionID,
			"request_id":        "ms-r1",
			"expected_revision": 3,
		},
	})
	if err != nil {
		t.Fatalf("call session.resume: %v", err)
	}
	resumed := decodeToolResult[harness.SessionSnapshot](t, resumeRes)
	if resumed.Status != harness.SessionStatusActive || resumed.Run == nil || resumed.Run.Commands != 0 {
		t.Fatalf("unexpected resumed snapshot: %+v", resumed)
	}

	// session.stop while active -> cancels pending run
	stopRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "session.stop",
		Arguments: map[string]any{
			"session_id":        started.SessionID,
			"request_id":        "ms-stop",
			"expected_revision": 4,
		},
	})
	if err != nil {
		t.Fatalf("call session.stop: %v", err)
	}
	stopped := decodeToolResult[harness.SessionSnapshot](t, stopRes)
	if stopped.Status != harness.SessionStatusStopped || stopped.Run == nil || stopped.Run.Status != harness.StatusCancelled {
		t.Fatalf("unexpected stopped snapshot: %+v", stopped)
	}

	// session.attach and session.list and session.events on stopped session
	attRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "session.attach",
		Arguments: map[string]any{"session_id": started.SessionID},
	})
	if err != nil {
		t.Fatalf("call session.attach: %v", err)
	}
	att := decodeToolResult[harness.SessionSnapshot](t, attRes)
	if !reflect.DeepEqual(att, stopped) {
		t.Fatalf("attach mismatch: %+v vs %+v", att, stopped)
	}

	listRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "session.list",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("call session.list: %v", err)
	}
	listed := decodeToolResult[harness.SessionListResult](t, listRes)
	if len(listed.Sessions) != 1 || listed.Sessions[0].SessionID != started.SessionID {
		t.Fatalf("unexpected list result: %+v", listed)
	}

	evRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "session.events",
		Arguments: map[string]any{"session_id": started.SessionID, "after": 0},
	})
	if err != nil {
		t.Fatalf("call session.events: %v", err)
	}
	evs := decodeToolResult[harness.SessionEventsResult](t, evRes)
	if len(evs.Events) == 0 || evs.NextCursor != stopped.Cursor {
		t.Fatalf("unexpected session.events: %+v", evs)
	}

	// impossible future cursor -> IsError invalid
	futRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "session.events",
		Arguments: map[string]any{"session_id": started.SessionID, "after": stopped.Cursor + 5},
	})
	if err != nil {
		t.Fatalf("call session.events future: %v", err)
	}
	if !futRes.IsError || !strings.Contains(futRes.Content[0].(*mcp.TextContent).Text, `"invalid"`) {
		t.Fatalf("expected invalid error for future cursor, got %+v", futRes)
	}
}

func TestMCPBackgroundCapabilitiesSchemaAndAssignContract(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "mcp-bg.db")
	session, svc := connectTestMCP(t, dbPath)

	// Verify capabilities advertises background.v1 additively.
	capRes, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "capabilities", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("call capabilities: %v", err)
	}
	caps := decodeToolResult[harness.CapabilitiesResult](t, capRes)
	if caps.Background.Version != harness.BackgroundVersion || !caps.Background.OptInOnly || !caps.Background.SessionBound {
		t.Fatalf("unexpected background capabilities: %+v", caps.Background)
	}

	// Verify assign schema exposes optional background.fixture_gold without leaking model_url/model_id.
	listRes, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	foundAssign := false
	for _, tool := range listRes.Tools {
		if tool.Name == "assign" {
			foundAssign = true
			schemaBytes, _ := json.Marshal(tool.InputSchema)
			schemaText := string(schemaBytes)
			if !strings.Contains(schemaText, `"background"`) || !strings.Contains(schemaText, `"fixture_gold"`) {
				t.Fatalf("assign schema missing background.fixture_gold: %s", schemaText)
			}
		}
	}
	if !foundAssign {
		t.Fatalf("assign tool not found")
	}

	// Start a session.
	startRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "session.start",
		Arguments: map[string]any{"request_id": "mbg-s1", "character_id": "scout"},
	})
	if err != nil {
		t.Fatalf("session.start: %v", err)
	}
	started := decodeToolResult[harness.SessionSnapshot](t, startRes)

	// Invalid / standalone / model-policy background requests rejected via MCP.
	for _, tc := range []struct {
		name     string
		args     map[string]any
		wantCode string
	}{
		{
			name: "missing_fixture_gold",
			args: map[string]any{
				"request_id": "mbg-e1", "character_id": "scout", "objective": "buy bread",
				"session_id": started.SessionID, "expected_session_revision": 1,
				"background": map[string]any{},
			},
			wantCode: "invalid",
		},
		{
			name: "neg_fixture_gold",
			args: map[string]any{
				"request_id": "mbg-e2", "character_id": "scout", "objective": "buy bread",
				"session_id": started.SessionID, "expected_session_revision": 1,
				"background": map[string]any{"fixture_gold": -1},
			},
			wantCode: "invalid",
		},
		{
			name: "over_fixture_gold",
			args: map[string]any{
				"request_id": "mbg-e3", "character_id": "scout", "objective": "buy bread",
				"session_id": started.SessionID, "expected_session_revision": 1,
				"background": map[string]any{"fixture_gold": 1000001},
			},
			wantCode: "invalid",
		},
		{
			name: "float_fixture_gold",
			args: map[string]any{
				"request_id": "mbg-e3f", "character_id": "scout", "objective": "buy bread",
				"session_id": started.SessionID, "expected_session_revision": 1,
				"background": map[string]any{"fixture_gold": 5.5},
			},
			wantCode: "invalid",
		},
		{
			name: "string_fixture_gold",
			args: map[string]any{
				"request_id": "mbg-e3s", "character_id": "scout", "objective": "buy bread",
				"session_id": started.SessionID, "expected_session_revision": 1,
				"background": map[string]any{"fixture_gold": "5"},
			},
			wantCode: "invalid",
		},
		{
			name: "unknown_nested_field",
			args: map[string]any{
				"request_id": "mbg-e3u", "character_id": "scout", "objective": "buy bread",
				"session_id": started.SessionID, "expected_session_revision": 1,
				"background": map[string]any{"fixture_gold": 5, "extra": 1},
			},
			wantCode: "invalid",
		},
		{
			name: "standalone",
			args: map[string]any{
				"request_id": "mbg-e4", "character_id": "scout", "objective": "buy bread",
				"background": map[string]any{"fixture_gold": 5},
			},
			wantCode: "invalid",
		},
		{
			name: "model_policy",
			args: map[string]any{
				"request_id": "mbg-e5", "character_id": "scout", "objective": "buy bread",
				"policy": "model", "session_id": started.SessionID, "expected_session_revision": 1,
				"background": map[string]any{"fixture_gold": 5},
			},
			wantCode: "denied",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "assign", Arguments: tc.args})
			if err != nil {
				t.Fatalf("CallTool(%s) protocol error: %v", tc.name, err)
			}
			if !res.IsError {
				t.Fatalf("CallTool(%s) expected IsError", tc.name)
			}
			if tc.wantCode == "denied" {
				tcText := res.Content[0].(*mcp.TextContent).Text
				if !strings.Contains(tcText, `"denied"`) {
					t.Fatalf("CallTool(%s) got %s, want denied", tc.name, tcText)
				}
			}
		})
	}

	// Valid background assign via MCP -> returns blocked run (not executed inline).
	assignRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "assign",
		Arguments: map[string]any{
			"request_id":                "mbg-a1",
			"character_id":              "scout",
			"objective":                 "buy bread",
			"session_id":                started.SessionID,
			"expected_session_revision": 1,
			"background":                map[string]any{"fixture_gold": 5},
		},
	})
	if err != nil {
		t.Fatalf("assign bg: %v", err)
	}
	run := decodeToolResult[harness.RunState](t, assignRes)
	if run.Status != harness.StatusBlocked || run.Reason != harness.ReasonUnknownGold || run.Commands != 0 || run.Decisions != 1 {
		t.Fatalf("unexpected MCP bg assign result: %+v", run)
	}

	// Drain via worker and verify MCP attach sees succeeded + idle + one worker.observation.
	if _, err := svc.DrainBackground(ctx); err != nil {
		t.Fatalf("DrainBackground: %v", err)
	}
	attRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "session.attach",
		Arguments: map[string]any{"session_id": started.SessionID},
	})
	if err != nil {
		t.Fatalf("session.attach: %v", err)
	}
	att := decodeToolResult[harness.SessionSnapshot](t, attRes)
	if att.Status != harness.SessionStatusIdle || att.Run == nil || att.Run.Status != harness.StatusSucceeded || att.Run.Commands != 1 {
		t.Fatalf("unexpected MCP attach after worker drain: %+v", att)
	}
}

func TestMCPSessionShopSchemaContractAndInterveneIsolation(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "mcp-shop.db")
	session, _ := connectTestMCP(t, dbPath)

	// Verify session.shop tool schema exposes ONLY session_id, request_id, expected_revision.
	listRes, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	foundShop := false
	for _, tool := range listRes.Tools {
		if tool.Name == "session.shop" {
			foundShop = true
			schemaBytes, _ := json.Marshal(tool.InputSchema)
			schemaText := string(schemaBytes)
			for _, reqField := range []string{`"session_id"`, `"request_id"`, `"expected_revision"`} {
				if !strings.Contains(schemaText, reqField) {
					t.Fatalf("session.shop schema missing %s: %s", reqField, schemaText)
				}
			}
			for _, forbidden := range []string{"password", "pass", "credential", "path", "model", "command", "host", "port"} {
				if strings.Contains(strings.ToLower(schemaText), forbidden) {
					t.Fatalf("session.shop schema must not expose %q: %s", forbidden, schemaText)
				}
			}
		}
	}
	if !foundShop {
		t.Fatalf("session.shop tool not registered")
	}

	// Start idle session.
	startRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "session.start",
		Arguments: map[string]any{"request_id": "msh-s1", "character_id": "scout"},
	})
	if err != nil {
		t.Fatalf("session.start: %v", err)
	}
	started := decodeToolResult[harness.SessionSnapshot](t, startRes)

	// Reject unknown fields (e.g. command / credentials).
	badRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "session.shop",
		Arguments: map[string]any{
			"session_id":        started.SessionID,
			"request_id":        "msh-bad",
			"expected_revision": 1,
			"command":           "buy bread",
		},
	})
	if err != nil {
		t.Fatalf("session.shop bad args protocol err: %v", err)
	}
	if !badRes.IsError {
		t.Fatalf("expected IsError for extra field on session.shop")
	}

	// Valid session.shop -> SessionSnapshot with run_id and active status.
	shopRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "session.shop",
		Arguments: map[string]any{
			"session_id":        started.SessionID,
			"request_id":        "msh-1",
			"expected_revision": 1,
		},
	})
	if err != nil {
		t.Fatalf("session.shop: %v", err)
	}
	snap := decodeToolResult[harness.SessionSnapshot](t, shopRes)
	if snap.Status != harness.SessionStatusActive || snap.RunID == "" || snap.Run == nil || snap.Run.Status != harness.StatusQueued {
		t.Fatalf("unexpected session.shop snapshot: %+v", snap)
	}

	// Fixture intervene on shop run -> IsError conflict.
	intRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "intervene",
		Arguments: map[string]any{
			"run_id":            snap.RunID,
			"request_id":        "msh-int",
			"expected_revision": 1,
			"gold":              5,
		},
	})
	if err != nil {
		t.Fatalf("intervene: %v", err)
	}
	if !intRes.IsError || !strings.Contains(intRes.Content[0].(*mcp.TextContent).Text, `"conflict"`) {
		t.Fatalf("expected conflict error on fixture intervene of shop run, got %+v", intRes)
	}
}

func TestGeminiDiscoveryAndMissingGold(t *testing.T) {
	t.Setenv(harness.EnvGeminiKey, "dummy-test-only")
	session, _ := connectTestMCP(t, filepath.Join(t.TempDir(), "gemini.db"))
	call := func(name string, args map[string]any) *mcp.CallToolResult {
		r, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	caps := decodeToolResult[harness.CapabilitiesResult](t, call("capabilities", map[string]any{}))
	if !slices.Contains(caps.SupportedPolicies, harness.PolicyGemini) || caps.OfflineOnly {
		t.Fatal("Gemini not advertised")
	}
	res := call("assign", map[string]any{"request_id": "test-start", "character_id": "scout", "objective": "buy bread", "policy": "gemini"})
	run := decodeToolResult[harness.RunState](t, res)
	if run.ModelID != harness.GeminiModel || run.Commands != 0 || run.Reason != harness.ReasonUnknownGold {
		t.Fatal("missing gold must block")
	}
	t.Setenv(harness.EnvGeminiKey, "")
	denied := call("intervene", map[string]any{"run_id": run.RunID, "request_id": "after-disable", "expected_revision": run.Revision, "gold": 5})
	if !denied.IsError {
		t.Fatal("disabled policy resumed")
	}
}

var idPattern = regexp.MustCompile(`(ses|obj)_[0-9a-f]+`)

func normalizeObjectiveJSON(t *testing.T, raw string) string {
	t.Helper()
	raw = idPattern.ReplaceAllString(raw, "$1_ID")
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("normalize %q: %v", raw, err)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// TestObjectiveCLIMCPParity runs the same operations through the CLI and MCP on
// separate stores and requires identical normalized results and error classes.
func TestObjectiveCLIMCPParity(t *testing.T) {
	ctx := context.Background()
	cliSvc := harness.NewService(filepath.Join(t.TempDir(), "cli.db"))
	defer func() { _ = cliSvc.Close() }()
	mcpSess, _ := connectTestMCP(t, filepath.Join(t.TempDir(), "mcp.db"))

	runCLI := func(op string, body map[string]any) (int, string) {
		b, _ := json.Marshal(body)
		var out, errb bytes.Buffer
		code := cli.Run(ctx, cliSvc, []string{op, "--json"}, bytes.NewReader(b), &out, &errb)
		return code, strings.TrimSpace(out.String())
	}
	callMCP := func(op string, body map[string]any) (int, string) {
		res, err := mcpSess.CallTool(ctx, &mcp.CallToolParams{Name: op, Arguments: body})
		if err != nil {
			// Schema validation failures surface as protocol errors: invalid.
			return 2, err.Error()
		}
		if res.IsError {
			var env harness.ErrorEnvelope
			txt := res.Content[0].(*mcp.TextContent).Text
			if err := json.Unmarshal([]byte(txt), &env); err != nil || env.Error == nil {
				// SDK-level schema validation (for example an unknown field) is not an envelope.
				return 2, txt
			}
			return harness.ExitCode(env.Error), txt
		}
		b, _ := json.Marshal(res.StructuredContent)
		return 0, string(b)
	}

	legs := []any{
		map[string]any{"label": "Start", "target": map[string]any{"room_id": "r1"}},
		map[string]any{"label": "End", "target": map[string]any{"room_id": "r2", "room_name": "Hall"}},
	}
	budget := map[string]any{"max_steps": 10, "max_commands": 5}

	var objID, sessID = map[string]string{}, map[string]string{}
	both := func(name, op string, mk func(who string) map[string]any) {
		t.Helper()
		cc, co := runCLI(op, mk("cli"))
		mc, mo := callMCP(op, mk("mcp"))
		if cc != mc {
			t.Fatalf("%s: exit/class mismatch cli=%d (%s) mcp=%d (%s)", name, cc, co, mc, mo)
		}
		if cc != 0 {
			return
		}
		var cs, ms harness.ObjectiveSnapshot
		if err := json.Unmarshal([]byte(co), &cs); err == nil && cs.ObjectiveID != "" {
			objID["cli"] = cs.ObjectiveID
		}
		if err := json.Unmarshal([]byte(mo), &ms); err == nil && ms.ObjectiveID != "" {
			objID["mcp"] = ms.ObjectiveID
		}
		if a, b := normalizeObjectiveJSON(t, co), normalizeObjectiveJSON(t, mo); a != b {
			t.Fatalf("%s: result mismatch\ncli=%s\nmcp=%s", name, a, b)
		}
	}

	both("session.start", "session.start", func(string) map[string]any {
		return map[string]any{"request_id": "p-s", "character_id": "scout"}
	})
	// Learn each side's session id.
	for who, run := range map[string]func(string, map[string]any) (int, string){"cli": runCLI, "mcp": callMCP} {
		_, out := run("session.list", map[string]any{})
		var list struct {
			Sessions []harness.SessionSnapshot `json:"sessions"`
		}
		if err := json.Unmarshal([]byte(out), &list); err != nil || len(list.Sessions) != 1 {
			t.Fatalf("%s session.list %q: %v", who, out, err)
		}
		sessID[who] = list.Sessions[0].SessionID
	}
	startBody := func(who string) map[string]any {
		return map[string]any{"session_id": sessID[who], "request_id": "p-o", "expected_session_revision": 1, "legs": legs, "budget": budget}
	}
	both("objective.start", "objective.start", startBody)
	both("objective.start retry", "objective.start", startBody)
	both("objective.start changed payload", "objective.start", func(who string) map[string]any {
		b := startBody(who)
		b["budget"] = map[string]any{"max_steps": 11, "max_commands": 5}
		return b
	})
	ctl := func(rid string, rev int) func(string) map[string]any {
		return func(who string) map[string]any {
			return map[string]any{"objective_id": objID[who], "request_id": rid, "expected_revision": rev}
		}
	}
	both("attach", "objective.attach", func(who string) map[string]any { return map[string]any{"objective_id": objID[who]} })
	both("pause", "objective.pause", ctl("p-p", 1))
	both("pause retry", "objective.pause", ctl("p-p", 1))
	both("resume stale", "objective.resume", ctl("p-r0", 1))
	both("resume", "objective.resume", ctl("p-r", 2))
	both("finish early", "objective.finish", ctl("p-f", 3))
	both("stop", "objective.stop", ctl("p-x", 4))
	both("stop again", "objective.stop", ctl("p-x2", 5))

	// Unknown fields are invalid on the CLI. MCP schema validation rejects them too.
	cc, _ := runCLI("objective.attach", map[string]any{"objective_id": objID["cli"], "extra": 1})
	mc, _ := callMCP("objective.attach", map[string]any{"objective_id": objID["mcp"], "extra": 1})
	if cc != 2 || mc != 2 {
		t.Fatalf("unknown field: cli=%d mcp=%d, want 2/2", cc, mc)
	}
}
