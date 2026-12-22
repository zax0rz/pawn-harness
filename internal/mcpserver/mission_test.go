package mcpserver_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/mcpserver"
	"github.com/zax0rz/pawn-harness/internal/missionhost"
	"github.com/zax0rz/pawn-harness/internal/missionhost/missiontest"
)

func connectMission(t *testing.T, h *missionhost.Host) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	svc := harness.NewService(filepath.Join(t.TempDir(), "x.db"))
	server := mcpserver.New(svc, nil)
	if h != nil {
		mcpserver.EnableMission(server, h)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0.1.0"}, nil)
	t1, t2 := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, t1, nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := client.Connect(ctx, t2, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close(); _ = ss.Close(); _ = svc.Close() })
	return cs
}

func callMission[T any](t *testing.T, cs *mcp.ClientSession, name string, args any) (T, *mcp.CallToolResult) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var out T
	if !res.IsError {
		out = decodeToolResult[T](t, res)
	}
	return out, res
}

func TestMissionToolsOptIn(t *testing.T) {
	cs := connectMission(t, nil)
	list, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range list.Tools {
		if strings.HasPrefix(tool.Name, "mission.") {
			t.Fatalf("mission tool %s registered without opt-in", tool.Name)
		}
	}
}

func TestMissionToolsReattachWithCursor(t *testing.T) {
	eng := missiontest.New()
	h := missionhost.New(eng, func() time.Time { return time.Date(2026, 12, 21, 3, 0, 0, 0, time.UTC) })
	cs := connectMission(t, h)

	list, _ := cs.ListTools(context.Background(), nil)
	want := map[string]bool{"mission.assign": false, "mission.status": false, "mission.events": false, "mission.answer": false, "mission.pause": false, "mission.resume": false, "mission.stop": false, "mission.takeover": false}
	for _, tool := range list.Tools {
		if _, ok := want[tool.Name]; ok {
			want[tool.Name] = true
			b, _ := json.Marshal(tool.InputSchema)
			if strings.Contains(string(b), "path") || strings.Contains(string(b), "key") {
				t.Fatalf("%s schema exposes a path or key field: %s", tool.Name, b)
			}
		}
	}
	for n, ok := range want {
		if !ok {
			t.Fatalf("tool %s missing", n)
		}
	}

	st, res := callMission[missionhost.PublicStatus](t, cs, "mission.assign", map[string]any{
		"world": "synthetic-a", "character": "c1", "goal": "bread-water", "max_steps": 30, "max_spend": 10, "deadline": "2026-12-21T04:00:00Z",
	})
	if res.IsError || st.State != "active" {
		t.Fatalf("assign: %+v", res.Content)
	}
	// Unknown fields (e.g. a client-set path) are rejected by the schema.
	if _, res := callMission[missionhost.PublicStatus](t, cs, "mission.assign", map[string]any{
		"world": "synthetic-a", "character": "c1", "goal": "bread-water", "max_steps": 30, "max_spend": 10, "deadline": "2026-12-21T04:00:00Z", "db_path": "/tmp/x",
	}); !res.IsError {
		t.Fatal("unknown field accepted")
	}

	// A worker in another "process" advances the mission between client sessions.
	db, err := missionhost.OpenSynthDB(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	w, _ := missionhost.NewSynthWorld(db, st.ID, "town")
	pol := missionhost.OraclePolicy{Layout: missionhost.SynthLayouts()["town"]}
	if _, err := missionhost.RunWorker(context.Background(), eng, st.ID, w, pol, missionhost.WorkerOptions{MaxSteps: 2}); err != nil {
		t.Fatal(err)
	}
	page, _ := callMission[missionhost.EventsResult](t, cs, "mission.events", map[string]any{"id": st.ID})
	if len(page.Events) == 0 || page.Terminal {
		t.Fatalf("events: %+v", page)
	}
	cursor := page.NextCursor

	// Reattach: a fresh client session resumes from the saved cursor.
	cs2 := connectMission(t, h)
	paused, _ := callMission[missionhost.PublicStatus](t, cs2, "mission.pause", map[string]any{"id": st.ID})
	if paused.State != "paused" {
		t.Fatalf("pause: %+v", paused)
	}
	if _, res := callMission[missionhost.PublicStatus](t, cs2, "mission.pause", map[string]any{"id": st.ID}); !res.IsError {
		t.Fatal("double pause accepted")
	} else if tc := res.Content[0].(*mcp.TextContent); !strings.Contains(tc.Text, `"conflict"`) {
		t.Fatalf("double pause error: %s", tc.Text)
	}
	acts := w.Actions
	if r, _ := missionhost.RunWorker(context.Background(), eng, st.ID, w, pol, missionhost.WorkerOptions{}); r.Calls != 0 || w.Actions != acts {
		t.Fatal("paused mission dispatched")
	}
	callMission[missionhost.PublicStatus](t, cs2, "mission.resume", map[string]any{"id": st.ID})
	if r, err := missionhost.RunWorker(context.Background(), eng, st.ID, w, pol, missionhost.WorkerOptions{}); err != nil || r.Status.State != "completed" {
		t.Fatalf("finish: %+v %v", r, err)
	}
	rest, _ := callMission[missionhost.EventsResult](t, cs2, "mission.events", map[string]any{"id": st.ID, "after": cursor})
	if len(rest.Events) == 0 || rest.Events[0].Seq != cursor+1 || !rest.Terminal || rest.State != "completed" {
		t.Fatalf("reattached feed: first=%+v terminal=%v", rest.Events, rest.Terminal)
	}
	kinds := map[string]int{}
	for _, ev := range rest.Events {
		kinds[ev.Kind]++
	}
	if kinds["control"] != 2 || kinds["terminal"] != 1 {
		t.Fatalf("kinds after cursor: %v", kinds)
	}
	final, _ := callMission[missionhost.PublicStatus](t, cs2, "mission.status", map[string]any{"id": st.ID})
	if final.Cursor != rest.NextCursor || final.Current == nil || final.Current.AtStart == nil || !*final.Current.AtStart || final.Current.Bread != 1 || final.Current.Skin != "full" {
		t.Fatalf("final status: %+v", final)
	}
	if _, res := callMission[missionhost.PublicStatus](t, cs2, "mission.stop", map[string]any{"id": st.ID}); !res.IsError {
		t.Fatal("stop after completion accepted")
	}
	if _, res := callMission[missionhost.PublicStatus](t, cs2, "mission.status", map[string]any{"id": "missing"}); !res.IsError {
		t.Fatal("unknown id accepted")
	}
}
