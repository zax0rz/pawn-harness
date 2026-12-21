package replay

import (
	"reflect"
	"strings"

	"github.com/zax0rz/pawn-harness/internal/darkpawns/combat"
)

// Diagnostic is a machine-readable observation-adapter condition or schema-gap
// marker. Diagnostics never carry world identifiers or hidden game state.
type Diagnostic string

const (
	// Transport / envelope conditions (fail closed).
	DiagDisconnected            Diagnostic = "disconnected"
	DiagDisconnectConflict      Diagnostic = "disconnect_conflict"
	DiagGMCPDisabled            Diagnostic = "gmcp_disabled"
	DiagZeroSeq                 Diagnostic = "zero_seq"
	DiagSeqRegression           Diagnostic = "seq_regression"
	DiagDuplicateSeq            Diagnostic = "duplicate_seq"
	DiagConflictingDuplicateSeq Diagnostic = "conflicting_duplicate_seq"
	DiagSeqInconsistent         Diagnostic = "seq_inconsistent"
	DiagNonMonotonicEvents      Diagnostic = "non_monotonic_events"
	DiagSessionMismatch         Diagnostic = "session_mismatch"
	DiagNoPrompt                Diagnostic = "no_prompt"
	DiagPromptFlagConflict      Diagnostic = "prompt_flag_conflict"

	// Required combat bucket missing/stale/malformed conditions (fail closed).
	DiagVitalsUnknown           Diagnostic = "vitals_unknown"
	DiagVitalsStale             Diagnostic = "vitals_stale"
	DiagVitalsMissingValue      Diagnostic = "vitals_missing_value"
	DiagStatusUnknown           Diagnostic = "status_unknown"
	DiagStatusStale             Diagnostic = "status_stale"
	DiagStatusMissingValue      Diagnostic = "status_missing_value"
	DiagProgressionUnknown      Diagnostic = "progression_unknown"
	DiagProgressionStale        Diagnostic = "progression_stale"
	DiagProgressionMissingValue Diagnostic = "progression_missing_value"
	DiagCombatUnknown           Diagnostic = "combat_unknown"
	DiagCombatStale             Diagnostic = "combat_stale"
	DiagCombatMissingValue      Diagnostic = "combat_missing_value"
	DiagEquipmentUnknown        Diagnostic = "equipment_unknown"
	DiagEquipmentStale          Diagnostic = "equipment_stale"
	DiagEquipmentMissingValue   Diagnostic = "equipment_missing_value"
	DiagRoomUnknown             Diagnostic = "room_unknown"
	DiagRoomStale               Diagnostic = "room_stale"
	DiagRoomMissingValue        Diagnostic = "room_missing_value"
	DiagInvalidRoom             Diagnostic = "invalid_room"
	DiagEntitiesUnknown         Diagnostic = "entities_unknown"
	DiagEntitiesStale           Diagnostic = "entities_stale"
	DiagEntitiesMissingValue    Diagnostic = "entities_missing_value"

	// Cross-bucket coherence & text conflict conditions (fail closed).
	DiagRoomEntityMismatch     Diagnostic = "room_entity_mismatch"
	DiagDarknessConflict       Diagnostic = "darkness_conflict"
	DiagDeathWithoutGMCPUpdate Diagnostic = "death_without_gmcp_update"
	DiagAsyncCombatSkew        Diagnostic = "async_combat_skew"

	// Documented Dark Pawns <-> combat schema-gap & non-blocking markers.
	DiagNegativeHP                Diagnostic = "negative_hp"
	DiagSchemaGapNegativeHPDowned Diagnostic = "schema_gap_negative_hp_downed"
	DiagCombatHealthBucketOmitted Diagnostic = "combat_health_bucket_omitted"
	DiagEntitiesOlderThanCombat   Diagnostic = "entities_older_than_combat"
	DiagInventoryUnknown          Diagnostic = "inventory_unknown"
	DiagInventoryStale            Diagnostic = "inventory_stale"
	DiagAffectsUnknown            Diagnostic = "affects_unknown"
	DiagAffectsStale              Diagnostic = "affects_stale"
	DiagDeathTextObserved         Diagnostic = "death_text_observed"
	DiagMenuTextObserved          Diagnostic = "menu_text_observed"
	DiagFleeFailedTextObserved    Diagnostic = "flee_failed_text_observed"
	DiagFleeSucceededTextObserved Diagnostic = "flee_succeeded_text_observed"
)

