package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/missionhost"
	"github.com/zax0rz/pawn-harness/internal/missionhost/missiontest"
)

func runMissionCLI(t *testing.T, open MissionOpener, op, in string) (int, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := RunWithMission(context.Background(), harness.NewService(""), open, []string{op, "--json"}, strings.NewReader(in), &out, &errb)
	if strings.Count(out.String(), "\n") != 1 {
		t.Fatalf("%s: want exactly one stdout line, got %q", op, out.String())
	}
	return code, out.String()
}

func TestMissionOpsRequireOptIn(t *testing.T) {
	code, out := runMissionCLI(t, nil, "mission.status", `{"id":"m1"}`)
	if code != 2 || !strings.Contains(out, "unknown operation") {
		t.Fatalf("without opt-in: %d %s", code, out)
	}
}

func TestMissionCLIFlow(t *testing.T) {
	eng := missiontest.New()
	opened := 0
	open := func() (*missionhost.Host, error) {
		opened++
		return missionhost.New(eng, func() time.Time { return time.Date(2026, 12, 21, 3, 0, 0, 0, time.UTC) }), nil
	}
	code, out := runMissionCLI(t, open, "mission.assign", `{"world":"synthetic-a","character":"c","goal":"water-bread","max_steps":20,"max_spend":9,"deadline":"2026-12-21T04:00:00Z"}`)
	if code != 0 {
		t.Fatalf("assign: %d %s", code, out)
	}
	var st missionhost.PublicStatus
	_ = json.Unmarshal([]byte(out), &st)
	if st.ID == "" || st.State != "active" {
		t.Fatalf("assign: %s", out)
	}
	id := `{"id":"` + st.ID + `"}`
	for _, c := range []struct {
		op, in, state string
		code          int
	}{
		{"mission.status", id, "active", 0},
		{"mission.pause", id, "paused", 0},
		{"mission.pause", id, "", 4},
		{"mission.resume", id, "active", 0},
		{"mission.takeover", id, "takeover", 0},
		{"mission.resume", id, "active", 0},
		{"mission.stop", id, "stopped", 0},
		{"mission.takeover", id, "", 4},
		{"mission.status", `{"id":"m1","path":"/x"}`, "", 2},
		{"mission.bogus", id, "", 2},
	} {
		code, out := runMissionCLI(t, open, c.op, c.in)
		if code != c.code || (c.state != "" && !strings.Contains(out, `"state":"`+c.state+`"`)) {
			t.Fatalf("%s %s: %d %s", c.op, c.in, code, out)
		}
	}
	code, out = runMissionCLI(t, open, "mission.events", `{"id":"`+st.ID+`","after":1}`)
	var ev missionhost.EventsResult
	if err := json.Unmarshal([]byte(out), &ev); err != nil || code != 0 || !ev.Terminal || ev.State != "stopped" || ev.NextCursor != 6 || len(ev.Events) != 5 {
		t.Fatalf("events: %d %s", code, out)
	}
	// Invalid input is rejected before the store is opened.
	before := opened
	if code, _ := runMissionCLI(t, open, "mission.assign", `{"world":"w","extra":1}`); code != 2 || opened != before {
		t.Fatalf("strict decode: code %d opened %d->%d", code, before, opened)
	}
}

func TestMissionModelsNeedsNoStore(t *testing.T) {
	t.Setenv("PAWN_GEMINI_API_KEY", "secret-gemini")
	t.Setenv("TYPESAFE_API_KEY", "")
	open := func() (*missionhost.Host, error) {
		t.Fatal("opened the store")
		return nil, nil
	}
	code, out := runMissionCLI(t, open, "mission.models", `{}`)
	if code != 0 || !strings.Contains(out, `"id":"gemini"`) || !strings.Contains(out, `"has_key":true`) || strings.Contains(out, "secret-gemini") {
		t.Fatalf("%d %s", code, out)
	}
	if code, _ = runMissionCLI(t, open, "mission.models", `{"key":"x"}`); code != 2 {
		t.Fatalf("accepted a key: %d", code)
	}
}
