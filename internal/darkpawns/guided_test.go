package darkpawns

import (
	"slices"
	"strings"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/harness"
)

func guidedView() harness.NavPolicyView {
	return harness.NavPolicyView{
		CurrentLeg: "Bakery",
		Observation: harness.NavPolicyObservation{
			RoomName: "Lane",
			Exits:    []harness.NavExit{{Direction: "west", Name: "Square"}, {Direction: "east", Name: "Bakery"}},
			Vitals:   &harness.NavVitals{HP: 20, MaxHP: 20, MV: 40, MaxMV: 80, Position: "standing"},
		},
		Memento: &harness.MementoView{
			Route: []harness.RouteStep{{Direction: "east", Destination: "Bakery"}},
			Exits: []harness.ExitMemory{{Direction: "west", Attempts: 1, Destination: "Square"}, {Direction: "east", Attempts: 1, Destination: "Bakery"}},
		},
		Options: []string{"move west", "move east", "rest", "wait"},
	}
}

func allDirectives() []Directive {
	var out []Directive
	for _, task := range []BreadTask{{}, {AtShop: true}, {PurchaseVerified: true}, {PurchaseVerified: true, AtHome: true}} {
		p, s := task.Directive()
		out = append(out, Directive{p, s})
	}
	for _, task := range []ProvisionTask{{BreadTask: BreadTask{PurchaseVerified: true}}, {BreadTask: BreadTask{PurchaseVerified: true}, AtFountain: true}} {
		d, err := task.Directive()
		if err != nil {
			panic(err)
		}
		out = append(out, d)
	}
	return out
}

func TestGuideTravelOnlyDuringTravel(t *testing.T) {
	for _, d := range allDirectives() {
		v := guidedView()
		before := slices.Clone(v.Options)
		got, g, ok := GuideTravel(d, v)
		if !slices.Equal(v.Options, before) {
			t.Fatalf("%s: options changed", d.Phase)
		}
		if got.Phase != d.Phase {
			t.Fatalf("%s: phase rewritten to %s", d.Phase, got.Phase)
		}
		if !d.Phase.IsTravel() {
			if ok || got != d || g != (harness.Guidance{}) {
				t.Fatalf("%s: non-travel directive altered: %+v %+v", d.Phase, got, g)
			}
			continue
		}
		if !ok || g.Mode != harness.GuidanceNavigate || g.Direction != "east" {
			t.Fatalf("%s: want NAVIGATE east, got %+v", d.Phase, g)
		}
		if !strings.HasPrefix(got.Instruction, travelGoal(d.Instruction)+" ") || !strings.HasSuffix(got.Instruction, g.Instruction) {
			t.Fatalf("%s: instruction %q", d.Phase, got.Instruction)
		}
		// The conflicting "explore untried exits" text is replaced, not appended.
		if strings.Contains(got.Instruction, "Explore untried exits") || strings.Contains(got.Instruction, "Use a return route") {
			t.Fatalf("%s: conflicting travel text kept: %q", d.Phase, got.Instruction)
		}
	}
}

func TestGuideTravelRecoverNeverCues(t *testing.T) {
	v := guidedView()
	v.Observation.LastFailure = "exhausted"
	v.Observation.Vitals.MV = 0
	d, g, ok := GuideTravel(Directive{Explore, "Find the bakery in current_leg. Explore untried exits and avoid loops. Choose one offered move."}, v)
	if !ok || g.Mode != harness.GuidanceRecover || g.Direction != "" || g.CuedOption(v.Options) != "" {
		t.Fatalf("got %+v", g)
	}
	for _, o := range v.Options {
		if g.CueFor(o) != "" {
			t.Fatalf("cue on %q during RECOVER", o)
		}
	}
	if strings.Contains(d.Instruction, "Choose one offered move") {
		t.Fatalf("recovery instruction still demands a move: %q", d.Instruction)
	}
}

func TestGuidanceCueMatchingOptionOnly(t *testing.T) {
	v := guidedView()
	g := harness.Guide(v)
	cued := 0
	for _, o := range v.Options {
		if c := g.CueFor(o); c != "" {
			cued++
			if o != "move east" || c != harness.GuidanceCue {
				t.Fatalf("cue on %q", o)
			}
		}
	}
	if cued != 1 || g.CuedOption(v.Options) != "move east" {
		t.Fatalf("cued=%d option=%q", cued, g.CuedOption(v.Options))
	}
	if g.CuedOption([]string{"move west", "wait"}) != "" {
		t.Fatal("cue offered for an option that is not on the menu")
	}
}

