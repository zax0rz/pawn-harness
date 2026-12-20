package darkpawns

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/zax0rz/pawn-harness/internal/harness"
)

const (
	// OriginScripted marks harness-scripted actions distinctly from model decisions.
	OriginScripted = "scripted"

	// MinErrandRouteLen and MaxErrandRouteLen bound the operator-supplied route to the shop.
	MinErrandRouteLen = 1
	MaxErrandRouteLen = 4

	// eatBreadReceiptLine is the exact CircleMUD/Dark Pawns confirmation line for "eat bread".
	eatBreadReceiptLine = "You eat a loaf of bread."
)

// Safe machine-readable reason codes specific to Errand.
const (
	ReasonDuplicateErrand     = "duplicate_errand_invocation"
	ReasonInvalidRoute        = "invalid_route"
	ReasonMoveRefused         = "movement_refused"
	ReasonRoomUnchanged       = "movement_room_unchanged"
	ReasonEatOutcomeUnknown   = "eat_outcome_unknown"
	ReasonMissingEatReceipt   = "missing_eat_receipt_text"
	ReasonEatUnconfirmed      = "eat_unconfirmed"
	ReasonEquipmentUnverified = "equipment_unverified"
	ReasonEquipmentChanged    = "equipment_changed"
)

// MoveStep records one scripted movement step verified against fresh GMCP room state.
type MoveStep struct {
	Index           int    `json:"index"`
	Origin          string `json:"origin"`
	Direction       string `json:"direction"`
	RoomBefore      int    `json:"room_before"`
	RoomBeforeKnown bool   `json:"room_before_known"`
	RoomAfter       int    `json:"room_after"`
	RoomAfterKnown  bool   `json:"room_after_known"`
	Moved           bool   `json:"moved"`
}

// MovementEvidence captures scripted operator-route travel distinctly from model decisions.
type MovementEvidence struct {
	Origin         string     `json:"origin"`
	Route          []string   `json:"route"`
	StartRoom      int        `json:"start_room"`
	StartRoomKnown bool       `json:"start_room_known"`
	EndRoom        int        `json:"end_room"`
	EndRoomKnown   bool       `json:"end_room_known"`
	Completed      bool       `json:"completed"`
	Steps          []MoveStep `json:"steps"`
	Commands       []string   `json:"commands"`
}

// EatEvidence captures the single post-receipt "eat bread" attempt and inventory verification.
type EatEvidence struct {
	Origin           string   `json:"origin"`
	Attempted        bool     `json:"attempted"`
	ReceiptConfirmed bool     `json:"receipt_confirmed"`
	Verified         bool     `json:"verified"`
	BreadBefore      int      `json:"bread_before"`
	BreadBeforeKnown bool     `json:"bread_before_known"`
	BreadAfter       int      `json:"bread_after"`
	BreadAfterKnown  bool     `json:"bread_after_known"`
	Commands         []string `json:"commands"`
}

// EquipmentEvidence captures read-only equipment preservation checks as SHA-256 digests
// without exposing raw game text.
type EquipmentEvidence struct {
	Origin       string   `json:"origin"`
	BeforeKnown  bool     `json:"before_known"`
	BeforeCount  int      `json:"before_count"`
	BeforeDigest string   `json:"before_digest,omitempty"`
	AfterKnown   bool     `json:"after_known"`
	AfterCount   int      `json:"after_count"`
	AfterDigest  string   `json:"after_digest,omitempty"`
	Preserved    bool     `json:"preserved"`
	Commands     []string `json:"commands"`
}

// ErrandResult captures the sanitized outcome of a single bounded food errand.
type ErrandResult struct {
	InventoryPreserved bool              `json:"inventory_preserved"`
	Status             string            `json:"status"`
	Reason             string            `json:"reason"`
	Movement           MovementEvidence  `json:"movement"`
	Shop               *Result           `json:"shop,omitempty"`
	Eat                EatEvidence       `json:"eat"`
	Equipment          EquipmentEvidence `json:"equipment"`
}

