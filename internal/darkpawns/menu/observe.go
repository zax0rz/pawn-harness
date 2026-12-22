package menu

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/zax0rz/pawn-harness/internal/darkpawns/combat/replay"
	"github.com/zax0rz/pawn-harness/internal/options"
)

// ErrInvalidRow is returned when a dp-play-mcp JSON snapshot row cannot be
// decoded strictly. Error messages never echo raw input values, room numbers,
// or item vnums.
var ErrInvalidRow = errors.New("invalid snapshot row")

// Door is one player-visible door state for the current room (room number
// stripped). Name is "door" when the game text did not name it, and empty
// when the name was not a single safe ASCII identifier.
type Door struct {
	Direction string
	Name      string
	State     string
}

var (
	// canonicalShortDirs fixes deterministic exit and door ordering.
	canonicalShortDirs = []string{"n", "e", "s", "w", "u", "d"}

	shortToFullDir = map[string]string{
		"n": "north",
		"e": "east",
		"s": "south",
		"w": "west",
		"u": "up",
		"d": "down",
	}

	validPositions = map[string]bool{
		"dead":             true,
		"mortally wounded": true,
		"incapacitated":    true,
		"stunned":          true,
		"sleeping":         true,
		"resting":          true,
		"sitting":          true,
		"fighting":         true,
		"standing":         true,
	}

	// itemStopWords are common English articles, prepositions, and quantifiers
	// skipped when guessing an item keyword from its displayed name.
	itemStopWords = map[string]bool{
		"a":     true,
		"an":    true,
		"the":   true,
		"of":    true,
		"in":    true,
		"on":    true,
		"at":    true,
		"to":    true,
		"for":   true,
		"with":  true,
		"from":  true,
		"by":    true,
		"some":  true,
		"pair":  true,
		"set":   true,
		"piece": true,
		"bit":   true,
		"and":   true,
		"or":    true,
		"all":   true,
	}
)

// DefaultMaxOptions is a safety bound, not a menu size: recorded rows reach
// about fifty options. Use options.Groups to offer a short first choice.
const DefaultMaxOptions = 200

// FromRow strictly decodes one dp-play-mcp JSON snapshot row and builds its
// options.Menu using the default options configuration.
func FromRow(row []byte) (options.Menu, error) {
	return FromRowWithConfig(row, options.Config{})
}

// FromRowWithConfig strictly decodes one dp-play-mcp JSON snapshot row and
// builds its options.Menu with cfg.
func FromRowWithConfig(row []byte, cfg options.Config) (options.Menu, error) {
	snap, err := replay.DecodeWireSnapshot(row)
	if err != nil {
		return options.Menu{}, sanitizeDecodeError(err)
	}
	return FromSnapshot(snap, cfg), nil
}

// FromSnapshot maps a decoded WireSnapshot to an options.Observation and builds
// the resulting options.Menu with cfg.
func FromSnapshot(snap replay.WireSnapshot, cfg options.Config) options.Menu {
	if cfg.MaxOptions <= 0 {
		cfg.MaxOptions = DefaultMaxOptions
	}
	lookedDir, seen, looked := lookedToward(snap.Command, snap.Text)
	obs, doors := Observe(snap.State)
	// A room too dark to see sends no Room.Info. A player still knows the way
	// they came, and the exits command still lists the ways out. Like a door
	// read from a look, either lasts until the next command.
	if snap.State.Connected && snap.State.GMCPEnabled && !snap.State.Room.Known && !obs.Exits.Known {
		if exits, ok := listedExits(snap.Command, snap.Text); ok {
			obs.Exits = options.Known(exits)
		} else if back, ok := wayBack(snap.Command, snap.Text); ok {
			obs.Exits = options.Known([]string{back})
		}
	}
	g := Grammar()
	g.Verbs = append(g.Verbs, lookVerbs()...)
	if st := snap.State.Status; st.Known && st.Fresh && st.Value != nil && CanRecall(st.Value.Level) {
		g.Verbs = append(g.Verbs, recallVerb)
	}
	g.Verbs = append(g.Verbs, doorVerbs(doors)...)
	if looked {
		g.Verbs = append(g.Verbs, readDoorVerbs(lookedDir, seen, obs, doors)...)
	}
	return options.Build(obs, g, cfg)
}

