package missionhost

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/mission"
)

// lost looks around until it may ask, then does what the answer says.
func lost(layout SynthLayout) mission.Policy {
	oracle := OraclePolicy{Layout: layout}
	return mission.PolicyFunc(func(ctx context.Context, r mission.Request) (string, error) {
		if len(r.Help) == 0 || r.Help[len(r.Help)-1].Answer == "" {
			if !slices.Contains(r.Options, mission.OptAsk) {
				return mission.OptLook, nil
			}
			return mission.OptAsk, nil
		}
		return oracle.Choose(ctx, r)
	})
}

func openHelpHost(t *testing.T) (*Host, PublicStatus, *SynthWorld) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "p.db")
	st, err := mission.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h := New(st, nil)
	ps, err := h.Assign(context.Background(), AssignRequest{World: "synthetic-h", Character: "c", Goal: GoalWaterBread, MaxSteps: 60, MaxSpend: 50,
		Deadline: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	if err != nil {
		t.Fatal(err)
	}
	db, err := OpenSynthDB(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	w, err := NewSynthWorld(db, ps.ID, "town")
	if err != nil {
		t.Fatal(err)
	}
	return h, ps, w
}

// One worker stays attached. It asks, a sleeping supervisor is woken by Wait,
// answers, and the same worker finishes the mission.
func TestAskWakeAnswerFinish(t *testing.T) {
	h, ps, w := openHelpHost(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	done := make(chan WorkerResult, 1)
	go func() {
		res, err := RunWorker(ctx, h.Engine(), ps.ID, w, lost(SynthLayouts()["town"]), WorkerOptions{Follow: 20 * time.Second, Poll: 10 * time.Millisecond})
		if err != nil {
			t.Error(err)
		}
		done <- res
	}()
	got, err := h.Wait(ctx, WaitRequest{ID: ps.ID})
	if err != nil || got.Why != WaitHelp || !got.Status.NeedsHelp || !strings.HasPrefix(got.Status.Help[0].Question, "Stuck trying to fill") {
		t.Fatalf("wait = %+v %v", got, err)
	}
	if _, err := h.Answer(ctx, AnswerRequest{ID: ps.ID, Text: "Look for the fountain."}); err != nil {
		t.Fatal(err)
	}
	if got, err = h.Wait(ctx, WaitRequest{ID: ps.ID}); err != nil || got.Why != WaitEnded || got.Status.State != "completed" {
		t.Fatalf("second wait = %+v %v", got, err)
	}
	if res := <-done; res.Status.State != "completed" {
		t.Fatalf("worker = %+v", res)
	}
	evs, err := h.Events(ctx, EventsRequest{ID: ps.ID})
	if err != nil {
		t.Fatal(err)
	}
	var controls []string
	for _, e := range evs.Events {
		if e.Kind == "control" {
			controls = append(controls, e.Action)
		}
	}
	if !slices.Equal(controls, []string{"start", "ask for help", "answer"}) {
		t.Fatalf("controls = %v", controls)
	}
}

func TestWaitEndsForEachReason(t *testing.T) {
	h, ps, _ := openHelpHost(t)
	ctx := context.Background()
	now := time.Now()
	h.now = func() time.Time { return now }
	h.sleep = func(_ context.Context, d time.Duration) error { now = now.Add(d); return nil }
	wait := func(req WaitRequest) string {
		t.Helper()
		req.ID = ps.ID
		got, err := h.Wait(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		return got.Why
	}
	if got := wait(WaitRequest{TimeoutS: 5}); got != WaitTimeout {
		t.Errorf("quiet mission: %s", got)
	}
	// No worker is running, so nothing is ever recorded.
	if got := wait(WaitRequest{}); got != WaitStalled {
		t.Errorf("dead worker: %s", got)
	}
	if _, err := h.Pause(ctx, IDRequest{ID: ps.ID}); err != nil {
		t.Fatal(err)
	}
	if got := wait(WaitRequest{}); got != WaitIdle {
		t.Errorf("paused: %s", got)
	}
	now = now.Add(2 * time.Hour)
	if got := wait(WaitRequest{}); got != WaitDeadline {
		t.Errorf("past the deadline: %s", got)
	}
	if _, err := h.Stop(ctx, IDRequest{ID: ps.ID}); err != nil {
		t.Fatal(err)
	}
	if got := wait(WaitRequest{}); got != WaitEnded {
		t.Errorf("stopped: %s", got)
	}
	for _, bad := range []WaitRequest{{}, {ID: ps.ID, TimeoutS: -1}, {ID: ps.ID, StallS: 86401}} {
		if _, err := h.Wait(ctx, bad); harness.SanitizeError(err).Code != harness.CodeInvalid {
			t.Errorf("%+v: %v", bad, err)
		}
	}
	h.sleep = realSleep
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := h.Wait(cctx, WaitRequest{ID: ps.ID}); err == nil {
		t.Error("a cancelled wait must not report success")
	}
}
