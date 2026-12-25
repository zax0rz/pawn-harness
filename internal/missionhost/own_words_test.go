package missionhost

import (
	"context"
	"testing"
	"time"

	"github.com/zax0rz/pawn-harness/internal/mission"
)

func TestAnsweringAClaim(t *testing.T) {
	store, err := mission.Open(t.TempDir() + "/m.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	h := New(store, nil)
	ps, err := h.Assign(t.Context(), AssignRequest{World: "w", Character: "Pip", Goal: "find  the well", MaxSteps: 9, Deadline: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	if err != nil || ps.Goal != "find the well" {
		t.Fatalf("assign: %+v %v", ps, err)
	}
	if _, err := h.Answer(t.Context(), AnswerRequest{ID: ps.ID, Done: true}); err == nil {
		t.Fatal("agreed before any claim")
	}
	w := ownWorld{}
	for _, pick := range []string{"look", "finish"} {
		if _, err := store.Step(t.Context(), ps.ID, w, pickPolicy(pick)); err != nil {
			t.Fatal(err)
		}
	}
	d, err := h.Decisions(t.Context(), DecisionsRequest{ID: ps.ID})
	if err != nil || !d.SaysDone || !d.NeedsHelp || d.Decisions[1].Question == "" {
		t.Fatalf("decisions: %+v %v", d, err)
	}
	if _, err := h.Answer(t.Context(), AnswerRequest{ID: ps.ID, Done: true, Text: "yes"}); err == nil {
		t.Fatal("accepted done and text together")
	}
	if ps, err = h.Answer(t.Context(), AnswerRequest{ID: ps.ID, Done: true}); err != nil || ps.State != "completed" || !ps.Terminal || ps.SaysDone {
		t.Fatalf("agree: %+v %v", ps, err)
	}
}

type ownWorld struct{}

func (ownWorld) Observe(context.Context) (mission.Observation, error) {
	return mission.Observation{RoomKey: "k1", Room: "Lane", Skin: "empty"}, nil
}

func (w ownWorld) Act(ctx context.Context, _ string) (mission.Observation, error) {
	return w.Observe(ctx)
}

func pickPolicy(s string) mission.Policy {
	return mission.PolicyFunc(func(context.Context, mission.Request) (string, error) { return s, nil })
}
