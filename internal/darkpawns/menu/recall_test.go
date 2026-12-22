package menu_test

import (
	"testing"

	"github.com/zax0rz/pawn-harness/internal/darkpawns/menu"
	"github.com/zax0rz/pawn-harness/internal/options"
)

func TestRecallIsForNewPlayersOutOfCombat(t *testing.T) {
	for name, tc := range map[string]struct {
		level           int
		position        string
		fighting, stale bool
		want            bool
	}{
		"level one":  {level: 1, position: "standing", want: true},
		"level five": {level: 5, position: "standing", want: true},
		"level six":  {level: 6, position: "standing"},
		"no level":   {level: 0, position: "standing"},
		"old status": {level: 1, position: "standing", stale: true},
		"resting":    {level: 1, position: "resting", want: true},
		"asleep":     {level: 1, position: "sleeping"},
		"in a fight": {level: 1, position: "fighting", fighting: true},
	} {
		snap := baseSnapshot()
		snap.State.Status.Value.Level = tc.level
		snap.State.Status.Fresh = !tc.stale
		snap.State.Progression.Value.Position = tc.position
		snap.State.Progression.Value.Fighting = tc.fighting
		snap.State.Combat.Value.Fighting = tc.fighting
		if got := commandSet(menu.FromSnapshot(snap, options.Config{MaxOptions: 200}))["recall"]; got != tc.want {
			t.Errorf("%s: recall offered = %v, want %v", name, got, tc.want)
		}
	}
}
