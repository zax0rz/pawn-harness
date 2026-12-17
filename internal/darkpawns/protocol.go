package darkpawns

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zax0rz/pawn-harness/internal/harness"
)

const (
	breadItemExact   = "a loaf of bread"
	breadReceiptLine = "You now have a loaf of bread."
)

var (
	ansiCSIRegex    = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	shopRowRegex    = regexp.MustCompile(`^\s*([0-9]+)\)\s+(\S+)\s+(.+?)\s+([0-9]+)\s*$`)
	numberedRowRe   = regexp.MustCompile(`^\s*[0-9]+\)`)
	breadWordRegex  = regexp.MustCompile(`\bbread\b`)
	errProtocolData = errors.New("protocol error")
)

type toolCaller interface {
	CallTool(ctx context.Context, name string, args map[string]any) (*mcp.CallToolResult, error)
	Close() error
}

type mcpToolCaller struct {
	session *mcp.ClientSession
}

func (c *mcpToolCaller) CallTool(ctx context.Context, name string, args map[string]any) (*mcp.CallToolResult, error) {
	return c.session.CallTool(ctx, &mcp.CallToolParams{
		Name:      name,
		Arguments: args,
	})
}

func (c *mcpToolCaller) Close() error {
	return c.session.Close()
}

type statusSlot struct {
	Present     bool
	Known       bool
	Fresh       bool
	Seq         uint64
	Gold        int
	GoldPresent bool
}

type roomSlot struct {
	Present    bool
	Known      bool
	Fresh      bool
	Seq        uint64
	Num        int
	NumPresent bool
}

type inventorySlot struct {
	contents   [32]byte
	Present    bool
	Known      bool
	Fresh      bool
	Seq        uint64
	BreadCount int
	Valid      bool
}

type gameState struct {
	Connected   bool
	GMCPEnabled bool
	Status      statusSlot
	Room        roomSlot
	Inventory   inventorySlot
}

type toolPayload struct {
	SessionID      string
	Seq            uint64
	Text           string
	PromptReceived bool
	State          gameState
}

func parseToolPayload(res *mcp.CallToolResult) (toolPayload, error) {
	if res == nil || res.IsError {
		return toolPayload{}, errProtocolData
	}
	root, ok := res.StructuredContent.(map[string]any)
	if !ok || root == nil {
		return toolPayload{}, errProtocolData
	}

	sessionID, ok := asString(root, "session_id")
	if !ok || sessionID != SessionID {
		return toolPayload{}, errProtocolData
	}
	seqVal, exists := root["seq"]
	if !exists {
		return toolPayload{}, errProtocolData
	}
	seq, ok := parseUint64(seqVal)
	if !ok {
		return toolPayload{}, errProtocolData
	}

	text := ""
	if rawText, exists := root["text"]; exists && rawText != nil {
		s, ok := rawText.(string)
		if !ok {
			return toolPayload{}, errProtocolData
		}
		text = s
	}

	promptReceived, ok := asBool(root, "prompt_received")
	if !ok {
		return toolPayload{}, errProtocolData
	}

	stateObj, ok := asMap(root, "state")
	if !ok {
		return toolPayload{}, errProtocolData
	}
	connected, ok := asBool(stateObj, "connected")
	if !ok {
		return toolPayload{}, errProtocolData
	}
	gmcpEnabled, ok := asBool(stateObj, "gmcp_enabled")
	if !ok {
		return toolPayload{}, errProtocolData
	}

	status, err := parseStatusSlot(stateObj)
	if err != nil {
		return toolPayload{}, err
	}
	room, err := parseRoomSlot(stateObj)
	if err != nil {
		return toolPayload{}, err
	}
	inv, err := parseInventorySlot(stateObj)
	if err != nil {
		return toolPayload{}, err
	}

	return toolPayload{
		SessionID:      sessionID,
		Seq:            seq,
		Text:           text,
		PromptReceived: promptReceived,
		State: gameState{
			Connected:   connected,
			GMCPEnabled: gmcpEnabled,
			Status:      status,
			Room:        room,
			Inventory:   inv,
		},
	}, nil
}

