package replay

import (
	"encoding/json"
	"strings"
	"time"
)

// DeltaEventKind classifies one synthetic wire-level event fed to WireSession.
type DeltaEventKind string

const (
	DeltaGMCP       DeltaEventKind = "gmcp"
	DeltaText       DeltaEventKind = "text"
	DeltaPrompt     DeltaEventKind = "prompt"
	DeltaChannel    DeltaEventKind = "channel"
	DeltaDisconnect DeltaEventKind = "disconnect"
)

// DeltaEvent is one incremental server-to-client frame processed by
// WireSession to faithfully reconstruct dp-play-mcp GMCP delta semantics.
type DeltaEvent struct {
	Kind    DeltaEventKind
	Package string // for DeltaGMCP (e.g., "Char.Vitals", "Char.Combat", "Room.Info")
	Payload string // raw JSON body for DeltaGMCP
	Text    string // for DeltaText or DeltaChannel
	Channel string // for DeltaChannel
	Talker  string // for DeltaChannel
}

// DeltaStep represents one dp-play-mcp tool boundary (observe, wait, or
// send_command) over a sequence of incremental wire events.
type DeltaStep struct {
	Action  string       // "observe", "wait", or "command"
	Command string       // command string when Action == "command"
	Events  []DeltaEvent // wire frames arriving during this step
}

// WireSession is a deterministic, socketless mirror of pkg/mudclient.Client's
// GMCP delta state machine, room freshness invalidation, darkness/blindness
// invalidation, and monotonic event sequence buffer.
type WireSession struct {
	sessionID string
	state     WireStateSnapshot
	nextSeq   uint64
	events    []WireEvent
	darkTail  string
	baseTime  time.Time
}

