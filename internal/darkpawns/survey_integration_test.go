// Synthetic integration fixture for the cartography pilot: a blinded survey
// driven by harness.Survey through real ObjectiveStep/Memento updates, a service
// restart, recall of the completed survey map, and a homeward leg driven by
// GuideTravel(ReturnHome) with current_leg reset to the observed origin.
//
// The town is invented. Ground truth (ids, edges) is used only by the grader
// half of each test, never by the policy, which sees NavPolicyView only.
package darkpawns

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/navworld"
)

// Synthetic town (grader-only ground truth). Arrows are directed exits.
//
//	Quiet Square: north->North Lane, east->East Lane, south->Dead End Court
//	North Lane: south->Quiet Square, east->Corner Garden
//	East Lane: west->Quiet Square, north->Corner Garden
//	Corner Garden: west->North Lane, south->East Lane, up->Bell Loft, east->Slide Yard (one way)
//	Bell Loft: down->Corner Garden
//	Slide Yard: north->East Lane
//	Dead End Court: north->Quiet Square, down->Locked Vault (always refused "closed")
//
// Locked Vault is a sign-only landmark: seen, never visited.
func surveyTown() navworld.Spec {
	return navworld.Spec{
		Start: "o",
		Rooms: []navworld.Room{
			{ID: "o", Name: "Quiet Square"}, {ID: "a", Name: "North Lane"}, {ID: "b", Name: "East Lane"},
			{ID: "c", Name: "Dead End Court"}, {ID: "d", Name: "Corner Garden"}, {ID: "e", Name: "Bell Loft"},
			{ID: "f", Name: "Slide Yard"}, {ID: "g", Name: "Locked Vault"},
		},
		Edges: []navworld.Edge{
			{From: "o", Dir: "north", To: "a"}, {From: "o", Dir: "east", To: "b"}, {From: "o", Dir: "south", To: "c"},
			{From: "a", Dir: "south", To: "o"}, {From: "a", Dir: "east", To: "d"},
			{From: "b", Dir: "west", To: "o"}, {From: "b", Dir: "north", To: "d"},
			{From: "c", Dir: "north", To: "o"}, {From: "c", Dir: "down", To: "g"},
			{From: "d", Dir: "west", To: "a"}, {From: "d", Dir: "south", To: "b"}, {From: "d", Dir: "up", To: "e"}, {From: "d", Dir: "east", To: "f"},
			{From: "e", Dir: "down", To: "d"},
			{From: "f", Dir: "north", To: "b"},
			{From: "g", Dir: "up", To: "c"},
		},
	}
}

var reachable = []string{"a", "b", "c", "d", "e", "f", "o"}

// refusingWorld refuses c->down as "closed" (a permanent, non-transient
// refusal) and reports it on the next observation, as the live adapter does.
type refusingWorld struct {
	*navworld.World
	here, pending string
	refusedSends  int
}

func (w *refusingWorld) Observe(ctx context.Context) (harness.NavObservation, error) {
	o, err := w.World.Observe(ctx)
	if err == nil {
		w.here = o.RoomID
		o.LastFailure, w.pending = w.pending, ""
		o.Vitals = &harness.NavVitals{HP: 20, MaxHP: 20, MV: 60, MaxMV: 80, Position: "standing"}
	}
	return o, err
}

func (w *refusingWorld) Send(ctx context.Context, cmd string) error {
	if w.here == "c" && cmd == harness.NavMovePrefix+"down" {
		w.refusedSends++
		w.pending = "closed"
		return nil
	}
	return w.World.Send(ctx, cmd)
}

// traceRow is the offline scorer contract (one row per fresh accepted observation).
type traceExit struct {
	Direction string `json:"direction"`
	Name      string `json:"name"`
}
type traceRow struct {
	Step        int         `json:"step"`
	Room        string      `json:"room"`
	Exits       []traceExit `json:"exits"`
	Choice      string      `json:"choice"`
	LastFailure string      `json:"last_failure"`
}

const (
	stopExhausted  = "frontier_exhausted"
	stopCap        = "cap"
	stopNoRoute    = "frontier_known_but_unconfirmed"
	returnReserveD = 16
	returnReserveM = 12
)

