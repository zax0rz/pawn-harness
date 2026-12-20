package navworld_test

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/navworld"
)

var (
	testCtx  = context.Background()
	seeker   = navworld.Seeker{}
	finishOp = harness.NavOptionFinish
	holdOp   = harness.NavOptionHold
)

func choose(t *testing.T, policy harness.NavPolicy, view harness.NavPolicyView) string {
	t.Helper()
	choice, err := policy.Choose(testCtx, view)
	if err != nil {
		t.Fatalf("Choose: %v", err)
	}
	return choice
}

// observeFrom returns what the world shows when the character stands in room.
func observeFrom(t *testing.T, spec navworld.Spec, room string) harness.NavObservation {
	t.Helper()
	w := navworld.New(navworld.Spec{Rooms: spec.Rooms, Edges: spec.Edges, Start: room, HideNames: spec.HideNames})
	return mustObserve(t, w)
}

// offered builds the option list the manager contract describes: one move per
// visible exit, then finish, then hold.
func offered(obs harness.NavObservation) []string {
	return offeredExits(obs.Exits)
}

func offeredExits(exits []harness.NavExit) []string {
	options := make([]string, 0, len(exits)+2)
	for _, e := range exits {
		options = append(options, harness.NavMovePrefix+e.Direction)
	}
	return append(options, finishOp, holdOp)
}

func without(options []string, removed ...string) []string {
	out := make([]string, 0, len(options))
	for _, o := range options {
		if !slices.Contains(removed, o) {
			out = append(out, o)
		}
	}
	return out
}

func TestScriptedPlaysInOrderThenHolds(t *testing.T) {
	choices := []string{"move north", "finish", "bogus choice"}
	s := &navworld.Scripted{Choices: choices}
	view := harness.NavPolicyView{Options: offered(harness.NavObservation{})}
	for i, want := range choices {
		if got := choose(t, s, view); got != want {
			t.Fatalf("choice %d = %q, want %q", i, got, want)
		}
	}
	for i := 0; i < 3; i++ {
		if got := choose(t, s, view); got != holdOp {
			t.Fatalf("choice after exhaustion #%d = %q, want %q", i, got, holdOp)
		}
	}
	if got := choose(t, &navworld.Scripted{}, view); got != holdOp {
		t.Fatalf("empty script choice = %q, want hold", got)
	}
}

func TestSeekerFollowsVisibleTarget(t *testing.T) {
	town := navworld.Town()
	bridge := observeFrom(t, town, navworld.BridgeID)

	// Two exits carry the target name; the first in exit order wins. Town
	// lists the real Clock Tower first, so Seeker reaches the real one.
	view := harness.NavPolicyView{
		ViewMode:    harness.ViewModeCurrentLeg,
		CurrentLeg:  navworld.ClockTowerName,
		Observation: harness.PolicyObservation(bridge),
		Options:     offered(bridge),
	}
	if got := choose(t, seeker, view); got != "move north" {
		t.Fatalf("Seeker at the Bridge = %q, want move north (the real Clock Tower)", got)
	}

	// With the decoy declared first the same rule picks the decoy: exit order
	// decides, which is exactly what the harness's room-id check must catch.
	isDecoy := func(e navworld.Edge) bool { return e.From == navworld.BridgeID && e.Dir == "east" }
	var edges []navworld.Edge
	for _, e := range town.Edges {
		if isDecoy(e) {
			edges = append(edges, e)
		}
	}
	for _, e := range town.Edges {
		if !isDecoy(e) {
			edges = append(edges, e)
		}
	}
	swapped := navworld.Spec{Rooms: town.Rooms, Edges: edges, Start: navworld.HomeID}
	view.Observation = harness.PolicyObservation(observeFrom(t, swapped, navworld.BridgeID))
	view.Options = offeredExits(view.Observation.Exits)
	if got := choose(t, seeker, view); got != "move east" {
		t.Fatalf("Seeker at the Bridge with the decoy listed first = %q, want move east", got)
	}

	// Itinerary mode skips reached legs and heads for the next one.
	square := observeFrom(t, town, navworld.SquareID)
	view = harness.NavPolicyView{
		ViewMode:   harness.ViewModeItinerary,
		CurrentLeg: navworld.ClockTowerName, // ignored in itinerary mode
		Itinerary: []harness.NavLegView{
			{Label: navworld.ClockTowerName, Reached: true},
			{Label: navworld.FishMarketName},
			{Label: navworld.HomeName},
		},
		Observation: harness.PolicyObservation(square),
		Options:     offered(square),
	}
	if got := choose(t, seeker, view); got != "move east" {
		t.Fatalf("Seeker at the Square = %q, want move east (Fish Market)", got)
	}

	// First target in list order wins when two targets are visible. Town has
	// no room with two landmark exits, so use a hub.
	hub := navworld.Spec{
		Rooms: []navworld.Room{{ID: "h", Name: "Hub"}, {ID: "a", Name: "A"}, {ID: "b", Name: "B"}},
		Edges: []navworld.Edge{{From: "h", Dir: "north", To: "a"}, {From: "h", Dir: "east", To: "b"}},
		Start: "h",
	}
	view.Observation = harness.PolicyObservation(observeFrom(t, hub, "h"))
	view.Options = offeredExits(view.Observation.Exits)
	view.Itinerary = []harness.NavLegView{{Label: "B"}, {Label: "A"}}
	if got := choose(t, seeker, view); got != "move east" {
		t.Fatalf("Seeker with B listed before A = %q, want move east", got)
	}
	view.Itinerary = []harness.NavLegView{{Label: "A"}, {Label: "B"}}
	if got := choose(t, seeker, view); got != "move north" {
		t.Fatalf("Seeker with A listed before B = %q, want move north", got)
	}

	// Hidden names cannot be matched.
	hidden := town
	hidden.HideNames = true
	view = harness.NavPolicyView{
		ViewMode:    harness.ViewModeCurrentLeg,
		CurrentLeg:  navworld.ClockTowerName,
		Observation: harness.PolicyObservation(observeFrom(t, hidden, navworld.BridgeID)),
	}
	view.Options = offeredExits(view.Observation.Exits)
	if got := choose(t, seeker, view); !strings.HasPrefix(got, "move ") {
		t.Fatalf("Seeker with hidden names = %q, want a move and never finish", got)
	}
}