// Observe maps a decoded WireStateSnapshot to mortal-visible options.Observation
// and current-room door states. Any stale, unknown, or malformed slot becomes
// Unknown (never empty). World identifiers (room numbers and item vnums) never
// appear in the returned values.
func Observe(state replay.WireStateSnapshot) (options.Observation, options.Observed[[]Door]) {
	if !state.Connected || !state.GMCPEnabled {
		return options.Observation{}, options.Unknown[[]Door]()
	}

	var obs options.Observation

	// 1. Posture (Char.Progression).
	progOK := state.Progression.Known && state.Progression.Fresh && state.Progression.Value != nil
	if progOK {
		pos := strings.ToLower(strings.TrimSpace(state.Progression.Value.Position))
		if validPositions[pos] {
			obs.Posture = options.Known(pos)
		}
	}

	// 2. Combat state (Char.Combat + Char.Progression coherence).
	combatOK := state.Combat.Known && state.Combat.Fresh && state.Combat.Value != nil
	switch {
	case combatOK && progOK:
		if state.Combat.Value.Fighting == state.Progression.Value.Fighting {
			obs.InCombat = options.Known(state.Combat.Value.Fighting)
		}
		// Contradictory fighting flags stay Unknown (fail closed).
	case combatOK:
		obs.InCombat = options.Known(state.Combat.Value.Fighting)
	case progOK:
		obs.InCombat = options.Known(state.Progression.Value.Fighting)
	}

	// 3. Resources (Char.Vitals).
	if state.Vitals.Known && state.Vitals.Fresh && state.Vitals.Value != nil {
		v := state.Vitals.Value
		if v.MaxHP > 0 && v.MaxMP >= 0 && v.MaxMV >= 0 {
			obs.Resources = options.Known(map[string]options.Resource{
				"hp": {Current: v.HP, Max: v.MaxHP},
				"mp": {Current: v.MP, Max: v.MaxMP},
				"mv": {Current: v.MV, Max: v.MaxMV},
			})
		}
	}

	// 4. Current room & doors (Room.Info + Room.Door).
	roomOK := state.Room.Known && state.Room.Fresh && state.Room.Value != nil &&
		state.Room.Value.Num > 0 && strings.TrimSpace(state.Room.Value.Name) != ""
	doors := options.Unknown[[]Door]()
	blockedDirs, openDirs := map[string]bool{}, map[string]bool{}
	if roomOK && state.Doors.Known && state.Doors.Fresh && state.Doors.Value != nil &&
		state.Doors.Value.Num > 0 && state.Doors.Value.Doors != nil &&
		state.Doors.Value.Num == state.Room.Value.Num {
		if parsed, ok := mapDoors(state.Doors.Value.Doors); ok {
			doors = options.Known(parsed)
			for _, d := range parsed {
				if d.State == "open" {
					openDirs[d.Direction] = true
				} else {
					blockedDirs[d.Direction] = true
				}
			}
		}
	}

	// 5. Exits (Room.Info.Exits minus closed/locked doors; destination vnums
	// stripped). Room.Info is not sent again when a door opens, so a door the
	// game reported open is an exit too.
	if roomOK && state.Room.Value.Exits != nil {
		if exits, ok := mapExits(state.Room.Value.Exits, blockedDirs, openDirs); ok {
			obs.Exits = options.Known(exits)
		}
	}

	// 6. Entities (Room.Entities tied to current room).
	entitiesOK := roomOK && state.Entities.Known && state.Entities.Fresh &&
		state.Entities.Value != nil && state.Entities.Value.Num > 0 &&
		state.Entities.Value.Num == state.Room.Value.Num

	var roomItems []replay.WireRoomItem
	if entitiesOK {
		e := state.Entities.Value
		if e.Mobs != nil {
			creatures := make([]options.Entity, 0, len(e.Mobs))
			for _, m := range e.Mobs {
				creatures = append(creatures, options.Entity{
					Keyword:  m.Target,
					Name:     sanitizeDisplayText(m.Name),
					IsPlayer: false,
				})
			}
			obs.Creatures = options.Known(creatures)
		}
		if e.Players != nil {
			players := make([]options.Entity, 0, len(e.Players))
			for _, p := range e.Players {
				players = append(players, options.Entity{
					Keyword:  strings.ToLower(strings.TrimSpace(p.Name)),
					Name:     sanitizeDisplayText(p.Name),
					IsPlayer: true,
				})
			}
			obs.Players = options.Known(players)
		}
		if e.Items != nil {
			roomItems = e.Items
			items := make([]options.Item, 0, len(e.Items))
			for _, it := range e.Items {
				items = append(items, options.Item{
					Keyword: it.Target,
					Name:    sanitizeDisplayText(it.Name),
				})
			}
			obs.RoomItems = options.Known(items)
		}
	}

	// 7. Inventory and Equipment (Char.Items.Inv / Char.Items.Eq).
	// GMCP does not carry typed item keywords for inventory or equipment; we
	// guess one keyword from the displayed name and skip any item whose guessed
	// keyword collides with a different visible item.
	invOK := state.Inventory.Known && state.Inventory.Fresh && state.Inventory.Value != nil
	eqOK := state.Equipment.Known && state.Equipment.Fresh && state.Equipment.Value != nil

	var invRaw []replay.WireItemEntry
	if invOK {
		invRaw = *state.Inventory.Value
	}
	var eqRaw map[string]replay.WireItemEntry
	if eqOK {
		eqRaw = *state.Equipment.Value
	}

	colliding := collidingItemKeywords(invRaw, eqRaw, roomItems)
	if invOK {
		inv := make([]options.Item, 0, len(invRaw))
		for _, it := range invRaw {
			kw := guessItemKeyword(it.Name)
			if kw == "" || colliding[kw] {
				continue
			}
			inv = append(inv, options.Item{
				Keyword: kw,
				Name:    sanitizeDisplayText(it.Name),
			})
		}
		obs.Inventory = options.Known(inv)
	}
	if eqOK {
		eq := make([]options.Item, 0, len(eqRaw))
		for _, slot := range slices.Sorted(maps.Keys(eqRaw)) {
			it := eqRaw[slot]
			kw := guessItemKeyword(it.Name)
			if kw == "" || colliding[kw] {
				continue
			}
			eq = append(eq, options.Item{
				Keyword: kw,
				Name:    sanitizeDisplayText(it.Name),
				Slot:    sanitizeDisplayText(slot),
			})
		}
		obs.Equipment = options.Known(eq)
	}

	// 8. Learned skills (Char.Skills; "not learned" entries are excluded).
	if state.Skills.Known && state.Skills.Fresh && state.Skills.Value != nil &&
		strings.TrimSpace(state.Skills.Value.Kind) != "" && state.Skills.Value.Skills != nil {
		learned := make([]string, 0, len(state.Skills.Value.Skills))
		for _, entry := range state.Skills.Value.Skills {
			name := strings.ToLower(strings.TrimSpace(entry.Name))
			prof := strings.TrimSpace(entry.Proficiency)
			if name == "" || prof == "" || strings.EqualFold(prof, "not learned") {
				continue
			}
			learned = append(learned, name)
		}
		obs.Skills = options.Known(learned)
	}

	return obs, doors
}

