package darkpawns

import (
	"context"

	"github.com/zax0rz/pawn-harness/internal/harness"
)

// Prompt supplements a single accepted navigation observation. The unexported
// sequence binds posture commands to that observation without exposing IDs.
type Prompt struct {
	Vitals      *PhysicalState `json:"vitals,omitempty"`
	LastFailure string         `json:"last_failure,omitempty"`
	seq         uint64
}

func (p Prompt) PostureAction() string {
	if p.Vitals != nil {
		switch p.Vitals.Position {
		case "standing":
			return "rest"
		case "resting", "sitting":
			return "stand"
		}
	}
	return ""
}

func (l *LazyNavAdapter) Prompt() Prompt {
	l.mu.Lock()
	a := l.nav
	if l.closed {
		a = nil
	}
	l.mu.Unlock()
	if a == nil {
		return Prompt{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.physical
	if p.Vitals != nil {
		v := *p.Vitals
		p.Vitals = &v
	}
	return p
}

// ChangePosture sends one allowed command. Reobserve to verify its effect.
func (l *LazyNavAdapter) ChangePosture(ctx context.Context, p Prompt, cmd string) error {
	l.mu.Lock()
	a := l.nav
	if l.closed {
		a = nil
	}
	l.mu.Unlock()
	if a == nil {
		return harness.UnavailableError("no active observation")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if cmd == "" || p.seq == 0 || p.seq != a.physical.seq || cmd != a.physical.PostureAction() {
		return harness.InvalidError("invalid or stale posture action")
	}
	if err := a.pace(ctx); err != nil {
		return err
	}
	a.physical = Prompt{}
	a.postures++
	_, reason, err := a.s.sendCommand(ctx, cmd)
	if reason != "" || err != nil {
		return navTransportError(err)
	}
	return nil
}