// TextSignals captures non-authoritative player-visible text cues from a
// snapshot's Text / WireEventText stream. TextSignals NEVER fabricates or
// overwrites GMCP fields in combat.Observation; it is used only for conflict
// detection (fail closed) and replay diagnostics.
type TextSignals struct {
	DarknessOrBlind bool `json:"darkness_or_blind,omitempty"`
	DeathText       bool `json:"death_text,omitempty"`
	MenuText        bool `json:"menu_text,omitempty"`
	FleeFailed      bool `json:"flee_failed,omitempty"`
	FleeSucceeded   bool `json:"flee_succeeded,omitempty"`
}

// AdapterConfig controls optional adapter strictness. DefaultAdapterConfig
// enables every fail-closed check.
type AdapterConfig struct {
	// RequirePrompt marks snapshots without PromptReceived as Fresh=false so
	// torn mid-pulse async frames or death-to-menu frames never drive actions.
	// Exact duplicate Seq snapshots are still handed to combat.Observe with
	// their Seq intact so benign duplicate polls remain duplicate_observation.
	RequirePrompt bool
	// RequireEquipment marks snapshots with unknown or stale Char.Items.Eq as
	// Fresh=false so weapon checks never run against uninitialized equipment.
	RequireEquipment bool
}

// DefaultAdapterConfig returns the fail-closed default configuration.
func DefaultAdapterConfig() AdapterConfig {
	return AdapterConfig{
		RequirePrompt:    true,
		RequireEquipment: true,
	}
}

// AdaptedObservation is the pure output of adapting one WireSnapshot.
type AdaptedObservation struct {
	Observation       combat.Observation
	Diagnostics       []Diagnostic
	TextHints         TextSignals
	ConflictingDupSeq bool // true when Seq repeated with different observation data
}

// HasDiagnostic reports whether d is present in Diagnostics.
func (a AdaptedObservation) HasDiagnostic(d Diagnostic) bool {
	for _, got := range a.Diagnostics {
		if got == d {
			return true
		}
	}
	return false
}

// Adapter converts sequential player-visible dp-play-mcp WireSnapshots into
// combat.Observations while tracking session identity and sequence coherence.
// It holds no sockets, clocks, or external references.
type Adapter struct {
	cfg       AdapterConfig
	sessionID string
	hasLast   bool
	lastSeq   uint64
	lastObs   combat.Observation
	lastHints TextSignals
}

// NewAdapter constructs an Adapter with cfg.
func NewAdapter(cfg AdapterConfig) *Adapter {
	return &Adapter{cfg: cfg}
}

