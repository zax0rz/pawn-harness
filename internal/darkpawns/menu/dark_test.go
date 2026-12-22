package menu_test

import (
	"slices"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/darkpawns/combat/replay"
	"github.com/zax0rz/pawn-harness/internal/darkpawns/menu"
	"github.com/zax0rz/pawn-harness/internal/options"
)

// exitsOffered lists the directions the menu offers after command printed text
// in a room too dark to see, where the game sends no Room.Info.
func exitsOffered(command, text string, dark bool) []string {
	snap := baseSnapshot()
	snap.Command, snap.Text = command, text
	if dark {
		snap.State.Room = replay.WireTracked[replay.WireRoomInfo]{}
		snap.State.Entities = replay.WireTracked[replay.WireRoomEntities]{}
	} else {
		snap.State.Room.Value.Exits = map[string]int{"e": 84731}
	}
	got := commandSet(menu.FromSnapshot(snap, options.Config{MaxOptions: 200}))
	out := []string{}
	for _, d := range []string{"north", "east", "south", "west", "up", "down"} {
		if got[d] {
			out = append(out, d)
		}
	}
	return out
}

// The text is from a live game. The exits command still answers in the dark,
// and it is the only thing there that says which ways lead out.
func TestExitsCommandShowsTheWayOutOfTheDark(t *testing.T) {
	const listed = "Obvious exits:\r\nNorth - Entering a Dim Street\r\nEast  - Too dark to tell\r\n\r\n24H 100M 60V > "
	for name, tc := range map[string]struct {
		command, text string
		dark          bool
		want          []string
	}{
		"dark room":           {"exits", listed, true, []string{"north", "east"}},
		"after other output":  {"exits", "A rat squeaks.\r\n" + listed, true, []string{"north", "east"}},
		"no way out":          {"exits", "Obvious exits:\r\n None.\r\n\r\n24H 100M 60V > ", true, []string{}},
		"blind":               {"exits", "You can't see a damned thing, you're blind!\r\n", true, []string{}},
		"stops at other text": {"exits", "Obvious exits:\r\nNorth - A Street\r\nA rat leaves east.\r\nWest  - said a rat\r\n", true, []string{"north"}},
		"another command":     {"say hi", listed, true, []string{}},
		"quoted by somebody":  {"exits", "Bob says, 'Obvious exits:'\r\nNorth - A Street\r\n", true, []string{}},
		"lit room keeps GMCP": {"exits", listed, false, []string{"east"}},
	} {
		if got := exitsOffered(tc.command, tc.text, tc.dark); !slices.Equal(got, tc.want) {
			t.Errorf("%s: exits = %v, want %v", name, got, tc.want)
		}
	}
}

// A player who walks into the dark knows which way they came from. The text is
// from a live game.
func TestSteppingIntoTheDarkOffersTheWayBack(t *testing.T) {
	const dark = "Darkness\r\nIt is too dark here to see much of anything...\r\n\r\n24H 100M 60V > "
	for name, tc := range map[string]struct {
		command, text string
		dark          bool
		want          []string
	}{
		"walked south":        {"south", dark, true, []string{"north"}},
		"climbed down":        {"down", dark, true, []string{"up"}},
		"could not move":      {"south", "Alas, you cannot go that way...\r\n", true, []string{}},
		"looked in the dark":  {"look", dark, true, []string{}},
		"looked that way":     {"look south", dark, true, []string{}},
		"fled somewhere":      {"flee", dark, true, []string{}},
		"quoted by somebody":  {"south", "Bob says, 'It is too dark here to see much of anything...'\r\n", true, []string{}},
		"lit room keeps GMCP": {"south", dark, false, []string{"east"}},
	} {
		if got := exitsOffered(tc.command, tc.text, tc.dark); !slices.Equal(got, tc.want) {
			t.Errorf("%s: exits = %v, want %v", name, got, tc.want)
		}
	}
}

// "help hold" gives the torch as its example.
func TestHoldIsOfferedForCarriedItems(t *testing.T) {
	snap := baseSnapshot()
	snap.State.Inventory = replay.WireTracked[[]replay.WireItemEntry]{Known: true, Fresh: true, Seq: 9,
		Value: &[]replay.WireItemEntry{{Name: "a torch"}}}
	if !commandSet(menu.FromSnapshot(snap, options.Config{MaxOptions: 200}))["hold torch"] {
		t.Error("missing hold torch")
	}
}
