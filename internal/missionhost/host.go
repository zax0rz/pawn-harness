// Package missionhost exposes the opt-in mission pilot to local clients (CLI, MCP)
// and to an explicitly launched pawn-worker. It owns request validation, redaction
// of private observation fields and the worker loop. Mission semantics (budgets,
// guards, verification, state transitions) belong to the mission Store.
package missionhost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/mission"
	"github.com/zax0rz/pawn-harness/internal/mudletmap"
)

const (
	EnvMission = "PAWN_MISSION"
	EnvDB      = "PAWN_DB"

	GoalWaterBread = mission.GoalWaterBread
	GoalBreadWater = mission.GoalBreadWater

	maxScopeLen      = 128
	maxMissionSteps  = 500
	maxMissionSpend  = 100000
	maxDeadlineAhead = 7 * 24 * time.Hour
	defaultEventPage = 100
	maxEventPage     = 500
	maxTextRunes     = 160
	maxHelpRunes     = 620
	maxIDLen         = 128
	maxWaitMS        = 30000
	longPollInterval = 250 * time.Millisecond
)

// Engine is the mission Store method set used by the host. *mission.Store implements it.
type Engine interface {
	Start(ctx context.Context, spec mission.Spec) (mission.Status, error)
	Get(ctx context.Context, id string) (mission.Status, error)
	Control(ctx context.Context, id, verb string) (mission.Status, error)
	Answer(ctx context.Context, id, text string) (mission.Status, error)
	Confirm(ctx context.Context, id string) (mission.Status, error)
	Events(ctx context.Context, id string, after int64) ([]mission.Event, error)
	Step(ctx context.Context, id string, w mission.World, p mission.Policy) (mission.Status, error)
}

// Host serves client-facing mission operations over an Engine.
type Host struct {
	eng   Engine
	now   func() time.Time
	close func() error
	// sleep waits between long-poll reads; tests replace it.
	sleep func(ctx context.Context, d time.Duration) error
}

// New wraps an engine. now may be nil (wall clock).
func New(eng Engine, now func() time.Time) *Host {
	if now == nil {
		now = time.Now
	}
	return &Host{eng: eng, now: now, sleep: realSleep}
}

// Engine returns the underlying engine (for the worker).
func (h *Host) Engine() Engine { return h.eng }

// Close releases the underlying store when the host opened it.
func (h *Host) Close() error {
	if h == nil || h.close == nil {
		return nil
	}
	return h.close()
}

// Enabled reports whether the owner opted in to mission operations.
func Enabled(getenv func(string) string) bool { return getenv(EnvMission) == "1" }

// DBPathFromEnv returns the explicit absolute database path. Missions never fall back
// to a default location.
func DBPathFromEnv(getenv func(string) string) (string, error) {
	p := strings.TrimSpace(getenv(EnvDB))
	if p == "" || !filepath.IsAbs(p) || hasControl(p) {
		return "", harness.InvalidError("PAWN_DB must be an explicit absolute path for missions")
	}
	return p, nil
}

// OpenFromEnv opens the mission store at the owner-configured PAWN_DB.
// It returns (nil, nil) when PAWN_MISSION is not "1".
func OpenFromEnv(getenv func(string) string) (*Host, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	raw := getenv(EnvMission)
	if raw == "" {
		return nil, nil
	}
	if raw != "1" {
		return nil, harness.InvalidError("PAWN_MISSION must be unset or 1")
	}
	path, err := DBPathFromEnv(getenv)
	if err != nil {
		return nil, err
	}
	st, err := mission.Open(path)
	if err != nil || st == nil {
		return nil, harness.UnavailableError("mission store unavailable")
	}
	h := New(st, nil)
	h.close = st.Close
	return h, nil
}

// ---- requests and public views ----