// Adapt converts one WireSnapshot into an AdaptedObservation without mutating
// the input and without inventing missing data.
func (a *Adapter) Adapt(snap WireSnapshot) AdaptedObservation {
	var diags []Diagnostic
	addDiag := func(d Diagnostic) {
		for _, existing := range diags {
			if existing == d {
				return
			}
		}
		diags = append(diags, d)
	}

	obs := combat.Observation{
		Seq:       snap.Seq,
		Fresh:     true,
		Connected: snap.State.Connected,
	}

	// 1. Session identity coherence.
	if snap.SessionID != "" {
		if a.sessionID == "" {
			a.sessionID = snap.SessionID
		} else if snap.SessionID != a.sessionID {
			addDiag(DiagSessionMismatch)
			obs.Fresh = false
		}
	}

	// 2. Sequence & event-stream checks.
	if snap.Seq == 0 {
		addDiag(DiagZeroSeq)
		obs.Fresh = false
	} else if a.hasLast && snap.Seq < a.lastSeq {
		addDiag(DiagSeqRegression)
		obs.Fresh = false
	} else if a.hasLast && snap.Seq == a.lastSeq {
		addDiag(DiagDuplicateSeq)
	}

	var (
		prevEvSeq         uint64
		sawPromptEvent    bool
		sawDisconnect     bool
		latestDarkTextSeq uint64
		combinedText      strings.Builder
	)
	if snap.Text != "" {
		combinedText.WriteString(snap.Text)
	}
	for _, ev := range snap.Events {
		if ev.Seq == 0 || (prevEvSeq != 0 && ev.Seq <= prevEvSeq) {
			addDiag(DiagNonMonotonicEvents)
			obs.Fresh = false
		}
		if ev.Seq > snap.Seq {
			addDiag(DiagSeqInconsistent)
			obs.Fresh = false
		}
		prevEvSeq = ev.Seq
		switch ev.Kind {
		case WireEventPrompt:
			sawPromptEvent = true
		case WireEventDisconnect:
			sawDisconnect = true
		case WireEventText:
			if ev.Text != "" {
				combinedText.WriteByte('\n')
				combinedText.WriteString(ev.Text)
				if hasObscuredVisionPhrase(strings.ToLower(ev.Text)) && ev.Seq > latestDarkTextSeq {
					latestDarkTextSeq = ev.Seq
				}
			}
		}
	}

	// 3. Disconnect & GMCP availability checks.
	if sawDisconnect && snap.State.Connected {
		addDiag(DiagDisconnectConflict)
		obs.Connected = false
	}
	if !obs.Connected {
		addDiag(DiagDisconnected)
	}
	if !snap.State.GMCPEnabled {
		addDiag(DiagGMCPDisabled)
		obs.Fresh = false
	}

	// 4. Prompt flag checks.
	if sawPromptEvent && !snap.PromptReceived {
		addDiag(DiagPromptFlagConflict)
		obs.Fresh = false
	}
	if a.cfg.RequirePrompt && !snap.PromptReceived {
		addDiag(DiagNoPrompt)
		obs.Fresh = false
	}

	// 5. Inspect player-visible text cues (non-authoritative).
	hints := extractTextSignals(combinedText.String())
	if hints.DeathText {
		addDiag(DiagDeathTextObserved)
	}
	if hints.MenuText {
		addDiag(DiagMenuTextObserved)
	}
	if hints.FleeFailed {
		addDiag(DiagFleeFailedTextObserved)
	}
	if hints.FleeSucceeded {
		addDiag(DiagFleeSucceededTextObserved)
	}

	// Check known slot sequences against envelope Seq.
	checkSlotSeq := func(known bool, slotSeq uint64) {
		if known && slotSeq > snap.Seq {
			addDiag(DiagSeqInconsistent)
			obs.Fresh = false
		}
	}
	st := snap.State
	checkSlotSeq(st.Vitals.Known, st.Vitals.Seq)
	checkSlotSeq(st.Status.Known, st.Status.Seq)
	checkSlotSeq(st.Progression.Known, st.Progression.Seq)
	checkSlotSeq(st.Affects.Known, st.Affects.Seq)
	checkSlotSeq(st.Combat.Known, st.Combat.Seq)
	checkSlotSeq(st.Inventory.Known, st.Inventory.Seq)
	checkSlotSeq(st.Equipment.Known, st.Equipment.Seq)
	checkSlotSeq(st.Room.Known, st.Room.Seq)
	checkSlotSeq(st.Entities.Known, st.Entities.Seq)

	// If GMCP is disabled, do not populate any GMCP-derived fields.
	if !st.GMCPEnabled {
		return a.finalize(snap, obs, diags, hints)
	}

	// 6. Map Vitals (preserve negative HP verbatim; never clamp or invent).
	switch {
	case !st.Vitals.Known:
		addDiag(DiagVitalsUnknown)
	case st.Vitals.Value == nil:
		addDiag(DiagVitalsMissingValue)
		obs.Fresh = false
	case !st.Vitals.Fresh:
		addDiag(DiagVitalsStale)
		obs.Fresh = false
	default:
		v := *st.Vitals.Value
		obs.Vitals = &combat.Vitals{
			HP:    v.HP,
			MaxHP: v.MaxHP,
			MP:    v.MP,
			MaxMP: v.MaxMP,
			MV:    v.MV,
			MaxMV: v.MaxMV,
		}
		if v.HP < 0 {
			addDiag(DiagNegativeHP)
		}
	}

	// 7. Map Status.
	switch {
	case !st.Status.Known:
		addDiag(DiagStatusUnknown)
	case st.Status.Value == nil:
		addDiag(DiagStatusMissingValue)
		obs.Fresh = false
	case !st.Status.Fresh:
		addDiag(DiagStatusStale)
		obs.Fresh = false
	default:
		s := *st.Status.Value
		obs.Status = &combat.Status{
			Name:  s.Name,
			Level: s.Level,
			Race:  s.Race,
			Class: s.Class,
			Gold:  s.Gold,
		}
	}

	// 8. Map Progression.
	switch {
	case !st.Progression.Known:
		addDiag(DiagProgressionUnknown)
	case st.Progression.Value == nil:
		addDiag(DiagProgressionMissingValue)
		obs.Fresh = false
	case !st.Progression.Fresh:
		addDiag(DiagProgressionStale)
		obs.Fresh = false
	default:
		p := *st.Progression.Value
		obs.Progression = &combat.Progression{
			Exp:       p.Exp,
			TNL:       p.TNL,
			BankGold:  p.BankGold,
			Alignment: p.Alignment,
			Position:  p.Position,
			Fighting:  p.Fighting,
		}
	}

	// 9. Map Combat (preserve HealthBucket omission as nil; never invent 0).
	switch {
	case !st.Combat.Known:
		addDiag(DiagCombatUnknown)
	case st.Combat.Value == nil:
		addDiag(DiagCombatMissingValue)
		obs.Fresh = false
	case !st.Combat.Fresh:
		addDiag(DiagCombatStale)
		obs.Fresh = false
	default:
		c := *st.Combat.Value
		var bucket *int
		if c.HealthBucket != nil {
			b := *c.HealthBucket
			bucket = &b
		} else if c.Fighting {
			addDiag(DiagCombatHealthBucketOmitted)
		}
		obs.Combat = &combat.Combat{
			Fighting:     c.Fighting,
			Target:       c.Target,
			Condition:    c.Condition,
			HealthBucket: bucket,
		}
	}

	// 10. Map Equipment (strip VNum; preserve observed-empty map {}).
	switch {
	case !st.Equipment.Known:
		addDiag(DiagEquipmentUnknown)
		if a.cfg.RequireEquipment {
			obs.Fresh = false
		}
	case st.Equipment.Value == nil:
		addDiag(DiagEquipmentMissingValue)
		obs.Fresh = false
	case !st.Equipment.Fresh:
		addDiag(DiagEquipmentStale)
		if a.cfg.RequireEquipment {
			obs.Fresh = false
		}
	default:
		eq := make(map[string]combat.Item, len(*st.Equipment.Value))
		for slotName, item := range *st.Equipment.Value {
			eq[slotName] = combat.Item{Name: item.Name}
		}
		obs.Equipment = eq
	}

	// 11. Map optional Inventory and Affects (strip VNum; informational only).
	switch {
	case !st.Inventory.Known:
		addDiag(DiagInventoryUnknown)
	case st.Inventory.Value == nil || !st.Inventory.Fresh:
		addDiag(DiagInventoryStale)
	default:
		inv := make([]combat.Item, len(*st.Inventory.Value))
		for i, item := range *st.Inventory.Value {
			inv[i] = combat.Item{Name: item.Name}
		}
		obs.Inventory = inv
	}

	switch {
	case !st.Affects.Known:
		addDiag(DiagAffectsUnknown)
	case st.Affects.Value == nil || !st.Affects.Fresh:
		addDiag(DiagAffectsStale)
	default:
		obs.Affects = cloneSlice(st.Affects.Value.Affects)
	}

	// 12. Map Room and Entities (strip Num, Exits, and floor Items).
	roomOK := false
	switch {
	case !st.Room.Known:
		addDiag(DiagRoomUnknown)
	case st.Room.Value == nil:
		addDiag(DiagRoomMissingValue)
		obs.Fresh = false
	case !st.Room.Fresh:
		addDiag(DiagRoomStale)
		obs.Fresh = false
	case strings.TrimSpace(st.Room.Value.Name) == "":
		addDiag(DiagInvalidRoom)
		obs.Fresh = false
	default:
		r := *st.Room.Value
		obs.Room = &combat.Room{
			Name:        r.Name,
			Area:        r.Area,
			Environment: r.Environment, Directions: visibleDirections(r.Exits),
		}
		roomOK = true
	}

	entitiesOK := false
	switch {
	case !st.Entities.Known:
		addDiag(DiagEntitiesUnknown)
	case st.Entities.Value == nil:
		addDiag(DiagEntitiesMissingValue)
		obs.Fresh = false
	case !st.Entities.Fresh:
		addDiag(DiagEntitiesStale)
		obs.Fresh = false
	default:
		e := *st.Entities.Value
		players := make([]combat.Player, len(e.Players))
		for i, p := range e.Players {
			players[i] = combat.Player{
				Name:     p.Name,
				Position: p.Position,
				Fighting: p.Fighting,
			}
		}
		mobs := make([]combat.Mob, len(e.Mobs))
		for i, m := range e.Mobs {
			mobs[i] = combat.Mob{
				Name:     m.Name,
				Target:   m.Target,
				Fighting: m.Fighting,
			}
		}
		obs.Entities = &combat.Entities{
			Players: players,
			Mobs:    mobs,
		}
		entitiesOK = true
	}

	// Internal-only Room.Info.num vs Room.Entities.num coherence check (never
	// expose room numbers in combat.Observation or diagnostics).
	if roomOK && entitiesOK && st.Room.Value.Num != st.Entities.Value.Num {
		addDiag(DiagRoomEntityMismatch)
		obs.Entities = nil
		obs.Fresh = false
	}

	// Darkness/blindness text conflict: if obscured-vision text arrived after
	// the room render (or in snap.Text without events while room claims known),
	// fail closed without trusting cached room/entities.
	if hints.DarknessOrBlind && (roomOK || entitiesOK) {
		if latestDarkTextSeq == 0 || latestDarkTextSeq > st.Room.Seq || latestDarkTextSeq > st.Entities.Seq {
			addDiag(DiagDarknessConflict)
			obs.Room = nil
			obs.Entities = nil
			obs.Fresh = false
		}
	}

	// Only count complete, newly observed escape sequences. Historical text
	// from overlapping windows must never get credit for a later move.
	var attempt, success bool
	for _, ev := range snap.Events {
		if ev.Kind != WireEventText || ev.Seq <= a.lastSeq {
			continue
		}
		for _, line := range strings.Split(ev.Text, "\n") {
			switch strings.TrimSpace(line) {
			case "You wimp out, and attempt to flee!":
				attempt, success = true, false
			case "You flee head over heels.":
				success = attempt
			}
		}
	}
	if success && !hints.FleeFailed && obs.Combat != nil && !obs.Combat.Fighting {
		if st.Entities.Seq <= a.lastSeq || st.Room.Seq <= a.lastSeq {
			addDiag(DiagEntitiesStale)
			obs.Fresh = false
		} else if st.Combat.Seq > a.lastSeq && st.Progression.Seq > a.lastSeq && obs.Room != nil &&
			a.lastObs.Room != nil && *obs.Room != *a.lastObs.Room {
			obs.ServerEscape = true
		}
	}

	// 13. Cross-bucket combat / progression / death diagnostics.
	if obs.Combat != nil && obs.Progression != nil {
		pos := normalizePosition(obs.Progression.Position)
		if !isDownedPosition(pos) {
			if obs.Combat.Fighting != obs.Progression.Fighting || obs.Combat.Fighting != (pos == "fighting") {
				addDiag(DiagAsyncCombatSkew)
			}
		}
	}

	if obs.Vitals != nil && obs.Vitals.HP < 0 {
		if (obs.Progression != nil && isDownedPosition(normalizePosition(obs.Progression.Position))) || hints.DeathText {
			addDiag(DiagSchemaGapNegativeHPDowned)
		}
	}

	// Player-visible death or menu text while GMCP progression does not report
	// dead/downed: fail closed via Fresh=false without inventing position="dead".
	if hints.DeathText || hints.MenuText {
		pos := ""
		if obs.Progression != nil {
			pos = normalizePosition(obs.Progression.Position)
		}
		if pos != "dead" {
			addDiag(DiagDeathWithoutGMCPUpdate)
			obs.Fresh = false
		}
	}

	// Informational marker: Room.Entities is not re-emitted during combat ticks.
	if obs.Combat != nil && obs.Combat.Fighting && entitiesOK && st.Entities.Seq < st.Combat.Seq {
		addDiag(DiagEntitiesOlderThanCombat)
	}

	return a.finalize(snap, obs, diags, hints)
}

