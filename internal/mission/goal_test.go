package mission

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"
)

func offered(t *testing.T, s *Store, id string, w World, pick string) (Status, []string) {
	t.Helper()
	var opts []string
	st, err := s.Step(t.Context(), id, w, PolicyFunc(func(_ context.Context, r Request) (string, error) {
		opts = r.Options
		return pick, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	return st, opts
}

func TestCleanGoal(t *testing.T) {
	for in, want := range map[string]string{
		GoalWaterBread: GoalWaterBread, " find\nthe  temple ": "find the temple",
		"": "", "water_bread": "", "fly": "", strings.Repeat("go ", MaxGoalRunes): "",
	} {
		got, err := CleanGoal(in)
		if got != want || (err != nil) != (want == "") {
			t.Errorf("CleanGoal(%.20q) = %q, %v", in, got, err)
		}
	}
}

func TestOwnWordsGoalEndsOnlyWhenTheSupervisorAgrees(t *testing.T) {
	s, clock := newTestStore(t, t.TempDir()+"/m.db")
	w := newFakeWorld()
	w.bread, w.skin = 1, SkinFull // an errand would refuse to start like this
	st := mustStart(t, s, testSpec("find the town well.", 20, 0, clock))
	st, opts := offered(t, s, st.ID, w, "move north")
	for _, no := range []string{OptFinish, OptBuy, OptFill, OptHelpBuy, OptHelpFill} {
		if slices.Contains(opts, no) {
			t.Errorf("%q offered at the start: %v", no, opts)
		}
	}
	if st.State != StateActive {
		t.Fatalf("after one move: %+v", st)
	}
	if _, err := s.Confirm(t.Context(), st.ID); !errors.Is(err, ErrNoQuestion) {
		t.Fatalf("agreed with nothing: %v", err)
	}
	st, opts = offered(t, s, st.ID, w, OptFinish)
	if !slices.Contains(opts, OptFinish) || st.State != StatePaused || !st.NeedsHelp() || !st.SaysDone() {
		t.Fatalf("after finish: %v %+v", opts, st)
	}
	if q := st.Help[0]; !q.Done || !strings.HasPrefix(q.Question, "I think this is done: find the town well. In: Market Square.") {
		t.Fatalf("question = %+v", q)
	}
	// Told no: it carries on, knows why, and cannot say it again at once.
	st, err := s.Answer(t.Context(), st.ID, "The well has a rope.")
	if err != nil || st.State != StateActive || st.SaysDone() {
		t.Fatalf("not yet: %+v %v", st, err)
	}
	for i := range claimAfterTries {
		var hist []string
		if _, err := s.Step(t.Context(), st.ID, w, PolicyFunc(func(_ context.Context, r Request) (string, error) {
			opts, hist = r.Options, r.History
			return OptLook, nil
		})); err != nil {
			t.Fatal(err)
		}
		if slices.Contains(opts, OptFinish) {
			t.Fatalf("finish offered %d decisions after a no", i)
		}
		if i == 0 && hist[len(hist)-1] != "finish (your guide says not yet)" {
			t.Fatalf("history = %q", hist)
		}
	}
	if st, _ = offered(t, s, st.ID, w, OptFinish); !st.SaysDone() || len(st.Help) != 2 {
		t.Fatalf("second claim: %+v", st)
	}
	for range 2 { // agreeing twice changes nothing
		if st, err = s.Confirm(t.Context(), st.ID); err != nil || st.State != StateCompleted {
			t.Fatalf("agree: %+v %v", st, err)
		}
	}
}

func TestResumingAClaimMeansNotYet(t *testing.T) {
	s, clock := newTestStore(t, t.TempDir()+"/m.db")
	w := newFakeWorld()
	st := mustStart(t, s, testSpec("find the well", 20, 0, clock))
	offered(t, s, st.ID, w, "move north")
	offered(t, s, st.ID, w, OptFinish)
	for _, verb := range []string{VerbTakeover, VerbResume} {
		if _, err := s.Control(t.Context(), st.ID, verb); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Confirm(t.Context(), st.ID); !errors.Is(err, ErrNoQuestion) {
		t.Fatalf("agreed after resuming: %v", err)
	}
	if _, err := s.Step(t.Context(), st.ID, w, PolicyFunc(func(_ context.Context, r Request) (string, error) {
		if last := r.History[len(r.History)-1]; last != "finish (your guide says not yet)" {
			t.Errorf("history ends %q", last)
		}
		return OptLook, nil
	})); err != nil {
		t.Fatal(err)
	}
}

func TestClaimsDoNotUseUpQuestions(t *testing.T) {
	r := &missionRow{Current: &Observation{RoomKey: "k"}, Spec: Spec{MaxSteps: 9}}
	r.Progress.Help = slices.Repeat([]Help{{Done: true}}, MaxAsks)
	if !r.mayAsk() {
		t.Error("claims were counted as questions")
	}
	r.Progress.Help = slices.Repeat([]Help{{}}, MaxAsks)
	if r.mayAsk() {
		t.Error("questions are not limited")
	}
}

// A version 1 file allows only the two errands. Opening it must keep all it holds.
func TestOpenUpgradesOldGoals(t *testing.T) {
	path := t.TempDir() + "/m.db"
	s, clock := newTestStore(t, path)
	st := mustStart(t, s, testSpec(GoalWaterBread, 20, 40, clock))
	stepN(t, s, st.ID, newFakeWorld(), newScript("move north", OptLook), 2)
	before, err := s.AuditEvents(t.Context(), st.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	old := strings.Replace(missionTableColumns, "CHECK (goal <> '')", "CHECK (goal IN ('water-bread','bread-water'))", 1)
	if old == missionTableColumns {
		t.Fatal("the goal column changed: rewrite this test")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	for _, q := range []string{
		`CREATE TABLE old (` + old + `);`,
		`INSERT INTO old SELECT * FROM missions;`,
		`DROP TABLE missions;`,
		`ALTER TABLE old RENAME TO missions;`,
		`CREATE UNIQUE INDEX idx_missions_open_scope ON missions(world, character) WHERE state IN ('active','paused','takeover','unknown');`,
		`UPDATE mission_meta SET value = '1' WHERE key = 'schema_version';`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(q, err)
		}
	}
	if _, err := db.Exec(`UPDATE missions SET goal = 'find it';`); err == nil {
		t.Fatal("the old table should refuse other goals")
	}
	_ = db.Close()

	for range 2 { // the second open finds nothing left to do
		s, err = Open(path)
		if err != nil {
			t.Fatal(err)
		}
		s.now = clock.Now
		got, err := s.Get(t.Context(), st.ID)
		after, err2 := s.AuditEvents(t.Context(), st.ID, 0)
		choices, err3 := s.Choices(t.Context(), st.ID)
		if errors.Join(err, err2, err3) != nil || got.Steps != 2 || got.Spec.Goal != GoalWaterBread || len(after) != len(before) || len(choices) != 2 {
			t.Fatalf("after the upgrade: %+v, %d events, %d choices, %v", got, len(after), len(choices), errors.Join(err, err2, err3))
		}
		var on int
		if err := s.db.QueryRow(`PRAGMA foreign_keys;`).Scan(&on); err != nil || on != 1 {
			t.Fatalf("foreign keys = %d %v", on, err)
		}
		if _, err := s.db.Exec(`INSERT INTO mission_events(mission_id, seq, revision, kind, at) VALUES ('none', 1, 1, 'control', '');`); err == nil {
			t.Fatal("an event was kept for a mission that does not exist")
		}
		// The rule of one open mission per character survives too.
		if _, err := s.Start(t.Context(), testSpec("find the well", 20, 0, clock)); err == nil {
			t.Fatal("a second open mission started")
		}
		_ = s.Close()
	}
	if s, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	s.now = clock.Now
	if _, err := s.Control(t.Context(), st.ID, VerbStop); err != nil {
		t.Fatal(err)
	}
	mustStart(t, s, testSpec("find the well", 20, 0, clock))
}