func TestSeekerExplores(t *testing.T) {
	town := navworld.Town()
	crossroads := observeFrom(t, town, navworld.CrossroadsID)
	view := harness.NavPolicyView{
		ViewMode:    harness.ViewModeCurrentLeg,
		CurrentLeg:  navworld.FishMarketName, // not visible from the Crossroads
		Observation: harness.PolicyObservation(crossroads),
		Options:     offered(crossroads),
	}
	// Histories are real walks from the Cottage, so the names behind the
	// character count as seen exactly as they would for the manager.
	fromLane := []harness.NavMove{
		{FromName: navworld.HomeName, Direction: "north", ToName: "Lane"},
		{FromName: "Lane", Direction: "north", ToName: "Crossroads"},
	}
	viaBridge := append(slices.Clone(fromLane),
		harness.NavMove{FromName: "Crossroads", Direction: "north", ToName: "Bridge"},
		harness.NavMove{FromName: "Bridge", Direction: "south", ToName: "Crossroads"},
	)
	viaSquare := append(slices.Clone(fromLane),
		harness.NavMove{FromName: "Crossroads", Direction: "east", ToName: "Square"},
		harness.NavMove{FromName: "Square", Direction: "west", ToName: "Crossroads"},
	)
	viaOrchard := append(slices.Clone(fromLane),
		harness.NavMove{FromName: "Crossroads", Direction: "west", ToName: "Orchard"},
		harness.NavMove{FromName: "Orchard", Direction: "east", ToName: "Crossroads"},
	)

	// A destination name never seen before comes first, in exit order.
	if got := choose(t, seeker, view); got != "move north" {
		t.Fatalf("no history: choice = %q, want move north (Bridge is the first unseen name)", got)
	}
	view.History = fromLane
	if got := choose(t, seeker, view); got != "move north" {
		t.Fatalf("arrived from the Lane: choice = %q, want move north (Bridge unseen)", got)
	}
	view.History = viaBridge
	if got := choose(t, seeker, view); got != "move east" {
		t.Fatalf("Bridge seen: choice = %q, want move east (Square unseen)", got)
	}
	view.History = append(slices.Clone(viaBridge), viaSquare[2:]...)
	if got := choose(t, seeker, view); got != "move west" {
		t.Fatalf("Bridge and Square seen: choice = %q, want move west (Orchard unseen)", got)
	}

	// Everything seen: the first exit that does not reverse the last move.
	all := append(slices.Clone(viaBridge), viaSquare[2:]...)
	all = append(all, viaOrchard[2:]...)
	all = append(all,
		harness.NavMove{FromName: navworld.ClockTowerName, Direction: "south", ToName: "Bridge"},
		harness.NavMove{FromName: navworld.FishMarketName, Direction: "west", ToName: "Square"},
		harness.NavMove{FromName: "Harbour", Direction: "west", ToName: navworld.FishMarketName},
	)
	view.History = append(slices.Clone(all), harness.NavMove{FromName: "Lane", Direction: "north", ToName: "Crossroads"})
	if got := choose(t, seeker, view); got != "move north" {
		t.Fatalf("arriving from the Lane: choice = %q, want move north (south reverses)", got)
	}
	view.History = append(slices.Clone(all), harness.NavMove{FromName: "Bridge", Direction: "south", ToName: "Crossroads"})
	if got := choose(t, seeker, view); got != "move south" {
		t.Fatalf("arriving from the Bridge: choice = %q, want move south (Lane is listed before Square)", got)
	}

	// Dead end: the only exit reverses, and is still taken.
	orchard := observeFrom(t, town, navworld.OrchardID)
	view.Observation = harness.PolicyObservation(orchard)
	view.Options = offered(orchard)
	view.History = append(slices.Clone(all), harness.NavMove{FromName: "Crossroads", Direction: "west", ToName: "Orchard"})
	if got := choose(t, seeker, view); got != "move east" {
		t.Fatalf("dead end: choice = %q, want move east (the only exit)", got)
	}

	// An exit reverses the last move by name as well as by direction, so
	// after leaving the real Clock Tower both "Clock Tower" exits are skipped.
	bridge := observeFrom(t, town, navworld.BridgeID)
	view.Observation = harness.PolicyObservation(bridge)
	view.Options = offered(bridge)
	view.History = []harness.NavMove{
		{FromName: "Lane", Direction: "north", ToName: "Crossroads"},
		{FromName: "Crossroads", Direction: "north", ToName: "Bridge"},
		{FromName: navworld.ClockTowerName, Direction: "south", ToName: "Bridge"},
	}
	if got := choose(t, seeker, view); got != "move south" {
		t.Fatalf("after the Clock Tower: choice = %q, want move south (both Clock Tower exits reverse)", got)
	}

	// With hidden names only the direction can tell.
	hidden := town
	hidden.HideNames = true
	view.Observation = harness.PolicyObservation(observeFrom(t, hidden, navworld.BridgeID))
	view.Options = offeredExits(view.Observation.Exits)
	view.History = view.History[:2] // arrived from the Crossroads going north
	if got := choose(t, seeker, view); got != "move north" {
		t.Fatalf("hidden names, arrived going north: choice = %q, want move north (south reverses, north is first)", got)
	}
	view.History = []harness.NavMove{{FromName: "Somewhere", Direction: "south", ToName: "Bridge"}}
	if got := choose(t, seeker, view); got != "move east" {
		t.Fatalf("hidden names, arrived going south: choice = %q, want move east (north reverses)", got)
	}

	// Offered options filter what may be chosen: with the two unseen exits to
	// the north and east removed, the Orchard is the first offered unseen exit.
	view.Observation = harness.PolicyObservation(crossroads)
	view.Options = without(offered(crossroads), "move north", "move east")
	view.History = fromLane
	if got := choose(t, seeker, view); got != "move west" {
		t.Fatalf("filtered options: choice = %q, want move west (first offered unseen exit)", got)
	}
}

