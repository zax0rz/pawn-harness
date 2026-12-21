package missionhost

import (
	"context"
	"testing"
)

func TestSyntheticPurchaseRollsBackOnLogFailure(t *testing.T) {
	w := newSynth(t, "atomic", "town")
	ctx := context.Background()
	for _, cmd := range []string{"move north", "move north", "list"} {
		if _, err := w.Act(ctx, cmd); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.db.Exec(`CREATE TRIGGER fail_receipt BEFORE INSERT ON missionhost_synth_log WHEN NEW.action='buy bread' BEGIN SELECT RAISE(ABORT,'receipt missing'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Act(ctx, "buy bread"); err == nil {
		t.Fatal("expected log failure")
	}
	got, err := w.Observe(ctx)
	if err != nil || got.Bread != 0 || got.Gold != 20 || got.Price != 6 {
		t.Fatalf("partially committed purchase: %+v %v", got, err)
	}
}
