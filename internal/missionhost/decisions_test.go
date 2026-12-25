package missionhost

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zax0rz/pawn-harness/internal/gemini"
	"github.com/zax0rz/pawn-harness/internal/mission"
)

// guarded is one hallway with an open way north and a guard to the south.
type guarded struct{ room, reply string }

func (g *guarded) Observe(context.Context) (mission.Observation, error) {
	return mission.Observation{RoomKey: "key-" + g.room, Room: g.room, Gold: 9, Skin: mission.SkinEmpty, Reply: g.reply,
		Exits: []mission.Exit{{Direction: "north"}, {Direction: "south"}}}, nil
}

func (g *guarded) Act(ctx context.Context, cmd string) (mission.Observation, error) {
	switch cmd {
	case "move south":
		g.reply = `The guard says "halt", and blocks your way.`
	case "move north":
		g.room, g.reply = "Vestibule", "Vestibule\nIt is round."
	}
	return g.Observe(ctx)
}

func TestDecisionsShowOddsAndWhatTheGameSaid(t *testing.T) {
	ctx := context.Background()
	s, err := mission.Open(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	h := New(s, nil)
	ps, err := h.Assign(ctx, AssignRequest{World: "w", Character: "c", Goal: GoalWaterBread, MaxSteps: 30, MaxSpend: 5, Deadline: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	if err != nil {
		t.Fatal(err)
	}
	// The real chooser reports the odds, so the test covers that path too.
	next := ""
	chooser := NewChooser(LiveConfig{APIKey: "k", MaxCalls: 9}, func(_ context.Context, _, _, _ string, crit map[string]string) (gemini.Result, error) {
		odds := map[string]float64{}
		for o := range crit {
			odds[o] = 0
		}
		odds[next], odds["escalate"] = 0.75, 0.25
		return gemini.Result{Choice: next, Confidence: 0.75, Probabilities: odds}, nil
	})
	w := &guarded{room: "Hallway"}
	for _, next = range []string{"look", "look", "move south", "ask for help"} {
		if _, err := h.Engine().Step(ctx, ps.ID, w, mission.PolicyFunc(func(ctx context.Context, r mission.Request) (string, error) {
			return chooser.Choose(ctx, "page", r.Options)
		})); err != nil {
			t.Fatal(next, err)
		}
	}
	if _, err := h.Answer(ctx, AnswerRequest{ID: ps.ID, Text: "Go north."}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Engine().Step(ctx, ps.ID, w, mission.PolicyFunc(func(context.Context, mission.Request) (string, error) { return "move north", nil })); err != nil {
		t.Fatal(err)
	}
	res, err := h.Decisions(ctx, DecisionsRequest{World: "w", Character: "c"})
	if err != nil || res.ID != ps.ID || len(res.Decisions) != 5 {
		t.Fatalf("%+v %v", res, err)
	}
	south := res.Decisions[2]
	odds := map[string]float64{}
	for _, o := range south.Options {
		if o.Odds == nil {
			t.Fatalf("no odds for %q", o.Option)
		}
		odds[o.Option] = *o.Odds
	}
	if south.Choice != "move south" || south.Room != "Hallway" || south.Result != "no movement" || odds["move south"] != 0.75 || south.Model != gemini.Model ||
		south.Reply != `The guard says "halt", and blocks your way.` {
		t.Errorf("south = %+v", south)
	}
	ask := res.Decisions[3]
	if !strings.Contains(ask.Question, `The game said: "The guard says 'halt', and blocks your way."`) || ask.Answer != "Go north." {
		t.Errorf("ask = %+v", ask)
	}
	north := res.Decisions[4]
	if north.Result != "moved" || north.After != "Vestibule" || len(north.Options) == 0 || north.Options[0].Odds != nil {
		t.Errorf("a policy without odds: %+v", north)
	}
	// Neither other operation may pick up what only this one carries.
	evs, err := h.Events(ctx, EventsRequest{ID: ps.ID})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs.Events {
		if e.Action != mission.OptAsk && strings.Contains(e.Reason, "guard") {
			t.Errorf("reply in the public feed: %+v", e)
		}
	}
	for _, bad := range []DecisionsRequest{{}, {World: "w"}, {ID: "../x y"}, {World: "w", Character: "c", At: "noon"}} {
		if _, err := h.Decisions(ctx, bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	for _, none := range []DecisionsRequest{{World: "w", Character: "other"}, {World: "w", Character: "c", At: "2001-01-01T00:00:00Z"}} {
		if res, err := h.Decisions(ctx, none); err != nil || res.ID != "" || len(res.Decisions) != 0 {
			t.Errorf("%+v: %+v %v", none, res, err)
		}
	}
}

// A policy failure still leaves the menu it failed on, and nothing else.
func TestDecisionsKeepAFailedChoice(t *testing.T) {
	ctx := context.Background()
	h, ps, w := openHelpHost(t)
	_, err := h.Engine().Step(ctx, ps.ID, w, mission.PolicyFunc(func(context.Context, mission.Request) (string, error) { return "", errors.New("down") }))
	if err == nil {
		t.Fatal("policy failure was silent")
	}
	res, err := h.Decisions(ctx, DecisionsRequest{ID: ps.ID})
	if err != nil || len(res.Decisions) != 1 || res.Decisions[0].Blocked != "policy error" || res.Decisions[0].Choice != "" || len(res.Decisions[0].Options) == 0 {
		t.Fatalf("%+v %v", res, err)
	}
}
