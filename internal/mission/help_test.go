package mission

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func stepN(t *testing.T, s *Store, id string, w World, p Policy, n int) Status {
	t.Helper()
	var st Status
	for range n {
		var err error
		if st, err = s.Step(context.Background(), id, w, p); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

func askingMission(t *testing.T) (*Store, *fakeClock, *fakeWorld, Status) {
	t.Helper()
	s, clock := newTestStore(t, t.TempDir()+"/m.db")
	w := newFakeWorld()
	st := mustStart(t, s, testSpec(GoalWaterBread, 20, 40, clock))
	st = stepN(t, s, st.ID, w, newScript("move north", OptLook, OptLook, OptAsk), 4)
	return s, clock, w, st
}

func TestAskingPausesWithAQuestion(t *testing.T) {
	s, _, w, st := askingMission(t)
	if st.State != StatePaused || st.Reason != ReasonHelp || !st.NeedsHelp() || len(st.Help) != 1 {
		t.Fatalf("after asking: %+v", st)
	}
	q := st.Help[0]
	for _, want := range []string{"fill the water skin", "Market Square", "south", "east", "west", "40 coins", "no bread", "empty", "move north"} {
		if !strings.Contains(q.Question, want) {
			t.Errorf("question lacks %q: %s", want, q.Question)
		}
	}
	if strings.Contains(q.Question, "key-") || q.Answer != "" || q.Step != 4 {
		t.Errorf("question = %+v", q)
	}
	acts := w.actCalls
	if again := stepN(t, s, st.ID, w, newScript("move east"), 1); again.State != StatePaused || w.actCalls != acts {
		t.Fatalf("a waiting mission acted: %+v", again)
	}
}

func TestAnswerResumesAndReachesThePlayer(t *testing.T) {
	s, _, w, st := askingMission(t)
	ctx := context.Background()
	st, err := s.Answer(ctx, st.ID, " The fountain\nis west. ")
	if err != nil || st.State != StateActive || st.NeedsHelp() || st.Help[0].Answer != "The fountain is west." {
		t.Fatalf("answer: %+v %v", st, err)
	}
	cursor := st.Cursor
	if st, err = s.Answer(ctx, st.ID, "The fountain is west."); err != nil || st.Cursor != cursor {
		t.Fatalf("a repeated answer should change nothing: %+v %v", st, err)
	}
	var seen []Help
	if _, err = s.Step(ctx, st.ID, w, PolicyFunc(func(_ context.Context, r Request) (string, error) {
		seen = r.Help
		return "move west", nil
	})); err != nil || w.here != "key-fountain" {
		t.Fatalf("step after the answer: here=%s %v", w.here, err)
	}
	if len(seen) != 1 || seen[0].Answer != "The fountain is west." {
		t.Fatalf("the player saw %+v", seen)
	}
}

func TestAnswerNeedsAnOpenQuestion(t *testing.T) {
	s, _, _, st := askingMission(t)
	ctx := context.Background()
	for _, bad := range []string{"", " \n", strings.Repeat("a", MaxAnswerRunes+1)} {
		if _, err := s.Answer(ctx, st.ID, bad); err == nil {
			t.Errorf("accepted an answer of %d bytes", len(bad))
		}
	}
	// Taking over by hand closes the question.
	if _, err := s.Control(ctx, st.ID, VerbTakeover); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Answer(ctx, st.ID, "west"); !errors.Is(err, ErrNoQuestion) {
		t.Errorf("answer during takeover: %v", err)
	}
	if _, err := s.Control(ctx, st.ID, VerbResume); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Answer(ctx, st.ID, "west"); !errors.Is(err, ErrNoQuestion) {
		t.Errorf("answer after handback: %v", err)
	}
	// An ordinary pause is not a question.
	if _, err := s.Control(ctx, st.ID, VerbPause); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Answer(ctx, st.ID, "west"); !errors.Is(err, ErrNoQuestion) {
		t.Errorf("answer to an ordinary pause: %v", err)
	}
}

func TestAnswerAfterTheDeadlineEndsTheMission(t *testing.T) {
	s, clock, _, st := askingMission(t)
	ctx := context.Background()
	clock.Advance(1000 * time.Hour)
	if st, err := s.Answer(ctx, st.ID, "west"); err != nil || st.State != StateExhausted {
		t.Errorf("answer after the deadline: %+v %v", st, err)
	}
}

func TestAskingIsLimited(t *testing.T) {
	s, clock := newTestStore(t, t.TempDir()+"/m.db")
	w := newFakeWorld()
	st := mustStart(t, s, testSpec(GoalWaterBread, 20, 40, clock))
	for i := range MaxAsks {
		if st = stepN(t, s, st.ID, w, newScript(OptLook, OptLook, OptAsk), 3); !st.NeedsHelp() {
			t.Fatalf("ask %d: %+v", i+1, st)
		}
		if _, err := s.Answer(context.Background(), st.ID, "keep going"); err != nil {
			t.Fatal(err)
		}
	}
	var menu []string
	stepN(t, s, st.ID, w, PolicyFunc(func(_ context.Context, r Request) (string, error) { menu = r.Options; return OptLook, nil }), 1)
	if slices.Contains(menu, OptAsk) || !slices.Contains(menu, OptEscalate) {
		t.Fatalf("menu after the last ask: %v", menu)
	}
}

// An answer with no step left to use it would only end the mission.
func TestAskingIsNotOfferedOnTheLastStep(t *testing.T) {
	s, clock := newTestStore(t, t.TempDir()+"/m.db")
	spec := testSpec(GoalWaterBread, 20, 40, clock)
	spec.MaxSteps = 4
	st := mustStart(t, s, spec)
	var offered []bool
	p := PolicyFunc(func(_ context.Context, r Request) (string, error) {
		offered = append(offered, slices.Contains(r.Options, OptAsk))
		return OptLook, nil
	})
	stepN(t, s, st.ID, newFakeWorld(), p, 4)
	if !slices.Equal(offered, []bool{false, false, true, false}) {
		t.Fatalf("offered = %v", offered)
	}
}

// tries is a mission deciding in one room with one exit.
func tries(here, elsewhere int) *missionRow {
	return &missionRow{Spec: Spec{MaxSteps: 70}, Current: &Observation{RoomKey: "here", Exits: []Exit{{Direction: "north"}}},
		Progress: progress{Tries: map[string]int{"here": here, "there": elsewhere}}}
}

func TestAskingWaitsUntilHeHasTried(t *testing.T) {
	for _, c := range []struct {
		name            string
		here, elsewhere int
		want            bool
	}{
		{"start", 0, 0, false},
		{"second time here", 1, 4, false},
		{"third time here", 2, 0, true},
		{"new ground, not long", 0, 14, false},
		{"new ground, long", 0, 15, true},
	} {
		if got := tries(c.here, c.elsewhere).mayAsk(); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
	trapped := tries(0, 0)
	trapped.Current.Exits = nil
	if !trapped.mayAsk() {
		t.Error("no way out: not offered")
	}
}

// A question or a finished task starts the count again, and pacing brings the
// option back.
func TestTryingStartsAgainAfterNews(t *testing.T) {
	s, clock := newTestStore(t, t.TempDir()+"/m.db")
	w := newFakeWorld()
	st := mustStart(t, s, testSpec(GoalWaterBread, 60, 40, clock))
	var offered []bool
	play := func(actions ...string) {
		t.Helper()
		offered = nil
		for _, a := range actions {
			st = stepN(t, s, st.ID, w, PolicyFunc(func(_ context.Context, r Request) (string, error) {
				offered = append(offered, slices.Contains(r.Options, OptAsk))
				return a, nil
			}), 1)
		}
	}
	play("move north", "move south", "move north", "move south", OptAsk)
	if !slices.Equal(offered, []bool{false, false, false, false, true}) || !st.NeedsHelp() {
		t.Fatalf("pacing: %v %+v", offered, st)
	}
	if _, err := s.Answer(context.Background(), st.ID, "North, then west."); err != nil {
		t.Fatal(err)
	}
	play("move north", "move west", OptLook, OptLook, OptFill, OptLook)
	if !slices.Equal(offered, []bool{false, false, false, false, true, false}) || st.Current.Skin != SkinFull {
		t.Fatalf("after an answer, then water: %v %+v", offered, st.Current)
	}
}
