package harness

import (
	"context"
	"path/filepath"
	"testing"
)

type frozenWorld struct {
	wkWorld
	first NavObservation
}

func (w *frozenWorld) Observe(ctx context.Context) (NavObservation, error) {
	if w.first.Seq == 0 {
		w.first, _ = w.wkWorld.Observe(ctx)
	}
	return w.first, nil
}

func TestRepeatedStaleFailsAndResumesWithoutResending(t *testing.T) {
	for _, mode := range []string{"worker", "direct"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			svc := NewService(filepath.Join(t.TempDir(), "test.db"))
			defer svc.Close()
			obj := startWkObjective(t, svc)
			w := new(frozenWorld)
			var err error
			if mode == "worker" {
				err = svc.RunWorker(ctx, WorkerOptions{Once: true, Objectives: &ObjectiveWorkerConfig{Adapter: w, Policy: wkPolicy{}}})
			} else {
				_, err = svc.RunObjective(ctx, obj.ObjectiveID, w, wkPolicy{}, ObjectiveRunOptions{})
			}
			if err == nil || ExitCode(err) != 5 || len(w.sent) != 1 {
				t.Fatalf("stalled drive: err=%v sends=%v", err, w.sent)
			}
			steps, err := svc.RunObjective(ctx, obj.ObjectiveID, &w.wkWorld, wkPolicy{}, ObjectiveRunOptions{})
			if err != nil || len(w.sent) != 2 || len(steps) == 0 || steps[len(steps)-1].Snapshot.Status != ObjectiveStatusCompleted {
				t.Fatalf("resume: err=%v sends=%v steps=%v", err, w.sent, steps)
			}
		})
	}
}

type noRoomWorld struct{ wkWorld }

func (*noRoomWorld) Observe(context.Context) (NavObservation, error) { return NavObservation{}, nil }
func TestEmptyInitialObservationCannotSpendStep(t *testing.T) {
	svc := NewService(filepath.Join(t.TempDir(), "test.db"))
	defer svc.Close()
	obj := startWkObjective(t, svc)
	w := new(noRoomWorld)
	res, err := svc.ObjectiveStep(context.Background(), obj.ObjectiveID, w, wkPolicy{}, ObjectiveStepOptions{})
	if err != nil || res.Outcome != StepStale || res.Snapshot.Used.Steps != 0 || len(w.sent) != 0 {
		t.Fatalf("empty observation: %+v err=%v", res, err)
	}
}