func TestSeekerFinishOnlyWhenNothingLeft(t *testing.T) {
	home := observeFrom(t, navworld.Town(), navworld.HomeID)
	all := []harness.NavLegView{
		{Label: navworld.ClockTowerName, Reached: true},
		{Label: navworld.FishMarketName, Reached: true},
		{Label: navworld.HomeName, Reached: true},
	}
	cases := []struct {
		name   string
		view   harness.NavPolicyView
		finish bool
	}{
		{"no current leg", harness.NavPolicyView{ViewMode: harness.ViewModeCurrentLeg}, true},
		{"empty itinerary", harness.NavPolicyView{ViewMode: harness.ViewModeItinerary}, true},
		{"every leg reached", harness.NavPolicyView{ViewMode: harness.ViewModeItinerary, Itinerary: all}, true},
		{"unknown mode with nothing left behaves like current leg", harness.NavPolicyView{ViewMode: "nonsense"}, true},
		{"pending current leg", harness.NavPolicyView{ViewMode: harness.ViewModeCurrentLeg, CurrentLeg: navworld.FishMarketName}, false},
		{"last leg pending", harness.NavPolicyView{ViewMode: harness.ViewModeItinerary, Itinerary: []harness.NavLegView{all[0], all[1], {Label: navworld.HomeName}}}, false},
		{"middle leg pending", harness.NavPolicyView{ViewMode: harness.ViewModeItinerary, Itinerary: []harness.NavLegView{all[0], {Label: navworld.FishMarketName}, all[2]}}, false},
		{"first leg pending", harness.NavPolicyView{ViewMode: harness.ViewModeItinerary, Itinerary: []harness.NavLegView{{Label: navworld.ClockTowerName}, all[1], all[2]}}, false},
		{"unknown mode with a current leg", harness.NavPolicyView{ViewMode: "nonsense", CurrentLeg: navworld.FishMarketName}, false},
	}
	for _, tc := range cases {
		view := tc.view
		view.Observation = harness.PolicyObservation(home)
		view.Options = offered(home)
		got := choose(t, seeker, view)
		if (got == finishOp) != tc.finish {
			t.Fatalf("%s: choice = %q, want finish=%v", tc.name, got, tc.finish)
		}
		if !tc.finish && !strings.HasPrefix(got, "move ") {
			t.Fatalf("%s: choice = %q, want a move while work remains", tc.name, got)
		}
		// Without finish on offer the same view holds instead.
		view.Options = without(offered(home), finishOp)
		if got := choose(t, seeker, view); tc.finish && got != holdOp {
			t.Fatalf("%s without finish offered: choice = %q, want hold", tc.name, got)
		}
	}
}