type equipmentSnapshot struct {
	Count  int
	Digest string
}

// Errand executes a single bounded food errand on the existing dp-play-mcp session:
// validates the operator's 1-4 direction route before sending any command, snapshots
// baseline room and worn equipment via read-only commands, executes scripted movement
// verified with fresh GMCP room updates, reuses Shop (including its model call, guard,
// and synced before-buy hook), eats bread once only on confirmed purchase receipt,
// verifies the eat reply and fresh GMCP inventory decrement, and confirms equipment
// preservation via a read-only equipment check.
//
// A Session is single-use across Shop and Errand to prevent replay.
func (s *Session) Errand(ctx context.Context, route []string) (ErrandResult, error) {
	res := ErrandResult{
		Status: StatusBlocked,
		Movement: MovementEvidence{
			Origin:   OriginScripted,
			Route:    []string{},
			Steps:    []MoveStep{},
			Commands: []string{},
		},
		Eat: EatEvidence{
			Origin:   OriginScripted,
			Commands: []string{},
		},
		Equipment: EquipmentEvidence{
			Origin:   OriginScripted,
			Commands: []string{},
		},
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil {
		res.Reason = ReasonSessionClosed
		return res, harness.UnavailableError("darkpawns session is closed")
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		res.Reason = ReasonSessionClosed
		return res, harness.UnavailableError("darkpawns session is closed")
	}
	if s.shopUsed {
		s.mu.Unlock()
		res.Reason = ReasonDuplicateErrand
		return res, harness.ConflictError("errand already executed for this session")
	}
	s.shopUsed = true
	s.mu.Unlock()

	// Validate operator route allowlist before issuing any game command.
	canonicalRoute, routeErr := validateRoute(route)
	if routeErr != nil {
		res.Reason = ReasonInvalidRoute
		return res, routeErr
	}
	res.Movement.Route = canonicalRoute

	if err := ctx.Err(); err != nil {
		res.Reason = ReasonContextCancelled
		return res, harness.UnavailableError("request cancelled")
	}

	// 1. Baseline read-only look probe to establish fresh GMCP starting room.
	res.Movement.Commands = append(res.Movement.Commands, "look")
	lookPayload, reason, err := s.sendCommand(ctx, "look")
	if reason != "" {
		res.Reason = reason
		return res, err
	}
	startRoom := lookPayload.State.Room
	if !startRoom.Known || !startRoom.NumPresent {
		res.Reason = ReasonIncompleteGMCPState
		return res, nil
	}
	if !startRoom.Fresh {
		res.Reason = ReasonStaleGMCPState
		return res, nil
	}
	currentRoom := startRoom.Num
	prevRoomSeq := startRoom.Seq
	res.Movement.StartRoom = currentRoom
	res.Movement.StartRoomKnown = true
	res.Movement.EndRoom = currentRoom
	res.Movement.EndRoomKnown = true

	// 2. Baseline read-only equipment probe before moving or shopping.
	if err := ctx.Err(); err != nil {
		res.Reason = ReasonContextCancelled
		return res, harness.UnavailableError("request cancelled")
	}
	res.Equipment.Commands = append(res.Equipment.Commands, "equipment")
	eqBeforePayload, reason, err := s.sendCommand(ctx, "equipment")
	if reason != "" {
		res.Reason = reason
		return res, err
	}
	if eqBeforePayload.State.Room.Known && eqBeforePayload.State.Room.Fresh && eqBeforePayload.State.Room.NumPresent {
		if eqBeforePayload.State.Room.Num != currentRoom {
			res.Reason = ReasonRoomChanged
			return res, nil
		}
		if eqBeforePayload.State.Room.Seq > prevRoomSeq {
			prevRoomSeq = eqBeforePayload.State.Room.Seq
		}
	}
	beforeEq, ok := parseEquipmentSnapshot(eqBeforePayload.Text)
	if !ok {
		res.Reason = ReasonEquipmentUnverified
		return res, nil
	}
	res.Equipment.BeforeKnown = true
	res.Equipment.BeforeCount = beforeEq.Count
	res.Equipment.BeforeDigest = beforeEq.Digest

	// 3. Execute scripted movement along the validated route, verifying fresh GMCP room change on every step.
	for i, dir := range canonicalRoute {
		if err := ctx.Err(); err != nil {
			res.Reason = ReasonContextCancelled
			return res, harness.UnavailableError("request cancelled")
		}
		step := MoveStep{
			Index:           i + 1,
			Origin:          OriginScripted,
			Direction:       dir,
			RoomBefore:      currentRoom,
			RoomBeforeKnown: true,
		}
		res.Movement.Commands = append(res.Movement.Commands, dir)
		movePayload, reason, err := s.sendCommand(ctx, dir)
		if reason != "" {
			res.Movement.Steps = append(res.Movement.Steps, step)
			res.Reason = reason
			return res, err
		}

		rm := movePayload.State.Room
		refused := isMovementRefusal(movePayload.Text)
		if !rm.Known || !rm.NumPresent {
			res.Movement.Steps = append(res.Movement.Steps, step)
			if refused {
				res.Reason = ReasonMoveRefused
			} else {
				res.Reason = ReasonIncompleteGMCPState
			}
			return res, nil
		}
		if !rm.Fresh || (prevRoomSeq > 0 && rm.Seq <= prevRoomSeq) {
			res.Movement.Steps = append(res.Movement.Steps, step)
			if refused {
				res.Reason = ReasonMoveRefused
			} else {
				res.Reason = ReasonStaleGMCPState
			}
			return res, nil
		}

		step.RoomAfter = rm.Num
		step.RoomAfterKnown = true
		if rm.Num == currentRoom {
			res.Movement.Steps = append(res.Movement.Steps, step)
			if refused {
				res.Reason = ReasonMoveRefused
			} else {
				res.Reason = ReasonRoomUnchanged
			}
			return res, nil
		}
		if refused {
			res.Movement.Steps = append(res.Movement.Steps, step)
			res.Reason = ReasonMoveRefused
			return res, nil
		}

		step.Moved = true
		res.Movement.Steps = append(res.Movement.Steps, step)
		currentRoom = rm.Num
		prevRoomSeq = rm.Seq
		res.Movement.EndRoom = currentRoom
		res.Movement.EndRoomKnown = true
	}
	res.Movement.Completed = true

	// 4. Reuse Shop (model decision, guard, post-inference re-validation, synced beforeBuy hook, single buy + receipt).
	shopRes, shopErr := s.runShop(ctx, true, currentRoom)
	res.Shop = &shopRes
	if shopErr != nil || shopRes.Status != StatusSucceeded || shopRes.Reason != ReasonObjectiveCompleted {
		res.Status = shopRes.Status
		res.Reason = shopRes.Reason
		return res, shopErr
	}

	// 5. Eat bread exactly once only after Shop confirmed receipt. Never retry on ambiguity.
	if err := ctx.Err(); err != nil {
		res.Status = StatusBlocked
		res.Reason = ReasonContextCancelled
		return res, harness.UnavailableError("request cancelled")
	}
	res.Eat.BreadBefore = shopRes.BreadAfter
	res.Eat.BreadBeforeKnown = shopRes.BreadAfterKnown
	res.Eat.Attempted = true
	res.Eat.Commands = append(res.Eat.Commands, "eat bread")

	eatPayload, reason, _ := s.sendCommand(ctx, "eat bread")
	if reason != "" {
		res.Status = StatusUnknown
		res.Reason = ReasonEatOutcomeUnknown
		return res, harness.UnavailableError("darkpawns eat outcome unknown")
	}
	if !hasEatBreadReceipt(eatPayload.Text) {
		res.Status = StatusUnknown
		res.Reason = ReasonMissingEatReceipt
		return res, harness.UnavailableError("eat receipt could not be verified")
	}
	res.Eat.ReceiptConfirmed = true

	// 6. Post-eat read-only inventory probe to confirm fresh GMCP bread decrement.
	res.Eat.Commands = append(res.Eat.Commands, "inventory")
	invPayload, reason, _ := s.sendCommand(ctx, "inventory")
	if reason != "" {
		res.Status = StatusUnknown
		res.Reason = ReasonEatOutcomeUnknown
		return res, harness.UnavailableError("darkpawns eat outcome unknown")
	}
	inv := invPayload.State.Inventory
	if !inv.Known || !inv.Fresh || !inv.Valid {
		res.Status = StatusUnknown
		res.Reason = ReasonEatUnconfirmed
		return res, harness.UnavailableError("eat receipt could not be verified")
	}
	res.Eat.BreadAfter = inv.BreadCount
	res.Eat.BreadAfterKnown = true
	if !res.Eat.BreadBeforeKnown || res.Eat.BreadAfter != res.Eat.BreadBefore-1 {
		res.Status = StatusUnknown
		res.Reason = ReasonEatUnconfirmed
		return res, harness.UnavailableError("eat receipt could not be verified")
	}
	res.Eat.Verified = true

	// 7. Post-eat read-only equipment probe to confirm worn equipment was preserved.
	res.Equipment.Commands = append(res.Equipment.Commands, "equipment")
	eqAfterPayload, reason, _ := s.sendCommand(ctx, "equipment")
	if reason != "" {
		res.Status = StatusUnknown
		res.Reason = ReasonEquipmentUnverified
		return res, harness.UnavailableError("darkpawns equipment verification failed")
	}
	afterEq, ok := parseEquipmentSnapshot(eqAfterPayload.Text)
	if !ok {
		res.Status = StatusUnknown
		res.Reason = ReasonEquipmentUnverified
		return res, harness.UnavailableError("darkpawns equipment verification failed")
	}
	res.Equipment.AfterKnown = true
	res.Equipment.AfterCount = afterEq.Count
	res.Equipment.AfterDigest = afterEq.Digest
	if afterEq.Digest != beforeEq.Digest || afterEq.Count != beforeEq.Count {
		res.Equipment.Preserved = false
		res.Status = StatusUnknown
		res.Reason = ReasonEquipmentChanged
		return res, harness.UnavailableError("darkpawns equipment changed during errand")
	}
	res.Equipment.Preserved = true
	// Check the carried items too, including gear that was never equipped.
	before := lookPayload.State.Inventory
	after := invPayload.State.Inventory
	if !before.Valid || !before.Fresh || !after.Valid || !after.Fresh || before.contents != after.contents {
		res.Status = StatusUnknown
		res.Reason = "inventory_unverified"
		return res, harness.UnavailableError("carried items could not be confirmed")
	}
	res.InventoryPreserved = true

	res.Status = StatusSucceeded
	res.Reason = ReasonObjectiveCompleted
	return res, nil
}

func validateRoute(route []string) ([]string, error) {
	if len(route) < MinErrandRouteLen || len(route) > MaxErrandRouteLen {
		return nil, harness.InvalidError("errand route must contain 1 to 4 directions")
	}
	canonical := make([]string, len(route))
	for i, raw := range route {
		dir, ok := canonicalDirection(raw)
		if !ok {
			return nil, harness.InvalidError("errand route contains disallowed direction")
		}
		canonical[i] = dir
	}
	return canonical, nil
}

func canonicalDirection(dir string) (string, bool) {
	switch dir {
	case "north", "n":
		return "north", true
	case "south", "s":
		return "south", true
	case "east", "e":
		return "east", true
	case "west", "w":
		return "west", true
	case "up", "u":
		return "up", true
	case "down", "d":
		return "down", true
	default:
		return "", false
	}
}

func splitCleanLines(text string) []string {
	clean := stripANSI(text)
	clean = strings.ReplaceAll(clean, "\r\n", "\n")
	clean = strings.ReplaceAll(clean, "\r", "\n")
	return strings.Split(clean, "\n")
}

func isMovementRefusal(text string) bool { return movementFailure(text) != "" }

func movementFailure(text string) string {
	for _, rawLine := range splitCleanLines(text) {
		line := strings.ToLower(strings.Join(strings.Fields(rawLine), " "))
		if line == "" {
			continue
		}
		switch {
		case strings.Contains(line, "cannot go that way") ||
			strings.Contains(line, "can't go that way") ||
			strings.Contains(line, "cannot go in there") ||
			strings.Contains(line, "can't go in there") ||
			strings.Contains(line, "cannot go there") ||
			strings.Contains(line, "can't go there"):
			return "no_exit"
		case strings.HasSuffix(line, "seems to be closed.") ||
			strings.HasSuffix(line, "seems to be locked.") ||
			line == "the door is closed." ||
			line == "the gate is closed." ||
			line == "it is closed." ||
			line == "that direction is closed." ||
			line == "it is locked.":
			return "closed"
		case strings.Contains(line, "you are too exhausted") ||
			strings.Contains(line, "you are exhausted"):
			return "exhausted"
		case strings.Contains(line, "need a boat to go there"):
			return "boat_required"
		case strings.Contains(line, "fighting for your life") ||
			strings.Contains(line, "while fighting"):
			return "combat"
		case strings.Contains(line, "too relaxed to do that") ||
			strings.Contains(line, "get on your feet") ||
			strings.Contains(line, "in your dreams, or what?"):
			return "posture"
		case strings.Contains(line, "blocks your way") ||
			strings.Contains(line, "bars your way") ||
			strings.Contains(line, "prevents you from going"):
			return "blocked"
		}
	}
	return ""
}

func hasEatBreadReceipt(eatText string) bool {
	for _, rawLine := range splitCleanLines(eatText) {
		if strings.TrimSpace(rawLine) == eatBreadReceiptLine {
			return true
		}
	}
	return false
}

func parseEquipmentSnapshot(text string) (equipmentSnapshot, bool) {
	lines := splitCleanLines(text)
	headerIdx := -1
	for i, rawLine := range lines {
		if strings.EqualFold(strings.TrimSpace(rawLine), "You are using:") {
			headerIdx = i
			break
		}
	}
	if headerIdx < 0 {
		return equipmentSnapshot{}, false
	}

	var items []string
	sawNothing := false
	for _, rawLine := range lines[headerIdx+1:] {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" {
			if len(items) > 0 || sawNothing {
				break
			}
			continue
		}
		if strings.EqualFold(trimmed, "Nothing.") {
			if len(items) > 0 {
				return equipmentSnapshot{}, false
			}
			sawNothing = true
			break
		}
		if strings.HasPrefix(trimmed, "<") {
			closeIdx := strings.IndexByte(trimmed, '>')
			if closeIdx > 1 {
				itemPart := strings.TrimSpace(trimmed[closeIdx+1:])
				if itemPart != "" {
					slotPart := strings.Join(strings.Fields(trimmed[:closeIdx+1]), " ")
					normItem := strings.Join(strings.Fields(itemPart), " ")
					items = append(items, slotPart+" "+normItem)
					continue
				}
			}
		}
		if len(items) > 0 {
			break
		}
		return equipmentSnapshot{}, false
	}

	if !sawNothing && len(items) == 0 {
		return equipmentSnapshot{}, false
	}

	sum := sha256.Sum256([]byte(strings.Join(items, "\n")))
	return equipmentSnapshot{
		Count:  len(items),
		Digest: "sha256:" + hex.EncodeToString(sum[:]),
	}, true
}
