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
	Reply         string
}
type Request struct {
	ID             string
	Spec           Spec
	Start, Current Observation
	Steps, Spent   int
	Options        []string
	History        []string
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
}
type World interface {
	Observe(context.Context) (Observation, error)
	Act(context.Context, string) (Observation, error)
}
type Policy interface {
	Choose(context.Context, Request) (string, error)
}
type PolicyFunc func(context.Context, Request) (string, error)

func (f PolicyFunc) Choose(c context.Context, r Request) (string, error) { return f(c, r) }
