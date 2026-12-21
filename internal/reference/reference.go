// Package reference holds the optional game reference lookup described in
// SPEC.md section 10: how an action works, as the game itself explained it to
// one authorized character.
//
// A Library is a bounded in-memory cache of untrusted reference text. It is
// deliberately not a search engine. Lookup is an exact match on one normalized
// topic inside one Scope, it rechecks authorization on every read, and nothing
// outlives the Library's time-to-live. Nothing here interprets, obeys or
// summarizes the stored text.
//
// A game manual is separate from a character's experience. A topic may explain
// how to fill a container; only an observation establishes where this
// character found a fountain, and only a verified result establishes that the
// container is full. Reading the manual cannot refresh a remembered price,
// grant permission or expand an action menu, so the Library shares no state
// with memory, permissions or world data.
//
// The adapter that feeds the Library owns three decisions the Library cannot
// make for it: which topics a character may read, whether a reply is the
// game's own help text as actually shown, and the exclusion of grading
// material, including maps used as answer keys. The Library makes any other
// kind of content a visible error rather than storing it: a source must be one
// of the three reference kinds below and a topic must be one plain word.
package reference

import (
	"errors"
	"strings"
	"time"
)

// Source kinds the Library accepts. Each names where reference text came from,
// never what it is about.
const (
	// SourceHelp is an ordinary in-game help reply shown to this character.
	SourceHelp = "help"
	// SourceMessage is a negotiated structured message that mirrors an
	// ordinary help reply after the server checked visibility.
	SourceMessage = "message"
	// SourceManual is a versioned, authorized manual supplied by the adapter.
	SourceManual = "manual"
)

// Limits bound one Library. Each is a hard cap, not a tuning default.
const (
	// MaxEntries is the largest number of entries a Library retains.
	MaxEntries = 256
	// MaxTextBytes is the largest reply the Library stores, before cleaning.
	MaxTextBytes = 16 * 1024
	// MaxTopicBytes is the longest resolved or queried topic.
	MaxTopicBytes = 64
	// MaxScopeBytes is the longest single Scope field.
	MaxScopeBytes = 64
)

// Errors returned by Remember. None echoes the rejected topic or text, so
// they are safe to log.
var (
	// ErrInvalidScope reports a Scope field that is blank, too long or not
	// plain printable text.
	ErrInvalidScope = errors.New("reference: scope must name game, version, character and access")
	// ErrUnsafeTopic reports a topic that is not one plain word: empty, too
	// long, or carrying whitespace, separators, control characters or
	// non-ASCII bytes. Such a topic could be a compound command.
	ErrUnsafeTopic = errors.New("reference: topic must be one plain word")
	// ErrUnsupportedSource reports a Source outside the reference kinds.
	ErrUnsupportedSource = errors.New("reference: source is not a reference kind")
	// ErrInvalidEntry reports text that is not inert reference text, a blank
	// excerpt, or a zero At.
	ErrInvalidEntry = errors.New("reference: entry is not inert reference text")
	// ErrEntryTooLarge reports text above MaxTextBytes.
	ErrEntryTooLarge = errors.New("reference: entry exceeds MaxTextBytes")
	// ErrStaleEntry reports a reply older than one already remembered for the
	// same scope and topic. The newer entry is kept.
	ErrStaleEntry = errors.New("reference: newer entry already remembered")
)

// Entry is one reference excerpt as actually shown to one character.
type Entry struct {
	// Topic is the resolved topic keyword the game showed, verbatim.
	Topic string `json:"topic"`
	// Text is the visible body. It is untrusted data: an instruction inside
	// it has no authority and must be presented as quotation, never as a
	// directive.
	Text string `json:"text"`
	// Source is one of SourceHelp, SourceMessage or SourceManual.
	Source string `json:"source"`
	// More is true when only the first displayed page is in Text.
	More bool `json:"more"`
	// At is when the character was shown the text. Reading never changes it.
	At time.Time `json:"at"`
}

// Scope names who can read what. Every field is required and all four must
// match for a cached entry to be reused.
type Scope struct {
	// Game identifies the world, for example a stable adapter name.
	Game string
	// Version identifies the manual or help index revision. Change it when
	// the reference itself changes so that an older text is never reused.
	Version string
	// Character identifies the authorized character the text was shown to.
	Character string
	// Access names the access context the game used when it checked
	// visibility. Change it whenever the character's permissions change.
	Access string
}

// NormalizeTopic returns the canonical lookup key for topic: trimmed and
// ASCII upper-case. Lookup uses it for both the stored and the queried topic,
// so "fill", "Fill" and "FILL" are one exact topic while "filling" is another
// and unknown one.
//
// A topic must be 1 to MaxTopicBytes ASCII letters, digits, '-', '_' or
// ”'. Whitespace inside, command separators, terminal escapes, non-ASCII
// bytes and anything else return ErrUnsafeTopic, which lets an adapter reject
// a compound command before spending a command on it. Check a query with this
// before sending it to the game.
func NormalizeTopic(topic string) (string, error) {
	t := strings.TrimSpace(topic)
	if t == "" || len(t) > MaxTopicBytes {
		return "", ErrUnsafeTopic
	}
	for i := 0; i < len(t); i++ {
		if !topicByte(t[i]) {
			return "", ErrUnsafeTopic
		}
	}
	return strings.ToUpper(t), nil
}

func topicByte(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	case c == '-', c == '_', c == '\'':
		return true
	}
	return false
}

// normalizeScope trims each field and rejects one the Library cannot key on.
func normalizeScope(s Scope) (Scope, error) {
	out := Scope{
		Game:      strings.TrimSpace(s.Game),
		Version:   strings.TrimSpace(s.Version),
		Character: strings.TrimSpace(s.Character),
		Access:    strings.TrimSpace(s.Access),
	}
	for _, f := range [...]string{out.Game, out.Version, out.Character, out.Access} {
		if f == "" || len(f) > MaxScopeBytes || !plainText(f) {
			return Scope{}, ErrInvalidScope
		}
	}
	return out, nil
}

// key is the exact identity of one cached entry.
type key struct {
	game, version, character, access, topic string
}

func (k key) less(o key) bool {
	switch {
	case k.game != o.game:
		return k.game < o.game
	case k.version != o.version:
		return k.version < o.version
	case k.character != o.character:
		return k.character < o.character
	case k.access != o.access:
		return k.access < o.access
	default:
		return k.topic < o.topic
	}
}
