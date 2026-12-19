package harness

import "context"

// NavObservation is one player-visible observation of the character's location.
// Seq must strictly increase for each fresh observation; a repeated or lower Seq
// is treated as stale and never establishes arrival.
type NavObservation struct {
	Seq      uint64    `json:"seq"`
	RoomID   string    `json:"room_id"`
	RoomName string    `json:"room_name"`
	Exits    []NavExit `json:"exits"`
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

// NavMove is one completed move in chronological history.
type NavMove struct {
	FromName  string `json:"from_name"`
	Direction string `json:"direction"`
	ToName    string `json:"to_name"`
}

// NavPolicyView is everything the supervisor supplies to the policy for one decision.
type NavPolicyView struct {
	ViewMode    string         `json:"view_mode"`
	CurrentLeg  string         `json:"current_leg"`
	Itinerary   []NavLegView   `json:"itinerary,omitempty"`
	Observation NavObservation `json:"observation"`
	History     []NavMove      `json:"history"`
	Options     []string       `json:"options"`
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