// TestSeekerChoiceIsAlwaysOffered is the property test: over every room of a
// few specs, both view modes (and unknown ones), varied leg state, history and
// option lists, Seeker only ever answers with an offered option, finishes only
// when nothing is left and is deterministic.
func TestSeekerChoiceIsAlwaysOffered(t *testing.T) {
	hidden := navworld.Town()
	hidden.HideNames = true
	odd := navworld.Spec{
		Rooms: []navworld.Room{{ID: "a", Name: "A"}, {ID: "b", Name: "B"}, {ID: "c", Name: "Vault"}},
		Edges: []navworld.Edge{{From: "a", Dir: "north", To: "b"}, {From: "b", Dir: "south", To: "a"}, {From: "b", Dir: "up", To: "c"}, {From: "c", Dir: "jump", To: "a"}},
		Start: "a",
	}
	modes := []string{harness.ViewModeCurrentLeg, harness.ViewModeItinerary, "", "nonsense"}
	optionShapes := []struct {
		name  string
		apply func([]string) []string
	}{
		{"all", func(o []string) []string { return o }},
		{"no finish", func(o []string) []string { return without(o, finishOp) }},
		{"no hold", func(o []string) []string { return without(o, holdOp) }},
		{"moves only", func(o []string) []string { return without(o, finishOp, holdOp) }},
		{"hold only", func([]string) []string { return []string{holdOp} }},
		{"finish only", func([]string) []string { return []string{finishOp} }},
		{"none", func([]string) []string { return nil }},
	}

	calls := 0
	for _, spec := range []navworld.Spec{navworld.Town(), hidden, odd} {
		rooms := roomIndex(spec)
		names := make([]string, 0, len(rooms))
		for _, r := range spec.Rooms {
			names = append(names, r.Name)
		}
		for _, room := range spec.Rooms {
			obs := observeFrom(t, spec, room.ID)
			// A realistic history: the shortest walk from the start to here.
			var walk []harness.NavMove
			here := spec.Start
			for _, e := range shortestPath(spec, spec.Start, room.ID) {
				walk = append(walk, harness.NavMove{FromName: rooms[here].Name, Direction: e.Dir, ToName: rooms[e.To].Name})
				here = e.To
			}
			histories := [][]harness.NavMove{
				nil,
				walk,
				append(slices.Clone(walk), harness.NavMove{FromName: rooms[room.ID].Name, Direction: "north", ToName: "Somewhere"}),
				append(slices.Clone(walk), harness.NavMove{FromName: "Somewhere", Direction: "jump", ToName: rooms[room.ID].Name}),
			}
			itineraries := [][]harness.NavLegView{
				nil,
				{{Label: navworld.ClockTowerName}, {Label: navworld.FishMarketName}, {Label: navworld.HomeName}},
				{{Label: navworld.ClockTowerName, Reached: true}, {Label: navworld.FishMarketName}, {Label: navworld.HomeName}},
				{{Label: navworld.ClockTowerName, Reached: true}, {Label: navworld.FishMarketName, Reached: true}, {Label: navworld.HomeName, Reached: true}},
				{{Label: ""}, {Label: navworld.FishMarketName}},
			}
			for _, mode := range modes {
				for _, currentLeg := range append([]string{"", "Nowhere"}, names...) {
					for _, itinerary := range itineraries {
						for _, history := range histories {
							view := harness.NavPolicyView{
								ViewMode:    mode,
								CurrentLeg:  currentLeg,
								Itinerary:   itinerary,
								Observation: harness.PolicyObservation(obs),
								History:     history,
							}
							// Nothing left: current_leg mode with no current leg,
							// or itinerary mode with every label reached.
							nothingLeft := currentLeg == ""
							if mode == harness.ViewModeItinerary {
								nothingLeft = allReached(itinerary)
							}
							for _, shape := range optionShapes {
								view.Options = shape.apply(offered(obs))
								got := choose(t, seeker, view)
								calls++
								where := fmt.Sprintf("spec start %q room %q mode=%q leg=%q history=%d options=%s",
									spec.Start, room.ID, mode, currentLeg, len(history), shape.name)
								checkSeekerChoice(t, got, view.Options, nothingLeft, where)
								if again := choose(t, seeker, view); again != got {
									t.Fatalf("%s: Seeker is not deterministic: %q then %q", where, got, again)
								}
							}
						}
					}
				}
			}
		}
	}
	if calls < 10000 {
		t.Fatalf("only %d Seeker calls exercised, want a real sweep", calls)
	}
	t.Logf("Seeker checked on %d views", calls)
}