func mapDoors(raw map[string]replay.WireRoomDoor) ([]Door, bool) {
	for shortDir, door := range raw {
		if _, ok := shortToFullDir[shortDir]; !ok {
			return nil, false
		}
		switch door.State {
		case "open", "closed", "locked":
		default:
			return nil, false
		}
	}
	out := make([]Door, 0, len(raw))
	for _, shortDir := range canonicalShortDirs {
		door, ok := raw[shortDir]
		if !ok {
			continue
		}
		name := ""
		if candidate := strings.ToLower(strings.TrimSpace(door.Name)); candidate == "" {
			// The game reported a door without naming it. "door" is a guess,
			// and the word a player would try. A wrong one is refused.
			name = "door"
		} else if validDoorName(candidate) {
			name = candidate
		}
		out = append(out, Door{
			Direction: shortToFullDir[shortDir],
			Name:      name,
			State:     door.State,
		})
	}
	return out, true
}

func mapExits(raw map[string]int, blockedDirs, openDirs map[string]bool) ([]string, bool) {
	for shortDir := range raw {
		if _, ok := shortToFullDir[shortDir]; !ok {
			return nil, false
		}
	}
	out := make([]string, 0, len(raw))
	for _, shortDir := range canonicalShortDirs {
		fullDir := shortToFullDir[shortDir]
		if _, ok := raw[shortDir]; !ok && !openDirs[fullDir] {
			continue
		}
		if blockedDirs[fullDir] {
			continue
		}
		out = append(out, fullDir)
	}
	return out, true
}