// surveyPolicy is the reference runner rule set for the pilot. It reads only
// the view. Survey supplies RECOVER/NAVIGATE; the runner itself picks the first
// untried offered exit when Survey says EXPLORE, and declares exhaustion only
// when the memento shows no untried local exit and no known frontier.
type surveyPolicy struct {
	maxDecisions, maxMoves int
	decisions, moves       int
	stop                   string
	rows                   []traceRow
	modes                  map[string]int
	navRefused             int
	lastNav                bool
}

func rowFor(v harness.NavPolicyView, step int) traceRow {
	r := traceRow{Step: step, Room: v.Observation.RoomName, LastFailure: v.Observation.LastFailure, Exits: []traceExit{}}
	for _, x := range v.Observation.Exits {
		r.Exits = append(r.Exits, traceExit{x.Direction, x.Name})
	}
	return r
}

func firstUntried(v harness.NavPolicyView) string {
	if v.Memento == nil {
		for _, x := range v.Observation.Exits {
			if slices.Contains(v.Options, harness.NavMovePrefix+x.Direction) {
				return x.Direction
			}
		}
		return ""
	}
	for _, x := range v.Memento.Exits {
		if x.Attempts == 0 && slices.Contains(v.Options, harness.NavMovePrefix+x.Direction) {
			return x.Direction
		}
	}
	return ""
}

func (p *surveyPolicy) Choose(_ context.Context, v harness.NavPolicyView) (string, error) {
	before := slices.Clone(v.Options)
	g := harness.Survey(v)
	if !slices.Equal(before, v.Options) {
		panic("Survey mutated options")
	}
	if p.lastNav && v.Observation.LastFailure != "" {
		p.navRefused++
	}
	p.lastNav = false
	p.modes[g.Mode]++
	p.decisions++
	r := rowFor(v, len(p.rows)+1)
	choice := ""
	switch {
	case p.decisions > p.maxDecisions || p.moves >= p.maxMoves:
		p.stop = stopCap
	case g.Mode == harness.GuidanceRecover:
		choice = harness.NavOptionHold
	case firstUntried(v) != "":
		choice = harness.NavMovePrefix + firstUntried(v)
	case g.Mode == harness.GuidanceNavigate:
		choice, p.lastNav = harness.NavMovePrefix+g.Direction, true
	case v.Memento != nil && len(v.Memento.Frontier) == 0:
		p.stop = stopExhausted
	default:
		p.stop = stopNoRoute
	}
	if p.stop != "" {
		choice = harness.NavOptionFinish
	}
	if strings.HasPrefix(choice, harness.NavMovePrefix) {
		p.moves++
	}
	r.Choice = bareChoice(choice)
	p.rows = append(p.rows, r)
	return choice, nil
}

func bareChoice(c string) string {
	switch {
	case strings.HasPrefix(c, harness.NavMovePrefix):
		return strings.TrimPrefix(c, harness.NavMovePrefix)
	case c == harness.NavOptionFinish:
		return ""
	}
	return c
}

type returnPolicy struct {
	rows        []traceRow
	explore     int
	firstView   *harness.NavPolicyView
	instruction []string
}

func (p *returnPolicy) Choose(_ context.Context, v harness.NavPolicyView) (string, error) {
	if p.firstView == nil {
		c := v
		p.firstView = &c
	}
	r := rowFor(v, len(p.rows)+1)
	choice := harness.NavOptionHold
	if v.CurrentLeg == "" {
		choice = harness.NavOptionFinish
	} else {
		d, g, ok := GuideTravel(Directive{Phase: ReturnHome, Instruction: "Return to the observed origin in current_leg. Choose one offered move."}, v)
		if !ok {
			panic("ReturnHome not travel")
		}
		p.instruction = append(p.instruction, d.Instruction)
		switch g.Mode {
		case harness.GuidanceNavigate:
			choice = harness.NavMovePrefix + g.Direction
		case harness.GuidanceExplore:
			p.explore++
		}
	}
	r.Choice = bareChoice(choice)
	p.rows = append(p.rows, r)
	return choice, nil
}

type pilotResult struct {
	stop                 string
	survey               *surveyPolicy
	ret                  *returnPolicy
	world                *refusingWorld
	surveyOutcome        string
	returnOutcome        string
	departed, homeAfter  bool
	recalledPlaces       int
	distinctNamesVisited int
}