// AssignRequest starts a mission. Deadline is an absolute RFC 3339 UTC time ending in Z.
type AssignRequest struct {
	World     string `json:"world" jsonschema:"opaque world identifier owned by the operator"`
	Character string `json:"character" jsonschema:"opaque character identifier within the world"`
	Goal      string `json:"goal" jsonschema:"water-bread, bread-water, or a goal in your own words (2 or more words, at most 200 characters) that you confirm when the character says it is done"`
	MaxSteps  int    `json:"max_steps" jsonschema:"maximum policy decisions"`
	MaxSpend  int    `json:"max_spend" jsonschema:"maximum game coins to spend"`
	Deadline  string `json:"deadline" jsonschema:"absolute UTC deadline, RFC 3339 ending in Z"`
}

// IDRequest names a mission.
type IDRequest struct {
	ID string `json:"id" jsonschema:"mission identifier"`
}

// EventsRequest reads events strictly after a cursor.
type EventsRequest struct {
	ID    string `json:"id" jsonschema:"mission identifier"`
	After int64  `json:"after,omitempty" jsonschema:"return events with seq strictly greater than this cursor"`
	Limit int    `json:"limit,omitempty" jsonschema:"maximum events to return (default 100, max 500)"`
	// WaitMS long-polls: when no event is newer than After and the mission is not
	// terminal, wait up to this many milliseconds (max 30000) for one.
	WaitMS int `json:"wait_ms,omitempty" jsonschema:"long-poll up to this many milliseconds (max 30000) when no newer event exists"`
}

// PublicExit is a visible exit.
type PublicExit struct {
	Direction string `json:"direction"`
	Name      string `json:"name,omitempty"`
}

// PublicObservation is the client-safe projection of an observation. It never carries
// the private room key or raw game reply text.
type PublicObservation struct {
	Room     string       `json:"room"`
	Exits    []PublicExit `json:"exits"`
	Gold     int          `json:"gold"`
	Bread    int          `json:"bread"`
	Skin     string       `json:"skin"`
	Price    int          `json:"price"`
	Fountain bool         `json:"fountain"`
	// AtStart is present only when the engine exposes private room identity to the
	// host; the key itself is never returned.
	AtStart *bool `json:"at_start,omitempty"`
}

// PublicStatus is the client-safe mission status.
type PublicStatus struct {
	ID        string             `json:"id"`
	State     string             `json:"state"`
	Terminal  bool               `json:"terminal"`
	Reason    string             `json:"reason,omitempty"`
	World     string             `json:"world"`
	Character string             `json:"character"`
	Goal      string             `json:"goal"`
	MaxSteps  int                `json:"max_steps"`
	MaxSpend  int                `json:"max_spend"`
	Deadline  string             `json:"deadline"`
	Steps     int                `json:"steps"`
	Spent     int                `json:"spent"`
	Cursor    int64              `json:"cursor"`
	Start     *PublicObservation `json:"start,omitempty"`
	Current   *PublicObservation `json:"current,omitempty"`
	// NeedsHelp is true while the last question in Help waits for an answer.
	NeedsHelp bool `json:"needs_help"`
	// SaysDone is true while that question is whether the goal is reached.
	SaysDone bool         `json:"says_done"`
	Help     []PublicHelp `json:"help,omitempty"`
}

// PublicHelp is one question from the character. Question quotes game text,
// which is untrusted.
type PublicHelp struct {
	Step     int    `json:"step"`
	Question string `json:"question"`
	Answer   string `json:"answer,omitempty"`
	AskedAt  string `json:"asked_at"`
}

// PublicEvent is a client-safe event.
type PublicEvent struct {
	Seq         int64              `json:"seq"`
	Kind        string             `json:"kind"`
	Action      string             `json:"action,omitempty"`
	Reason      string             `json:"reason,omitempty"`
	Step        int                `json:"step"`
	At          string             `json:"at"`
	Observation *PublicObservation `json:"observation,omitempty"`
}