// guessItemKeyword derives a best-effort single-word keyword from an item's
// displayed name.
//
// IMPORTANT: This is a guess. Dark Pawns GMCP Char.Items.Inv and Char.Items.Eq
// omit item keywords and send only displayed names (plus vnums, which are world
// identifiers and must never be used). Like a human player reading inventory
// text, this picks the last substantive ASCII word outside parenthetical or
// bracketed flags (e.g. "a short sword" -> "sword"). Names containing control
// bytes or command-separator metacharacters are rejected outright.
func guessItemKeyword(displayName string) string {
	if hasUnsafeChars(displayName) {
		return ""
	}
	cleaned := stripBracketedAnnotations(displayName)
	var candidate string
	for _, rawTok := range strings.Fields(cleaned) {
		tok := strings.ToLower(strings.Trim(rawTok, ".,!?:;\"'()[]{}"))
		if tok == "" || itemStopWords[tok] {
			continue
		}
		if !validSingleIdent(tok) {
			continue
		}
		candidate = tok
	}
	return candidate
}

// collidingItemKeywords reports guessed keywords shared by two or more
// different visible items (comparing normalized display names across inventory,
// equipment, and visible room items). Callers skip any inventory or equipment
// item whose guessed keyword collides rather than arbitrarily picking one.
func collidingItemKeywords(inv []replay.WireItemEntry, eq map[string]replay.WireItemEntry, room []replay.WireRoomItem) map[string]bool {
	namesByKW := make(map[string]map[string]bool)
	record := func(kw, displayName string) {
		if kw == "" {
			return
		}
		norm := normalizeItemName(displayName)
		if norm == "" {
			return
		}
		set := namesByKW[kw]
		if set == nil {
			set = make(map[string]bool)
			namesByKW[kw] = set
		}
		set[norm] = true
	}

	for _, it := range inv {
		record(guessItemKeyword(it.Name), it.Name)
	}
	for _, it := range eq {
		record(guessItemKeyword(it.Name), it.Name)
	}
	for _, it := range room {
		base := baseTargetWord(it.Target)
		if validSingleIdent(base) {
			record(base, it.Name)
		}
	}

	colliding := make(map[string]bool)
	for kw, names := range namesByKW {
		if len(names) > 1 {
			colliding[kw] = true
		}
	}
	return colliding
}

func normalizeItemName(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

func baseTargetWord(target string) string {
	t := strings.TrimSpace(target)
	if _, after, ok := strings.Cut(t, "."); ok {
		t = after
	}
	return strings.ToLower(t)
}

func stripBracketedAnnotations(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	parenDepth, bracketDepth := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			parenDepth++
			b.WriteByte(' ')
		case ')':
			if parenDepth > 0 {
				parenDepth--
			}
			b.WriteByte(' ')
		case '[':
			bracketDepth++
			b.WriteByte(' ')
		case ']':
			if bracketDepth > 0 {
				bracketDepth--
			}
			b.WriteByte(' ')
		default:
			if parenDepth == 0 && bracketDepth == 0 {
				b.WriteByte(s[i])
			}
		}
	}
	return b.String()
}

func hasUnsafeChars(s string) bool {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b < 0x20 || b > 0x7e {
			return true
		}
		switch b {
		case ';', '|', '&', '$', '`', '\\':
			return true
		}
	}
	return false
}

func validDoorName(s string) bool {
	return validSingleIdent(s) && s != "all"
}

func validSingleIdent(s string) bool {
	if !options.ValidKeyword(s) {
		return false
	}
	// Reject numeric-prefixed forms (e.g. "2.sword") for single-word names.
	return !strings.ContainsRune(s, '.')
}

func sanitizeDisplayText(s string) string {
	var b strings.Builder
	for i := 0; i < len(s) && b.Len() < 128; i++ {
		if s[i] >= 0x20 && s[i] <= 0x7e {
			b.WriteByte(s[i])
		}
	}
	return strings.TrimSpace(b.String())
}

// sanitizeDecodeError maps a replay decode error to a safe static error that
// never includes raw JSON tokens, room numbers, or item vnums.
func sanitizeDecodeError(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	for _, slot := range []string{"vitals", "status", "progression", "affects", "combat", "skills", "inventory", "equipment", "room", "doors", "entities"} {
		if strings.Contains(msg, `slot "`+slot+`"`) {
			return fmt.Errorf("%w: malformed %s slot", ErrInvalidRow, slot)
		}
	}
	return ErrInvalidRow
}
