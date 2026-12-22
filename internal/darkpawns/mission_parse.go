package darkpawns

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/zax0rz/pawn-harness/internal/harness"
)

const maxMissionReplyBytes = 1024

var (
	skinFullRegex     = regexp.MustCompile(`(?i)^(?:it's|it is) full(?:\.| of (?:(?:a )?(?:crystal[- ]+)?clear(?:,? [a-z]+)? liquid|(?:[a-z]+ )?water)\.)$`)
	skinPartialRegex  = regexp.MustCompile(`(?i)^(?:it's|it is) (?:less than half|about half|more than half) full\b`)
	fountainWordRegex = regexp.MustCompile(`(?i)\bfountain\b`)
	// A prompt emitted after ambient text can share a line with the next reply.
	// Only remove the complete numeric vitals prefix, never arbitrary text up to >.
	skinPromptPrefix     = regexp.MustCompile(`^(?:<?[0-9]+H[ \t]+[0-9]+M[ \t]+[0-9]+V[ \t]*>[ \t]*)+`)
	mudPromptLineRegex   = regexp.MustCompile(`^\s*<?\s*\d+\s*H\b.*>?\s*$`)
	exitDirectionLineRe  = regexp.MustCompile(`(?i)^\s*(?:north|south|east|west|up|down)\s*-`)
	ambientSpeechLineRe  = regexp.MustCompile(`(?i)(?:\btells you\b|\basks you\b|\bwhispers?\b|\bsays(?:\s*[,:'"]|\s+to\b)|\bgossips\s*[,:'"]|\bshouts\s*[,:'"]|\byells\s*[,:'"]|\bexclaims\s*[,:'"]|\bauctions\s*[,:'"]|\bchats\s*[,:'"]|\bhollers\s*[,:'"]|\byou say\s*[,:'"]|\byou tell\b)`)
	distantOrDryFountain = regexp.MustCompile(`(?i)(?:\bto the (?:north|south|east|west|up|down)\b|\bfurther (?:north|south|east|west)\b|\bdistant fountain\b|\bno fountain\b|\bdry fountain\b|\bbroken fountain\b|\bempty fountain\b|\bwithout a fountain\b)`)
)

type missionActionKind int

const (
	actionMove missionActionKind = iota + 1
	actionList
	actionBuyBread
	actionFillSkin
	actionHelp
	actionLook
	actionWait
	actionRecall
)

type parsedMissionAction struct {
	kind      missionActionKind
	direction string
	helpTopic string
}

// parseMissionAction validates action against the frozen Dark Pawns mission
// action menu. Controller actions ("finish", "escalate") and arbitrary game
// commands are rejected before touching the wire.
func parseMissionAction(action string) (parsedMissionAction, error) {
	switch action {
	case "finish", "escalate":
		return parsedMissionAction{}, harness.InvalidError("controller action cannot be dispatched to game world")
	case "list":
		return parsedMissionAction{kind: actionList}, nil
	case "buy bread":
		return parsedMissionAction{kind: actionBuyBread}, nil
	case "fill skin fountain":
		return parsedMissionAction{kind: actionFillSkin}, nil
	case "help fill":
		return parsedMissionAction{kind: actionHelp, helpTopic: "fill"}, nil
	case "help buy":
		return parsedMissionAction{kind: actionHelp, helpTopic: "buy"}, nil
	case "look":
		return parsedMissionAction{kind: actionLook}, nil
	case "wait":
		return parsedMissionAction{kind: actionWait}, nil
	case "recall":
		return parsedMissionAction{kind: actionRecall}, nil
	}
	if dir, ok := strings.CutPrefix(action, "move "); ok {
		switch dir {
		case "north", "south", "east", "west", "up", "down":
			return parsedMissionAction{kind: actionMove, direction: dir}, nil
		}
	}
	return parsedMissionAction{}, harness.InvalidError("unsupported mission action")
}

// parseSkinState strictly verifies the water skin contents from "look in skin"
// output. Only an unambiguous line-anchored "empty" or "full" confirmation is
// accepted; ambient speech/arrivals are ignored, while missing skin, partial
// fullness, or contradictory confirmations fail closed.
func parseSkinState(raw string) (string, error) {
	lines := splitMissionLines(raw)
	emptyCount := 0
	fullCount := 0

	for _, rawLine := range lines {
		line := skinPromptPrefix.ReplaceAllString(strings.TrimSpace(rawLine), "")
		if line == "" || mudPromptLineRegex.MatchString(line) {
			continue
		}
		if ambientSpeechLineRe.MatchString(line) {
			continue
		}
		lower := strings.ToLower(strings.Join(strings.Fields(line), " "))

		if isMissingOrInvalidSkinLine(lower) {
			return "", harness.UnavailableError("water skin could not be verified")
		}
		if skinPartialRegex.MatchString(lower) {
			return "", harness.UnavailableError("water skin state is neither empty nor full")
		}
		if lower == "it is empty." {
			emptyCount++
			continue
		}
		if skinFullRegex.MatchString(lower) {
			fullCount++
			continue
		}
	}

	if emptyCount == 1 && fullCount == 0 {
		return "empty", nil
	}
	if fullCount == 1 && emptyCount == 0 {
		return "full", nil
	}
	return "", harness.UnavailableError("water skin state could not be confirmed")
}

