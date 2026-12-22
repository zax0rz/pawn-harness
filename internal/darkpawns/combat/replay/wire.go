package replay

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// WireEventKind matches pkg/mudclient.EventKind.
type WireEventKind string

const (
	WireEventText       WireEventKind = "text"
	WireEventPrompt     WireEventKind = "prompt"
	WireEventGMCP       WireEventKind = "gmcp"
	WireEventChannel    WireEventKind = "channel"
	WireEventDisconnect WireEventKind = "disconnect"
)

// WireTracked mirrors pkg/mudclient.Tracked[T] while preserving the distinction
// between:
//   - Known == false (unknown bucket; value must be absent),
//   - Known == true with Value != nil (observed value, including observed-empty
//     slices [] and maps {}), and
//   - Known == true with Value == nil (malformed/missing value; never invented).
type WireTracked[T any] struct {
	Known bool   `json:"known"`
	Fresh bool   `json:"fresh"`
	Seq   uint64 `json:"seq,omitempty"`
	Value *T     `json:"value,omitempty"`
}

// MarshalJSON mirrors pkg/mudclient.Tracked[T].MarshalJSON: unknown or nil
// values omit "value"; known values (including observed-empty slices/maps)
// preserve "value".
func (t WireTracked[T]) MarshalJSON() ([]byte, error) {
	if !t.Known || t.Value == nil {
		return json.Marshal(struct {
			Known bool   `json:"known"`
			Fresh bool   `json:"fresh"`
			Seq   uint64 `json:"seq,omitempty"`
		}{
			Known: t.Known,
			Fresh: t.Fresh,
			Seq:   t.Seq,
		})
	}
	return json.Marshal(struct {
		Known bool   `json:"known"`
		Fresh bool   `json:"fresh"`
		Seq   uint64 `json:"seq,omitempty"`
		Value *T     `json:"value"`
	}{
		Known: t.Known,
		Fresh: t.Fresh,
		Seq:   t.Seq,
		Value: t.Value,
	})
}

// UnmarshalJSON strictly decodes a Tracked[T] slot without inventing missing
// values or silently turning null into an empty value.
func (t *WireTracked[T]) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := decodeStrictObject(data, &raw); err != nil {
		return err
	}
	known, ok := parseRequiredBoolField(raw, "known")
	if !ok {
		return errors.New("tracked slot missing required boolean field \"known\"")
	}
	fresh, ok := parseRequiredBoolField(raw, "fresh")
	if !ok {
		return errors.New("tracked slot missing required boolean field \"fresh\"")
	}
	var seq uint64
	if rawSeq, exists := raw["seq"]; exists && !isJSONNull(rawSeq) {
		parsed, err := parseStrictUint64(rawSeq)
		if err != nil {
			return fmt.Errorf("tracked slot invalid \"seq\": %w", err)
		}
		seq = parsed
	}
	out := WireTracked[T]{
		Known: known,
		Fresh: fresh,
		Seq:   seq,
	}
	if rawVal, exists := raw["value"]; exists && !isJSONNull(rawVal) {
		var val T
		if err := json.Unmarshal(rawVal, &val); err != nil {
			return fmt.Errorf("tracked slot invalid \"value\": %w", err)
		}
		out.Value = &val
	}
	*t = out
	return nil
}

// WireVitals mirrors pkg/mudclient.Vitals (GMCP Char.Vitals).
// Custom UnmarshalJSON requires all six integer fields to be present so
// partial payloads cannot silently zero-fill missing fields.
type WireVitals struct {
	HP    int `json:"hp"`
	MaxHP int `json:"maxhp"`
	MP    int `json:"mp"`
	MaxMP int `json:"maxmp"`
	MV    int `json:"mv"`
	MaxMV int `json:"maxmv"`
}