func TestRetraceHome(t *testing.T) {
	v := guidedView()
	v.Memento = nil
	v.CurrentLeg = "Square"
	v.History = []harness.NavMove{
		{FromName: "Square", Direction: "north", ToName: "Lane", Outcome: harness.MoveOutcomeMoved},
		{FromName: "Lane", Direction: "east", ToName: "Bakery", Outcome: harness.MoveOutcomeMoved},
		{FromName: "Bakery", Direction: "west", ToName: "Lane", Outcome: harness.MoveOutcomeMoved},
	}
	d := Directive{ReturnHome, "Return home. Pick an exit."}
	check := func(want bool) {
		t.Helper()
		got, g, _ := GuideTravel(d, v)
		if strings.Contains(got.Instruction, "untried") || !strings.Contains(got.Instruction, "Retrace") || strings.Contains(got.Instruction, "move west") != want || g.Direction != "" {
			t.Fatal(got, g)
		}
	}
	check(true)
	v.Observation.Exits[0].Name = "Elsewhere"
	check(false)
	v.Observation.Exits[0].Name = "Square"
	v.History = append(v.History, harness.NavMove{Outcome: harness.MoveOutcomeStayed, Direction: "west", FromName: "Lane", ToName: "Lane"})
	check(false)
	v.Observation.LastFailure = "blocked"
	if _, g, _ := GuideTravel(d, v); g.Mode != harness.GuidanceRecover {
		t.Fatal(g)
	}
}

func TestGuideTravelUsesObservedBacktrack(t *testing.T) {
	v := guidedView()
	v.Memento = &harness.MementoView{
		Version:   2,
		Places:    2,
		Backtrack: &harness.BacktrackHint{Direction: "west", Destination: "Square", Confirmed: false},
	}
	v.CurrentLeg = "Square"
	v.History = nil // fresh history after service restart
	v.Observation.RoomName = "Lane"
	v.Observation.Exits = []harness.NavExit{{Direction: "west"}, {Direction: "east", Name: "Bakery"}}
	d := Directive{ReturnHome, "Return home. Pick an exit."}
	got, g, ok := GuideTravel(d, v)
	if !ok || g.Mode != harness.GuidanceExplore || g.Direction != "" {
		t.Fatalf("tentative reverse must not become NAVIGATE: %+v", g)
	}
	if !strings.Contains(got.Instruction, "move west") || !strings.Contains(got.Instruction, "unverified") {
		t.Fatalf("missing guarded reverse guidance: %q", got.Instruction)
	}
	if g.CuedOption(v.Options) != "" {
		t.Fatal("unverified reverse must not carry confirmed cue")
	}
	v.Memento.Exits = []harness.ExitMemory{{Direction: "west", Attempts: 1, Stayed: 1}}
	if rejected, _, _ := GuideTravel(d, v); strings.Contains(rejected.Instruction, "move west") {
		t.Fatal("adapter repeated a breadcrumb rejected by exit memory")
	}
	v.Memento.Exits = nil
	v.Options = []string{"move east", "finish"}
	if got := harness.TentativeBacktrack(v); got != "" {
		t.Fatalf("unoffered reverse accepted: %q", got)
	}
	v.Options = []string{"move west", "finish"}
	v.Observation.LastFailure = "closed"
	if got := harness.TentativeBacktrack(v); got != "" {
		t.Fatalf("refused reverse accepted: %q", got)
	}
}

func TestRetraceRequiresVisiblePredecessor(t *testing.T) {
	v := guidedView()
	v.CurrentLeg = "Square"
	v.Memento = nil
	v.History = []harness.NavMove{{FromName: "Square", Direction: "north", ToName: "Lane", Outcome: harness.MoveOutcomeMoved}}
	for _, tc := range []struct {
		name   string
		change func(*harness.NavPolicyView)
	}{
		{"history truncated", func(w *harness.NavPolicyView) { w.History = nil }},
		{"missing option", func(w *harness.NavPolicyView) { w.Options = w.Options[1:] }},
		{"two signs", func(w *harness.NavPolicyView) {
			w.Observation.Exits = append(slices.Clone(w.Observation.Exits), harness.NavExit{Direction: "south", Name: "Square"})
		}},
		{"teleport", func(w *harness.NavPolicyView) { w.Observation.RoomName = "Park" }},
		{"broken trail", func(w *harness.NavPolicyView) {
			w.History = append(w.History, harness.NavMove{FromName: "Other", Direction: "east", ToName: "Lane", Outcome: harness.MoveOutcomeMoved})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := v
			tc.change(&w)
			if d := homewardExit(w); d != "" {
				t.Fatalf("unexpected suggestion %q", d)
			}
		})
	}
}