// NewWireSession creates a connected GMCP+EOR session ready to receive
// incremental DeltaEvent frames. No real clock or network is touched.
func NewWireSession(sessionID string, gmcpEnabled, eorEnabled bool) *WireSession {
	if sessionID == "" {
		sessionID = "default"
	}
	return &WireSession{
		sessionID: sessionID,
		state: WireStateSnapshot{
			Connected:   true,
			GMCPEnabled: gmcpEnabled,
			EOREnabled:  eorEnabled,
		},
		baseTime: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
}

// ApplyStep mirrors one dp-play-mcp Observe, Wait, or SendCommand call:
//   - For "command", marks Room and Entities stale before feeding frames when
//     the command matches pkg/mudclient.mayChangeRoomView (including "flee").
//   - Feeds each DeltaEvent in order, advancing monotonic Seq and updating
//     only the GMCP buckets that arrived (preserving prior deltas).
//   - Returns the resulting WireSnapshot with all events since the step began.
func (s *WireSession) ApplyStep(step DeltaStep) WireSnapshot {
	afterSeq := s.nextSeq
	sendSeq := s.nextSeq
	if step.Action == "command" && mayChangeRoomView(step.Command) {
		s.state.Room.Fresh = false
		s.state.Entities.Fresh = false
	}

	for _, ev := range step.Events {
		s.feed(ev)
	}

	evs := s.since(afterSeq)
	text, promptSeen := collectWireTextAndPrompt(evs, sendSeq, step.Action == "command")
	return WireSnapshot{
		SessionID:      s.sessionID,
		Action:         step.Action,
		Command:        step.Command,
		Seq:            s.nextSeq,
		Text:           text,
		State:          cloneWireState(s.state),
		Events:         evs,
		PromptReceived: promptSeen,
	}
}

func (s *WireSession) appendEvent(ev WireEvent) uint64 {
	s.nextSeq++
	ev.Seq = s.nextSeq
	ev.Timestamp = s.baseTime.Add(time.Duration(s.nextSeq) * time.Millisecond)
	s.events = append(s.events, ev)
	return ev.Seq
}

func (s *WireSession) since(afterSeq uint64) []WireEvent {
	out := make([]WireEvent, 0)
	for _, ev := range s.events {
		if ev.Seq > afterSeq {
			out = append(out, ev)
		}
	}
	return out
}

func (s *WireSession) feed(ev DeltaEvent) {
	switch ev.Kind {
	case DeltaText:
		if ev.Text == "" {
			return
		}
		s.appendEvent(WireEvent{Kind: WireEventText, Text: ev.Text})
		s.darkTail += strings.ToLower(ev.Text)
		if len(s.darkTail) > 512 {
			s.darkTail = s.darkTail[len(s.darkTail)-512:]
		}
		if hasObscuredVisionPhrase(s.darkTail) {
			s.state.Room = WireTracked[WireRoomInfo]{}
			s.state.Entities = WireTracked[WireRoomEntities]{}
			s.darkTail = ""
		}

	case DeltaPrompt:
		s.appendEvent(WireEvent{Kind: WireEventPrompt})

	case DeltaDisconnect:
		s.state.Connected = false
		s.appendEvent(WireEvent{Kind: WireEventDisconnect})

	case DeltaChannel:
		s.appendEvent(WireEvent{
			Kind:    WireEventChannel,
			Channel: ev.Channel,
			Talker:  ev.Talker,
			Text:    ev.Text,
		})

	case DeltaGMCP:
		s.handleGMCP(ev.Package, ev.Payload)
	}
}

func (s *WireSession) handleGMCP(pkg, payload string) {
	if pkg == "Help.Topic" {
		var h struct {
			Topic string  `json:"topic"`
			Text  *string `json:"text"`
			More  *bool   `json:"more"`
		}
		if json.Unmarshal([]byte(payload), &h) == nil && strings.TrimSpace(h.Topic) != "" && h.Text != nil && h.More != nil {
			s.appendEvent(WireEvent{
				Kind:    WireEventGMCP,
				Package: pkg,
				Help:    &WireHelpReply{Topic: h.Topic, Text: *h.Text, More: *h.More},
			})
		}
		return
	}

	seq := s.appendEvent(WireEvent{Kind: WireEventGMCP, Package: pkg})
	if strings.TrimSpace(payload) == "null" {
		return
	}

	switch pkg {
	case "Char.Vitals":
		var v WireVitals
		if json.Unmarshal([]byte(payload), &v) == nil {
			s.state.Vitals = WireTracked[WireVitals]{Known: true, Fresh: true, Seq: seq, Value: &v}
		}
	case "Char.Status":
		var st WireStatus
		if json.Unmarshal([]byte(payload), &st) == nil {
			s.state.Status = WireTracked[WireStatus]{Known: true, Fresh: true, Seq: seq, Value: &st}
		}
	case "Char.Progression":
		var pr WireProgression
		if json.Unmarshal([]byte(payload), &pr) == nil {
			s.state.Progression = WireTracked[WireProgression]{Known: true, Fresh: true, Seq: seq, Value: &pr}
		}
	case "Char.Affects":
		var af WireAffects
		if json.Unmarshal([]byte(payload), &af) == nil {
			if af.Affects == nil {
				af.Affects = []string{}
			}
			s.state.Affects = WireTracked[WireAffects]{Known: true, Fresh: true, Seq: seq, Value: &af}
		}
	case "Char.Combat":
		var cb WireCombat
		if json.Unmarshal([]byte(payload), &cb) == nil {
			s.state.Combat = WireTracked[WireCombat]{Known: true, Fresh: true, Seq: seq, Value: &cb}
		}
	case "Char.Items.Inv":
		var inv []WireItemEntry
		if json.Unmarshal([]byte(payload), &inv) == nil {
			if inv == nil {
				inv = []WireItemEntry{}
			}
			s.state.Inventory = WireTracked[[]WireItemEntry]{Known: true, Fresh: true, Seq: seq, Value: &inv}
		}
	case "Char.Items.Eq":
		var eq map[string]WireItemEntry
		if json.Unmarshal([]byte(payload), &eq) == nil {
			if eq == nil {
				eq = map[string]WireItemEntry{}
			}
			s.state.Equipment = WireTracked[map[string]WireItemEntry]{Known: true, Fresh: true, Seq: seq, Value: &eq}
		}
	case "Room.Info":
		var rm WireRoomInfo
		if json.Unmarshal([]byte(payload), &rm) == nil {
			if rm.Exits == nil {
				rm.Exits = map[string]int{}
			}
			s.state.Room = WireTracked[WireRoomInfo]{Known: true, Fresh: true, Seq: seq, Value: &rm}
			// Mirror pkg/mudclient: wipe entities if cached entities belong to a different room.
			if s.state.Entities.Known && s.state.Entities.Value != nil && s.state.Entities.Value.Num != rm.Num {
				s.state.Entities = WireTracked[WireRoomEntities]{}
			}
		}
	case "Room.Entities":
		var en WireRoomEntities
		if json.Unmarshal([]byte(payload), &en) == nil {
			if en.Players == nil {
				en.Players = []WireRoomPlayer{}
			}
			if en.Mobs == nil {
				en.Mobs = []WireRoomMob{}
			}
			if en.Items == nil {
				en.Items = []WireRoomItem{}
			}
			s.state.Entities = WireTracked[WireRoomEntities]{Known: true, Fresh: true, Seq: seq, Value: &en}
		}
	case "Comm.Channel.Text":
		var ch struct {
			Channel string `json:"channel"`
			Talker  string `json:"talker"`
			Text    string `json:"text"`
		}
		if json.Unmarshal([]byte(payload), &ch) == nil {
			s.appendEvent(WireEvent{
				Kind:    WireEventChannel,
				Channel: ch.Channel,
				Talker:  ch.Talker,
				Text:    ch.Text,
			})
		}
	}
}

// mayChangeRoomView mirrors pkg/mudclient/client.go:mayChangeRoomView exactly.
func mayChangeRoomView(cmd string) bool {
	fields := strings.Fields(strings.ToLower(strings.TrimSpace(cmd)))
	if len(fields) == 0 {
		return false
	}
	switch fields[0] {
	case "n", "north", "e", "east", "s", "south", "w", "west", "u", "up", "d", "down",
		"l", "look", "flee", "recall", "enter", "leave", "goto", "teleport":
		return true
	default:
		return false
	}
}

func hasObscuredVisionPhrase(lower string) bool {
	return strings.Contains(lower, "you see nothing but infinite darkness...") ||
		strings.Contains(lower, "it is too dark here to see much of anything...") ||
		strings.Contains(lower, "you can't see a damned thing, you're blind!")
}

func collectWireTextAndPrompt(events []WireEvent, sendSeq uint64, isCommand bool) (string, bool) {
	var sb strings.Builder
	promptSeen := false
	for _, ev := range events {
		switch ev.Kind {
		case WireEventText:
			sb.WriteString(ev.Text)
		case WireEventPrompt:
			if !isCommand || ev.Seq > sendSeq {
				promptSeen = true
			}
		}
	}
	return sb.String(), promptSeen
}

func cloneWireState(st WireStateSnapshot) WireStateSnapshot {
	out := st
	if st.Vitals.Value != nil {
		v := *st.Vitals.Value
		out.Vitals.Value = &v
	}
	if st.Status.Value != nil {
		v := *st.Status.Value
		out.Status.Value = &v
	}
	if st.Progression.Value != nil {
		v := *st.Progression.Value
		out.Progression.Value = &v
	}
	if st.Affects.Value != nil {
		v := WireAffects{Affects: cloneSlice(st.Affects.Value.Affects)}
		out.Affects.Value = &v
	}
	if st.Combat.Value != nil {
		v := *st.Combat.Value
		if st.Combat.Value.HealthBucket != nil {
			b := *st.Combat.Value.HealthBucket
			v.HealthBucket = &b
		}
		out.Combat.Value = &v
	}
	if st.Inventory.Value != nil {
		v := cloneSlice(*st.Inventory.Value)
		out.Inventory.Value = &v
	}
	if st.Equipment.Value != nil {
		m := make(map[string]WireItemEntry, len(*st.Equipment.Value))
		for k, item := range *st.Equipment.Value {
			m[k] = item
		}
		out.Equipment.Value = &m
	}
	if st.Room.Value != nil {
		v := *st.Room.Value
		if st.Room.Value.Exits != nil {
			m := make(map[string]int, len(st.Room.Value.Exits))
			for k, dest := range st.Room.Value.Exits {
				m[k] = dest
			}
			v.Exits = m
		}
		out.Room.Value = &v
	}
	if st.Entities.Value != nil {
		v := WireRoomEntities{
			Num:     st.Entities.Value.Num,
			Players: cloneSlice(st.Entities.Value.Players),
			Mobs:    cloneSlice(st.Entities.Value.Mobs),
			Items:   cloneSlice(st.Entities.Value.Items),
		}
		out.Entities.Value = &v
	}
	return out
}