// UnmarshalJSON requires all six vitals integer fields to be explicitly present.
func (v *WireVitals) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := decodeStrictObject(data, &raw); err != nil {
		return err
	}
	hp, err := parseRequiredIntField(raw, "hp")
	if err != nil {
		return err
	}
	maxHP, err := parseRequiredIntField(raw, "maxhp")
	if err != nil {
		return err
	}
	mp, err := parseRequiredIntField(raw, "mp")
	if err != nil {
		return err
	}
	maxMP, err := parseRequiredIntField(raw, "maxmp")
	if err != nil {
		return err
	}
	mv, err := parseRequiredIntField(raw, "mv")
	if err != nil {
		return err
	}
	maxMV, err := parseRequiredIntField(raw, "maxmv")
	if err != nil {
		return err
	}
	*v = WireVitals{HP: hp, MaxHP: maxHP, MP: mp, MaxMP: maxMP, MV: mv, MaxMV: maxMV}
	return nil
}

// WireStatus mirrors pkg/mudclient.Status (GMCP Char.Status).
type WireStatus struct {
	Name  string `json:"name"`
	Level int    `json:"level"`
	Race  string `json:"race"`
	Class string `json:"class"`
	Gold  int    `json:"gold"`
}

// UnmarshalJSON requires name and level to be explicitly present.
func (s *WireStatus) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := decodeStrictObject(data, &raw); err != nil {
		return err
	}
	name, err := parseRequiredStringField(raw, "name")
	if err != nil {
		return err
	}
	level, err := parseRequiredIntField(raw, "level")
	if err != nil {
		return err
	}
	race, err := parseOptionalStringField(raw, "race")
	if err != nil {
		return err
	}
	class, err := parseOptionalStringField(raw, "class")
	if err != nil {
		return err
	}
	gold, err := parseOptionalIntField(raw, "gold")
	if err != nil {
		return err
	}
	*s = WireStatus{Name: name, Level: level, Race: race, Class: class, Gold: gold}
	return nil
}

// WireProgression mirrors pkg/mudclient.Progression (GMCP Char.Progression).
type WireProgression struct {
	Exp       int    `json:"exp"`
	TNL       int    `json:"tnl"`
	BankGold  int    `json:"bank_gold"`
	Alignment int    `json:"alignment"`
	Position  string `json:"position"`
	Fighting  bool   `json:"fighting"`
}

// UnmarshalJSON requires exp, tnl, position, and fighting to be explicitly present.
func (p *WireProgression) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := decodeStrictObject(data, &raw); err != nil {
		return err
	}
	exp, err := parseRequiredIntField(raw, "exp")
	if err != nil {
		return err
	}
	tnl, err := parseRequiredIntField(raw, "tnl")
	if err != nil {
		return err
	}
	bankGold, err := parseOptionalIntField(raw, "bank_gold")
	if err != nil {
		return err
	}
	alignment, err := parseOptionalIntField(raw, "alignment")
	if err != nil {
		return err
	}
	position, err := parseRequiredStringField(raw, "position")
	if err != nil {
		return err
	}
	fighting, ok := parseRequiredBoolField(raw, "fighting")
	if !ok {
		return errors.New("progression missing required boolean field \"fighting\"")
	}
	*p = WireProgression{
		Exp:       exp,
		TNL:       tnl,
		BankGold:  bankGold,
		Alignment: alignment,
		Position:  position,
		Fighting:  fighting,
	}
	return nil
}

// WireAffects mirrors pkg/mudclient.Affects (GMCP Char.Affects).
type WireAffects struct {
	Affects []string `json:"affects"`
}

// WireCombat mirrors pkg/mudclient.Combat (GMCP Char.Combat).
// HealthBucket is a pointer so wire omission (which Dark Pawns emits both when
// idle and when health_bucket==0 due to omitempty) stays nil rather than being
// fabricated as 0.
type WireCombat struct {
	Fighting     bool   `json:"fighting"`
	Target       string `json:"target,omitempty"`
	Condition    string `json:"condition,omitempty"`
	HealthBucket *int   `json:"health_bucket,omitempty"`
}

