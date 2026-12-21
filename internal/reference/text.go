package reference

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// inertText reduces a reply to inert reference data, or rejects it.
//
// Game replies routinely carry CRLF line endings and terminal escape
// sequences. Neither is part of the visible excerpt, so both are removed:
// CRLF and a lone CR become LF, and ANSI ESC sequences (CSI, OSC and the
// two-byte forms) are dropped.
//
// Anything else that is not plainly visible text rejects the whole reply
// rather than being silently altered, so that a stored excerpt stays what the
// character saw. That covers C0 and C1 controls, DEL, Unicode format
// characters such as bidi overrides and zero-width joiners, private-use and
// unassigned code points, and invalid UTF-8.
func inertText(text string) (string, error) {
	if text == "" {
		return "", ErrInvalidEntry
	}
	if len(text) > MaxTextBytes {
		return "", ErrEntryTooLarge
	}
	var b strings.Builder
	b.Grow(len(text))
	for i, n := 0, len(text); i < n; {
		switch c := text[i]; {
		case c == '\r':
			// CRLF and a lone CR both become LF.
			b.WriteByte('\n')
			i++
			if i < n && text[i] == '\n' {
				i++
			}
		case c == 0x1b:
			next, ok := skipEscape(text, i)
			if !ok {
				return "", ErrInvalidEntry
			}
			i = next
		default:
			r, size := utf8.DecodeRuneInString(text[i:])
			if !inertRune(r) {
				return "", ErrInvalidEntry
			}
			b.WriteString(text[i : i+size])
			i += size
		}
	}
	out := b.String()
	if strings.TrimSpace(out) == "" {
		return "", ErrInvalidEntry
	}
	return out, nil
}

// skipEscape returns the index just past the escape sequence starting at
// text[i] == ESC, or false when the sequence is unterminated. An unterminated
// sequence has no defined end, so the reply is rejected instead of guessed at.
func skipEscape(text string, i int) (int, bool) {
	n := len(text)
	if i+1 >= n {
		return 0, false
	}
	switch text[i+1] {
	case '[': // CSI: parameters, intermediates, one final byte.
		j := i + 2
		for j < n && text[j] >= 0x30 && text[j] <= 0x3f {
			j++
		}
		for j < n && text[j] >= 0x20 && text[j] <= 0x2f {
			j++
		}
		if j < n && text[j] >= 0x40 && text[j] <= 0x7e {
			return j + 1, true
		}
		return 0, false
	case ']', 'P', 'X', '^', '_': // OSC, DCS, SOS, PM and APC: strings that run to BEL or ST.
		for j := i + 2; j < n; j++ {
			if text[j] == 0x07 {
				return j + 1, true
			}
			if text[j] == 0x1b && j+1 < n && text[j+1] == '\\' {
				return j + 2, true
			}
		}
		return 0, false
	default: // Two-byte forms such as ESC 7, ESC ( or ESC \\.
		return i + 2, true
	}
}

// inertRune reports whether r is visible text or ordinary whitespace.
func inertRune(r rune) bool {
	switch {
	case r == '\n' || r == '\t':
		return true
	case r < 0x20 || r == 0x7f, r >= 0x80 && r <= 0x9f, r == utf8.RuneError:
		return false
	case unicode.Is(unicode.Cf, r):
		return false
	}
	return unicode.IsSpace(r) || unicode.IsPrint(r)
}

// plainText reports whether s is printable on one line: every rune is inert
// and none is a line break or tab.
func plainText(s string) bool {
	for _, r := range s {
		if r == '\n' || r == '\t' || !inertRune(r) {
			return false
		}
	}
	return true
}