func runPilot(t *testing.T, maxDecisions, maxMoves int) pilotResult {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "pilot.db")
	w := &refusingWorld{World: navworld.New(surveyTown())}
	svc := harness.NewService(path)
	defer func() { svc.Close() }()
	sess, err := svc.SessionStart(ctx, harness.SessionStartRequest{RequestID: "s1", CharacterID: "mortal"})
	if err != nil {
		t.Fatal(err)
	}
	// Trusted verifier side: origin identity comes from the first fresh observation.
	first, err := w.Observe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	origin := harness.LegTarget{RoomID: first.RoomID}
	n, c := 80, 64
	obj, err := svc.ObjectiveStart(ctx, harness.ObjectiveStartRequest{SessionID: sess.SessionID, RequestID: "survey", ExpectedSessionRevision: &sess.Revision,
		Legs:   []harness.ObjectiveLegSpec{{Label: first.RoomName, Target: origin}},
		Budget: harness.ObjectiveBudgetRequest{MaxSteps: &n, MaxCommands: &c}})
	if err != nil {
		t.Fatal(err)
	}
	sp := &surveyPolicy{maxDecisions: maxDecisions - returnReserveD, maxMoves: maxMoves - returnReserveM, modes: map[string]int{}}
	res := pilotResult{survey: sp, world: w}
	opts := harness.ObjectiveStepOptions{Wayfinding: true}
	for i := 0; i < n && res.surveyOutcome == ""; i++ {
		r, err := svc.ObjectiveStep(ctx, obj.ObjectiveID, w, sp, opts)
		if err != nil {
			t.Fatal(err)
		}
		switch r.Outcome {
		case harness.StepSent, harness.StepHold:
		default:
			res.surveyOutcome = r.Outcome
			for _, m := range r.Snapshot.History {
				if m.Outcome == harness.MoveOutcomeMoved && m.FromName == first.RoomName {
					res.departed = true
				}
			}
		}
	}
	res.stop = sp.stop
	// Restart: stop the session, close the service, reopen from disk.
	at, err := svc.SessionAttach(ctx, harness.SessionAttachRequest{SessionID: sess.SessionID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SessionStop(ctx, harness.SessionControlRequest{SessionID: sess.SessionID, RequestID: "stop", ExpectedRevision: &at.Revision}); err != nil {
		t.Fatal(err)
	}
	svc.Close()
	svc = harness.NewService(path)
	sess2, err := svc.SessionStart(ctx, harness.SessionStartRequest{RequestID: "s2", CharacterID: "mortal"})
	if err != nil {
		t.Fatal(err)
	}
	rn, rc := returnReserveD, returnReserveM
	back, err := svc.ObjectiveStart(ctx, harness.ObjectiveStartRequest{SessionID: sess2.SessionID, RequestID: "home", ExpectedSessionRevision: &sess2.Revision,
		RecallFrom: obj.ObjectiveID,
		Legs:       []harness.ObjectiveLegSpec{{Label: first.RoomName, Target: origin}},
		Budget:     harness.ObjectiveBudgetRequest{MaxSteps: &rn, MaxCommands: &rc}})
	if err != nil {
		t.Fatalf("recall after restart: %v", err)
	}
	rp := &returnPolicy{}
	res.ret = rp
	for i := 0; i < rn && res.returnOutcome == ""; i++ {
		r, err := svc.ObjectiveStep(ctx, back.ObjectiveID, w, rp, opts)
		if err != nil {
			t.Fatal(err)
		}
		switch r.Outcome {
		case harness.StepSent, harness.StepHold:
		default:
			res.returnOutcome = r.Outcome
			res.homeAfter = r.Snapshot.Status == harness.ObjectiveStatusCompleted && r.Snapshot.LastObservation != nil && r.Snapshot.LastObservation.RoomID == first.RoomID
		}
	}
	if rp.firstView != nil && rp.firstView.Memento != nil {
		res.recalledPlaces = rp.firstView.Memento.Places
	}
	names := map[string]bool{}
	for _, row := range sp.rows {
		names[row.Room] = true
	}
	res.distinctNamesVisited = len(names)
	return res
}

// checkTrace enforces the scorer contract shape. It knows nothing hidden.
func checkTrace(t *testing.T, name string, rows []traceRow) {
	t.Helper()
	for i, r := range rows {
		if r.Step != i+1 || r.Room == "" {
			t.Errorf("%s row %d: bad step/room %+v", name, i, r)
		}
		if strings.HasPrefix(r.Room, "id") || len(r.Room) <= 1 {
			t.Errorf("%s row %d: room looks like an id %q", name, i, r.Room)
		}
		last := i == len(rows)-1
		if (r.Choice == "") != last {
			t.Errorf("%s row %d: empty choice only at the end, got %q (last=%v)", name, i, r.Choice, last)
		}
		if r.LastFailure != "" && (i == 0 || !isDir(rows[i-1].Choice)) {
			t.Errorf("%s row %d: last_failure %q does not follow a move", name, i, r.LastFailure)
		}
	}
}

func isDir(s string) bool { d, ok := canonicalDirection(s); return ok && d == s }

func visitedIDs(w *refusingWorld) []string {
	seen := map[string]bool{}
	for _, o := range w.Observations() {
		seen[o.RoomID] = true
	}
	var ids []string
	for id := range seen {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// Matched control 1: generous budget. Expect honest frontier exhaustion, full
// reachable coverage (graded from ground truth here only), one probe of the
// closed door, no NAVIGATE refused, recall after restart, verified return.
func TestSurveyPilotFrontierExhaustion(t *testing.T) {
	r := runPilot(t, 80, 64)
	t.Logf("stop=%s survey=%s return=%s decisions=%d moves=%d modes=%v refused=%d recalled=%d returnRows=%d",
		r.stop, r.surveyOutcome, r.returnOutcome, r.survey.decisions, r.survey.moves, r.survey.modes, r.world.refusedSends, r.recalledPlaces, len(r.ret.rows))
	if r.stop != stopExhausted {
		t.Fatalf("stop %q, want %q", r.stop, stopExhausted)
	}
	if r.surveyOutcome != harness.StepFinishCompleted || !r.departed {
		t.Fatalf("survey outcome %q departed=%v", r.surveyOutcome, r.departed)
	}
	if got := visitedIDs(r.world); !slices.Equal(got, reachable) {
		t.Errorf("visited %v, want reachable %v", got, reachable)
	}
	if r.world.refusedSends != 1 {
		t.Errorf("closed door probed %d times, want 1", r.world.refusedSends)
	}
	if r.survey.navRefused != 0 {
		t.Errorf("%d NAVIGATE hops refused", r.survey.navRefused)
	}
	if r.recalledPlaces != len(reachable) {
		t.Errorf("recalled places %d, want %d", r.recalledPlaces, len(reachable))
	}
	if r.returnOutcome != harness.StepFinishCompleted || !r.homeAfter {
		t.Errorf("return %q home=%v", r.returnOutcome, r.homeAfter)
	}
	if len(r.ret.rows) < 2 {
		t.Errorf("return made no move; homeward leg untested")
	}
	if r.ret.explore != 0 {
		t.Errorf("return needed %d unguided EXPLORE steps with a recalled map", r.ret.explore)
	}
	checkTrace(t, "survey", r.survey.rows)
	checkTrace(t, "return", r.ret.rows)
	for _, row := range r.survey.rows {
		if row.Room == "Locked Vault" {
			t.Fatalf("sign-only room counted as visited")
		}
	}
}

// Matched control 2: same town, tight cap. Must stop as "cap", never claim
// exhaustion, and still return home from recalled evidence.
func TestSurveyPilotCapIsNotExhaustion(t *testing.T) {
	r := runPilot(t, returnReserveD+6, returnReserveM+4)
	t.Logf("stop=%s decisions=%d moves=%d visited=%v return=%s", r.stop, r.survey.decisions, r.survey.moves, visitedIDs(r.world), r.returnOutcome)
	if r.stop != stopCap {
		t.Fatalf("stop %q, want %q", r.stop, stopCap)
	}
	if got := visitedIDs(r.world); len(got) >= len(reachable) {
		t.Errorf("cap run visited everything %v; control is not discriminating", got)
	}
	if r.survey.moves > 4 {
		t.Errorf("survey used %d moves, cap 4", r.survey.moves)
	}
	if r.returnOutcome != harness.StepFinishCompleted || !r.homeAfter {
		t.Errorf("return %q home=%v", r.returnOutcome, r.homeAfter)
	}
}

// Characterization: the harness accepts finish of a survey objective whose only
// leg is the origin before any departure. Only the runner guard prevents a
// trivially "completed" survey, so the pilot must check departure from history.
func TestSurveyPrematureFinishNeedsRunnerGuard(t *testing.T) {
	ctx := context.Background()
	svc := harness.NewService(filepath.Join(t.TempDir(), "p.db"))
	defer svc.Close()
	w := &refusingWorld{World: navworld.New(surveyTown())}
	sess, err := svc.SessionStart(ctx, harness.SessionStartRequest{RequestID: "s", CharacterID: "m"})
	if err != nil {
		t.Fatal(err)
	}
	n := 4
	obj, err := svc.ObjectiveStart(ctx, harness.ObjectiveStartRequest{SessionID: sess.SessionID, RequestID: "o", ExpectedSessionRevision: &sess.Revision,
		Legs: []harness.ObjectiveLegSpec{{Label: "Quiet Square", Target: harness.LegTarget{RoomID: "o"}}}, Budget: harness.ObjectiveBudgetRequest{MaxSteps: &n, MaxCommands: &n}})
	if err != nil {
		t.Fatal(err)
	}
	r, err := svc.ObjectiveStep(ctx, obj.ObjectiveID, w, &fixedChoice{harness.NavOptionFinish}, harness.ObjectiveStepOptions{Wayfinding: true})
	if err != nil {
		t.Fatal(err)
	}
	if r.Outcome != harness.StepFinishCompleted || len(r.Snapshot.History) != 0 {
		t.Fatalf("harness behaviour changed (%s, %d moves): revisit the runner guard", r.Outcome, len(r.Snapshot.History))
	}
}

// Negative: a survey ended by budget exhaustion is not recallable, so the
// runner must finish (not exhaust) the survey objective to keep its evidence.
func TestSurveyExhaustedObjectiveNotRecallable(t *testing.T) {
	ctx := context.Background()
	svc := harness.NewService(filepath.Join(t.TempDir(), "x.db"))
	defer svc.Close()
	w := &refusingWorld{World: navworld.New(surveyTown())}
	sess, err := svc.SessionStart(ctx, harness.SessionStartRequest{RequestID: "s", CharacterID: "m"})
	if err != nil {
		t.Fatal(err)
	}
	n := 2
	obj, err := svc.ObjectiveStart(ctx, harness.ObjectiveStartRequest{SessionID: sess.SessionID, RequestID: "o", ExpectedSessionRevision: &sess.Revision,
		Legs: []harness.ObjectiveLegSpec{{Label: "Nowhere", Target: harness.LegTarget{RoomID: "zz"}}}, Budget: harness.ObjectiveBudgetRequest{MaxSteps: &n, MaxCommands: &n}})
	if err != nil {
		t.Fatal(err)
	}
	p := &fixedChoice{harness.NavMovePrefix + "north"}
	for i := 0; i < 4; i++ {
		r, err := svc.ObjectiveStep(ctx, obj.ObjectiveID, w, p, harness.ObjectiveStepOptions{Wayfinding: true})
		if err != nil {
			t.Fatal(err)
		}
		if r.Outcome == harness.StepExhausted {
			break
		}
		p.c = harness.NavMovePrefix + "south"
	}
	at, _ := svc.SessionAttach(ctx, harness.SessionAttachRequest{SessionID: sess.SessionID})
	_, _ = svc.SessionStop(ctx, harness.SessionControlRequest{SessionID: sess.SessionID, RequestID: "x", ExpectedRevision: &at.Revision})
	s2, err := svc.SessionStart(ctx, harness.SessionStartRequest{RequestID: "s2", CharacterID: "m"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ObjectiveStart(ctx, harness.ObjectiveStartRequest{SessionID: s2.SessionID, RequestID: "r", ExpectedSessionRevision: &s2.Revision, RecallFrom: obj.ObjectiveID,
		Legs: []harness.ObjectiveLegSpec{{Label: "Quiet Square", Target: harness.LegTarget{RoomID: "o"}}}, Budget: harness.ObjectiveBudgetRequest{MaxSteps: &n, MaxCommands: &n}}); err == nil {
		t.Fatal("budget-exhausted survey was recallable")
	}
}

type fixedChoice struct{ c string }

func (f *fixedChoice) Choose(context.Context, harness.NavPolicyView) (string, error) { return f.c, nil }