func (a *Adapter) finalize(snap WireSnapshot, obs combat.Observation, diags []Diagnostic, hints TextSignals) AdaptedObservation {
	conflictingDup := false
	if a.hasLast && snap.Seq != 0 && snap.Seq == a.lastSeq {
		// Compare observation state payloads (ignoring Fresh which legitimately
		// differs on an empty observe poll with prompt_received=false) plus
		// newly-appearing critical text cues (death/menu/darkness).
		if !obsPayloadEqual(obs, a.lastObs) ||
			(hints.DeathText && !a.lastHints.DeathText) ||
			(hints.MenuText && !a.lastHints.MenuText) ||
			(hints.DarknessOrBlind && !a.lastHints.DarknessOrBlind) {
			conflictingDup = true
			diags = append(diags, DiagConflictingDuplicateSeq)
			obs.Fresh = false
		}
	} else if snap.Seq != 0 && (!a.hasLast || snap.Seq > a.lastSeq) {
		a.hasLast = true
		a.lastSeq = snap.Seq
		a.lastObs = cloneObservation(obs)
		a.lastHints = hints
	}
	return AdaptedObservation{
		Observation:       obs,
		Diagnostics:       diags,
		TextHints:         hints,
		ConflictingDupSeq: conflictingDup,
	}
}

