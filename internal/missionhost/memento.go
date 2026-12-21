package missionhost

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/mission"
)

// MementoStats counts how the offline memento chooser decided. Every field is a
// count of chooser calls; Prompts is the denominator.
type MementoStats struct {
	Prompts        int `json:"prompts"`
	MemoryGuided   int `json:"memory_guided"`
	OracleFallback int `json:"oracle_fallback"`
	LeakRefusals   int `json:"leak_refusals"`
}

// MementoSynth runs the real character-scoped mission memory policy
// (harness.NewMissionPolicy) offline against the synthetic world, so the
// store -> policy -> memory -> chooser path is exercised by real binaries without a
// model. The chooser sees only what a model would: the sanitized prompt JSON and the
// raw option strings. It follows the first move of a non-tentative remembered route
// for the next unfinished ordered task when that move is offered; otherwise it
// defers to the layout oracle. MemoryGuided therefore counts choices taken from
// persisted memory alone. Any prompt that contains a private room key is refused.
type MementoSynth struct {
	inner  mission.Policy
	oracle OraclePolicy
	keys   []string

	mu    sync.Mutex
	req   mission.Request
	stats MementoStats
}

// NewMementoSynth binds memory at memoryPath (the explicit mission database by
// default) for the synthetic world w.
func NewMementoSynth(memoryPath string, w *SynthWorld) *MementoSynth {
	m := &MementoSynth{oracle: OraclePolicy{Layout: w.layout}}
	for i := range w.layout.Rooms {
		m.keys = append(m.keys, w.roomKey(i))
	}
	m.inner = harness.NewMissionPolicy(memoryPath, m.choose)
	return m
}

// Stats returns a snapshot of the chooser counters.
func (m *MementoSynth) Stats() MementoStats {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stats
}

// Choose implements mission.Policy.
func (m *MementoSynth) Choose(ctx context.Context, req mission.Request) (string, error) {
	m.mu.Lock()
	m.req = req
	m.mu.Unlock()
	return m.inner.Choose(ctx, req)
}

type mementoPrompt struct {
	OrderedSteps []struct {
		Task string `json:"task"`
		Done bool   `json:"done"`
	} `json:"ordered_steps"`
	Memory struct {
		RouteHome        []harness.RouteStep `json:"route_home"`
		RouteToFountain  []harness.RouteStep `json:"route_to_fountain"`
		RouteToBreadShop []harness.RouteStep `json:"route_to_bread_shop"`
	} `json:"memory"`
}

var errPromptLeak = errors.New("prompt contained a private room key")

func (m *MementoSynth) choose(ctx context.Context, prompt string, options []string) (string, error) {
	m.mu.Lock()
	m.stats.Prompts++
	req := m.req
	for _, k := range m.keys {
		if strings.Contains(prompt, k) {
			m.stats.LeakRefusals++
			m.mu.Unlock()
			return "", errPromptLeak
		}
	}
	m.mu.Unlock()
	var p mementoPrompt
	if err := json.Unmarshal([]byte(prompt), &p); err != nil {
		return "", errors.New("mission prompt is not JSON")
	}
	var route []harness.RouteStep
	for _, s := range p.OrderedSteps {
		if s.Done {
			continue
		}
		switch {
		case strings.Contains(s.Task, "water"):
			route = p.Memory.RouteToFountain
		case strings.Contains(s.Task, "bread"):
			route = p.Memory.RouteToBreadShop
		case strings.Contains(s.Task, "return"):
			route = p.Memory.RouteHome
		}
		break
	}
	if len(route) > 0 && !route[0].Tentative && contains(options, "move "+route[0].Direction) {
		m.mu.Lock()
		m.stats.MemoryGuided++
		m.mu.Unlock()
		return "move " + route[0].Direction, nil
	}
	req.Options = options
	choice, err := m.oracle.Choose(ctx, req)
	if err == nil {
		m.mu.Lock()
		m.stats.OracleFallback++
		m.mu.Unlock()
	}
	return choice, err
}
