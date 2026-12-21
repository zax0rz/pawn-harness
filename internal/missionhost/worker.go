package missionhost

import (
	"context"
	"encoding/json"
	"io"
	"time"

	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/mission"
)

// WorkerOptions bounds one explicit worker invocation.
type WorkerOptions struct {
	// MaxSteps limits Step calls in this process; 0 means until the mission is not active.
	MaxSteps int
	// Progress receives one client-safe JSON line per step when non-nil.
	Progress io.Writer
	// Pace waits between steps (0 = none).
	Pace time.Duration
	// Follow keeps the worker attached while the mission is open but not active
	// (paused, takeover, unknown), polling every Poll, for at most Follow of idle
	// time in total. 0 exits as soon as the mission is not active.
	Follow time.Duration
	// Poll is the follow polling interval (default 500ms).
	Poll time.Duration
	// Sleep waits for d or until ctx ends; tests inject a fake. nil = real timer.
	Sleep func(ctx context.Context, d time.Duration) error
}

func realSleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// WorkerResult summarizes one worker invocation.
type WorkerResult struct {
	Status PublicStatus `json:"status"`
	Calls  int          `json:"step_calls"`
	Exit   string       `json:"exit"`
}

// RunWorker steps one mission until it is no longer active, the per-process step
// limit is reached, the context ends, or a step fails. It never retries a failed step:
// the store records the outcome and a later invocation decides from fresh state.
func RunWorker(ctx context.Context, eng Engine, id string, w mission.World, p mission.Policy, opt WorkerOptions) (WorkerResult, error) {
	var res WorkerResult
	sleep := opt.Sleep
	if sleep == nil {
		sleep = realSleep
	}
	poll := opt.Poll
	if poll <= 0 {
		poll = 500 * time.Millisecond
	}
	var idle time.Duration
	st, err := eng.Get(ctx, id)
	if err != nil {
		return res, classify(err)
	}
	for {
		res.Status = projectSettled(ctx, eng, id, st)
		if st.State != "active" && !Terminal(st.State) && idle < opt.Follow && ctx.Err() == nil {
			if sleep(ctx, poll) != nil {
				res.Exit = "cancelled"
				return res, nil
			}
			idle += poll
			if st, err = eng.Get(ctx, id); err != nil {
				return res, classify(err)
			}
			continue
		}
		switch {
		case st.State != "active":
			res.Exit = "not_active"
			return res, nil
		case opt.MaxSteps > 0 && res.Calls >= opt.MaxSteps:
			res.Exit = "step_limit"
			return res, nil
		case ctx.Err() != nil:
			res.Exit = "cancelled"
			return res, nil
		}
		if opt.Pace > 0 && res.Calls > 0 {
			if sleep(ctx, opt.Pace) != nil {
				res.Exit = "cancelled"
				return res, nil
			}
			// Re-read: a control verb may have arrived during the pause.
			if st, err = eng.Get(ctx, id); err != nil {
				return res, classify(err)
			}
			if st.State != "active" {
				continue
			}
		}
		before := st.Cursor
		step := eng.Step
		if worker, ok := eng.(interface {
			WorkerStep(context.Context, string, mission.World, mission.Policy) (mission.Status, error)
		}); ok {
			step = worker.WorkerStep
		}
		next, err := step(ctx, id, w, p)
		res.Calls++
		if err != nil {
			// Refresh status so the caller sees what the store recorded.
			if cur, gerr := eng.Get(context.WithoutCancel(ctx), id); gerr == nil {
				res.Status = projectSettled(context.WithoutCancel(ctx), eng, id, cur)
			}
			res.Exit = "step_error"
			return res, classify(err)
		}
		st = next
		if opt.Progress != nil {
			line, _ := json.Marshal(struct {
				Call   int    `json:"call"`
				State  string `json:"state"`
				Steps  int    `json:"steps"`
				Spent  int    `json:"spent"`
				Cursor int64  `json:"cursor"`
			}{res.Calls, st.State, st.Steps, st.Spent, st.Cursor})
			_, _ = opt.Progress.Write(append(line, '\n'))
		}
		if st.State == "active" && st.Cursor <= before {
			res.Status = projectSettled(ctx, eng, id, st)
			res.Exit = "no_progress"
			return res, harness.UnavailableError("mission step made no recorded progress")
		}
	}
}