func parseSlotHeader(parent map[string]any, key string) (map[string]any, bool, bool, uint64, bool, error) {
	raw, exists := parent[key]
	if !exists || raw == nil {
		return nil, false, false, 0, false, nil
	}
	slot, ok := raw.(map[string]any)
	if !ok {
		return nil, false, false, 0, false, errProtocolData
	}
	known, ok := asBool(slot, "known")
	if !ok {
		return nil, false, false, 0, false, errProtocolData
	}
	fresh, ok := asBool(slot, "fresh")
	if !ok {
		return nil, false, false, 0, false, errProtocolData
	}
	var seq uint64
	if seqRaw, hasSeq := slot["seq"]; hasSeq && seqRaw != nil {
		parsedSeq, ok := parseUint64(seqRaw)
		if !ok {
			return nil, false, false, 0, false, errProtocolData
		}
		seq = parsedSeq
	} else if known {
		return nil, false, false, 0, false, errProtocolData
	}
	return slot, known, fresh, seq, true, nil
}

func parseStatusSlot(state map[string]any) (statusSlot, error) {
	slot, known, fresh, seq, present, err := parseSlotHeader(state, "status")
	if err != nil || !present {
		return statusSlot{}, err
	}
	out := statusSlot{
		Present: true,
		Known:   known,
		Fresh:   fresh,
		Seq:     seq,
	}
	if !known {
		return out, nil
	}
	valRaw, exists := slot["value"]
	if !exists || valRaw == nil {
		return out, nil
	}
	val, ok := valRaw.(map[string]any)
	if !ok {
		return statusSlot{}, errProtocolData
	}
	if nameRaw, hasName := val["name"]; hasName && nameRaw != nil {
		if _, ok := nameRaw.(string); !ok {
			return statusSlot{}, errProtocolData
		}
	}
	if goldRaw, hasGold := val["gold"]; hasGold && goldRaw != nil {
		gold, ok := parseNonNegInt(goldRaw)
		if !ok {
			return statusSlot{}, errProtocolData
		}
		out.Gold = gold
		out.GoldPresent = true
	}
	return out, nil
}

func parseRoomSlot(state map[string]any) (roomSlot, error) {
	slot, known, fresh, seq, present, err := parseSlotHeader(state, "room")
	if err != nil || !present {
		return roomSlot{}, err
	}
	out := roomSlot{
		Present: true,
		Known:   known,
		Fresh:   fresh,
		Seq:     seq,
	}
	if !known {
		return out, nil
	}
	valRaw, exists := slot["value"]
	if !exists || valRaw == nil {
		return out, nil
	}
	val, ok := valRaw.(map[string]any)
	if !ok {
		return roomSlot{}, errProtocolData
	}
	if nameRaw, hasName := val["name"]; hasName && nameRaw != nil {
		if _, ok := nameRaw.(string); !ok {
			return roomSlot{}, errProtocolData
		}
	}
	if numRaw, hasNum := val["num"]; hasNum && numRaw != nil {
		num, ok := parseNonNegInt(numRaw)
		if !ok {
			return roomSlot{}, errProtocolData
		}
		out.Num = num
		out.NumPresent = true
	}
	return out, nil
}

func parseInventorySlot(state map[string]any) (inventorySlot, error) {
	slot, known, fresh, seq, present, err := parseSlotHeader(state, "inventory")
	if err != nil || !present {
		return inventorySlot{}, err
	}
	out := inventorySlot{
		Present: true,
		Known:   known,
		Fresh:   fresh,
		Seq:     seq,
	}
	if !known {
		return out, nil
	}
	valRaw, exists := slot["value"]
	if !exists || valRaw == nil {
		return out, nil
	}
	items, ok := valRaw.([]any)
	if !ok {
		return inventorySlot{}, errProtocolData
	}
	breadCount := 0
	var inventory []string
	for _, rawItem := range items {
		itemMap, ok := rawItem.(map[string]any)
		if !ok {
			return inventorySlot{}, errProtocolData
		}
		name, ok := asString(itemMap, "name")
		if !ok {
			return inventorySlot{}, errProtocolData
		}
		if vnumRaw, hasVnum := itemMap["vnum"]; hasVnum && vnumRaw != nil {
			if _, ok := parseNonNegInt(vnumRaw); !ok {
				return inventorySlot{}, errProtocolData
			}
		}
		entry, err := json.Marshal([]any{name, itemMap["vnum"]})
		if err != nil {
			return inventorySlot{}, errProtocolData
		}
		inventory = append(inventory, string(entry))
		if normalizeItemName(name) == breadItemExact {
			breadCount++
		}
	}
	slices.Sort(inventory)
	out.contents = sha256.Sum256([]byte(strings.Join(inventory, "\n")))
	out.BreadCount = breadCount
	out.Valid = true
	return out, nil
}