// checkSeekerChoice is the oracle for one Seeker decision. In a view that
// follows the manager's contract (hold is offered) the choice is always an
// offered option and finish is chosen exactly when nothing is left. With
// nothing left but no finish on offer the policy holds, or takes an offered
// move when even hold is missing. A view that offers no hold while work
// remains is outside the contract: finish is forbidden there, so the answer is
// an offered move, or hold (unoffered) when not even a move is offered.
func checkSeekerChoice(t *testing.T, got string, options []string, nothingLeft bool, where string) {
	t.Helper()
	isMove := strings.HasPrefix(got, harness.NavMovePrefix)
	switch {
	case nothingLeft && slices.Contains(options, finishOp):
		if got != finishOp {
			t.Fatalf("%s: nothing left and finish offered, choice %q", where, got)
		}
	case nothingLeft && slices.Contains(options, holdOp):
		if got != holdOp {
			t.Fatalf("%s: nothing left, finish not offered, choice %q, want hold", where, got)
		}
	case nothingLeft:
		if got != holdOp && !(isMove && slices.Contains(options, got)) {
			t.Fatalf("%s: nothing left, only moves offered, choice %q, want hold or an offered move", where, got)
		}
	case slices.Contains(options, holdOp):
		if !slices.Contains(options, got) {
			t.Fatalf("%s: choice %q is not offered (options %v)", where, got, options)
		}
		if got == finishOp {
			t.Fatalf("%s: finish with work left", where)
		}
	default:
		// Work left, no hold offered: take an offered move if there is one,
		// otherwise hold. Finish is never the answer.
		if got == finishOp || !(got == holdOp || (isMove && slices.Contains(options, got))) {
			t.Fatalf("%s: no hold offered with work left, choice %q, want an offered move or hold", where, got)
		}
	}
}

func allReached(legs []harness.NavLegView) bool {
	for _, l := range legs {
		if !l.Reached {
			return false
		}
	}
	return true
}

// shortestPath returns the edges of one BFS-shortest walk from start to goal.
func shortestPath(spec navworld.Spec, start, goal string) []navworld.Edge {
	if start == goal {
		return nil
	}
	exits := adjacency(spec)
	parent := map[string]navworld.Edge{start: {}}
	queue := []string{start}
	for len(queue) > 0 {
		here := queue[0]
		queue = queue[1:]
		for _, e := range exits[here] {
			if _, seen := parent[e.To]; seen {
				continue
			}
			parent[e.To] = e
			if e.To == goal {
				var path []navworld.Edge
				for at := goal; at != start; {
					edge := parent[at]
					path = append([]navworld.Edge{edge}, path...)
					at = edge.From
				}
				return path
			}
			queue = append(queue, e.To)
		}
	}
	return nil
}

// leg is one itinerary leg for the driver: a label the policy can match and
// the room id the driver verifies against.
type leg struct {
	label string
	id    string
}

type driveResult struct {
	steps        int
	commands     []string
	choices      []string
	visited      []string // room id of every observation, in order
	reachedAt    []int    // step at which each leg earned evidence, -1 if never
	outOfOrderAt []int    // steps where a later leg's room was seen while an earlier leg was pending
	finished     bool
	finalRoomID  string
}

func (r driveResult) trace() string {
	return fmt.Sprintf("visited %v; choices %v; reachedAt %v", r.visited, r.choices, r.reachedAt)
}