// EventsResult is a page of events. NextCursor is the seq of the last returned event,
// or the request cursor when the page is empty; More reports that further events
// were already available when the page was read.
type EventsResult struct {
	ID         string        `json:"id"`
	Events     []PublicEvent `json:"events"`
	NextCursor int64         `json:"next_cursor"`
	More       bool          `json:"more"`
	State      string        `json:"state"`
	Terminal   bool          `json:"terminal"`
}

// Terminal reports whether a state is final.
func Terminal(state string) bool {
	switch state {
	case "completed", "stopped", "exhausted", "escalated":
		return true
	}
	return false
}

// ---- operations ----

// Assign validates and starts a mission. It never dispatches a game command.
func (h *Host) Assign(ctx context.Context, req AssignRequest) (PublicStatus, error) {
	spec, err := h.validateAssign(req)
	if err != nil {
		return PublicStatus{}, err
	}
	st, err := h.eng.Start(ctx, spec)
	if err != nil {
		return PublicStatus{}, classify(err)
	}
	return Project(st), nil
}

func (h *Host) validateAssign(req AssignRequest) (mission.Spec, error) {
	if !validScope(req.World) || !validScope(req.Character) {
		return mission.Spec{}, harness.InvalidError("world and character must be non-empty printable identifiers")
	}
	goal, err := mission.CleanGoal(req.Goal)
	if err != nil {
		return mission.Spec{}, classify(err)
	}
	if req.MaxSteps < 1 || req.MaxSteps > maxMissionSteps {
		return mission.Spec{}, harness.InvalidError("max_steps must be between 1 and 500")
	}
	if req.MaxSpend < 0 || req.MaxSpend > maxMissionSpend {
		return mission.Spec{}, harness.InvalidError("max_spend must be between 0 and 100000")
	}
	if !strings.HasSuffix(req.Deadline, "Z") {
		return mission.Spec{}, harness.InvalidError("deadline must be an absolute RFC 3339 UTC time ending in Z")
	}
	dl, err := time.Parse(time.RFC3339, req.Deadline)
	if err != nil {
		return mission.Spec{}, harness.InvalidError("deadline must be an absolute RFC 3339 UTC time ending in Z")
	}
	now := h.now().UTC()
	if !dl.After(now) {
		return mission.Spec{}, harness.InvalidError("deadline must be in the future")
	}
	if dl.Sub(now) > maxDeadlineAhead {
		return mission.Spec{}, harness.InvalidError("deadline must be within 7 days")
	}
	return mission.Spec{
		Scope:    mission.Scope{World: req.World, Character: req.Character},
		Goal:     goal,
		MaxSteps: req.MaxSteps,
		MaxSpend: req.MaxSpend,
		Deadline: dl.UTC(),
	}, nil
}

// Status returns the client-safe status.
func (h *Host) Status(ctx context.Context, req IDRequest) (PublicStatus, error) {
	if !validID(req.ID) {
		return PublicStatus{}, harness.InvalidError("id is required")
	}
	st, err := h.status(ctx, req.ID)
	if err != nil {
		return PublicStatus{}, classify(err)
	}
	return Project(st), nil
}

// auditEngine is implemented by the SQLite store. Its private view keeps the
// room keys so the host can redact them and report at_start; the public
// projection never carries a key.
type auditEngine interface {
	AuditStatus(ctx context.Context, id string) (mission.Status, error)
	AuditEvents(ctx context.Context, id string, after int64) ([]mission.Event, error)
}

// status and events read through the private view when the engine offers one.
func (h *Host) status(ctx context.Context, id string) (mission.Status, error) {
	if a, ok := h.eng.(auditEngine); ok {
		return a.AuditStatus(ctx, id)
	}
	return h.eng.Get(ctx, id)
}