// UnmarshalJSON requires fighting to be explicitly present and preserves
// health_bucket omission as nil.
func (c *WireCombat) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := decodeStrictObject(data, &raw); err != nil {
		return err
	}
	fighting, ok := parseRequiredBoolField(raw, "fighting")
	if !ok {
		return errors.New("combat missing required boolean field \"fighting\"")
	}
	target, err := parseOptionalStringField(raw, "target")
	if err != nil {
		return err
	}
	condition, err := parseOptionalStringField(raw, "condition")
	if err != nil {
		return err
	}
	var bucket *int
	if rawBucket, exists := raw["health_bucket"]; exists && !isJSONNull(rawBucket) {
		n, err := parseStrictInt(rawBucket)
		if err != nil {
			return fmt.Errorf("combat invalid \"health_bucket\": %w", err)
		}
		bucket = &n
	}
	*c = WireCombat{
		Fighting:     fighting,
		Target:       target,
		Condition:    condition,
		HealthBucket: bucket,
	}
	return nil
}

// WireItemEntry mirrors pkg/mudclient.ItemEntry (GMCP Char.Items.Inv / Eq).
// VNum is accepted for wire fidelity and stripped at the observation boundary.
type WireItemEntry struct {
	Name string `json:"name"`
	VNum int    `json:"vnum"`
}

// WireRoomInfo mirrors pkg/mudclient.RoomInfo (GMCP Room.Info).
// Num and Exits are accepted for wire fidelity and never copied into
// combat.Observation or replay outputs.
type WireRoomInfo struct {
	Num         int            `json:"num"`
	Name        string         `json:"name"`
	Area        string         `json:"area"`
	Environment string         `json:"environment"`
	Exits       map[string]int `json:"exits"`
}

// UnmarshalJSON requires name to be explicitly present on a known Room.Info.
func (r *WireRoomInfo) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := decodeStrictObject(data, &raw); err != nil {
		return err
	}
	name, err := parseRequiredStringField(raw, "name")
	if err != nil {
		return err
	}
	num, err := parseOptionalIntField(raw, "num")
	if err != nil {
		return err
	}
	area, err := parseOptionalStringField(raw, "area")
	if err != nil {
		return err
	}
	env, err := parseOptionalStringField(raw, "environment")
	if err != nil {
		return err
	}
	var exits map[string]int
	if rawExits, exists := raw["exits"]; exists && !isJSONNull(rawExits) {
		if err := json.Unmarshal(rawExits, &exits); err != nil {
			return fmt.Errorf("room invalid \"exits\": %w", err)
		}
	}
	*r = WireRoomInfo{
		Num:         num,
		Name:        name,
		Area:        area,
		Environment: env,
		Exits:       exits,
	}
	return nil
}

// WireRoomPlayer mirrors pkg/mudclient.RoomPlayer.
type WireRoomPlayer struct {
	Name     string `json:"name"`
	Position string `json:"position"`
	Fighting bool   `json:"fighting"`
}

// WireRoomMob mirrors pkg/mudclient.RoomMob.
type WireRoomMob struct {
	Name     string `json:"name"`
	Target   string `json:"target"`
	Fighting bool   `json:"fighting"`
}

// WireRoomItem mirrors pkg/mudclient.RoomItem.
type WireRoomItem struct {
	Name   string `json:"name"`
	Target string `json:"target"`
}

// WireRoomEntities mirrors pkg/mudclient.RoomEntities (GMCP Room.Entities).
type WireRoomEntities struct {
	Num     int              `json:"num"`
	Players []WireRoomPlayer `json:"players"`
	Mobs    []WireRoomMob    `json:"mobs"`
	Items   []WireRoomItem   `json:"items"`
}

// WireSkillEntry mirrors pkg/mudclient.SkillEntry (one Char.Skills entry).
// Cost is a pointer so wire omission stays nil rather than being fabricated as 0.
type WireSkillEntry struct {
	Name        string `json:"name"`
	Proficiency string `json:"proficiency"`
	Cost        *int   `json:"cost,omitempty"`
	CostUnit    string `json:"cost_unit,omitempty"`
}

