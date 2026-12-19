package navworld

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/zax0rz/pawn-harness/internal/harness"
)

// Policies in this file are mock harness.NavPolicy implementations for
// harness tests. They are deterministic and are not model results.

// Scripted plays a fixed list of choices in order, whatever the view says.
// When the view carries a Step (as every harness view does), the choice is
// Choices[Step-1], so a withheld decision or a restarted worker process replays
// nothing; otherwise it advances an in-memory cursor.
// Once the list is exhausted it answers "hold". Choices are returned verbatim,
// so a choice outside view.Options is delivered as-is and the harness records
// it as invalid.
type Scripted struct {
	Choices []string

	mu   sync.Mutex
	next int
}

// Choose returns the next scripted choice, or "hold" when exhausted.
func (s *Scripted) Choose(_ context.Context, view harness.NavPolicyView) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if view.Step > 0 {
		if view.Step > len(s.Choices) {
			return harness.NavOptionHold, nil
		}
		return s.Choices[view.Step-1], nil
	}
	if s.next >= len(s.Choices) {
		return harness.NavOptionHold, nil
	}
	choice := s.Choices[s.next]
	s.next++
	return choice, nil
}

// Seeker is a deterministic mock policy that uses only the policy view.
//
// Targets are the current leg label in current_leg mode, or every leg label
// not yet reached in itinerary mode, in listed order. Any view mode other than
// itinerary is treated as current_leg. Labels are matched against visible exit
// names, so a label must be a room name for Seeker to find it.
//
// Seeker chooses, in order:
//
//  1. "finish", only when nothing is left: current_leg mode with an empty
//     CurrentLeg, or itinerary mode with every label reached. If finish is
//     not offered then it holds, and if hold is not offered either it takes
//     the first offered move.
//  2. "move <dir>" for the first exit (in exit order) whose name equals a
//     target (first target wins).
//  3. Otherwise it explores: the first exit whose destination name has not
//     appeared in History as a ToName or FromName; else the first exit that
//     does not reverse the last move; else the first exit.
//
// An exit reverses the last move when it is the opposite direction or leads
// back to the room the last move started from. Exits with a hidden name are
// never treated as unseen or as a target.
//
// The result is always taken from view.Options. The only exception is a view
// that offers no hold (or nothing at all) while work remains: finish is then
// forbidden, so Seeker answers "hold" and lets the harness record an invalid
// choice rather than request a premature finish. The manager's option list
// always ends with hold, so this cannot happen through the harness.
type Seeker struct{}

// Choose implements harness.NavPolicy.
func (Seeker) Choose(_ context.Context, view harness.NavPolicyView) (string, error) {
	options := optionSet(view.Options)
	allowed := func(choice string) (string, bool) {
		if options[choice] {
			return choice, true
		}
		return "", false
	}

	if len(seekerTargets(view)) == 0 {
		if choice, ok := allowed(harness.NavOptionFinish); ok {
			return choice, nil
		}
		if options[harness.NavOptionHold] {
			return harness.NavOptionHold, nil
		}
		// Nothing left to do and neither finish nor hold is offered: any
		// offered move keeps the promise that the choice is an option.
		for _, exit := range view.Observation.Exits {
			if choice, ok := allowed(harness.NavMovePrefix + exit.Direction); ok {
				return choice, nil
			}
		}
		return hold(), nil
	}

	// A visible target.
	for _, target := range seekerTargets(view) {
		for _, exit := range view.Observation.Exits {
			if exit.Name != "" && exit.Name == target {
				if choice, ok := allowed(harness.NavMovePrefix + exit.Direction); ok {
					return choice, nil
				}
			}
		}
	}

	// Explore: a destination name never seen before.
	seen := make(map[string]bool, len(view.History)*2)
	for _, m := range view.History {
		seen[m.FromName] = true
		seen[m.ToName] = true
	}
	for _, exit := range view.Observation.Exits {
		if exit.Name != "" && !seen[exit.Name] {
			if choice, ok := allowed(harness.NavMovePrefix + exit.Direction); ok {
				return choice, nil
			}
		}
	}

	// Explore: the first exit that does not undo the last move.
	var last *harness.NavMove
	if n := len(view.History); n > 0 {
		last = &view.History[n-1]
	}
	for _, exit := range view.Observation.Exits {
		if !reverses(exit, last) {
			if choice, ok := allowed(harness.NavMovePrefix + exit.Direction); ok {
				return choice, nil
			}
		}
	}

	// Explore: any exit.
	for _, exit := range view.Observation.Exits {
		if choice, ok := allowed(harness.NavMovePrefix + exit.Direction); ok {
			return choice, nil
		}
	}
	return hold(), nil
}

