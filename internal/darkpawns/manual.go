package darkpawns

import (
	"context"
	"errors"
	"time"

	"github.com/zax0rz/pawn-harness/internal/reference"
)

// Manual is a session-local reference library. It never updates world memory.
// The owner must supply a live access check and discard the manual on a
// game build or permission change. No ordinary play path enables it implicitly.
type Manual struct {
	session    *Session
	scope      reference.Scope
	library    *reference.Library
	authorized func(string) bool
}

var errUnavailable = errors.New("reference unavailable")

func (s *Session) Manual(version, access string, allowed func(string) bool) (*Manual, error) {
	if s == nil || version == "" || access == "" || allowed == nil {
		return nil, errUnavailable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.charName == "" || s.identity.gate() != nil {
		return nil, errUnavailable
	}
	return &Manual{session: s, scope: reference.Scope{Game: "darkpawns", Version: version, Character: s.charName, Access: access}, library: reference.New(5 * time.Minute), authorized: allowed}, nil
}

// Consult returns the entry and whether it was served from memory. Callers
// reserve one command before allowing a miss to reach the game.
func (m *Manual) Consult(ctx context.Context, topic string, allowCommand bool) (reference.Entry, bool, error) {
	var zero reference.Entry
	if m == nil || m.session == nil || ctx == nil || ctx.Err() != nil {
		return zero, false, errUnavailable
	}
	canonical, _, err := normalizeHelpTopic(topic)
	if err != nil {
		return zero, false, errUnavailable
	}
	topic = canonical
	valid := func(string) bool {
		m.session.mu.Lock()
		active := !m.session.closed && m.session.identity.gate() == nil && m.session.charName == m.scope.Character
		m.session.mu.Unlock()
		return active && m.authorized(topic)
	}
	if !valid(topic) {
		return zero, false, errUnavailable
	}
	if e, ok := m.library.Lookup(m.scope, topic, time.Now(), valid); ok {
		return e, true, nil
	}
	if !allowCommand {
		return zero, false, errUnavailable
	}
	e, err := m.session.ReadHelp(ctx, topic)
	if err != nil {
		return zero, false, err
	}
	if e.More || !valid(topic) || m.library.Remember(m.scope, e) != nil {
		return zero, false, errUnavailable
	}
	stored, ok := m.library.Lookup(m.scope, topic, time.Now(), valid)
	if !ok {
		return zero, false, errUnavailable
	}
	return stored, false, nil
}
