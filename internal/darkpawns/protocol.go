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
	maxRoomNameBytes = 80
)

var (
	ansiCSIRegex    = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	shopRowRegex    = regexp.MustCompile(`^\s*([0-9]+)\)\s+(\S+)\s+(.+?)\s+([0-9]+)\s*$`)
	numberedRowRe   = regexp.MustCompile(`^\s*[0-9]+\)`)
	breadWordRegex  = regexp.MustCompile(`\bbread\b`)
	autoExitLineRe  = regexp.MustCompile(`(?i)^\s*\[?\s*exits:\s*([^\]]*?)\s*\]?\s*$`)
	errProtocolData = errors.New("protocol error")
	canonicalOrder  = []string{"north", "east", "south", "west", "up", "down"}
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
	Level       int // 0 when the game did not report one
	// Name is the raw Char.Status "name" as reported. Only identity checks read
	// it; it is never copied into observations, events or errors.
	Name        string
	NamePresent bool
}

type roomSlot struct {
	Present      bool
	Known        bool
	Fresh        bool
	Seq          uint64
	Num          int
	NumPresent   bool
	Name         string
	NamePresent  bool
	Exits        []string
	ExitsPresent bool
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

// PhysicalState holds verified, fresh character vitals from GMCP Char.Vitals
// and an optional canonical position from GMCP Char.Progression.
type PhysicalState struct {
	HP       int    `json:"hp"`
	MaxHP    int    `json:"maxhp"`
	MP       int    `json:"mp"`
	MaxMP    int    `json:"maxmp"`
	MV       int    `json:"mv"`
	MaxMV    int    `json:"maxmv"`
	Position string `json:"position,omitempty"`
}

type gameState struct {
	Connected   bool
	GMCPEnabled bool
	Status      statusSlot
	Room        roomSlot
	Inventory   inventorySlot
	Physical    *PhysicalState
	Fighting    bool
	Others      othersSlot
}

// othersSlot is who the game showed in a room besides the scenery.
type othersSlot struct {
	Known bool // known and fresh
	Num   int
	Names []string
}

type helpEvent struct {
	Seq       uint64
	Topic     string
	Text      string
	More      bool
	Malformed bool
}

type toolPayload struct {
	SessionID      string
	Seq            uint64
	Text           string
	PromptReceived bool
	State          gameState
	HelpEvents     []helpEvent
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
	physical := parsePhysicalState(stateObj)
	helpEvents, err := parseHelpEvents(root)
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
			Physical:    physical,
			Fighting:    parseFighting(stateObj),
			Others:      parseOthers(stateObj),
		},
		HelpEvents: helpEvents,
	}, nil
}

