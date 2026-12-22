package mission

import (
	"slices"
	"strings"
	"testing"
)

func TestRecallIsOfferedOnlyWhenTheGameAllowsIt(t *testing.T) {
	for _, can := range []bool{true, false} {
		opts := optionsFor(&Observation{Recall: can}, true)
		if slices.Contains(opts, OptRecall) != can {
			t.Errorf("recall allowed %v: options %v", can, opts)
		}
		row := &missionRow{Current: &Observation{Recall: can}}
		if blocked := guardReason(row, OptRecall) != ""; blocked == can {
			t.Errorf("recall allowed %v: blocked %v", can, blocked)
		}
	}
	if slices.Contains(optionsFor(nil, true), OptRecall) {
		t.Error("recall offered with no observation")
	}
}

// A recall is settled by the room it ends in, like a move.
func TestRecallIsSettledByTheRoom(t *testing.T) {
	away := Observation{RoomKey: "far", Room: "Wall Road", Skin: SkinEmpty, Recall: true}
	temple := Observation{RoomKey: "altar", Room: "Temple Altar", Skin: SkinEmpty, Recall: true}
	for name, tc := range map[string]struct {
		from, to Observation
		reason   string
		history  string
	}{
		"moved":               {away, temple, "moved", OptRecall},
		"already there":       {temple, temple, "no movement", OptRecall + " (no movement)"},
		"refused by the room": {away, away, "no movement", OptRecall + " (no movement)"},
	} {
		start := tc.from
		row := &missionRow{State: StateActive, Start: &start, Current: &start, History: []string{OptRecall},
			Pending: &intent{Kind: intentKind(OptRecall), Command: OptRecall, Status: statusSent, From: tc.from}}
		events := applyObservation(row, tc.to, "after recall", OptRecall)
		if row.Pending != nil || row.State != StateActive || row.History[0] != tc.history || !strings.HasPrefix(events[0].Reason, tc.reason) {
			t.Errorf("%s: pending %v, state %s, history %v, reason %q", name, row.Pending, row.State, row.History, events[0].Reason)
		}
	}
}