// UnmarshalJSON strictly decodes one Char.Skills entry without inventing
// missing fields or zeroing omitted costs.
func (e *WireSkillEntry) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := decodeStrictObject(data, &raw); err != nil {
		return err
	}
	name, err := parseRequiredStringField(raw, "name")
	if err != nil {
		return err
	}
	if strings.TrimSpace(name) == "" {
		return errors.New("skill entry missing non-empty \"name\"")
	}
	prof, err := parseRequiredStringField(raw, "proficiency")
	if err != nil {
		return err
	}
	if strings.TrimSpace(prof) == "" {
		return errors.New("skill entry missing non-empty \"proficiency\"")
	}
	var cost *int
	if rawCost, exists := raw["cost"]; exists && !isJSONNull(rawCost) {
		n, err := parseStrictInt(rawCost)
		if err != nil {
			return fmt.Errorf("skill entry invalid \"cost\": %w", err)
		}
		if n < 0 {
			return errors.New("skill entry invalid \"cost\": must be non-negative")
		}
		cost = &n
	}
	costUnit, err := parseOptionalStringField(raw, "cost_unit")
	if err != nil {
		return err
	}
	*e = WireSkillEntry{
		Name:        name,
		Proficiency: prof,
		Cost:        cost,
		CostUnit:    costUnit,
	}
	return nil
}

// WireSkills mirrors pkg/mudclient.Skills (GMCP Char.Skills).
type WireSkills struct {
	Practices int              `json:"practices"`
	Kind      string           `json:"kind"`
	Skills    []WireSkillEntry `json:"skills"`
}

// UnmarshalJSON requires practices, non-empty kind, and an explicit skills
// array (preserving observed-empty [] as a non-nil empty slice).
func (s *WireSkills) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := decodeStrictObject(data, &raw); err != nil {
		return err
	}
	practices, err := parseRequiredIntField(raw, "practices")
	if err != nil {
		return err
	}
	if practices < 0 {
		return errors.New("skills invalid \"practices\": must be non-negative")
	}
	kind, err := parseRequiredStringField(raw, "kind")
	if err != nil {
		return err
	}
	if strings.TrimSpace(kind) == "" {
		return errors.New("skills missing non-empty \"kind\"")
	}
	rawSkills, exists := raw["skills"]
	if !exists || isJSONNull(rawSkills) {
		return errors.New("skills missing required array field \"skills\"")
	}
	trimmed := bytes.TrimSpace(rawSkills)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return errors.New("skills invalid \"skills\": expected JSON array")
	}
	var entries []WireSkillEntry
	if err := json.Unmarshal(trimmed, &entries); err != nil {
		return fmt.Errorf("skills invalid \"skills\": %w", err)
	}
	if entries == nil {
		entries = []WireSkillEntry{}
	}
	*s = WireSkills{
		Practices: practices,
		Kind:      kind,
		Skills:    entries,
	}
	return nil
}

// WireRoomDoor mirrors pkg/mudclient.RoomDoor (last observed state for one
// direction of a room). Name is empty when the game text named no door.
type WireRoomDoor struct {
	Name  string `json:"name,omitempty"`
	State string `json:"state"`
}

// UnmarshalJSON requires state to be one of open, closed, or locked.
func (d *WireRoomDoor) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := decodeStrictObject(data, &raw); err != nil {
		return err
	}
	name, err := parseOptionalStringField(raw, "name")
	if err != nil {
		return err
	}
	state, err := parseRequiredStringField(raw, "state")
	if err != nil {
		return err
	}
	switch state {
	case "open", "closed", "locked":
	default:
		return errors.New("room door invalid \"state\"")
	}
	*d = WireRoomDoor{
		Name:  name,
		State: state,
	}
	return nil
}

// WireRoomDoors mirrors pkg/mudclient.RoomDoors (GMCP Room.Door state for room
// Num). Num ties the doors to Room.Info.Num and is stripped at the observation
// boundary.
type WireRoomDoors struct {
	Num   int                     `json:"num"`
	Doors map[string]WireRoomDoor `json:"doors"`
}