func asMap(m map[string]any, key string) (map[string]any, bool) {
	v, ok := m[key]
	if !ok || v == nil {
		return nil, false
	}
	out, ok := v.(map[string]any)
	return out, ok
}

func asString(m map[string]any, key string) (string, bool) {
	v, ok := m[key]
	if !ok || v == nil {
		return "", false
	}
	out, ok := v.(string)
	return out, ok
}

func asBool(m map[string]any, key string) (bool, bool) {
	v, ok := m[key]
	if !ok || v == nil {
		return false, false
	}
	out, ok := v.(bool)
	return out, ok
}

func parseUint64(v any) (uint64, bool) {
	switch n := v.(type) {
	case json.Number:
		s := n.String()
		if !isUnsignedDecimal(s) {
			return 0, false
		}
		parsed, err := strconv.ParseUint(s, 10, 64)
		return parsed, err == nil
	case uint64:
		return n, true
	case uint:
		return uint64(n), true
	case uint32:
		return uint64(n), true
	case int:
		if n < 0 {
			return 0, false
		}
		return uint64(n), true
	case int64:
		if n < 0 {
			return 0, false
		}
		return uint64(n), true
	case int32:
		if n < 0 {
			return 0, false
		}
		return uint64(n), true
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || math.Trunc(n) != n || n > (1<<53) {
			return 0, false
		}
		return uint64(n), true
	default:
		return 0, false
	}
}

func parseNonNegInt(v any) (int, bool) {
	u, ok := parseUint64(v)
	if !ok || u > uint64(math.MaxInt) {
		return 0, false
	}
	return int(u), true
}

func isUnsignedDecimal(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func stripANSI(s string) string {
	return ansiCSIRegex.ReplaceAllString(s, "")
}

func normalizeItemName(name string) string {
	return strings.ToLower(strings.Join(strings.Fields(stripANSI(name)), " "))
}

// parseBreadPrice strictly parses the current shop list for an exact, unambiguous
// "A loaf of bread" row (e.g. "  2)  Unlimited   A loaf of bread                                       3").
func parseBreadPrice(listText string) (int, string) {
	clean := stripANSI(listText)
	clean = strings.ReplaceAll(clean, "\r\n", "\n")
	clean = strings.ReplaceAll(clean, "\r", "\n")

	var prices []int
	ambiguousOtherBread := false

	for _, line := range strings.Split(clean, "\n") {
		if line == "" {
			continue
		}
		m := shopRowRegex.FindStringSubmatch(line)
		if m == nil {
			lower := strings.ToLower(line)
			if numberedRowRe.MatchString(line) && breadWordRegex.MatchString(lower) {
				return 0, ReasonShopListMalformed
			}
			continue
		}

		avail := m[2]
		itemNorm := normalizeItemName(m[3])
		priceStr := m[4]

		if itemNorm == breadItemExact {
			if !strings.EqualFold(avail, "Unlimited") {
				qty, err := strconv.Atoi(avail)
				if err != nil || qty <= 0 {
					return 0, ReasonShopListMalformed
				}
			}
			price, err := strconv.Atoi(priceStr)
			if err != nil || price <= 0 {
				return 0, ReasonShopListMalformed
			}
			prices = append(prices, price)
			continue
		}

		if breadWordRegex.MatchString(itemNorm) {
			ambiguousOtherBread = true
		}
	}

	if ambiguousOtherBread || len(prices) > 1 {
		return 0, ReasonShopListAmbiguous
	}
	if len(prices) == 0 {
		return 0, ReasonShopItemNotFound
	}
	return prices[0], ""
}

func hasBreadReceipt(buyText string) bool {
	return strings.Contains(stripANSI(buyText), breadReceiptLine)
}

func sanitizeModelRaw(raw string) string {
	if raw == "" {
		return ""
	}
	s := stripANSI(raw)
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")

	var b strings.Builder
	b.Grow(min(len(s), harness.ModelMaxRawOutputBytes))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			i++
			continue
		}
		i += size
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || !unicode.IsPrint(r)) {
			continue
		}
		if b.Len()+utf8.RuneLen(r) > harness.ModelMaxRawOutputBytes {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

func isLoggedIn(p toolPayload) bool {
	return p.State.Status.Known || p.State.Room.Known || p.State.Inventory.Known
}
