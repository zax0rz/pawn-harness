package mcpserver_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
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

	// Verify exact 6 registered tools.
	listRes, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var names []string
	for _, tool := range listRes.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	wantNames := []string{"assign", "capabilities", "events", "intervene", "observe", "review"}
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