func obsPayloadEqual(a, b combat.Observation) bool {
	a.Fresh = false
	b.Fresh = false
	return reflect.DeepEqual(a, b)
}

func extractTextSignals(text string) TextSignals {
	if text == "" {
		return TextSignals{}
	}
	low := strings.ToLower(text)
	return TextSignals{
		DarknessOrBlind: hasObscuredVisionPhrase(low),
		DeathText:       strings.Contains(low, "you are dead!") || strings.Contains(low, "lie still; you are dead"),
		MenuText:        strings.Contains(low, "make your choice:") || strings.Contains(low, "1) enter the game"),
		FleeFailed:      strings.Contains(low, "panic!  you couldn't escape!") || strings.Contains(low, "panic! you couldn't escape!") || strings.Contains(low, "you attempt to flee but cannot!"),
		FleeSucceeded:   strings.Contains(low, "you flee head over heels."),
	}
}

func normalizePosition(raw string) string {
	p := strings.ToLower(strings.TrimSpace(raw))
	if p == "mortally_wounded" {
		return "mortally wounded"
	}
	return p
}

func isDownedPosition(pos string) bool {
	switch pos {
	case "dead", "mortally wounded", "incapacitated", "stunned":
		return true
	}
	return false
}

func cloneObservation(o combat.Observation) combat.Observation {
	out := o
	if o.Vitals != nil {
		v := *o.Vitals
		out.Vitals = &v
	}
	if o.Status != nil {
		s := *o.Status
		out.Status = &s
	}
	if o.Progression != nil {
		p := *o.Progression
		out.Progression = &p
	}
	out.Affects = cloneSlice(o.Affects)
	if o.Combat != nil {
		c := *o.Combat
		if o.Combat.HealthBucket != nil {
			b := *o.Combat.HealthBucket
			c.HealthBucket = &b
		}
		out.Combat = &c
	}
	if o.Equipment != nil {
		eq := make(map[string]combat.Item, len(o.Equipment))
		for k, v := range o.Equipment {
			eq[k] = v
		}
		out.Equipment = eq
	}
	out.Inventory = cloneSlice(o.Inventory)
	if o.Room != nil {
		r := *o.Room
		out.Room = &r
	}
	if o.Entities != nil {
		out.Entities = &combat.Entities{
			Players: cloneSlice(o.Entities.Players),
			Mobs:    cloneSlice(o.Entities.Mobs),
		}
	}
	return out
}

func cloneSlice[T any](s []T) []T {
	if s == nil {
		return nil
	}
	out := make([]T, len(s))
	copy(out, s)
	return out
}

// Do not carry GMCP destination numbers or arbitrary map keys into the pilot.
func visibleDirections(exits map[string]int) string {
	var dirs []string
	for _, d := range []string{"n", "e", "s", "w", "u", "d"} {
		if _, ok := exits[d]; ok {
			dirs = append(dirs, d)
		}
	}
	return strings.Join(dirs, " ")
}
