package missionhost

import (
	"context"
	"time"

	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/mission"
)

const (
	defaultWait  = time.Hour
	maxWait      = 24 * time.Hour
	defaultStall = 5 * time.Minute
	waitInterval = 500 * time.Millisecond
)

// AnswerRequest answers the character's open question.
type AnswerRequest struct {
	ID   string `json:"id" jsonschema:"mission identifier"`
	Text string `json:"text,omitempty" jsonschema:"what the character should know or do next, at most 400 characters"`
	// Done agrees that a goal in the supervisor's own words is reached.
	Done bool `json:"done,omitempty" jsonschema:"true, without text, to agree the goal is reached and end the mission; only while status says_done is true"`
}

// Answer gives the waiting character a reply and resumes the mission. It never
// dispatches a game command.
func (h *Host) Answer(ctx context.Context, req AnswerRequest) (PublicStatus, error) {
	if !validID(req.ID) {
		return PublicStatus{}, harness.InvalidError("id is required")
	}
	if req.Done && req.Text != "" {
		return PublicStatus{}, harness.InvalidError("send done or text, not both")
	}
	var st mission.Status
	var err error
	if req.Done {
		st, err = h.eng.Confirm(ctx, req.ID)
	} else {
		st, err = h.eng.Answer(ctx, req.ID, req.Text)
	}
	if err != nil {
		return PublicStatus{}, classify(err)
	}
	return Project(st), nil
}

// WaitRequest waits until a mission needs its supervisor.
type WaitRequest struct {
	ID       string `json:"id"`
	TimeoutS int    `json:"timeout_s,omitempty"` // default 1 hour, max 24 hours
	StallS   int    `json:"stall_s,omitempty"`   // default 5 minutes
}

// Reasons a wait ends.
const (
	WaitHelp     = "needs_help" // the character asked a question
	WaitEnded    = "ended"      // the mission is over
	WaitIdle     = "not_active" // paused, taken over or unresolved without a question
	WaitDeadline = "deadline"   // the mission deadline passed
	WaitStalled  = "stalled"    // active, but nothing was recorded for stall_s
	WaitTimeout  = "timeout"    // nothing needs attention yet
)

// WaitResult says why the wait ended. The caller can read status at any time;
// a wait keeps no state, so starting one late misses nothing that still needs
// attention.
type WaitResult struct {
	Why    string       `json:"why"`
	Status PublicStatus `json:"status"`
}

// Wait blocks until the mission needs attention or the timeout passes. It only
// reads. A supervisor whose host resumes it when a command exits can run it in
// the background and end its turn.
func (h *Host) Wait(ctx context.Context, req WaitRequest) (WaitResult, error) {
	if !validID(req.ID) {
		return WaitResult{}, harness.InvalidError("id is required")
	}
	limit, stall := time.Duration(req.TimeoutS)*time.Second, time.Duration(req.StallS)*time.Second
	if limit == 0 {
		limit = defaultWait
	}
	if stall == 0 {
		stall = defaultStall
	}
	if limit < 0 || limit > maxWait || stall < 0 || stall > maxWait {
		return WaitResult{}, harness.InvalidError("timeout_s and stall_s must be between 0 and 86400")
	}
	start := h.now()
	moved, cursor := start, int64(-1)
	for {
		st, err := h.status(ctx, req.ID)
		if err != nil {
			return WaitResult{}, classify(err)
		}
		now := h.now()
		if st.Cursor != cursor {
			moved, cursor = now, st.Cursor
		}
		why := ""
		switch {
		case Terminal(st.State):
			why = WaitEnded
		case !st.Spec.Deadline.IsZero() && now.After(st.Spec.Deadline):
			why = WaitDeadline
		case st.NeedsHelp():
			why = WaitHelp
		case st.State != "active":
			why = WaitIdle
		case now.Sub(moved) >= stall:
			why = WaitStalled
		case now.Sub(start) >= limit:
			why = WaitTimeout
		}
		if why != "" {
			return WaitResult{Why: why, Status: Project(st)}, nil
		}
		if err := h.sleep(ctx, waitInterval); err != nil {
			return WaitResult{}, classify(err)
		}
	}
}
