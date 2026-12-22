package mission

import (
	"context"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ErrorCode is a stable machine-readable classification for mission errors.
// The strings match the harness codes and their CLI exit mapping:
// invalid=2, denied=3, conflict=4, unavailable=5.
type ErrorCode string

const (
	CodeInvalid     ErrorCode = "invalid"
	CodeDenied      ErrorCode = "denied"
	CodeConflict    ErrorCode = "conflict"
	CodeUnavailable ErrorCode = "unavailable"
)

// Error is a sanitized, client-safe mission error. Message never carries raw
// storage, world or policy text; the cause is only reachable in-process
// through errors.Unwrap / errors.Is.
type Error struct {
	Code    ErrorCode
	Message string
	cause   error
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Message }
func (e *Error) Unwrap() error { return e.cause }

func newError(code ErrorCode, message string, cause error) *Error {
	return &Error{Code: code, Message: message, cause: cause}
}

// Invalid reports a malformed request.
func Invalid(message string) *Error { return newError(CodeInvalid, message, nil) }

// Conflict reports a request that contradicts durable state.
func Conflict(message string) *Error { return newError(CodeConflict, message, nil) }

// Unavailable reports a transient or environmental failure.
func Unavailable(message string, cause error) *Error {
	return newError(CodeUnavailable, message, cause)
}

// Sentinel errors. Compare with errors.Is.
var (
	// ErrNotFound: no mission has this ID.
	ErrNotFound = newError(CodeInvalid, "mission not found", nil)
	// ErrBusy: another live worker holds the mission's step lease. Step still returns the current Status.
	ErrBusy = newError(CodeConflict, "mission busy: another worker holds the step lease", nil)
	// ErrScopeOpen: Start found an open mission for the same world and character. Start still returns that mission's Status.
	ErrScopeOpen = newError(CodeConflict, "scope already has an open mission", nil)
	// ErrTerminal: the control verb does not apply to a terminal mission.
	ErrTerminal = newError(CodeConflict, "mission is terminal", nil)
	// ErrNotActive: the control verb does not apply to the mission's current state.
	ErrNotActive = newError(CodeConflict, "mission is not in a state that allows this verb", nil)
	// ErrNoQuestion: Answer needs a mission that is waiting for help.
	ErrNoQuestion = newError(CodeConflict, "mission is not waiting for an answer", nil)
	// ErrUnresolved: a dispatched command has an unresolved outcome; take over before resuming.
	ErrUnresolved = newError(CodeConflict, "mission has an unresolved command outcome", nil)
)

// CodeOf returns the code of any error. Mission codes are returned as-is;
// context cancellation and every unrecognized error map to unavailable.
func CodeOf(err error) ErrorCode {
	if err == nil {
		return ""
	}
	var me *Error
	if errors.As(err, &me) && me != nil {
		return me.Code
	}
	return CodeUnavailable
}

func wrapContext(err error) error {
	if err == nil {
		return nil
	}
	msg := "cancelled"
	if errors.Is(err, context.DeadlineExceeded) {
		msg = "deadline exceeded"
	}
	return newError(CodeUnavailable, msg, err)
}

// NotSent is implemented by errors returned by World.Act that guarantee the
// command was never delivered to the game (a pre-send refusal, a guard that
// fired, a connection that was already down). The Store records such a result
// as a refusal and keeps the mission active. Any other Act error is treated as
// "possibly delivered" and moves a consequential mission to the unknown state.
type NotSent interface{ NotSent() bool }

type notSentError struct{ reason string }

func (e notSentError) Error() string { return "not sent: " + e.reason }
func (e notSentError) NotSent() bool { return true }

// NotSentError builds an Act error that guarantees no delivery. The reason is
// sanitized and bounded; it is recorded in the event log.
func NotSentError(reason string) error {
	return notSentError{reason: sanitizeText(reason, 80)}
}

// notSent reports that an Act error guarantees the command was not delivered.
// Besides the explicit NotSent interface, errors in the harness
// "code: message" format with a refusal code (invalid, denied, conflict) count:
// by convention those codes describe a request that was refused before it
// reached the game. Only unavailable or uncoded errors are treated as
// possibly delivered.
func notSent(err error) bool {
	var ns NotSent
	if errors.As(err, &ns) && ns.NotSent() {
		return true
	}
	code, _, ok := strings.Cut(err.Error(), ":")
	if !ok {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(code)) {
	case string(CodeInvalid), string(CodeDenied), string(CodeConflict):
		return true
	}
	return false
}

// refusalReason renders a not-sent error for the event log without its code.
func refusalReason(err error) string {
	msg := err.Error()
	if _, rest, ok := strings.Cut(msg, ":"); ok && len(rest) < len(msg) {
		msg = rest
	}
	return sanitizeText(strings.TrimPrefix(msg, "not sent: "), 80)
}

const replyRunes = 400

// sanitizeText removes control characters, collapses whitespace and bounds length.
func sanitizeText(s string, max int) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	space := false
	for _, r := range s {
		if unicode.IsSpace(r) {
			space = true
			continue
		}
		if unicode.IsControl(r) {
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	out := b.String()
	if max > 0 && utf8.RuneCountInString(out) > max {
		rs := []rune(out)
		out = string(rs[:max]) + "..."
	}
	return out
}

// sanitizeReply prepares world text for prompts, events and clients. The
// private room key is redacted when it is long enough to match as a word;
// adapters should prefer keys that cannot occur in ordinary game text.
func sanitizeReply(reply, roomKey string) string {
	out := sanitizeText(reply, replyRunes)
	if roomKey == "" || out == "" {
		return out
	}
	if utf8.RuneCountInString(roomKey) >= 3 {
		out = redactWord(out, roomKey)
	} else if out == roomKey {
		out = "[redacted]"
	}
	return out
}

// redactWord replaces standalone occurrences of key with [redacted].
func redactWord(s, key string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		j := strings.Index(s[i:], key)
		if j < 0 {
			b.WriteString(s[i:])
			break
		}
		start := i + j
		end := start + len(key)
		if leftBoundary(s, start) && rightBoundary(s, end) {
			b.WriteString(s[i:start])
			b.WriteString("[redacted]")
		} else {
			b.WriteString(s[i:end])
		}
		i = end
	}
	return b.String()
}

// leftBoundary reports whether s[i] falls between runes and the rune before
// it (if any) is not a letter, digit or underscore.
func leftBoundary(s string, i int) bool {
	if i == 0 {
		return true
	}
	if !utf8.RuneStart(s[i]) {
		return false
	}
	before, _ := utf8.DecodeLastRuneInString(s[:i])
	return !isWordRune(before)
}

// rightBoundary is leftBoundary mirrored to the rune after s[i].
func rightBoundary(s string, i int) bool {
	if i == len(s) {
		return true
	}
	if !utf8.RuneStart(s[i]) {
		return false
	}
	after, _ := utf8.DecodeRuneInString(s[i:])
	return !isWordRune(after)
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}