func isMissingOrInvalidSkinLine(lower string) bool {
	switch {
	case strings.Contains(lower, "you do not see that here"),
		strings.Contains(lower, "you don't see that here"),
		strings.Contains(lower, "you don't seem to have"),
		strings.Contains(lower, "you do not seem to have"),
		strings.Contains(lower, "nothing like that here"),
		strings.Contains(lower, "you can't look inside"),
		strings.Contains(lower, "you cannot look inside"),
		lower == "it is closed.":
		return true
	default:
		return false
	}
}

// hasVisibleFountain reports whether a fountain is visibly present in the
// current room's "look" text, ignoring the room title, exits, prompts,
// distant/negated mentions, and ambient player/NPC speech.
func hasVisibleFountain(lookText, roomName string) bool {
	normRoom := strings.ToLower(strings.TrimSpace(roomNumberTag.ReplaceAllString(roomName, "")))
	skippedTitle := false

	for _, rawLine := range splitMissionLines(lookText) {
		line := strings.TrimSpace(rawLine)
		if line == "" || mudPromptLineRegex.MatchString(line) {
			continue
		}
		if autoExitLineRe.MatchString(line) ||
			strings.EqualFold(line, "Obvious exits:") ||
			exitDirectionLineRe.MatchString(line) {
			continue
		}
		if ambientSpeechLineRe.MatchString(line) {
			continue
		}
		cleaned := strings.TrimSpace(roomNumberTag.ReplaceAllString(line, ""))
		if !skippedTitle && normRoom != "" && strings.EqualFold(cleaned, normRoom) {
			skippedTitle = true
			continue
		}
		if distantOrDryFountain.MatchString(cleaned) {
			continue
		}
		if fountainWordRegex.MatchString(cleaned) {
			return true
		}
	}
	return false
}

// hasExactBreadReceipt requires both the standard protocol receipt check and an
// exact line-anchored receipt line so ambient tells/says cannot spoof a purchase.
func hasExactBreadReceipt(buyText string) bool {
	if !hasBreadReceipt(buyText) {
		return false
	}
	for _, rawLine := range splitMissionLines(buyText) {
		if strings.TrimSpace(rawLine) == breadReceiptLine {
			return true
		}
	}
	return false
}

// sanitizeMissionReply strips ANSI escapes, control/format runes, room-number
// annotations, and trailing prompt lines, bounding output to maxMissionReplyBytes.
func sanitizeMissionReply(raw string) string {
	if raw == "" {
		return ""
	}
	if len(raw) > maxHelpRawBytes {
		raw = raw[:trimUTF8Cut(raw, maxHelpRawBytes)]
	}
	lines := splitMissionLines(raw)
	kept := make([]string, 0, len(lines))
	for _, rawLine := range lines {
		line := sanitizeReplyLine(rawLine)
		if line == "" || mudPromptLineRegex.MatchString(line) {
			continue
		}
		kept = append(kept, line)
	}
	out := strings.TrimSpace(strings.Join(kept, "\n"))
	if len(out) > maxMissionReplyBytes {
		cut := trimUTF8Cut(out, maxMissionReplyBytes)
		out = strings.TrimRightFunc(out[:cut], unicode.IsSpace)
	}
	return out
}

func sanitizeReplyLine(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); {
		r, size := utf8.DecodeRuneInString(raw[i:])
		if r == utf8.RuneError && size == 1 {
			i++
			continue
		}
		i += size
		if r == '\t' {
			b.WriteByte(' ')
			continue
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || !unicode.IsPrint(r) {
			continue
		}
		b.WriteRune(r)
	}
	cleaned := roomNumberTag.ReplaceAllString(b.String(), "")
	return strings.TrimSpace(cleaned)
}

func splitMissionLines(raw string) []string {
	clean := stripHelpANSI(raw)
	clean = strings.ReplaceAll(clean, "\r\n", "\n")
	clean = strings.ReplaceAll(clean, "\r", "\n")
	return strings.Split(clean, "\n")
}