// projectSettled projects the status a worker reports, reading it through the
// private view when the engine offers one so at_start is present; the
// engine's own status is used otherwise or on any read error.
func projectSettled(ctx context.Context, eng Engine, id string, st mission.Status) PublicStatus {
	if a, ok := eng.(auditEngine); ok {
		if cur, err := a.AuditStatus(ctx, id); err == nil {
			return Project(cur)
		}
	}
	return Project(st)
}

func (h *Host) events(ctx context.Context, id string, after int64) ([]mission.Event, error) {
	if a, ok := h.eng.(auditEngine); ok {
		return a.AuditEvents(ctx, id, after)
	}
	return h.eng.Events(ctx, id, after)
}

// Locate returns a function that names the mission's current and start rooms with
// opaque keys. A key is stable for one world and character, so remembered routes
// carry over between missions, and it does not reveal the game's own room key.
func (h *Host) Locate(id string) func(context.Context) (here, start string, ok bool) {
	return func(ctx context.Context) (string, string, bool) {
		st, err := h.status(ctx, id)
		if err != nil || st.Current.RoomKey == "" || st.Start.RoomKey == "" {
			return "", "", false
		}
		opaque := func(key string) string {
			sum := sha256.Sum256([]byte(st.Spec.Scope.World + "\x00" + st.Spec.Scope.Character + "\x00" + key))
			return "room_" + hex.EncodeToString(sum[:8])
		}
		return opaque(st.Current.RoomKey), opaque(st.Start.RoomKey), true
	}
}

// GameMap returns a function that looks at m from the mission's current room. It
// places the character with the private room keys and returns names only.
func (h *Host) GameMap(id string, m *mudletmap.Map) func(context.Context) (mudletmap.View, bool) {
	return func(ctx context.Context) (mudletmap.View, bool) {
		st, err := h.status(ctx, id)
		if err != nil || st.Current.Dark() {
			return mudletmap.View{}, false
		}
		return m.From(st.Current.RoomKey, st.Start.RoomKey)
	}
}

// Events returns a bounded page of client-safe events after a cursor.
func (h *Host) Events(ctx context.Context, req EventsRequest) (EventsResult, error) {
	if !validID(req.ID) {
		return EventsResult{}, harness.InvalidError("id is required")
	}
	if req.After < 0 {
		return EventsResult{}, harness.InvalidError("after must be non-negative")
	}
	limit := req.Limit
	switch {
	case limit == 0:
		limit = defaultEventPage
	case limit < 0 || limit > maxEventPage:
		return EventsResult{}, harness.InvalidError("limit must be between 1 and 500")
	}
	if req.WaitMS < 0 || req.WaitMS > maxWaitMS {
		return EventsResult{}, harness.InvalidError("wait_ms must be between 0 and 30000")
	}
	wait := time.Duration(req.WaitMS) * time.Millisecond
	for {
		res, err := h.eventsPage(ctx, req, limit)
		if err != nil || len(res.Events) > 0 || res.Terminal || wait <= 0 {
			return res, err
		}
		d := min(wait, longPollInterval)
		if h.sleep(ctx, d) != nil {
			return res, nil
		}
		wait -= d
	}
}

