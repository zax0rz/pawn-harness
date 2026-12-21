package darkpawns

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/reference"
)

const (
	// HelpSourceGMCP identifies untrusted reference text received through the
	// negotiated Dark Pawns GMCP Help.Topic event.
	HelpSourceGMCP = reference.SourceMessage

	maxHelpTopicBytes = 64
	maxHelpTextBytes  = 4096
	maxHelpRawBytes   = 65536
)

var (
	ansiOSCRegex  = regexp.MustCompile("\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)")
	ansiESC2Regex = regexp.MustCompile(`\x1b[@-Z\\-_]`)

	// Explicit allowlist of safe mortal help topics mapped to literal ordinary
	// commands so user/model strings can never form compound commands.
	allowedHelpCommands = map[string]string{
		"fill":  "help fill",
		"drink": "help drink",
		"pour":  "help pour",
		"eat":   "help eat",
		"buy":   "help buy",
	}
)

// HelpTopicAllowed reports whether topic is on the explicit safe Dark Pawns
// help allowlist (fill, drink, pour, eat, buy). It rejects control characters,
// whitespace, and compound inputs and is suitable as a reference.Library
// access predicate.
func HelpTopicAllowed(topic string) bool {
	_, _, err := normalizeHelpTopic(topic)
	return err == nil
}

func normalizeHelpTopic(topic string) (string, string, error) {
	if topic == "" || len(topic) > maxHelpTopicBytes || !utf8.ValidString(topic) || hasControlChars(topic) {
		return "", "", harness.InvalidError("invalid help topic")
	}
	for _, r := range topic {
		if unicode.IsControl(r) || unicode.IsSpace(r) || r > unicode.MaxASCII || !unicode.IsLetter(r) {
			return "", "", harness.InvalidError("invalid help topic")
		}
	}
	canonical := strings.ToLower(topic)
	cmd, ok := allowedHelpCommands[canonical]
	if !ok {
		return "", "", harness.DeniedError("help topic is not allowed")
	}
	return canonical, cmd, nil
}

// SetBeforeHelp registers an optional command-budget or policy gate invoked
// immediately before ReadHelp transmits its single ordinary "help <topic>"
// command. Returning a non-nil error prevents the command from being sent.
func (s *Session) SetBeforeHelp(fn func(command string) error) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.beforeHelp = fn
	s.mu.Unlock()
}

// HelpCommands returns how many ordinary help commands ReadHelp has dispatched
// on this session (including misses and transport failures; excluding locally
// rejected topics or blocked budget checks).
func (s *Session) HelpCommands() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.helpCommands
}

// ReadHelp issues at most one budgeted ordinary "help <topic>" command over the
// active MCP session for an allowlisted topic (fill, drink, pour, eat, buy) and
// returns the sanitized, untrusted reference text from a single fresh GMCP
// Help.Topic event. Missing, restricted, stale, malformed, or mismatched replies
// fail closed with a sanitized harness error. When a reply is paged or exceeds
// the excerpt bound, only the displayed prefix is returned with More=true and no
// follow-up pager command is sent.
func (s *Session) ReadHelp(ctx context.Context, topic string) (reference.Entry, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil {
		return reference.Entry{}, harness.UnavailableError("darkpawns session is closed")
	}
	if err := ctx.Err(); err != nil {
		return reference.Entry{}, harness.UnavailableError("request cancelled")
	}

	canonical, cmd, err := normalizeHelpTopic(topic)
	if err != nil {
		return reference.Entry{}, err
	}

	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return reference.Entry{}, harness.UnavailableError("darkpawns session is closed")
	}
	if err := s.identity.gate(); err != nil {
		s.mu.Unlock()
		return reference.Entry{}, err
	}
	beforeHelp := s.beforeHelp
	lastHelpSeq := s.lastHelpSeq
	nowFn := s.now
	s.mu.Unlock()

	if beforeHelp != nil {
		if err := beforeHelp(cmd); err != nil {
			var he *harness.Error
			if errors.As(err, &he) && he != nil {
				return reference.Entry{}, he
			}
			return reference.Entry{}, harness.DeniedError("help command budget exhausted")
		}
	}
	if err := ctx.Err(); err != nil {
		return reference.Entry{}, harness.UnavailableError("request cancelled")
	}

	payload, prevSeq, reason, err := s.sendCommandLocked(ctx, cmd, func() {
		s.helpCommands++
	})
	if reason != "" || err != nil {
		if err != nil {
			return reference.Entry{}, err
		}
		return reference.Entry{}, harness.UnavailableError("darkpawns command failed")
	}

	ev, err := selectFreshHelpEvent(payload, prevSeq, lastHelpSeq)
	if err != nil {
		return reference.Entry{}, err
	}

	if !matchesRequestedHelpTopic(ev.Topic, canonical) {
		return reference.Entry{}, harness.UnavailableError("help topic unavailable")
	}

	text, truncated := sanitizeHelpText(ev.Text)
	if text == "" {
		return reference.Entry{}, harness.UnavailableError("help topic unavailable")
	}

	s.mu.Lock()
	if ev.Seq > s.lastHelpSeq {
		s.lastHelpSeq = ev.Seq
	}
	s.mu.Unlock()

	at := time.Now().UTC()
	if nowFn != nil {
		at = nowFn().UTC()
	}

	return reference.Entry{
		Topic:  canonical,
		Text:   text,
		Source: HelpSourceGMCP,
		More:   ev.More || truncated || hasPagerPrompt(payload.Text),
		At:     at,
	}, nil
}