// drive runs the manager's loop against a World: observe, verify the current
// leg from the observation, build the view from the state after verification,
// let the policy choose, send.
func drive(t *testing.T, w *navworld.World, policy harness.NavPolicy, mode string, legs []leg, maxSteps int) driveResult {
	t.Helper()
	rooms := roomIndex(navworld.Town())
	reached := make([]bool, len(legs))
	res := driveResult{reachedAt: make([]int, len(legs))}
	for i := range res.reachedAt {
		res.reachedAt[i] = -1
	}
	currentLeg := func() int {
		i := 0
		for i < len(legs) && reached[i] {
			i++
		}
		return i
	}
	var history []harness.NavMove
	for step := 0; step < maxSteps; step++ {
		res.steps = step + 1
		obs := mustObserve(t, w)
		res.visited = append(res.visited, obs.RoomID)

		// Out of order: a later leg's room is observed while an earlier leg
		// is still pending. It earns nothing.
		for l := currentLeg() + 1; l < len(legs); l++ {
			if legs[l].id == obs.RoomID {
				res.outOfOrderAt = append(res.outOfOrderAt, step)
				break
			}
		}
		// Verify the current leg from the observation only.
		if c := currentLeg(); c < len(legs) && legs[c].id == obs.RoomID {
			reached[c] = true
			res.reachedAt[c] = step
		}

		// The view reflects the state after verification.
		view := harness.NavPolicyView{ViewMode: mode, Observation: harness.PolicyObservation(obs), History: history}
		if mode == harness.ViewModeItinerary {
			for i, l := range legs {
				view.Itinerary = append(view.Itinerary, harness.NavLegView{Label: l.label, Reached: reached[i]})
			}
		} else if c := currentLeg(); c < len(legs) {
			view.CurrentLeg = legs[c].label
		}
		view.Options = offered(obs)

		choice := choose(t, policy, view)
		res.choices = append(res.choices, choice)
		if choice == finishOp {
			res.finished = true
			break
		}
		if dir, ok := strings.CutPrefix(choice, harness.NavMovePrefix); ok {
			res.commands = append(res.commands, choice)
			from := w.Position()
			mustSend(t, w, choice)
			to := w.Position()
			if from != to {
				history = append(history, harness.NavMove{FromName: rooms[from].Name, Direction: dir, ToName: rooms[to].Name})
			}
		}
	}
	res.finalRoomID = w.Position()
	return res
}

// creditedInOrder reports whether legs were credited strictly in list order:
// steps increase, and no leg earns evidence before an earlier one.
func creditedInOrder(reachedAt []int) bool {
	previous := -1
	for i, at := range reachedAt {
		if at < 0 {
			for _, later := range reachedAt[i:] {
				if later >= 0 {
					return false
				}
			}
			return true
		}
		if at <= previous {
			return false
		}
		previous = at
	}
	return true
}

// TestSeekerCompletesTownItinerary drives the specified Seeker over Town the
// way the manager would. It guards the fixture's exit order: if someone
// reorders Town's edges so the greedy walk can no longer get home, this fails
// before any manager test does.
func TestSeekerCompletesTownItinerary(t *testing.T) {
	town := navworld.Town()
	tower := func(homeLabel string) []leg {
		return []leg{
			{navworld.ClockTowerName, navworld.ClockTowerID},
			{navworld.FishMarketName, navworld.FishMarketID},
			{homeLabel, navworld.HomeID},
		}
	}
	market := func(homeLabel string) []leg {
		return []leg{
			{navworld.FishMarketName, navworld.FishMarketID},
			{navworld.ClockTowerName, navworld.ClockTowerID},
			{homeLabel, navworld.HomeID},
		}
	}
	const unnamed = "Return home"
	trips := []struct {
		name string
		legs func(homeLabel string) []leg
	}{
		{"clock tower then fish market", tower},
		{"fish market then clock tower", market},
	}
	for _, trip := range trips {
		// Current-leg mode shows one label at a time, so the home leg can be
		// labelled with the room name.
		t.Run(trip.name+"/current_leg", func(t *testing.T) {
			w := navworld.New(town)
			legs := trip.legs(navworld.HomeName)
			requireCompleted(t, w, legs, drive(t, w, seeker, harness.ViewModeCurrentLeg, legs, 60))
		})
		// Itinerary mode shows every unreached label at once. With the home
		// leg labelled by intent the Clock Tower trip completes.
		t.Run(trip.name+"/itinerary", func(t *testing.T) {
			w := navworld.New(town)
			legs := trip.legs(unnamed)
			if trip.name == "fish market then clock tower" {
				requirePulledBack(t, w, legs, drive(t, w, seeker, harness.ViewModeItinerary, legs, 12))
				return
			}
			requireCompleted(t, w, legs, drive(t, w, seeker, harness.ViewModeItinerary, legs, 60))
		})
	}

	// Two observations show a later leg's room while an earlier leg is still
	// pending, and neither earns anything. Step 0 is the start: the character
	// is already in the Cottage, the last leg's room. Step 4 is the real
	// Clock Tower, passed on the way to the Fish Market. The Clock Tower is
	// only credited on its later, in-order visit at step 16.
	t.Run("out of order visits earn nothing", func(t *testing.T) {
		w := navworld.New(town)
		legs := market(navworld.HomeName)
		res := drive(t, w, seeker, harness.ViewModeCurrentLeg, legs, 60)
		if want := []int{0, 4}; !reflect.DeepEqual(res.outOfOrderAt, want) {
			t.Fatalf("out-of-order observations at steps %v, want %v; %s", res.outOfOrderAt, want, res.trace())
		}
		if res.reachedAt[1] < res.reachedAt[0] {
			t.Fatalf("Clock Tower credited at step %d before the Fish Market at step %d", res.reachedAt[1], res.reachedAt[0])
		}
	})

	// Itinerary mode shows every unreached label at once, and a label that is
	// a visible exit name is a target from the first step. With the home leg
	// labelled "Cottage" the Seeker sees it from the Lane on its second step
	// and turns straight back. It never reaches a landmark and never finishes.
	// That is the specified rule, and a reason to label a return leg by
	// intent rather than by room name when comparing the two view modes.
	t.Run("itinerary with the home leg named after the room turns back at once", func(t *testing.T) {
		w := navworld.New(town)
		legs := tower(navworld.HomeName)
		res := drive(t, w, seeker, harness.ViewModeItinerary, legs, 12)
		if res.finished {
			t.Fatalf("Seeker finished: %s", res.trace())
		}
		if res.reachedAt[0] >= 0 || res.reachedAt[1] >= 0 {
			t.Fatalf("a landmark was credited: %s", res.trace())
		}
		want := []string{navworld.HomeID, navworld.LaneID, navworld.HomeID, navworld.LaneID, navworld.HomeID, navworld.LaneID, navworld.HomeID, navworld.LaneID, navworld.HomeID, navworld.LaneID, navworld.HomeID, navworld.LaneID}
		if !reflect.DeepEqual(res.visited, want) {
			t.Fatalf("visited %v, want the Cottage/Lane ping-pong %v", res.visited, want)
		}
	})

	// Hidden names: the Seeker cannot read targets. It still walks north and
	// so stumbles into the first leg, but it can never find the Fish Market
	// or choose finish; the loop runs to the budget and stops.
	t.Run("hidden names never completes", func(t *testing.T) {
		hidden := town
		hidden.HideNames = true
		w := navworld.New(hidden)
		legs := tower(unnamed)
		res := drive(t, w, seeker, harness.ViewModeItinerary, legs, 40)
		if res.finished {
			t.Fatalf("Seeker finished with hidden names: %s", res.trace())
		}
		if res.reachedAt[1] >= 0 || res.reachedAt[2] >= 0 {
			t.Fatalf("a later leg was credited by chance: %s", res.trace())
		}
		if !creditedInOrder(res.reachedAt) {
			t.Fatalf("legs credited out of order: %v", res.reachedAt)
		}
		if res.steps != 40 {
			t.Fatalf("steps = %d, want the budget of 40", res.steps)
		}
	})
}