// UnmarshalJSON requires a positive room num and an explicit doors object
// keyed only by short directions (n, e, s, w, u, d).
func (r *WireRoomDoors) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := decodeStrictObject(data, &raw); err != nil {
		return err
	}
	num, err := parseRequiredIntField(raw, "num")
	if err != nil {
		return err
	}
	if num <= 0 {
		return errors.New("doors invalid \"num\": must be positive")
	}
	rawDoorsVal, exists := raw["doors"]
	if !exists || isJSONNull(rawDoorsVal) {
		return errors.New("doors missing required object field \"doors\"")
	}
	var rawDoors map[string]json.RawMessage
	if err := decodeStrictObject(rawDoorsVal, &rawDoors); err != nil {
		return fmt.Errorf("doors invalid \"doors\": %w", err)
	}
	doors := make(map[string]WireRoomDoor, len(rawDoors))
	for dir, rawDoor := range rawDoors {
		switch dir {
		case "n", "e", "s", "w", "u", "d":
		default:
			return errors.New("doors invalid direction")
		}
		var door WireRoomDoor
		if err := json.Unmarshal(rawDoor, &door); err != nil {
			return fmt.Errorf("doors entry: %w", err)
		}
		doors[dir] = door
	}
	*r = WireRoomDoors{
		Num:   num,
		Doors: doors,
	}
	return nil
}

// WireHelpReply mirrors pkg/mudclient.HelpReply.
type WireHelpReply struct {
	Topic string `json:"topic"`
	Text  string `json:"text"`
	More  bool   `json:"more"`
}

// WireEvent mirrors pkg/mudclient.Event.
type WireEvent struct {
	Seq       uint64         `json:"seq"`
	Timestamp time.Time      `json:"ts"`
	Kind      WireEventKind  `json:"kind"`
	Text      string         `json:"text,omitempty"`
	Package   string         `json:"package,omitempty"`
	Channel   string         `json:"channel,omitempty"`
	Talker    string         `json:"talker,omitempty"`
	Help      *WireHelpReply `json:"help,omitempty"`
}

// WireStateSnapshot mirrors pkg/mudclient.StateSnapshot.
// Group and WorldTime are accepted on JSON decode (ignored) because they are
// outside the combat observation contract.
type WireStateSnapshot struct {
	Connected   bool                                  `json:"connected"`
	GMCPEnabled bool                                  `json:"gmcp_enabled"`
	EOREnabled  bool                                  `json:"eor_enabled"`
	Vitals      WireTracked[WireVitals]               `json:"vitals"`
	Status      WireTracked[WireStatus]               `json:"status"`
	Progression WireTracked[WireProgression]          `json:"progression"`
	Affects     WireTracked[WireAffects]              `json:"affects"`
	Combat      WireTracked[WireCombat]               `json:"combat"`
	Skills      WireTracked[WireSkills]               `json:"skills"`
	Inventory   WireTracked[[]WireItemEntry]          `json:"inventory"`
	Equipment   WireTracked[map[string]WireItemEntry] `json:"equipment"`
	Room        WireTracked[WireRoomInfo]             `json:"room"`
	Doors       WireTracked[WireRoomDoors]            `json:"doors"`
	Entities    WireTracked[WireRoomEntities]         `json:"entities"`
}

// UnmarshalJSON requires connected and gmcp_enabled booleans to be present.
func (s *WireStateSnapshot) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := decodeStrictObject(data, &raw); err != nil {
		return err
	}
	connected, ok := parseRequiredBoolField(raw, "connected")
	if !ok {
		return errors.New("state snapshot missing required boolean field \"connected\"")
	}
	gmcpEnabled, ok := parseRequiredBoolField(raw, "gmcp_enabled")
	if !ok {
		return errors.New("state snapshot missing required boolean field \"gmcp_enabled\"")
	}
	eorEnabled := false
	if rawEOR, exists := raw["eor_enabled"]; exists && !isJSONNull(rawEOR) {
		var b bool
		if err := json.Unmarshal(rawEOR, &b); err != nil {
			return fmt.Errorf("state snapshot invalid \"eor_enabled\": %w", err)
		}
		eorEnabled = b
	}

	out := WireStateSnapshot{
		Connected:   connected,
		GMCPEnabled: gmcpEnabled,
		EOREnabled:  eorEnabled,
	}
	if err := decodeOptionalSlot(raw, "vitals", &out.Vitals); err != nil {
		return err
	}
	if err := decodeOptionalSlot(raw, "status", &out.Status); err != nil {
		return err
	}
	if err := decodeOptionalSlot(raw, "progression", &out.Progression); err != nil {
		return err
	}
	if err := decodeOptionalSlot(raw, "affects", &out.Affects); err != nil {
		return err
	}
	if err := decodeOptionalSlot(raw, "combat", &out.Combat); err != nil {
		return err
	}
	if err := decodeOptionalSlot(raw, "skills", &out.Skills); err != nil {
		return err
	}
	if err := decodeOptionalSlot(raw, "inventory", &out.Inventory); err != nil {
		return err
	}
	if err := decodeOptionalSlot(raw, "equipment", &out.Equipment); err != nil {
		return err
	}
	if err := decodeOptionalSlot(raw, "room", &out.Room); err != nil {
		return err
	}
	if err := decodeOptionalSlot(raw, "doors", &out.Doors); err != nil {
		return err
	}
	if err := decodeOptionalSlot(raw, "entities", &out.Entities); err != nil {
		return err
	}
	*s = out
	return nil
}

