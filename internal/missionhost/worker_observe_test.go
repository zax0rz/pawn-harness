package missionhost

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/zax0rz/pawn-harness/internal/mission"
)

type unavailableWorld struct{ mission.World }

func (unavailableWorld) Observe(context.Context) (mission.Observation, error) {
	return mission.Observation{}, errors.New("private observation")
}

func TestWorkerPausesOnUnconfirmedObservation(t *testing.T) {
	ctx := context.Background()
	s, err := mission.Open(t.TempDir() + "/worker.db")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	st, err := s.Start(ctx, mission.Spec{Scope: mission.Scope{Character: "tester", World: "synthetic"}, Goal: "water-bread", MaxSteps: 20, MaxSpend: 10, Deadline: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	res, err := RunWorker(ctx, s, st.ID, unavailableWorld{}, OraclePolicy{}, WorkerOptions{})
	if err == nil || res.Status.State != "paused" || res.Status.Steps != 0 {
		t.Fatalf("result %+v err %v", res, err)
	}
	events, err := s.Events(ctx, st.ID, st.Cursor)
	if err != nil || len(events) != 1 || events[0].Action != "pause" || events[0].Reason != "observation unavailable" {
		t.Fatalf("events %+v err %v", events, err)
	}
	cur, err := s.Control(ctx, st.ID, "resume")
	if err != nil || cur.State != "active" {
		t.Fatalf("resume %+v %v", cur, err)
	}
}