func selectFreshHelpEvent(payload toolPayload, prevSeq, lastHelpSeq uint64) (helpEvent, error) {
	var fresh []helpEvent
	for _, ev := range payload.HelpEvents {
		if ev.Seq > payload.Seq {
			return helpEvent{}, harness.UnavailableError("darkpawns protocol error")
		}
		if ev.Seq <= prevSeq || ev.Seq <= lastHelpSeq {
			continue
		}
		if ev.Malformed {
			return helpEvent{}, harness.UnavailableError("darkpawns protocol error")
		}
		fresh = append(fresh, ev)
	}
	if len(fresh) == 0 {
		return helpEvent{}, harness.UnavailableError("help topic unavailable")
	}
	if len(fresh) > 1 {
		return helpEvent{}, harness.UnavailableError("darkpawns protocol error")
	}
	return fresh[0], nil
}

func matchesRequestedHelpTopic(resolved, canonical string) bool {
	if resolved == "" || len(resolved) > maxHelpTopicBytes || !utf8.ValidString(resolved) || hasControlChars(resolved) {
		return false
	}
	for _, r := range resolved {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return strings.EqualFold(strings.TrimSpace(resolved), canonical)
}

func hasPagerPrompt(text string) bool {
	if text == "" {
		return false
	}
	clean := stripHelpANSI(text)
	return strings.Contains(clean, "Return to continue, (q)uit") ||
		strings.Contains(clean, "[ Return to continue ]")
}

func stripHelpANSI(s string) string {
	s = ansiOSCRegex.ReplaceAllString(s, "")
	s = ansiCSIRegex.ReplaceAllString(s, "")
	s = ansiESC2Regex.ReplaceAllString(s, "")
	return s
}

func sanitizeHelpText(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	truncated := false
	if len(raw) > maxHelpRawBytes {
		cut := trimUTF8Cut(raw, maxHelpRawBytes)
		raw = raw[:cut]
		truncated = true
	}
	s := stripHelpANSI(raw)
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")

	var b strings.Builder
	b.Grow(min(len(s), maxHelpTextBytes))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			i++
			continue
		}
		i += size
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || !unicode.IsPrint(r)) {
			continue
		}
		b.WriteRune(r)
	}

	cleaned := strings.TrimSpace(b.String())
	if len(cleaned) > maxHelpTextBytes {
		cut := trimUTF8Cut(cleaned, maxHelpTextBytes)
		cleaned = strings.TrimRightFunc(cleaned[:cut], unicode.IsSpace)
		truncated = true
	}
	return cleaned, truncated
}

func trimUTF8Cut(s string, limit int) int {
	if len(s) <= limit {
		return len(s)
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return cut
}
