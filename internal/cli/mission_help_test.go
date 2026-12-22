package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/mission"
	"github.com/zax0rz/pawn-harness/internal/missionhost"
	"github.com/zax0rz/pawn-harness/internal/missionhost/missiontest"
)

type still struct{}

func (still) Observe(context.Context) (mission.Observation, error) {
	return mission.Observation{RoomKey: "k1", Room: "Lane", Skin: "empty"}, nil
}
func (s still) Act(ctx context.Context, _ string) (mission.Observation, error) { return s.Observe(ctx) }

func TestMissionAnswerAndWaitCLI(t *testing.T) {
	eng := missiontest.New()
	open := func() (*missionhost.Host, error) { return missionhost.New(eng, nil), nil }
	st, err := eng.Start(context.Background(), mission.Spec{Scope: mission.Scope{World: "synthetic-a", Character: "c"}, Goal: "water-bread", MaxSteps: 9})
	if err != nil {
		t.Fatal(err)
	}
	ask := mission.PolicyFunc(func(context.Context, mission.Request) (string, error) { return mission.OptAsk, nil })
	if _, err := eng.Step(context.Background(), st.ID, still{}, ask); err != nil {
		t.Fatal(err)
	}
	id := `"id":"` + st.ID + `"`
	for _, c := range []struct {
		op, in, want string
		code         int
	}{
		{"mission.wait", `{` + id + `}`, `"why":"needs_help"`, 0},
		{"mission.answer", `{` + id + `,"note":"x"}`, "", 2},
		{"mission.answer", `{` + id + `,"text":"Go north."}`, `"needs_help":false`, 0},
		{"mission.answer", `{` + id + `,"text":"Again."}`, "", 4},
		{"mission.wait", `{` + id + `,"timeout_s":1}`, `"why":"timeout"`, 0},
		{"mission.wait", `{` + id + `,"timeout_s":-1}`, "", 2},
	} {
		code, out := runMissionCLI(t, open, c.op, c.in)
		if code != c.code || !strings.Contains(out, c.want) {
			t.Errorf("%s %s: %d %s", c.op, c.in, code, out)
		}
	}
}
