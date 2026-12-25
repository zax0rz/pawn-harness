// Package mission provides a local, opt-in compound objective pilot.
package mission

import (
	"context"
	"time"
)

type Scope struct{ World, Character string }
type Spec struct {
	Scope              Scope
	Goal               string
	MaxSteps, MaxSpend int
	Deadline           time.Time
}
type Exit struct{ Direction, Name string }
type Observation struct {
	RoomKey, Room string
	Exits         []Exit
	Gold, Bread   int
	Skin          string
	Price         int
	Fountain      bool
	// Recall is true when the game would let this character recall now.
	Recall bool
	// Condition is nil when the game did not report it.
	Condition *Condition
	// Here names the others in the room. nil means unknown, empty means nobody.
	Here  []string
	Reply string
}

// DarkRoom is the room name of a place too dark to see. Its key only tells
// apart the rooms walked through in the dark. It never says which room it is.
const DarkRoom = "somewhere too dark to see"

// Dark reports that the character cannot see the room it is in.
func (o Observation) Dark() bool { return o.Room == DarkRoom }

// Condition is how the character is doing, as a player reads it off the prompt.
type Condition struct {
	Health, MaxHealth     int
	Movement, MaxMovement int
	Posture               string // empty when the game did not say
	Fighting              bool
}
type Request struct {
	ID             string
	Spec           Spec
	Start, Current Observation
	Steps, Spent   int
	Options        []string
	History        []string
	Help           []Help
}
type Event struct {
	Seq                      int64
	ID, Kind, Action, Reason string
	Step                     int
	At                       time.Time
	Observation              *Observation
}
type Status struct {
	ID, State, Reason string
	Spec              Spec
	Start, Current    Observation
	Steps, Spent      int
	Cursor            int64
	Help              []Help
}

// Help is one question the character asked its supervisor. Answer is empty
// until one arrives.
type Help struct {
	Step     int       `json:"step"`
	Question string    `json:"question"`
	Answer   string    `json:"answer,omitempty"`
	AskedAt  time.Time `json:"asked_at"`
	// Done marks a claim that the goal is reached, for the supervisor to check.
	Done bool `json:"done,omitempty"`
}

// NeedsHelp reports that the mission is paused on an unanswered question.
func (s Status) NeedsHelp() bool {
	return s.State == StatePaused && (s.Reason == ReasonHelp || s.Reason == ReasonDone)
}

// SaysDone reports that the open question is whether the goal is reached.
func (s Status) SaysDone() bool { return s.State == StatePaused && s.Reason == ReasonDone }

type World interface {
	Observe(context.Context) (Observation, error)
	Act(context.Context, string) (Observation, error)
}
type Policy interface {
	Choose(context.Context, Request) (string, error)
}
type PolicyFunc func(context.Context, Request) (string, error)

func (f PolicyFunc) Choose(c context.Context, r Request) (string, error) { return f(c, r) }