func (h *Host) eventsPage(ctx context.Context, req EventsRequest, limit int) (EventsResult, error) {
	// Read status first: its start key is needed for redaction and at_start.
	st, err := h.status(ctx, req.ID)
	if err != nil {
		return EventsResult{}, classify(err)
	}
	if req.After > st.Cursor {
		// Cursors only grow; a cursor ahead of the mission would skip future events.
		return EventsResult{}, harness.InvalidError("after is beyond the mission cursor")
	}
	evs, err := h.events(ctx, req.ID, req.After)
	if err != nil {
		return EventsResult{}, classify(err)
	}
	res := EventsResult{ID: st.ID, Events: []PublicEvent{}, NextCursor: req.After, State: st.State, Terminal: Terminal(st.State)}
	keys := privateKeys(st)
	last := req.After
	for _, ev := range evs {
		if ev.Seq <= last {
			// Defensive: never return a non-increasing sequence to clients.
			continue
		}
		if len(res.Events) == limit {
			res.More = true
			break
		}
		if ev.Observation != nil && ev.Observation.RoomKey != "" {
			keys = append(keys, ev.Observation.RoomKey)
		}
		pe := PublicEvent{
			Seq:    ev.Seq,
			Kind:   cleanText(ev.Kind, keys),
			Action: cleanText(ev.Action, keys),
			Reason: cleanText(ev.Reason, keys),
			Step:   ev.Step,
			At:     ev.At.UTC().Format(time.RFC3339Nano),
		}
		if ev.Observation != nil {
			pe.Observation = projectObs(*ev.Observation, st.Start.RoomKey, keys)
		}
		res.Events = append(res.Events, pe)
		last = ev.Seq
	}
	res.NextCursor = last
	return res, nil
}

// Pause, Resume, Stop and Takeover forward the control verb to the store.
func (h *Host) Pause(ctx context.Context, req IDRequest) (PublicStatus, error) {
	return h.control(ctx, req, "pause")
}
func (h *Host) Resume(ctx context.Context, req IDRequest) (PublicStatus, error) {
	return h.control(ctx, req, "resume")
}
func (h *Host) Stop(ctx context.Context, req IDRequest) (PublicStatus, error) {
	return h.control(ctx, req, "stop")
}
func (h *Host) Takeover(ctx context.Context, req IDRequest) (PublicStatus, error) {
	return h.control(ctx, req, "takeover")
}

func (h *Host) control(ctx context.Context, req IDRequest, verb string) (PublicStatus, error) {
	if !validID(req.ID) {
		return PublicStatus{}, harness.InvalidError("id is required")
	}
	st, err := h.eng.Control(ctx, req.ID, verb)
	if err != nil {
		return PublicStatus{}, classify(err)
	}
	return Project(st), nil
}

// ---- projection and redaction ----

// Project converts a store status into its client-safe form.
func Project(st mission.Status) PublicStatus {
	keys := privateKeys(st)
	ps := PublicStatus{
		ID:        st.ID,
		State:     st.State,
		Terminal:  Terminal(st.State),
		Reason:    cleanText(st.Reason, keys),
		World:     st.Spec.Scope.World,
		Character: st.Spec.Scope.Character,
		Goal:      st.Spec.Goal,
		MaxSteps:  st.Spec.MaxSteps,
		MaxSpend:  st.Spec.MaxSpend,
		Steps:     st.Steps,
		Spent:     st.Spent,
		Cursor:    st.Cursor,
	}
	if !st.Spec.Deadline.IsZero() {
		ps.Deadline = st.Spec.Deadline.UTC().Format(time.RFC3339)
	}
	ps.NeedsHelp, ps.SaysDone = st.NeedsHelp(), st.SaysDone()
	for _, q := range st.Help {
		ps.Help = append(ps.Help, PublicHelp{
			Step: q.Step, Question: boundText(q.Question, keys, maxHelpRunes), Answer: boundText(q.Answer, keys, maxHelpRunes),
			AskedAt: q.AskedAt.UTC().Format(time.RFC3339),
		})
	}
	ps.Start = projectObs(st.Start, st.Start.RoomKey, keys)
	ps.Current = projectObs(st.Current, st.Start.RoomKey, keys)
	return ps
}

func privateKeys(st mission.Status) []string {
	var keys []string
	for _, k := range []string{st.Start.RoomKey, st.Current.RoomKey} {
		if k != "" {
			keys = append(keys, k)
		}
	}
	return keys
}

