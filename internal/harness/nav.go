package harness

import (
	"context"
	"slices"
)

// NavVitals is optional. Missing readings are never inferred as zero.
type NavVitals struct {
	HP       int    `json:"hp"`
	MaxHP    int    `json:"maxhp"`
	MP       int    `json:"mp"`
	MaxMP    int    `json:"maxmp"`
	MV       int    `json:"mv"`
	MaxMV    int    `json:"maxmv"`
	Position string `json:"position,omitempty"`
}

// NavObservation is one player-visible observation of the character's location.
// Seq must strictly increase for each fresh observation; a repeated or lower Seq
// is treated as stale and never establishes arrival.
type NavObservation struct {
	Vitals      *NavVitals `json:"vitals,omitempty"`
	LastFailure string     `json:"last_failure,omitempty"`
	// TransientFailure marks a refused move that says nothing about the exit.
	TransientFailure bool      `json:"transient_failure,omitempty"`
	Seq              uint64    `json:"seq"`
	RoomID           string    `json:"room_id"`
	RoomName         string    `json:"room_name"`
	Exits            []NavExit `json:"exits"`
}

// NavExit is one visible exit. Name is the visible neighbour name, or "" when the
// game does not show it.
type NavExit struct {
	Direction string `json:"direction"`
	Name      string `json:"name,omitempty"`
}

// NavAdapter connects the objective manager to a world. It is the only source of
// arrival evidence. Send carries out one movement command; a nil error means the
// command was handed to the world, not that the character arrived anywhere.
type NavAdapter interface {
	Observe(ctx context.Context) (NavObservation, error)
	Send(ctx context.Context, command string) error
}

// NavLegView is the leg information a policy may see in itinerary mode.
type NavLegView struct {
	Label   string `json:"label"`
	Reached bool   `json:"reached"`
}

const (
	MoveOutcomeMoved       = "moved"
	MoveOutcomeStayed      = "stayed"
	MoveOutcomeUnconfirmed = "unconfirmed"
)

// NavMove records the observed result of an intent, without inferring a cause.
type NavMove struct {
	Outcome   string `json:"outcome"`
	FromName  string `json:"from_name"`
	Direction string `json:"direction"`
	ToName    string `json:"to_name"`
}

// NavPolicyObservation is the part of an observation a policy may see: the
// visible room name, exits, vitals and categorized movement feedback. Room identifiers and observation sequence numbers
// are trusted verification data and never reach a policy, its history, or any
// prompt rendered from the view.
type NavPolicyObservation struct {
	Vitals      *NavVitals `json:"vitals,omitempty"`
	LastFailure string     `json:"last_failure,omitempty"`
	RoomName    string     `json:"room_name"`
	Exits       []NavExit  `json:"exits"`
}

// PolicyObservation strips verification-only fields from o.
func PolicyObservation(o NavObservation) NavPolicyObservation {
	var v *NavVitals
	if o.Vitals != nil {
		copy := *o.Vitals
		v = &copy
	}
	return NavPolicyObservation{Vitals: v, LastFailure: o.LastFailure, RoomName: o.RoomName, Exits: slices.Clone(o.Exits)}
}

// NavPolicyView is everything the supervisor supplies to the policy for one decision.
type NavPolicyView struct {
	Memento  *MementoView `json:"memento,omitempty"`
	ViewMode string       `json:"view_mode"`
	// Step is the objective step this decision will be charged as (1-based). A
	// withheld decision is asked again with the same Step, and a restarted
	// worker continues from the durable count.
	Step        int                  `json:"step"`
	CurrentLeg  string               `json:"current_leg"`
	Itinerary   []NavLegView         `json:"itinerary,omitempty"`
	Observation NavPolicyObservation `json:"observation"`
	History     []NavMove            `json:"history"`
	Options     []string             `json:"options"`
}

// NavPolicy chooses exactly one of view.Options.
type NavPolicy interface {
	Choose(ctx context.Context, view NavPolicyView) (string, error)
}

const (
	ViewModeCurrentLeg = "current_leg"
	ViewModeItinerary  = "itinerary"

	NavOptionFinish = "finish"
	NavOptionHold   = "hold"
	NavMovePrefix   = "move "
)
