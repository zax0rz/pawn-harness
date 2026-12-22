package menu_test

import (
	"testing"

	"github.com/zax0rz/pawn-harness/internal/darkpawns/combat/replay"
	"github.com/zax0rz/pawn-harness/internal/darkpawns/menu"
	"github.com/zax0rz/pawn-harness/internal/options"
)

// These shapes come from a live game rather than the protocol document: a door
// that the player opened by typing "door" arrives without a name, and
// Room.Info is not sent again when a door opens.
func TestDoorTheGameDidNotName(t *testing.T) {
	door := func(state string) map[string]bool {
		snap := baseSnapshot()
		snap.State.Room.Value.Exits = map[string]int{"e": 84731}
		snap.State.Doors = replay.WireTracked[replay.WireRoomDoors]{Known: true, Fresh: true, Seq: 9,
			Value: &replay.WireRoomDoors{Num: 84729, Doors: map[string]replay.WireRoomDoor{"s": {State: state}}}}
		return commandSet(menu.FromSnapshot(snap, options.Config{MaxOptions: 200}))
	}
	if got := door("closed"); !got["open door south"] || got["south"] {
		t.Errorf("closed: open=%v walk=%v", got["open door south"], got["south"])
	}
	if got := door("open"); !got["close door south"] || !got["south"] {
		t.Errorf("open: close=%v walk=%v", got["close door south"], got["south"])
	}
	if got := door("locked"); got["open door south"] || got["south"] {
		t.Errorf("locked: open=%v walk=%v", got["open door south"], got["south"])
	}
}

// A closed door is absent from the exits, so looking that way is how a player
// finds it. Every direction is offered: offering only some would give away
// where the doors are.
func TestLookingForDoorsGivesNothingAway(t *testing.T) {
	snap := baseSnapshot()
	snap.State.Room.Value.Exits = map[string]int{"e": 84731}
	got := commandSet(menu.FromSnapshot(snap, options.Config{MaxOptions: 200}))
	for _, d := range []string{"north", "east", "south", "west", "up", "down"} {
		if !got["look "+d] {
			t.Errorf("missing look %s", d)
		}
	}
	snap.State.Progression.Value.Position = "fighting"
	snap.State.Progression.Value.Fighting = true
	snap.State.Combat.Value.Fighting = true
	if commandSet(menu.FromSnapshot(snap, options.Config{MaxOptions: 200}))["look north"] {
		t.Error("the game refuses to look in a direction during a fight")
	}
}

func TestConsiderIsOfferedForCreatures(t *testing.T) {
	snap := baseSnapshot()
	snap.State.Entities.Value.Mobs = []replay.WireRoomMob{{Name: "a brown rat", Target: "rat"}}
	if !commandSet(menu.FromSnapshot(snap, options.Config{MaxOptions: 200}))["consider rat"] {
		t.Error("missing consider")
	}
}

// The game sends no door event when a look prints a written description, since
// that text does not say whether the door is closed. A player still reads the
// word and tries it.
func TestDoorReadFromALook(t *testing.T) {
	commands := func(command, text string, exits map[string]int) map[string]bool {
		snap := baseSnapshot()
		snap.State.Room.Value.Exits = exits
		snap.Command, snap.Text = command, text
		return commandSet(menu.FromSnapshot(snap, options.Config{}))
	}
	only := map[string]int{"e": 84731}
	const prompt = "\r\n\r\n20H 100M 80V > "
	for name, tc := range map[string]struct {
		command, text string
		exits         map[string]int
		want          bool
	}{
		"described door":         {"look north", "You look northwards.\r\nThe Door to the Old Mill." + prompt, only, true},
		"nothing described":      {"look north", "You look northwards." + prompt, only, false},
		"way is already open":    {"look north", "You look northwards.\r\nThe Door to the Old Mill." + prompt, map[string]int{"n": 84732}, false},
		"different command":      {"look", "You look northwards.\r\nThe Door to the Old Mill." + prompt, only, false},
		"part of another word":   {"look north", "You look northwards.\r\nAn outdoor market." + prompt, only, false},
		"said later by a player": {"look north", "You look northwards." + prompt + "\r\nWalker says, 'open the door'", only, false},
		"said before the look":   {"look north", "Walker says, 'open the door'\r\nYou look northwards." + prompt, only, false},
	} {
		if got := commands(tc.command, tc.text, tc.exits)["open door north"]; got != tc.want {
			t.Errorf("%s: open door north offered=%v, want %v", name, got, tc.want)
		}
	}
}

// A stale room never supplies exits or doors, whatever the last look said.
func TestStaleRoomOffersNoDoor(t *testing.T) {
	snap := baseSnapshot()
	snap.State.Room.Value.Exits = map[string]int{"e": 84731}
	snap.State.Room.Fresh = false
	snap.Command, snap.Text = "look north", "You look northwards.\r\nThe Door to the Old Mill.\r\n\r\n"
	if got := commandSet(menu.FromSnapshot(snap, options.Config{})); got["east"] || got["open door north"] {
		t.Errorf("stale room: east=%v open door north=%v", got["east"], got["open door north"])
	}
}
