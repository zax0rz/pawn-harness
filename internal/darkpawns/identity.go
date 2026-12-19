package darkpawns

import (
	"strings"
	"unicode/utf8"

	"github.com/zax0rz/pawn-harness/internal/harness"
)

// ReasonIdentityMismatch is the Result/transport reason used when the character
// the game reports does not match the character the caller expected.
const ReasonIdentityMismatch = "character_identity_mismatch"

// The identity source is the GMCP Char.Status "name" field, which dp-play-mcp
// exposes as state.status.value.name (known and fresh). It is the name the game
// itself reports for the logged-in character, not the login name we sent.
//
// Messages never contain the reported or expected name.
var (
	errIdentityUnverified = harness.DeniedError("darkpawns character identity could not be verified")
	errIdentityMismatch   = harness.DeniedError("darkpawns character does not match the expected character")
)

// identityState is guarded by Session.mu. expected == "" means no identity was
// requested and every check is skipped (standalone behaviour).
type identityState struct {
	expected      string
	connectStatus statusSlot // state.status from the connect response
	failed        error      // sticky: set by the first failed check
}

// gate must be called with Session.mu held. It blocks every command once a
// check has failed.
func (i *identityState) gate() error {
	if i.expected == "" {
		return nil
	}
	return i.failed
}

func validCharacterName(name string) bool {
	return name != "" && len(name) <= maxCharNameLen && utf8.ValidString(name) &&
		!hasControlChars(name) && strings.TrimSpace(name) == name
}

// checkStatusIdentity fails closed unless the status slot is known, fresh and
// reports a valid name equal to expected. Dark Pawns names are unique ignoring
// case and the game capitalizes them, so the comparison ignores case only.
func checkStatusIdentity(st statusSlot, expected string) error {
	if !st.Present || !st.Known || !st.Fresh || !st.NamePresent || !validCharacterName(st.Name) {
		return errIdentityUnverified
	}
	if !strings.EqualFold(st.Name, expected) {
		return errIdentityMismatch
	}
	return nil
}

// requireCharacter sets the expected character and verifies the identity the
// game reported on connect, before any command is sent. An empty or invalid
// expected name fails closed; callers that do not want a check must not call it.
func (s *Session) requireCharacter(expected string) error {
	if s == nil {
		return errIdentityUnverified
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !validCharacterName(expected) {
		s.identity.expected = expected
		s.identity.failed = errIdentityUnverified
		return errIdentityUnverified
	}
	s.identity.expected = expected
	s.identity.failed = checkStatusIdentity(s.identity.connectStatus, expected)
	return s.identity.failed
}

// checkResponseIdentity re-verifies every command response when an identity is
// expected, so a mid-session name change or a missing slot poisons the session.
func (s *Session) checkResponseIdentity(p toolPayload) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.identity.expected == "" {
		return nil
	}
	if s.identity.failed == nil {
		s.identity.failed = checkStatusIdentity(p.State.Status, s.identity.expected)
	}
	return s.identity.failed
}
