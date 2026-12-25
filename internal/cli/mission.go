package cli

import (
	"context"
	"os"

	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/missionhost"
)

// runMission serves mission.* operations. It only reads and writes the mission store;
// it never dispatches a game command and never starts a worker.
func runMission(ctx context.Context, open MissionOpener, op string, raw []byte) (any, error) {
	var (
		idReq  missionhost.IDRequest
		call   func(context.Context, missionhost.IDRequest) (missionhost.PublicStatus, error)
		assign *missionhost.AssignRequest
		events *missionhost.EventsRequest
		answer *missionhost.AnswerRequest
		wait   *missionhost.WaitRequest
		watch  *missionhost.DecisionsRequest
	)
	switch op {
	case "mission.models":
		// Asks about the owner's environment, so it needs no mission store.
		var req missionhost.ModelsRequest
		if err := decodeStrict(raw, &req); err != nil {
			return nil, err
		}
		return missionhost.Models(ctx, os.Getenv, req)
	case "mission.assign":
		assign = &missionhost.AssignRequest{}
		if err := decodeStrict(raw, assign); err != nil {
			return nil, err
		}
	case "mission.events":
		events = &missionhost.EventsRequest{}
		if err := decodeStrict(raw, events); err != nil {
			return nil, err
		}
	case "mission.answer":
		answer = &missionhost.AnswerRequest{}
		if err := decodeStrict(raw, answer); err != nil {
			return nil, err
		}
	case "mission.wait":
		wait = &missionhost.WaitRequest{}
		if err := decodeStrict(raw, wait); err != nil {
			return nil, err
		}
	case "mission.decisions":
		watch = &missionhost.DecisionsRequest{}
		if err := decodeStrict(raw, watch); err != nil {
			return nil, err
		}
	case "mission.status", "mission.pause", "mission.resume", "mission.stop", "mission.takeover":
		if err := decodeStrict(raw, &idReq); err != nil {
			return nil, err
		}
	default:
		return nil, harness.InvalidError("unknown operation")
	}
	h, err := open()
	if err != nil {
		return nil, err
	}
	if h == nil {
		return nil, harness.InvalidError("unknown operation")
	}
	defer func() { _ = h.Close() }()
	switch {
	case assign != nil:
		return h.Assign(ctx, *assign)
	case events != nil:
		return h.Events(ctx, *events)
	case answer != nil:
		return h.Answer(ctx, *answer)
	case wait != nil:
		return h.Wait(ctx, *wait)
	case watch != nil:
		return h.Decisions(ctx, *watch)
	}
	switch op {
	case "mission.status":
		call = h.Status
	case "mission.pause":
		call = h.Pause
	case "mission.resume":
		call = h.Resume
	case "mission.stop":
		call = h.Stop
	default:
		call = h.Takeover
	}
	return call(ctx, idReq)
}
