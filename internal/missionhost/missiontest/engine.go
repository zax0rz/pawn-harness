// Package missiontest provides a test-only in-memory mission engine for host, CLI and
// MCP plumbing tests. It is not the product store and implements only a subset of
// the mission contract.
package missiontest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/zax0rz/pawn-harness/internal/mission"
)

// memEngine is a test-only in-memory stand-in for the mission Store. It implements
// just enough of the contract to exercise host plumbing; it is not the product store.
// Engine is the in-memory test engine.
type Engine struct {
	mu        sync.Mutex
	next      int
	missions  map[string]*memMission
	StepErr   error
	StepCalls int // Step calls
}

type memMission struct {
	st      mission.Status
	events  []mission.Event
	started bool
	history []string
}

// New returns an empty engine.
func New() *Engine { return &Engine{missions: map[string]*memMission{}} }

func (e *Engine) add(m *memMission, kind, action, reason string, obs *mission.Observation) {
	m.st.Cursor++
	var o *mission.Observation
	if obs != nil {
		c := *obs
		o = &c
	}
	m.events = append(m.events, mission.Event{Seq: m.st.Cursor, ID: m.st.ID, Kind: kind, Action: action, Reason: reason, Step: m.st.Steps, At: time.Unix(1_800_000_000, 0).UTC(), Observation: o})
}

func (e *Engine) Start(_ context.Context, spec mission.Spec) (mission.Status, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.next++
	m := &memMission{st: mission.Status{ID: fmt.Sprintf("m%d", e.next), State: "active", Spec: spec}}
	e.missions[m.st.ID] = m
	e.add(m, "control", "assign", "", nil)
	return m.st, nil
}

func (e *Engine) Get(_ context.Context, id string) (mission.Status, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	m, ok := e.missions[id]
	if !ok {
		return mission.Status{}, errors.New("mission not found")
	}
	return m.st, nil
}

func (e *Engine) Control(_ context.Context, id, verb string) (mission.Status, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	m, ok := e.missions[id]
	if !ok {
		return mission.Status{}, errors.New("mission not found")
	}
	if terminal(m.st.State) {
		return mission.Status{}, errors.New("conflict: mission is terminal")
	}
	switch verb {
	case "pause":
		if m.st.State != "active" {
			return mission.Status{}, errors.New("conflict: not active")
		}
		m.st.State = "paused"
	case "resume":
		if m.st.State != "paused" && m.st.State != "takeover" {
			return mission.Status{}, errors.New("conflict: not paused")
		}
		m.st.State, m.st.Reason = "active", ""
	case "stop":
		m.st.State = "stopped"
	case "takeover":
		m.st.State = "takeover"
	default:
		return mission.Status{}, errors.New("invalid verb")
	}
	e.add(m, "control", verb, "", nil)
	return m.st, nil
}

// Answer implements missionhost.Engine.
func (e *Engine) Answer(_ context.Context, id, text string) (mission.Status, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	m, ok := e.missions[id]
	if !ok {
		return mission.Status{}, errors.New("mission not found")
	}
	if !m.st.NeedsHelp() {
		return mission.Status{}, errors.New("conflict: mission is not waiting for an answer")
	}
	m.st.Help = append([]mission.Help(nil), m.st.Help...)
	m.st.Help[len(m.st.Help)-1].Answer = text
	m.st.State, m.st.Reason = "active", ""
	e.add(m, "control", "answer", text, nil)
	return m.st, nil
}

func (e *Engine) Confirm(_ context.Context, id string) (mission.Status, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	m, ok := e.missions[id]
	if !ok {
		return mission.Status{}, errors.New("mission not found")
	}
	if !m.st.SaysDone() {
		return mission.Status{}, errors.New("conflict: mission is not waiting for an answer")
	}
	m.st.State, m.st.Reason = "completed", "completed"
	e.add(m, "terminal", "finish", "completed", nil)
	return m.st, nil
}

func (e *Engine) Events(_ context.Context, id string, after int64) ([]mission.Event, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	m, ok := e.missions[id]
	if !ok {
		return nil, errors.New("mission not found")
	}
	var out []mission.Event
	for _, ev := range m.events {
		if ev.Seq > after {
			out = append(out, ev)
		}
	}
	return out, nil
}

func (e *Engine) Step(ctx context.Context, id string, w mission.World, p mission.Policy) (mission.Status, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.StepCalls++
	m, ok := e.missions[id]
	if !ok {
		return mission.Status{}, errors.New("mission not found")
	}
	if m.st.State != "active" {
		return m.st, nil
	}
	if e.StepErr != nil {
		return m.st, e.StepErr
	}
	obs, err := w.Observe(ctx)
	if err != nil {
		return m.st, err
	}
	if !m.started {
		m.st.Start, m.started = obs, true
	}
	m.st.Current = obs
	opts := []string{}
	for _, x := range obs.Exits {
		opts = append(opts, "move "+x.Direction)
	}
	opts = append(opts, "list", "buy bread", "fill skin fountain", "help fill", "help buy", "look", "wait")
	if obs.Recall {
		opts = append(opts, "recall")
	}
	opts = append(opts, "ask for help", "escalate", "finish")
	req := mission.Request{ID: id, Spec: m.st.Spec, Start: m.st.Start, Current: obs, Steps: m.st.Steps, Spent: m.st.Spent, Help: m.st.Help, Options: opts, History: append([]string(nil), m.history...)}
	// Like the store, stay readable while the policy decides.
	e.mu.Unlock()
	choice, err := p.Choose(ctx, req)
	e.mu.Lock()
	if err != nil {
		return m.st, err
	}
	m.st.Steps++
	m.history = append(m.history, choice)
	e.add(m, "proposed", choice, "", nil)
	switch choice {
	case "finish":
		if obs.RoomKey == m.st.Start.RoomKey && obs.Bread == 1 && obs.Skin == "full" {
			m.st.State = "completed"
		} else {
			e.add(m, "blocked", choice, "not done", nil)
			return m.st, nil
		}
		e.add(m, "terminal", choice, "completed", &obs)
		return m.st, nil
	case "ask for help":
		m.st.State, m.st.Reason = "paused", mission.ReasonHelp
		m.st.Help = append(m.st.Help, mission.Help{Step: m.st.Steps, Question: "Stuck."})
		e.add(m, "control", choice, "Stuck.", nil)
		return m.st, nil
	case "escalate":
		m.st.State = "escalated"
		e.add(m, "terminal", choice, "voluntary", nil)
		return m.st, nil
	case "buy bread":
		if obs.Price <= 0 || m.st.Spent+obs.Price > m.st.Spec.MaxSpend {
			e.add(m, "blocked", choice, "no fresh quote", nil)
			return m.st, nil
		}
		m.st.Spent += obs.Price
	}
	e.add(m, "dispatch", choice, "", nil)
	after, err := w.Act(ctx, choice)
	if err != nil {
		return m.st, err
	}
	m.st.Current = after
	e.add(m, "observed", choice, "", &after)
	if m.st.Steps >= m.st.Spec.MaxSteps {
		m.st.State = "exhausted"
		e.add(m, "terminal", "", "step cap", nil)
	}
	return m.st, nil
}

func terminal(s string) bool {
	switch s {
	case "completed", "stopped", "exhausted", "escalated":
		return true
	}
	return false
}

// SetReason overwrites a mission's reason (to test redaction of store text).
func (e *Engine) SetReason(id, reason string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.missions[id].st.Reason = reason
}
