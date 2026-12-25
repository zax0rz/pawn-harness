package missionhost

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/mission"
)

const maxReplyRunes = 600

// DecisionsRequest names a mission by id, or by whose it is and a moment. At is
// RFC 3339 and defaults to now.
type DecisionsRequest struct {
	ID        string `json:"id,omitempty"`
	World     string `json:"world,omitempty"`
	Character string `json:"character,omitempty"`
	At        string `json:"at,omitempty"`
}

// Decision is one step as the character lived it: what it could do, what it
// picked, and what the game said back.
type Decision struct {
	Step    int            `json:"step"`
	At      string         `json:"at"`
	Room    string         `json:"room,omitempty"`
	Options []DecisionOdds `json:"options"`
	Choice  string         `json:"choice"`
	Model   string         `json:"model,omitempty"`
	// Blocked says why the harness did not send the choice.
	Blocked string `json:"blocked,omitempty"`
	// Result is the harness's own reading of the outcome, such as "moved".
	Result string `json:"result,omitempty"`
	// Reply is the game's text, and After the room it left the character in.
	Reply     string `json:"reply,omitempty"`
	After     string `json:"after,omitempty"`
	RepliedAt string `json:"replied_at,omitempty"`
	Question  string `json:"question,omitempty"`
	Answer    string `json:"answer,omitempty"`
}

// DecisionOdds is one option. Odds is nil when the policy gave none.
type DecisionOdds struct {
	Option string   `json:"option"`
	Odds   *float64 `json:"odds,omitempty"`
}

// DecisionsResult is every decision of one mission so far, oldest first.
type DecisionsResult struct {
	ID        string     `json:"id"`
	Goal      string     `json:"goal"`
	State     string     `json:"state"`
	Reason    string     `json:"reason,omitempty"`
	NeedsHelp bool       `json:"needs_help"`
	SaysDone  bool       `json:"says_done"`
	Terminal  bool       `json:"terminal"`
	Decisions []Decision `json:"decisions"`
}

type choiceEngine interface {
	Choices(ctx context.Context, id string) (map[int64]mission.Choice, error)
	LatestAt(ctx context.Context, scope mission.Scope, at time.Time) (string, error)
}

// Decisions is the owner's view of a mission, for a person watching it on their
// own machine. Unlike every other operation it carries the model's odds and the
// game's replies, so it is offered by the command line and never over MCP.
func (h *Host) Decisions(ctx context.Context, req DecisionsRequest) (DecisionsResult, error) {
	eng, ok := h.eng.(choiceEngine)
	if !ok {
		return DecisionsResult{}, harness.UnavailableError("decisions are not recorded by this store")
	}
	id := req.ID
	if id == "" {
		if req.World == "" || req.Character == "" {
			return DecisionsResult{}, harness.InvalidError("id, or world and character, is required")
		}
		at := h.now()
		if req.At != "" {
			var err error
			if at, err = time.Parse(time.RFC3339, req.At); err != nil {
				return DecisionsResult{}, harness.InvalidError("at must be an RFC 3339 time")
			}
		}
		var err error
		id, err = eng.LatestAt(ctx, mission.Scope{World: req.World, Character: req.Character}, at)
		if errors.Is(err, mission.ErrNotFound) {
			return DecisionsResult{Decisions: []Decision{}}, nil // nobody was running it yet
		}
		if err != nil {
			return DecisionsResult{}, classify(err)
		}
	} else if !validID(id) {
		return DecisionsResult{}, harness.InvalidError("id is required")
	}
	st, err := h.status(ctx, id)
	if err != nil {
		return DecisionsResult{}, classify(err)
	}
	choices, err := eng.Choices(ctx, id)
	if err != nil {
		return DecisionsResult{}, classify(err)
	}
	pub := Project(st)
	res := DecisionsResult{ID: st.ID, Goal: st.Spec.Goal, State: pub.State, Reason: pub.Reason, NeedsHelp: st.NeedsHelp(), SaysDone: st.SaysDone(), Terminal: Terminal(st.State), Decisions: []Decision{}}
	keys := privateKeys(st)
	room := ""
	for after := int64(0); ; {
		evs, err := h.events(ctx, id, after)
		if err != nil {
			return DecisionsResult{}, classify(err)
		}
		if len(evs) == 0 {
			return res, nil
		}
		for i := range evs {
			ev := &evs[i]
			after = ev.Seq
			if ev.Observation != nil && ev.Observation.RoomKey != "" {
				keys = append(keys, ev.Observation.RoomKey)
			}
			var d *Decision
			if n := len(res.Decisions); n > 0 {
				d = &res.Decisions[n-1]
			}
			at := ev.At.UTC().Format(time.RFC3339Nano)
			switch {
			case ev.Kind == mission.KindProposed:
				res.Decisions = append(res.Decisions, Decision{Step: ev.Step, At: at, Room: room, Choice: cleanText(ev.Action, keys), Options: []DecisionOdds{}})
				d = &res.Decisions[len(res.Decisions)-1]
				if ev.Reason != "accepted" {
					d.Blocked = cleanText(strings.TrimPrefix(ev.Reason, "blocked: "), keys)
				}
				c := choices[ev.Seq]
				d.Model = cleanText(c.Model, keys)
				for _, o := range c.Options {
					opt := DecisionOdds{Option: cleanText(o, keys)}
					if p, ok := c.Odds[o]; ok {
						opt.Odds = &p
					}
					d.Options = append(d.Options, opt)
				}
			case ev.Observation != nil:
				room = cleanText(ev.Observation.Room, keys)
				if d != nil && ev.Action != "" && ev.Step == d.Step {
					d.Result, d.After, d.RepliedAt = cleanText(ev.Reason, keys), room, at
					d.Reply = boundText(ev.Observation.Reply, keys, maxReplyRunes)
				}
			case d != nil && ev.Kind == mission.KindControl && (ev.Action == mission.OptAsk || ev.Action == mission.OptFinish):
				d.Question = boundText(ev.Reason, keys, maxReplyRunes)
			case d != nil && ev.Kind == mission.KindControl && ev.Action == mission.ActionAnswer:
				d.Answer = boundText(ev.Reason, keys, maxReplyRunes)
			}
		}
	}
}