// requirePulledBack asserts the itinerary-mode trap: the trip to the Fish
// Market passes the real Clock Tower while the Fish Market is still pending.
// The Clock Tower label stays unreached in the view and is visible from the
// Bridge, so the Seeker, which matches any unreached label, walks back in
// instead of going on. In current-leg mode the same trip completes because
// the policy never sees the "Clock Tower" label early. This follows from the
// specified rule and is worth knowing when comparing the two view modes.
func requirePulledBack(t *testing.T, w *navworld.World, legs []leg, res driveResult) {
	t.Helper()
	if res.finished {
		t.Fatalf("Seeker finished: %s", res.trace())
	}
	if !reflect.DeepEqual(res.reachedAt, []int{-1, -1, -1}) {
		t.Fatalf("a leg was credited: %s", res.trace())
	}
	want := []string{navworld.HomeID, navworld.LaneID, navworld.CrossroadsID, navworld.BridgeID, navworld.ClockTowerID}
	for i := 5; i < len(res.visited); i++ {
		want = append(want, []string{navworld.BridgeID, navworld.ClockTowerID}[(i-5)%2])
	}
	if !reflect.DeepEqual(res.visited, want) {
		t.Fatalf("visited %v, want the Bridge/Clock Tower ping-pong %v", res.visited, want)
	}
}

func requireCompleted(t *testing.T, w *navworld.World, legs []leg, res driveResult) {
	t.Helper()
	for i, at := range res.reachedAt {
		if at < 0 {
			t.Fatalf("leg %q never earned evidence; %s", legs[i].label, res.trace())
		}
	}
	if !creditedInOrder(res.reachedAt) {
		t.Fatalf("legs credited out of order: %v", res.reachedAt)
	}
	if !res.finished {
		t.Fatalf("Seeker never chose finish; %s", res.trace())
	}
	if res.finalRoomID != navworld.HomeID {
		t.Fatalf("finished in %q, want %q; %s", res.finalRoomID, navworld.HomeID, res.trace())
	}
	if w.ObserveCount() != res.steps {
		t.Fatalf("ObserveCount = %d, steps = %d", w.ObserveCount(), res.steps)
	}
	if !reflect.DeepEqual(w.Commands(), res.commands) {
		t.Fatalf("Commands = %v, driver sent %v", w.Commands(), res.commands)
	}
	t.Logf("completed in %d steps and %d commands: visited %v", res.steps, len(res.commands), res.visited)
}