func projectObs(o mission.Observation, startKey string, keys []string) *PublicObservation {
	if o.RoomKey == "" && o.Room == "" && len(o.Exits) == 0 {
		return nil
	}
	if o.RoomKey != "" {
		keys = append(keys, o.RoomKey)
	}
	po := &PublicObservation{
		Room:     cleanText(o.Room, keys),
		Exits:    make([]PublicExit, 0, len(o.Exits)),
		Gold:     o.Gold,
		Bread:    o.Bread,
		Skin:     cleanText(o.Skin, keys),
		Price:    o.Price,
		Fountain: o.Fountain,
	}
	if startKey != "" && o.RoomKey != "" {
		at := o.RoomKey == startKey
		po.AtStart = &at
	}
	for _, e := range o.Exits {
		po.Exits = append(po.Exits, PublicExit{Direction: cleanText(e.Direction, keys), Name: cleanText(e.Name, keys)})
	}
	return po
}

// cleanText strips control and escape sequences, redacts private keys and bounds length.
func cleanText(s string, keys []string) string { return boundText(s, keys, maxTextRunes) }

func boundText(s string, keys []string, limit int) string {
	if s == "" {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	s = stripANSI(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			b.WriteRune(' ')
		case unicode.IsControl(r) || r == ' ' || r == ' ' || unicode.Is(unicode.Cf, r):
		default:
			b.WriteRune(r)
		}
	}
	out := b.String()
	for _, k := range keys {
		if len(k) >= 2 {
			out = strings.ReplaceAll(out, k, "[private]")
		}
	}
	out = strings.Join(strings.Fields(out), " ")
	if utf8.RuneCountInString(out) > limit {
		r := []rune(out)
		out = string(r[:limit]) + "…"
	}
	return out
}

func stripANSI(s string) string {
	if !strings.ContainsRune(s, 0x1b) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != 0x1b {
			b.WriteByte(s[i])
			continue
		}
		// Skip ESC [ ... final byte, or ESC + one byte.
		if i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && (s[j] < 0x40 || s[j] > 0x7e) {
				j++
			}
			i = j
			continue
		}
		i++
	}
	return b.String()
}

func validScope(s string) bool {
	return s != "" && len(s) <= maxScopeLen && strings.TrimSpace(s) == s && !hasControl(s) && utf8.ValidString(s)
}

func validID(s string) bool {
	return s != "" && len(s) <= maxIDLen && strings.TrimSpace(s) == s && !hasControl(s)
}

func hasControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// ClassifyStoreError maps store errors to stable client-safe errors. The store's own
// message never reaches clients. Integration may replace it once the store exposes
// sentinel errors.
var ClassifyStoreError = defaultClassify

func classify(err error) error {
	return ClassifyStoreError(err)
}

func defaultClassify(err error) error {
	var he *harness.Error
	if errors.As(err, &he) && he != nil {
		return he
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return harness.UnavailableError("request cancelled")
	}
	// The store's errors render as "<code>: <sanitized message>" with harness codes.
	raw := err.Error()
	for _, code := range []harness.ErrorCode{harness.CodeInvalid, harness.CodeDenied, harness.CodeConflict, harness.CodeUnavailable} {
		if rest, ok := strings.CutPrefix(raw, string(code)+": "); ok {
			return harness.NewError(code, cleanText(rest, nil))
		}
	}
	msg := strings.ToLower(raw)
	switch {
	case strings.Contains(msg, "not found"), strings.Contains(msg, "unknown mission"), strings.Contains(msg, "no such mission"):
		return harness.InvalidError("mission not found")
	case strings.Contains(msg, "conflict"), strings.Contains(msg, "terminal"), strings.Contains(msg, "already"),
		strings.Contains(msg, "not active"), strings.Contains(msg, "not paused"), strings.Contains(msg, "transition"),
		strings.Contains(msg, "owned"), strings.Contains(msg, "busy"), strings.Contains(msg, "lease"):
		return harness.ConflictError("mission state does not allow this operation")
	case strings.Contains(msg, "invalid"):
		return harness.InvalidError("invalid mission request")
	}
	return harness.UnavailableError("mission store unavailable")
}