// WireSnapshot is the unified player-visible envelope produced by dp-play-mcp's
// connect/observe/wait (ObserveResult), send_command (CommandResult), and
// recorder JSONL rows (TrajectoryRecord, where state_after maps to State).
type WireSnapshot struct {
	SessionID      string            `json:"session_id"`
	Action         string            `json:"action,omitempty"`
	Command        string            `json:"command,omitempty"`
	Seq            uint64            `json:"seq"`
	Text           string            `json:"text"`
	State          WireStateSnapshot `json:"state"`
	Events         []WireEvent       `json:"events"`
	PromptReceived bool              `json:"prompt_received"`
}

// DecodeWireSnapshot strictly decodes one dp-play-mcp ObserveResult,
// CommandResult, or TrajectoryRecord JSON object. Missing required fields
// (seq, prompt_received, state or state_after) fail closed with an error.
func DecodeWireSnapshot(data []byte) (WireSnapshot, error) {
	var raw map[string]json.RawMessage
	if err := decodeStrictObject(data, &raw); err != nil {
		return WireSnapshot{}, err
	}
	sessionID, err := parseOptionalStringField(raw, "session_id")
	if err != nil {
		return WireSnapshot{}, err
	}
	action, err := parseOptionalStringField(raw, "action")
	if err != nil {
		return WireSnapshot{}, err
	}
	command, err := parseOptionalStringField(raw, "command")
	if err != nil {
		return WireSnapshot{}, err
	}
	rawSeq, exists := raw["seq"]
	if !exists || isJSONNull(rawSeq) {
		return WireSnapshot{}, errors.New("wire snapshot missing required field \"seq\"")
	}
	seq, err := parseStrictUint64(rawSeq)
	if err != nil {
		return WireSnapshot{}, fmt.Errorf("wire snapshot invalid \"seq\": %w", err)
	}
	text, err := parseOptionalStringField(raw, "text")
	if err != nil {
		return WireSnapshot{}, err
	}
	promptReceived, ok := parseRequiredBoolField(raw, "prompt_received")
	if !ok {
		return WireSnapshot{}, errors.New("wire snapshot missing required boolean field \"prompt_received\"")
	}

	rawState, hasState := raw["state"]
	rawAfter, hasAfter := raw["state_after"]
	var stateBytes json.RawMessage
	switch {
	case hasState && !isJSONNull(rawState) && hasAfter && !isJSONNull(rawAfter):
		return WireSnapshot{}, errors.New("wire snapshot cannot contain both \"state\" and \"state_after\"")
	case hasState && !isJSONNull(rawState):
		stateBytes = rawState
	case hasAfter && !isJSONNull(rawAfter):
		stateBytes = rawAfter
	default:
		return WireSnapshot{}, errors.New("wire snapshot missing required \"state\" or \"state_after\"")
	}
	var state WireStateSnapshot
	if err := json.Unmarshal(stateBytes, &state); err != nil {
		return WireSnapshot{}, fmt.Errorf("wire snapshot state: %w", err)
	}

	var events []WireEvent
	if rawEvents, exists := raw["events"]; exists && !isJSONNull(rawEvents) {
		if err := json.Unmarshal(rawEvents, &events); err != nil {
			return WireSnapshot{}, fmt.Errorf("wire snapshot events: %w", err)
		}
	}

	return WireSnapshot{
		SessionID:      sessionID,
		Action:         action,
		Command:        command,
		Seq:            seq,
		Text:           text,
		State:          state,
		Events:         events,
		PromptReceived: promptReceived,
	}, nil
}