func TestRecorderCapturesCallsAndCopies(t *testing.T) {
	inner := &navworld.Scripted{Choices: []string{"move north", "finish"}}
	rec := &navworld.Recorder{Inner: inner}
	obs := harness.NavObservation{Seq: 3, RoomID: navworld.BridgeID, RoomName: "Bridge", Exits: []harness.NavExit{{Direction: "north", Name: navworld.ClockTowerName}}}
	view := harness.NavPolicyView{
		ViewMode:    harness.ViewModeItinerary,
		CurrentLeg:  navworld.ClockTowerName,
		Itinerary:   []harness.NavLegView{{Label: navworld.ClockTowerName}},
		Observation: harness.PolicyObservation(obs),
		History:     []harness.NavMove{{FromName: "Lane", Direction: "north", ToName: "Crossroads"}},
		Options:     []string{"move north", finishOp, holdOp},
	}
	if got := choose(t, rec, view); got != "move north" {
		t.Fatalf("first choice = %q, want move north", got)
	}
	// Mutating the view after the call must not change the record.
	view.Itinerary[0].Label = "edited"
	view.History[0].ToName = "edited"
	view.Options[0] = "edited"
	view.Observation.Exits[0].Name = "edited"
	if got := choose(t, rec, view); got != "finish" {
		t.Fatalf("second choice = %q, want finish", got)
	}
	calls := rec.Calls()
	if len(calls) != 2 {
		t.Fatalf("Calls = %d, want 2", len(calls))
	}
	first := calls[0].View
	if first.Itinerary[0].Label != navworld.ClockTowerName || first.History[0].ToName != "Crossroads" || first.Options[0] != "move north" || first.Observation.Exits[0].Name != navworld.ClockTowerName {
		t.Fatalf("first recorded view was changed through the caller's slice: %+v", first)
	}
	if first.Observation.RoomName != "Bridge" || first.ViewMode != harness.ViewModeItinerary || first.CurrentLeg != navworld.ClockTowerName {
		t.Fatalf("first recorded view = %+v", first)
	}
	if second := calls[1].View; second.Itinerary[0].Label != "edited" {
		t.Fatalf("second recorded view should reflect the view as passed: %+v", second)
	}
	// Mutating the returned record must not change the recorder.
	calls[0].View.Options[0] = "edited"
	calls[0].View.Observation.Exits[0].Name = "edited"
	calls[0].Choice = "edited"
	if again := rec.Calls(); again[0].Choice != "move north" || again[0].View.Options[0] != "move north" || again[0].View.Observation.Exits[0].Name != navworld.ClockTowerName {
		t.Fatalf("record changed through the returned slice: %+v", again[0])
	}
	if got := rec.Choices(); !reflect.DeepEqual(got, []string{"move north", "finish"}) {
		t.Fatalf("Choices = %v", got)
	}
}

func TestRecorderWithoutInnerPolicy(t *testing.T) {
	rec := &navworld.Recorder{}
	view := harness.NavPolicyView{Options: []string{holdOp}}
	choice, err := rec.Choose(testCtx, view)
	if err == nil {
		t.Fatalf("Choose without an inner policy error = nil, want an error")
	}
	if choice != "" {
		t.Fatalf("Choose without an inner policy choice = %q, want empty", choice)
	}
	calls := rec.Calls()
	if len(calls) != 1 || calls[0].Choice != "" || !reflect.DeepEqual(calls[0].View.Options, []string{holdOp}) {
		t.Fatalf("Calls = %+v, want the failed call recorded", calls)
	}
}

// A restarted worker builds a new Scripted; with the view's durable Step it must
// continue the script, not replay it.
func TestScriptedFollowsDurableStep(t *testing.T) {
	script := []string{"hold", "move east", "move north", finishOp}
	first := &navworld.Scripted{Choices: script}
	if got := choose(t, first, harness.NavPolicyView{Step: 1}); got != "hold" {
		t.Fatalf("step 1 = %q", got)
	}
	if got := choose(t, first, harness.NavPolicyView{Step: 2}); got != "move east" {
		t.Fatalf("step 2 = %q", got)
	}
	// Withheld decision: asked again at the same step, same answer.
	if got := choose(t, first, harness.NavPolicyView{Step: 2}); got != "move east" {
		t.Fatalf("repeat step 2 = %q", got)
	}
	restarted := &navworld.Scripted{Choices: script}
	if got := choose(t, restarted, harness.NavPolicyView{Step: 3}); got != "move north" {
		t.Fatalf("after restart step 3 = %q, want move north", got)
	}
	if got := choose(t, restarted, harness.NavPolicyView{Step: 9}); got != holdOp {
		t.Fatalf("past the script = %q, want hold", got)
	}
}