// parseHelpEvents extracts GMCP Help.Topic events from the optional "events"
// array on dp-play-mcp command/observe responses (pkg/mudclient Event.Help).
// Non-Help events and spoofed "help" fields on non-GMCP/other packages are
// ignored. Malformed Help.Topic events are preserved with Malformed=true so
// ReadHelp fails closed on fresh bad replies without disrupting other commands.
func parseHelpEvents(root map[string]any) ([]helpEvent, error) {
	rawEvents, exists := root["events"]
	if !exists || rawEvents == nil {
		return nil, nil
	}
	items, ok := rawEvents.([]any)
	if !ok {
		return nil, errProtocolData
	}
	var out []helpEvent
	for _, rawEv := range items {
		evMap, ok := rawEv.(map[string]any)
		if !ok || evMap == nil {
			return nil, errProtocolData
		}
		var seq uint64
		if rawSeq, hasSeq := evMap["seq"]; hasSeq && rawSeq != nil {
			parsedSeq, ok := parseUint64(rawSeq)
			if !ok {
				return nil, errProtocolData
			}
			seq = parsedSeq
		}
		kind := ""
		if rawKind, hasKind := evMap["kind"]; hasKind && rawKind != nil {
			s, ok := rawKind.(string)
			if !ok {
				return nil, errProtocolData
			}
			kind = s
		}
		pkg := ""
		if rawPkg, hasPkg := evMap["package"]; hasPkg && rawPkg != nil {
			s, ok := rawPkg.(string)
			if !ok {
				return nil, errProtocolData
			}
			pkg = s
		}
		if kind != "gmcp" || pkg != "Help.Topic" {
			continue
		}
		helpObj, ok := asMap(evMap, "help")
		if !ok {
			out = append(out, helpEvent{Seq: seq, Malformed: true})
			continue
		}
		topic, topicOK := asString(helpObj, "topic")
		text, textOK := asString(helpObj, "text")
		more, moreOK := asBool(helpObj, "more")
		if !topicOK || !textOK || !moreOK {
			out = append(out, helpEvent{Seq: seq, Malformed: true})
			continue
		}
		out = append(out, helpEvent{
			Seq:   seq,
			Topic: topic,
			Text:  text,
			More:  more,
		})
	}
	return out, nil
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
		name, ok := nameRaw.(string)
		if !ok {
			return statusSlot{}, errProtocolData
		}
		out.Name = name
		out.NamePresent = true
	}
	if goldRaw, hasGold := val["gold"]; hasGold && goldRaw != nil {
		gold, ok := parseNonNegInt(goldRaw)
		if !ok {
			return statusSlot{}, errProtocolData
		}
		out.Gold = gold
		out.GoldPresent = true
	}
	if levelRaw, hasLevel := val["level"]; hasLevel && levelRaw != nil {
		level, ok := parseNonNegInt(levelRaw)
		if !ok {
			return statusSlot{}, errProtocolData
		}
		out.Level = level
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
		nameStr, ok := nameRaw.(string)
		if !ok {
			return roomSlot{}, errProtocolData
		}
		if sanitized := sanitizeRoomName(nameStr); sanitized != "" {
			out.Name = sanitized
			out.NamePresent = true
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
	if exitsRaw, hasExits := val["exits"]; hasExits && exitsRaw != nil {
		// Extract ONLY canonical direction names; never read or retain destination room IDs.
		exits, ok := parseGMCPExits(exitsRaw)
		if !ok {
			return roomSlot{}, errProtocolData
		}
		out.Exits = exits
		out.ExitsPresent = true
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

// parsePhysicalState parses optional GMCP state.vitals and state.progression
// tracked slots. Missing, unknown, stale, or malformed optional slots are
// omitted safely without failing payload parsing. Vitals are only populated
// when known, fresh, and all six integer fields are explicitly present.
func parsePhysicalState(state map[string]any) *PhysicalState {
	slot, known, fresh, _, present, err := parseSlotHeader(state, "vitals")
	if err != nil || !present || !known || !fresh {
		return nil
	}
	valRaw, exists := slot["value"]
	if !exists || valRaw == nil {
		return nil
	}
	val, ok := valRaw.(map[string]any)
	if !ok {
		return nil
	}
	hp, ok := parseRequiredInt(val, "hp")
	if !ok {
		return nil
	}
	maxHP, ok := parseRequiredNonNegInt(val, "maxhp")
	if !ok {
		return nil
	}
	mp, ok := parseRequiredInt(val, "mp")
	if !ok {
		return nil
	}
	maxMP, ok := parseRequiredNonNegInt(val, "maxmp")
	if !ok {
		return nil
	}
	mv, ok := parseRequiredInt(val, "mv")
	if !ok {
		return nil
	}
	maxMV, ok := parseRequiredNonNegInt(val, "maxmv")
	if !ok {
		return nil
	}
	return &PhysicalState{
		HP:       hp,
		MaxHP:    maxHP,
		MP:       mp,
		MaxMP:    maxMP,
		MV:       mv,
		MaxMV:    maxMV,
		Position: parseProgressionPosition(state),
	}
}

// freshValue returns the value of an optional slot, or nil when the slot is
// missing, unknown, stale or malformed.
func freshValue(state map[string]any, key string) map[string]any {
	slot, known, fresh, _, present, err := parseSlotHeader(state, key)
	if err != nil || !present || !known || !fresh {
		return nil
	}
	val, _ := slot["value"].(map[string]any)
	return val
}

func parseFighting(state map[string]any) bool {
	fighting, _ := asBool(freshValue(state, "combat"), "fighting")
	return fighting
}

// parseOthers reads Room.Entities. One malformed name makes the whole list
// unknown, so a creature is never silently left out.
func parseOthers(state map[string]any) othersSlot {
	val := freshValue(state, "entities")
	num, ok := parseRequiredNonNegInt(val, "num")
	if !ok {
		return othersSlot{}
	}
	out := othersSlot{Known: true, Num: num, Names: []string{}}
	for _, key := range []string{"players", "mobs"} {
		raw, exists := val[key]
		if !exists || raw == nil {
			continue
		}
		items, ok := raw.([]any)
		if !ok {
			return othersSlot{}
		}
		for _, item := range items {
			m, _ := item.(map[string]any)
			name, ok := asString(m, "name")
			if name = sanitizeRoomName(name); !ok || name == "" {
				return othersSlot{}
			}
			out.Names = append(out.Names, name)
		}
	}
	return out
}

func parseProgressionPosition(state map[string]any) string {
	slot, known, fresh, _, present, err := parseSlotHeader(state, "progression")
	if err != nil || !present || !known || !fresh {
		return ""
	}
	valRaw, exists := slot["value"]
	if !exists || valRaw == nil {
		return ""
	}
	val, ok := valRaw.(map[string]any)
	if !ok {
		return ""
	}
	posRaw, exists := val["position"]
	if !exists || posRaw == nil {
		return ""
	}
	posStr, ok := posRaw.(string)
	if !ok {
		return ""
	}
	pos, ok := canonicalPosition(posStr)
	if !ok {
		return ""
	}
	return pos
}

func canonicalPosition(raw string) (string, bool) {
	if hasControlChars(raw) {
		return "", false
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "dead":
		return "dead", true
	case "mortally wounded", "mortally_wounded":
		return "mortally wounded", true
	case "incapacitated":
		return "incapacitated", true
	case "stunned":
		return "stunned", true
	case "sleeping":
		return "sleeping", true
	case "resting":
		return "resting", true
	case "sitting":
		return "sitting", true
	case "fighting":
		return "fighting", true
	case "standing":
		return "standing", true
	default:
		return "", false
	}
}

func parseRequiredInt(m map[string]any, key string) (int, bool) {
	v, exists := m[key]
	if !exists || v == nil {
		return 0, false
	}
	return parseInt(v)
}

func parseRequiredNonNegInt(m map[string]any, key string) (int, bool) {
	v, exists := m[key]
	if !exists || v == nil {
		return 0, false
	}
	return parseNonNegInt(v)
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

func parseInt(v any) (int, bool) {
	switch n := v.(type) {
	case json.Number:
		s := n.String()
		if !isSignedDecimal(s) {
			return 0, false
		}
		parsed, err := strconv.ParseInt(s, 10, strconv.IntSize)
		return int(parsed), err == nil
	case int:
		return n, true
	case int64:
		if n < math.MinInt || n > math.MaxInt {
			return 0, false
		}
		return int(n), true
	case int32:
		return int(n), true
	case uint64:
		if n > uint64(math.MaxInt) {
			return 0, false
		}
		return int(n), true
	case uint:
		if uint64(n) > uint64(math.MaxInt) {
			return 0, false
		}
		return int(n), true
	case uint32:
		if uint64(n) > uint64(math.MaxInt) {
			return 0, false
		}
		return int(n), true
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || math.Trunc(n) != n || n < -(1<<53) || n > (1<<53) {
			return 0, false
		}
		return int(n), true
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

func isSignedDecimal(s string) bool {
	if strings.HasPrefix(s, "-") {
		s = s[1:]
	}
	return isUnsignedDecimal(s)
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

// sanitizeRoomName strips ANSI, control characters, delimiter characters (< >),
// collapses whitespace, and bounds the room title to maxRoomNameBytes UTF-8 bytes.
func sanitizeRoomName(raw string) string {
	s := stripANSI(raw)
	var b strings.Builder
	b.Grow(min(len(s), maxRoomNameBytes))
	for _, r := range s {
		if r == '\r' || r == '\n' || r == '\t' {
			b.WriteByte(' ')
			continue
		}
		if r == '<' || r == '>' {
			continue
		}
		if unicode.IsControl(r) || !unicode.IsPrint(r) {
			continue
		}
		b.WriteRune(r)
	}
	collapsed := strings.Join(strings.Fields(b.String()), " ")
	if len(collapsed) <= maxRoomNameBytes {
		return collapsed
	}
	cut := maxRoomNameBytes
	for cut > 0 && !utf8.RuneStart(collapsed[cut]) {
		cut--
	}
	return strings.TrimSpace(collapsed[:cut])
}

func orderCanonicalDirections(seen map[string]bool) []string {
	out := make([]string, 0, len(seen))
	for _, dir := range canonicalOrder {
		if seen[dir] {
			out = append(out, dir)
		}
	}
	return out
}

func parseGMCPExits(raw any) ([]string, bool) {
	seen := make(map[string]bool, len(canonicalOrder))
	switch v := raw.(type) {
	case map[string]any:
		for k := range v {
			if dir, ok := canonicalDirection(strings.ToLower(strings.TrimSpace(k))); ok {
				seen[dir] = true
			}
		}
		return orderCanonicalDirections(seen), true
	case []any:
		for _, elem := range v {
			s, ok := elem.(string)
			if !ok {
				return nil, false
			}
			if dir, ok := canonicalDirection(strings.ToLower(strings.TrimSpace(s))); ok {
				seen[dir] = true
			}
		}
		return orderCanonicalDirections(seen), true
	default:
		return nil, false
	}
}

func parseVisibleExits(p toolPayload) ([]string, bool) {
	if p.State.Room.ExitsPresent && len(p.State.Room.Exits) > 0 {
		return slices.Clone(p.State.Room.Exits), true
	}
	if exits, ok := parseExitsFromText(p.Text); ok {
		return exits, true
	}
	if p.State.Room.ExitsPresent {
		return []string{}, true
	}
	return nil, false
}

// parseExitsFromText extracts visible exit directions (never destination descriptions
// or IDs) from standard CircleMUD/Dark Pawns "[ Exits: ... ]" or "Obvious exits:" lines.
func parseExitsFromText(text string) ([]string, bool) {
	lines := splitCleanLines(text)

	// Prefer the last autoexit line if present.
	for i := len(lines) - 1; i >= 0; i-- {
		m := autoExitLineRe.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		inner := strings.TrimSpace(m[1])
		lowerInner := strings.ToLower(strings.TrimRight(inner, "!."))
		if lowerInner == "none" {
			return []string{}, true
		}
		seen := make(map[string]bool, len(canonicalOrder))
		valid := true
		fields := strings.FieldsFunc(inner, func(r rune) bool {
			return unicode.IsSpace(r) || r == ',' || r == ';'
		})
		for _, tok := range fields {
			tok = strings.TrimRight(tok, ".,!")
			if tok == "" {
				continue
			}
			// Parenthesized directions indicate closed doors in some MUDs; skip them.
			if (strings.HasPrefix(tok, "(") && strings.HasSuffix(tok, ")")) ||
				(strings.HasPrefix(tok, "[") && strings.HasSuffix(tok, "]")) {
				continue
			}
			dir, ok := canonicalDirection(strings.ToLower(tok))
			if !ok {
				valid = false
				break
			}
			seen[dir] = true
		}
		if valid {
			return orderCanonicalDirections(seen), true
		}
	}

	// Fallback: last "Obvious exits:" multi-line block (e.g. from "exits" command).
	headerIdx := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.EqualFold(strings.TrimSpace(lines[i]), "Obvious exits:") {
			headerIdx = i
			break
		}
	}
	if headerIdx < 0 {
		return nil, false
	}
	seen := make(map[string]bool, len(canonicalOrder))
	sawNone := false
	for _, rawLine := range lines[headerIdx+1:] {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" {
			if len(seen) > 0 || sawNone {
				break
			}
			continue
		}
		if strings.EqualFold(strings.TrimRight(trimmed, "!."), "none") {
			if len(seen) > 0 {
				return nil, false
			}
			sawNone = true
			break
		}
		left, _, hasDash := strings.Cut(trimmed, "-")
		if !hasDash {
			if len(seen) > 0 {
				break
			}
			return nil, false
		}
		dir, ok := canonicalDirection(strings.ToLower(strings.TrimSpace(left)))
		if !ok {
			if len(seen) > 0 {
				break
			}
			return nil, false
		}
		seen[dir] = true
	}
	if !sawNone && len(seen) == 0 {
		return nil, false
	}
	return orderCanonicalDirections(seen), true
}