// DecodeTrajectoryJSONL strictly decodes newline-delimited dp-play-mcp JSONL
// snapshots (ObserveResult, CommandResult, or TrajectoryRecord rows). Empty
// lines are skipped; any malformed line fails closed with an error.
func DecodeTrajectoryJSONL(data []byte) ([]WireSnapshot, error) {
	lines := bytes.Split(data, []byte{'\n'})
	out := make([]WireSnapshot, 0, len(lines))
	for i, line := range lines {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		snap, err := DecodeWireSnapshot(trimmed)
		if err != nil {
			return nil, fmt.Errorf("jsonl line %d: %w", i+1, err)
		}
		out = append(out, snap)
	}
	return out, nil
}

func decodeOptionalSlot[T any](raw map[string]json.RawMessage, key string, dst *WireTracked[T]) error {
	b, exists := raw[key]
	if !exists || isJSONNull(b) {
		return nil
	}
	if err := json.Unmarshal(b, dst); err != nil {
		return fmt.Errorf("slot %q: %w", key, err)
	}
	return nil
}

func decodeStrictObject(data []byte, dst *map[string]json.RawMessage) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("expected JSON object")
	}
	if err := json.Unmarshal(trimmed, dst); err != nil {
		return err
	}
	if *dst == nil {
		return errors.New("expected non-null JSON object")
	}
	return nil
}

func isJSONNull(b json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(b), []byte("null"))
}

func parseRequiredBoolField(raw map[string]json.RawMessage, key string) (bool, bool) {
	b, exists := raw[key]
	if !exists || isJSONNull(b) {
		return false, false
	}
	var v bool
	if err := json.Unmarshal(b, &v); err != nil {
		return false, false
	}
	return v, true
}

func parseRequiredStringField(raw map[string]json.RawMessage, key string) (string, error) {
	b, exists := raw[key]
	if !exists || isJSONNull(b) {
		return "", fmt.Errorf("missing required string field %q", key)
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return "", fmt.Errorf("invalid string field %q: %w", key, err)
	}
	return s, nil
}

func parseOptionalStringField(raw map[string]json.RawMessage, key string) (string, error) {
	b, exists := raw[key]
	if !exists || isJSONNull(b) {
		return "", nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return "", fmt.Errorf("invalid string field %q: %w", key, err)
	}
	return s, nil
}

func parseRequiredIntField(raw map[string]json.RawMessage, key string) (int, error) {
	b, exists := raw[key]
	if !exists || isJSONNull(b) {
		return 0, fmt.Errorf("missing required integer field %q", key)
	}
	n, err := parseStrictInt(b)
	if err != nil {
		return 0, fmt.Errorf("invalid integer field %q: %w", key, err)
	}
	return n, nil
}

func parseOptionalIntField(raw map[string]json.RawMessage, key string) (int, error) {
	b, exists := raw[key]
	if !exists || isJSONNull(b) {
		return 0, nil
	}
	n, err := parseStrictInt(b)
	if err != nil {
		return 0, fmt.Errorf("invalid integer field %q: %w", key, err)
	}
	return n, nil
}

func parseStrictInt(raw json.RawMessage) (int, error) {
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return 0, errors.New("empty number")
	}
	start := 0
	if s[0] == '-' {
		start = 1
	}
	if start >= len(s) {
		return 0, errors.New("invalid integer")
	}
	for i := start; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("non-integer token %q", s)
		}
	}
	n, err := strconv.ParseInt(s, 10, strconv.IntSize)
	if err != nil {
		return 0, err
	}
	if n < math.MinInt || n > math.MaxInt {
		return 0, errors.New("integer overflow")
	}
	return int(n), nil
}

func parseStrictUint64(raw json.RawMessage) (uint64, error) {
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return 0, errors.New("empty number")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("non-unsigned integer token %q", s)
		}
	}
	return strconv.ParseUint(s, 10, 64)
}
