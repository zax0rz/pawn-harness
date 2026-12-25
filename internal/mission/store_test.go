package mission

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOpenRequiresExplicitPath(t *testing.T) {
	if _, err := Open(""); CodeOf(err) != CodeInvalid {
		t.Fatalf("empty path = %v", err)
	}
	if _, err := Open("   "); CodeOf(err) != CodeInvalid {
		t.Fatalf("blank path = %v", err)
	}
	dir := t.TempDir()
	if _, err := Open(dir); CodeOf(err) != CodeUnavailable {
		t.Fatalf("directory path = %v", err)
	}
	nested := filepath.Join(dir, "a", "b", "state.db")
	s, err := Open(nested)
	if err != nil {
		t.Fatalf("nested open: %v", err)
	}
	s.Close()
	if fi, err := os.Stat(nested); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("db file mode %v %v", fi.Mode().Perm(), err)
	}
	if fi, err := os.Stat(filepath.Dir(nested)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("parent mode %v %v", fi.Mode().Perm(), err)
	}
}

// The mission tables never touch user_version or any harness table.
func TestOpenLeavesHarnessSchemaAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shared.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE runs (run_id TEXT PRIMARY KEY); INSERT INTO runs VALUES ('r1');
		PRAGMA user_version = 6;`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	db, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v int
	if err := db.QueryRow(`PRAGMA user_version;`).Scan(&v); err != nil || v != 6 {
		t.Fatalf("user_version = %d %v", v, err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(1) FROM runs;`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("runs rows = %d %v", n, err)
	}
	names := []string{}
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name;`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if strings.Join(names, ",") != "mission_choices,mission_events,mission_meta,missions,runs" {
		t.Fatalf("tables = %v", names)
	}
}

func TestOpenRejectsNewerSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	db, _ := sql.Open("sqlite", path)
	if _, err := db.Exec(`UPDATE mission_meta SET value = '99' WHERE key = 'schema_version';`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if _, err := Open(path); CodeOf(err) != CodeUnavailable || !strings.Contains(err.Error(), "schema") {
		t.Fatalf("newer schema = %v", err)
	}
}

func TestStartValidation(t *testing.T) {
	s, clock := newTestStore(t, filepath.Join(t.TempDir(), "state.db"))
	base := testSpec(GoalWaterBread, 10, 20, clock)
	cases := []struct {
		name   string
		mutate func(sp *Spec)
	}{
		{"no world", func(sp *Spec) { sp.Scope.World = " " }},
		{"no character", func(sp *Spec) { sp.Scope.Character = "" }},
		{"world with newline", func(sp *Spec) { sp.Scope.World = "a\nb" }},
		{"world too long", func(sp *Spec) { sp.Scope.World = strings.Repeat("w", 129) }},
		{"unknown goal", func(sp *Spec) { sp.Goal = "bread" }},
		{"goal case", func(sp *Spec) { sp.Goal = "Water-Bread" }},
		{"zero steps", func(sp *Spec) { sp.MaxSteps = 0 }},
		{"negative steps", func(sp *Spec) { sp.MaxSteps = -1 }},
		{"huge steps", func(sp *Spec) { sp.MaxSteps = maxStepsLimit + 1 }},
		{"negative spend", func(sp *Spec) { sp.MaxSpend = -1 }},
		{"huge spend", func(sp *Spec) { sp.MaxSpend = maxSpendLimit + 1 }},
		{"zero deadline", func(sp *Spec) { sp.Deadline = time.Time{} }},
		{"past deadline", func(sp *Spec) { sp.Deadline = clock.Now().Add(-time.Second) }},
		{"deadline now", func(sp *Spec) { sp.Deadline = clock.Now() }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := base
			tc.mutate(&spec)
			st, err := s.Start(context.Background(), spec)
			if CodeOf(err) != CodeInvalid || st.ID != "" {
				t.Fatalf("start = %+v, %v", st, err)
			}
		})
	}
	// Normalization: trimmed scope, UTC deadline, offsets accepted.
	spec := base
	spec.Scope.World = "  world-alpha "
	spec.Deadline = base.Deadline.In(time.FixedZone("x", 3600))
	st, err := s.Start(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if st.Spec.Scope.World != "world-alpha" || st.Spec.Deadline.Location() != time.UTC || !st.Spec.Deadline.Equal(base.Deadline) {
		t.Fatalf("spec not normalized: %+v", st.Spec)
	}
	if st.State != StateActive || st.Steps != 0 || st.Spent != 0 || st.Cursor != 1 || st.ID == "" || len(st.ID) != 18 {
		t.Fatalf("initial status %+v", st)
	}
	// Zero spend is a valid (if unbuyable) budget.
	spec = base
	spec.MaxSpend = 0
	if _, err := s.Start(context.Background(), spec); errors.Is(err, ErrScopeOpen) == false {
		t.Fatalf("different spec on open scope = %v", err)
	}
}

func TestStartScopeOwnership(t *testing.T) {
	s, clock := newTestStore(t, filepath.Join(t.TempDir(), "state.db"))
	ctx := context.Background()
	spec := testSpec(GoalWaterBread, 10, 20, clock)
	first := mustStart(t, s, spec)

	// Exact retry is idempotent.
	again, err := s.Start(ctx, spec)
	if err != nil || again.ID != first.ID || again.Cursor != first.Cursor {
		t.Fatalf("retry = %+v %v", again, err)
	}
	// A different spec for the same exact world+character is rejected with the open mission.
	other := spec
	other.MaxSteps = 11
	got, err := s.Start(ctx, other)
	if !errors.Is(err, ErrScopeOpen) || CodeOf(err) != CodeConflict || got.ID != first.ID {
		t.Fatalf("second start = %+v %v", got, err)
	}
	// Another character or world in the same file is a different scope.
	for _, scope := range []Scope{{"world-alpha", "merry"}, {"world-beta", "pippin"}} {
		o := spec
		o.Scope = scope
		if st, err := s.Start(ctx, o); err != nil || st.ID == first.ID {
			t.Fatalf("scope %v start = %v", scope, err)
		}
	}
	// Paused stays owned; stopped releases the scope.
	if _, err := s.Control(ctx, first.ID, VerbPause); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Start(ctx, other); !errors.Is(err, ErrScopeOpen) {
		t.Fatalf("paused scope start = %v", err)
	}
	if _, err := s.Control(ctx, first.ID, VerbStop); err != nil {
		t.Fatal(err)
	}
	if st, err := s.Start(ctx, other); err != nil || st.ID == first.ID || st.State != StateActive {
		t.Fatalf("start after stop = %+v %v", st, err)
	}
}

func TestGetAndEventsNotFound(t *testing.T) {
	s, _ := newTestStore(t, filepath.Join(t.TempDir(), "state.db"))
	ctx := context.Background()
	if _, err := s.Get(ctx, "m_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get = %v", err)
	}
	if _, err := s.Get(ctx, ""); CodeOf(err) != CodeInvalid {
		t.Fatalf("get empty = %v", err)
	}
	if _, err := s.Get(ctx, "bad id\n"); CodeOf(err) != CodeInvalid {
		t.Fatalf("get malformed = %v", err)
	}
	if _, err := s.Events(ctx, "m_missing", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("events = %v", err)
	}
	if _, err := s.Events(ctx, "m_missing", -1); CodeOf(err) != CodeInvalid {
		t.Fatalf("events after = %v", err)
	}
	if _, err := s.Control(ctx, "m_missing", VerbStop); !errors.Is(err, ErrNotFound) {
		t.Fatalf("control = %v", err)
	}
	if _, err := s.Control(ctx, "", VerbStop); CodeOf(err) != CodeInvalid {
		t.Fatalf("control empty = %v", err)
	}
	w := newFakeWorld()
	if _, err := s.Step(ctx, "m_missing", w, newScript("wait")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("step = %v", err)
	}
	if _, err := s.Step(ctx, "m_missing", nil, newScript("wait")); CodeOf(err) != CodeInvalid {
		t.Fatalf("step nil world = %v", err)
	}
}

func TestControlEventsAndTransitions(t *testing.T) {
	s, clock := newTestStore(t, filepath.Join(t.TempDir(), "state.db"))
	ctx := context.Background()
	st := mustStart(t, s, testSpec(GoalWaterBread, 10, 20, clock))
	id := st.ID

	do := func(verb, wantState string, wantErr error) Status {
		t.Helper()
		got, err := s.Control(ctx, id, verb)
		if wantErr == nil && err != nil {
			t.Fatalf("%s: %v", verb, err)
		}
		if wantErr != nil && !errors.Is(err, wantErr) {
			t.Fatalf("%s: err = %v, want %v", verb, err, wantErr)
		}
		if err == nil && got.State != wantState {
			t.Fatalf("%s: state %s want %s", verb, got.State, wantState)
		}
		return got
	}
	if _, err := s.Control(ctx, id, "cancel"); CodeOf(err) != CodeInvalid {
		t.Fatalf("unknown verb = %v", err)
	}
	do(VerbResume, "", ErrNotActive)
	do(VerbPause, StatePaused, nil)
	do(VerbPause, StatePaused, nil) // idempotent, no new event
	do(VerbResume, StateActive, nil)
	do(VerbTakeover, StateTakeover, nil)
	do(VerbTakeover, StateTakeover, nil) // idempotent
	do(VerbPause, "", ErrNotActive)      // pause is only meaningful while active
	do(VerbResume, StateActive, nil)     // handback
	do(VerbStop, StateStopped, nil)
	do(VerbStop, StateStopped, nil) // idempotent
	do(VerbResume, "", ErrTerminal)
	do(VerbPause, "", ErrTerminal)
	do(VerbTakeover, "", ErrTerminal)

	evs := events(t, s, id)
	want := []string{
		"control start", "control pause [active]", "control resume [paused]", "control takeover [active]",
		"control resume [takeover]", "control stop [active]", "terminal [stopped]",
	}
	if strings.Join(eventTrail(evs), "|") != strings.Join(want, "|") {
		t.Fatalf("events = %v", eventTrail(evs))
	}
	if got := mustGet(t, s, id); got.Cursor != int64(len(want)) {
		t.Fatalf("cursor = %d, want %d", got.Cursor, len(want))
	}
}

func TestControlResumePastDeadlineExhausts(t *testing.T) {
	s, clock := newTestStore(t, filepath.Join(t.TempDir(), "state.db"))
	ctx := context.Background()
	st := mustStart(t, s, testSpec(GoalWaterBread, 10, 20, clock))
	if _, err := s.Control(ctx, st.ID, VerbPause); err != nil {
		t.Fatal(err)
	}
	clock.Advance(2 * time.Hour)
	got, err := s.Control(ctx, st.ID, VerbResume)
	if err != nil || got.State != StateExhausted || got.Reason != "deadline" {
		t.Fatalf("resume = %+v %v", got, err)
	}
	trail := eventTrail(events(t, s, st.ID))
	if strings.Join(trail[len(trail)-2:], "|") != "control resume [deadline]|terminal [deadline]" {
		t.Fatalf("events = %v", trail)
	}
}

func TestStepSkipsPausedTakenOverAndTerminal(t *testing.T) {
	s, clock := newTestStore(t, filepath.Join(t.TempDir(), "state.db"))
	ctx := context.Background()
	st := mustStart(t, s, testSpec(GoalWaterBread, 10, 20, clock))
	w := newFakeWorld()
	p := newScript("wait")
	if _, err := s.Control(ctx, st.ID, VerbPause); err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{VerbPause, VerbTakeover, VerbStop} {
		if verb != VerbPause {
			if _, err := s.Control(ctx, st.ID, verb); err != nil {
				t.Fatal(err)
			}
		}
		got, err := s.Step(ctx, st.ID, w, p)
		if err != nil || got.State == StateActive || got.Steps != 0 || p.Calls() != 0 {
			t.Fatalf("step after %s = %v %s steps %d calls %d", verb, err, got.State, got.Steps, p.Calls())
		}
		if o, a := w.counts(); o != 0 || a != 0 {
			t.Fatalf("world touched after %s: %d %d", verb, o, a)
		}
	}
	// A terminal mission is never stepped again either.
	st2 := mustStart(t, s, testSpec(GoalWaterBread, 10, 20, clock))
	p2 := newScript("fill skin fountain", "escalate")
	runSteps(t, s, st2.ID, w, p2, 3)
	if got := mustGet(t, s, st2.ID); got.State != StateEscalated {
		t.Fatalf("state %s", got.State)
	}
	o, _ := w.counts()
	if got, err := s.Step(ctx, st2.ID, w, p2); err != nil || got.State != StateEscalated || p2.Calls() != 2 {
		t.Fatalf("terminal step = %v %d", err, p2.Calls())
	}
	if o2, _ := w.counts(); o2 != o {
		t.Fatalf("world touched on terminal mission")
	}
}

func TestEventsPaging(t *testing.T) {
	s, clock := newTestStore(t, filepath.Join(t.TempDir(), "state.db"))
	ctx := context.Background()
	st := mustStart(t, s, testSpec(GoalWaterBread, 10, 20, clock))
	w := newFakeWorld()
	p := newScript("wait", "wait", "wait")
	runSteps(t, s, st.ID, w, p, 3)
	all := events(t, s, st.ID)
	if len(all) != 7 || all[0].Kind != KindControl || all[1].Seq != 2 {
		t.Fatalf("events = %v", eventTrail(all))
	}
	for i, e := range all {
		if e.Seq != int64(i+1) || e.ID != st.ID || e.At.IsZero() || !e.At.Equal(clock.Now()) {
			t.Fatalf("event %d = %+v", i, e)
		}
	}
	if rest, _ := s.Events(ctx, st.ID, 7); len(rest) != 0 {
		t.Fatalf("events after cursor = %v", eventTrail(rest))
	}
	if page, _ := s.Events(ctx, st.ID, 5); len(page) != 2 || page[0].Seq != 6 {
		t.Fatalf("page = %v", eventTrail(page))
	}
	// Page size bound.
	err := s.write(ctx, func(conn *sql.Conn) error {
		row, err := loadMission(ctx, conn, st.ID)
		if err != nil {
			return err
		}
		bulk := make([]Event, eventsPageSize+5)
		for i := range bulk {
			bulk[i] = Event{Kind: KindObserved, Reason: "bulk"}
		}
		return appendEvents(ctx, conn, row, bulk, clock.Now())
	})
	if err != nil {
		t.Fatal(err)
	}
	first, _ := s.Events(ctx, st.ID, 0)
	if len(first) != eventsPageSize {
		t.Fatalf("first page = %d", len(first))
	}
	second, _ := s.Events(ctx, st.ID, first[len(first)-1].Seq)
	if len(second) != 12 {
		t.Fatalf("second page = %d", len(second))
	}
	if got := mustGet(t, s, st.ID); got.Cursor != int64(eventsPageSize+5+7) {
		t.Fatalf("cursor = %d", got.Cursor)
	}
}

func TestRestartKeepsLedgerAndContinues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s, clock := newTestStore(t, path)
	st := mustStart(t, s, testSpec(GoalWaterBread, 30, 40, clock))
	w := newFakeWorld()
	p := newScript("move north", "move west", "fill skin fountain", "move east", "move east", "list", "buy bread", "move west", "move south", "finish")
	for i := 0; i < 6; i++ {
		if _, err := s.Step(context.Background(), st.ID, w, p); err != nil {
			t.Fatal(err)
		}
	}
	before := mustGet(t, s, st.ID)
	beforeEvents := events(t, s, st.ID)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	s2.now = clock.Now
	after, err := s2.Get(context.Background(), st.ID)
	if err != nil || after.State != before.State || after.Steps != before.Steps || after.Spent != before.Spent ||
		after.Cursor != before.Cursor || after.Current.Room != before.Current.Room || after.Current.Price != before.Current.Price {
		t.Fatalf("after restart = %+v vs %+v (%v)", after, before, err)
	}
	if got := eventTrail(events(t, s2, st.ID)); strings.Join(got, "|") != strings.Join(eventTrail(beforeEvents), "|") {
		t.Fatalf("events differ after restart")
	}
	if row := loadRow(t, s2, st.ID); row.Progress.Quote == nil || row.Progress.Quote.Price != 28 || row.Progress.WaterAt != 3 {
		t.Fatalf("private progress lost: %+v", row.Progress)
	}
	// The next step goes through the quote preserved across the restart.
	final := runSteps(t, s2, st.ID, w, p, 6)
	last := final[len(final)-1]
	if last.State != StateCompleted || last.Spent != 28 || last.Steps != 10 {
		t.Fatalf("after restart: %s %d %d; events:\n%s", last.State, last.Spent, last.Steps, strings.Join(eventTrail(events(t, s2, st.ID)), "\n"))
	}
	// A second mission for the same scope is now allowed.
	st3 := mustStart(t, s2, testSpec(GoalWaterBread, 30, 40, clock))
	if st3.ID == st.ID {
		t.Fatalf("new mission reused id")
	}
	// A fresh start is required again: the character carries bread and a full skin.
	got, err := s2.Step(context.Background(), st3.ID, w, newScript("wait"))
	if err != nil || got.State != StateEscalated || !strings.HasPrefix(got.Reason, "precondition") {
		t.Fatalf("second mission = %s %s %v", got.State, got.Reason, err)
	}
}

func TestSanitization(t *testing.T) {
	s, clock := newTestStore(t, filepath.Join(t.TempDir(), "state.db"))
	st := mustStart(t, s, testSpec(GoalWaterBread, 10, 20, clock))
	w := newFakeWorld()
	// Private keys that could appear in game text.
	for _, r := range w.rooms {
		r.key = "secret-" + r.key
	}
	keys := []string{"secret-key-home", "secret-key-square", "secret-key-bakery", "secret-key-fountain"}
	w.lastReply = "You stand in secret-key-home.\x07\x1b[31m\r\n" + strings.Repeat("long ", 200)
	p := newScript("look", "look")
	var got Status
	var err error
	for i := 0; i < 2; i++ {
		got, err = s.Step(context.Background(), st.ID, w, p)
		if err != nil {
			t.Fatal(err)
		}
	}
	assertNoRoomKey(t, got, keys...)
	assertNoRoomKey(t, events(t, s, st.ID), keys...)
	assertNoRoomKey(t, p.Requests(), keys...)
	first := p.Requests()[0]
	if first.Current.Reply == "" || strings.Contains(first.Current.Reply, "\x07") || strings.Contains(first.Current.Reply, "\x1b") ||
		!strings.Contains(first.Current.Reply, "[redacted]") || strings.Contains(first.Current.Reply, "\n") {
		t.Fatalf("reply not sanitized: %q", first.Current.Reply)
	}
	if l := len([]rune(got.Start.Reply)); l > replyRunes+3 || l < replyRunes-10 {
		t.Fatalf("start reply not bounded: %d runes", l)
	}
	if !strings.HasSuffix(got.Start.Reply, "...") || !strings.HasPrefix(got.Start.Reply, "You stand in [redacted].") {
		t.Fatalf("long start reply should be truncated and redacted: %q", got.Start.Reply)
	}
	if got.Start.RoomKey != "" || got.Current.RoomKey != "" {
		t.Fatalf("room key in status: %+v", got.Current)
	}
	for _, e := range events(t, s, st.ID) {
		if e.Observation != nil && e.Observation.RoomKey != "" {
			t.Fatalf("room key in event %+v", e)
		}
	}
	// Short keys are only redacted when they are the whole reply.
	if out := sanitizeReply("k1", "k1"); out != "[redacted]" {
		t.Fatalf("whole-key reply = %q", out)
	}
	if out := sanitizeReply("k1 gold", "k1"); out != "k1 gold" {
		t.Fatalf("short key inside text = %q", out)
	}
	if out := sanitizeReply("see secret-key-home, then secret-key-homex", "secret-key-home"); out != "see [redacted], then secret-key-homex" {
		t.Fatalf("word-boundary redaction = %q", out)
	}
}

func TestErrorClassification(t *testing.T) {
	if CodeOf(nil) != "" || CodeOf(errors.New("x")) != CodeUnavailable {
		t.Fatalf("CodeOf")
	}
	if CodeOf(Invalid("x")) != CodeInvalid || CodeOf(ErrNotFound) != CodeInvalid || CodeOf(ErrBusy) != CodeConflict {
		t.Fatalf("codes")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s, clock := newTestStore(t, filepath.Join(t.TempDir(), "state.db"))
	st := mustStart(t, s, testSpec(GoalWaterBread, 10, 20, clock))
	_, err := s.Step(ctx, st.ID, newFakeWorld(), newScript("wait"))
	if !errors.Is(err, context.Canceled) || CodeOf(err) != CodeUnavailable || strings.Contains(err.Error(), "context") {
		t.Fatalf("cancelled step = %v", err)
	}
	// Storage errors are sanitized but keep their cause for in-process callers.
	inner := errors.New("disk i/o error secret-path")
	wrapped := Unavailable("storage unavailable", inner)
	if wrapped.Error() != "unavailable: storage unavailable" || !errors.Is(wrapped, inner) {
		t.Fatalf("wrap = %v", wrapped)
	}
}

// codedError mimics the harness "code: message" error shape without importing it.
type codedError struct{ code, msg string }

func (e codedError) Error() string { return e.code + ": " + e.msg }

func TestNotSentError(t *testing.T) {
	e := NotSentError("guard\nfired\x1b")
	if !notSent(e) || e.Error() != "not sent: guard fired" {
		t.Fatalf("notSent = %v", e)
	}
	if notSent(errors.New("not sent: x")) {
		t.Fatalf("plain error must not count as NotSent")
	}
	for _, code := range []string{"invalid", "denied", "conflict"} {
		if !notSent(codedError{code, "fresh quote required"}) {
			t.Fatalf("%s-coded errors are refusals without delivery", code)
		}
	}
	for _, err := range []error{codedError{"unavailable", "reply lost"}, errors.New("connection reset by peer: timeout"), fmt.Errorf("wrapped: %w", codedError{"unavailable", "x"})} {
		if notSent(err) {
			t.Fatalf("%v must be uncertain", err)
		}
	}
	if r := refusalReason(codedError{"denied", "bread quote expired\nbefore purchase"}); r != "bread quote expired before purchase" {
		t.Fatalf("refusal reason = %q", r)
	}
	if r := refusalReason(NotSentError("guard fired")); r != "guard fired" {
		t.Fatalf("not-sent reason = %q", r)
	}
}

// The audit (internal) view keeps private room keys for offline grading; the
// external view never does. Both carry sanitized replies.
func TestAuditEventsKeepRoomKeyExternallyBlanked(t *testing.T) {
	s, clock := newTestStore(t, filepath.Join(t.TempDir(), "state.db"))
	ctx := context.Background()
	st := mustStart(t, s, testSpec(GoalWaterBread, 10, 20, clock))
	w := newFakeWorld()
	runSteps(t, s, st.ID, w, newScript("move north"), 1)
	external, err := s.Events(ctx, st.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	audit, err := s.AuditEvents(ctx, st.ID, 0)
	if err != nil || len(audit) != len(external) {
		t.Fatalf("audit events = %d %v (external %d)", len(audit), err, len(external))
	}
	assertNoRoomKey(t, external, homeKeys...)
	seenHome, seenSquare := false, false
	for i := range audit {
		if audit[i].Observation != nil {
			switch audit[i].Observation.RoomKey {
			case "key-home":
				seenHome = true
			case "key-square":
				seenSquare = true
			default:
				t.Fatalf("unexpected key %q", audit[i].Observation.RoomKey)
			}
			if external[i].Observation == nil || external[i].Observation.RoomKey != "" {
				t.Fatalf("external event %d carries a key", i)
			}
		}
	}
	if !seenHome || !seenSquare {
		t.Fatalf("audit view lost keys: home=%v square=%v", seenHome, seenSquare)
	}
	if _, err := s.AuditEvents(ctx, "m_missing", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("audit not found = %v", err)
	}
	if _, err := s.AuditEvents(ctx, st.ID, -1); CodeOf(err) != CodeInvalid {
		t.Fatalf("audit after = %v", err)
	}
}