// seekerTargets lists the labels Seeker is looking for, in priority order.
func seekerTargets(view harness.NavPolicyView) []string {
	if view.ViewMode == harness.ViewModeItinerary {
		var targets []string
		for _, leg := range view.Itinerary {
			if !leg.Reached && leg.Label != "" {
				targets = append(targets, leg.Label)
			}
		}
		return targets
	}
	if view.CurrentLeg == "" {
		return nil
	}
	return []string{view.CurrentLeg}
}

// opposites maps a move direction to the direction that undoes it.
var opposites = map[string]string{
	"north": "south", "south": "north",
	"east": "west", "west": "east",
	"northeast": "southwest", "southwest": "northeast",
	"northwest": "southeast", "southeast": "northwest",
	"up": "down", "down": "up",
	"in": "out", "out": "in",
}

func reverses(exit harness.NavExit, last *harness.NavMove) bool {
	if last == nil {
		return false
	}
	if exit.Name != "" && exit.Name == last.FromName {
		return true
	}
	opposite, known := opposites[last.Direction]
	return known && opposite == exit.Direction
}

func optionSet(options []string) map[string]bool {
	set := make(map[string]bool, len(options))
	for _, o := range options {
		set[o] = true
	}
	return set
}

// hold answers "hold". It is the least harmful answer for a view that offers
// nothing at all; every other path returns an offered option.
func hold() string {
	return harness.NavOptionHold
}

// Call is one policy decision: the view that was supplied and the choice made.
type Call struct {
	View   harness.NavPolicyView
	Choice string
}

// Recorder wraps another policy and captures every (view, choice) pair, so a
// test can show what the supervisor supplied and what the policy chose.
type Recorder struct {
	Inner harness.NavPolicy

	mu    sync.Mutex
	calls []Call
}

// Choose delegates to Inner and records the call.
func (r *Recorder) Choose(ctx context.Context, view harness.NavPolicyView) (string, error) {
	var (
		choice string
		err    error
	)
	if r.Inner == nil {
		err = errors.New("navworld: Recorder has no inner policy")
	} else {
		choice, err = r.Inner.Choose(ctx, view)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, Call{View: cloneView(view), Choice: choice})
	return choice, err
}

// Calls returns every recorded (view, choice) pair in order. The views are
// deep copies taken at decision time.
func (r *Recorder) Calls() []Call {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Call, 0, len(r.calls))
	for _, c := range r.calls {
		out = append(out, Call{View: cloneView(c.View), Choice: c.Choice})
	}
	return out
}

// Choices returns just the recorded choices, in order.
func (r *Recorder) Choices() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	choices := make([]string, 0, len(r.calls))
	for _, c := range r.calls {
		choices = append(choices, c.Choice)
	}
	return choices
}

func cloneView(v harness.NavPolicyView) harness.NavPolicyView {
	v.Itinerary = slices.Clone(v.Itinerary)
	v.History = slices.Clone(v.History)
	v.Options = slices.Clone(v.Options)
	v.Observation.Exits = slices.Clone(v.Observation.Exits)
	return v
}
