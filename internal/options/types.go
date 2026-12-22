package options

// Observed distinguishes an unknown group (Known == false) from a known value
// (Known == true), including a known empty slice, map, or zero value.
type Observed[T any] struct {
	Known bool
	Value T
}

func Known[T any](v T) Observed[T] { return Observed[T]{Known: true, Value: v} }
func Unknown[T any]() Observed[T]  { return Observed[T]{} }

// Observation is the mortal-visible state at one decision point.
// World identifiers (room numbers, item vnums) are excluded by design.
type Observation struct {
	Posture   Observed[string]
	InCombat  Observed[bool]
	Exits     Observed[[]string]
	Creatures Observed[[]Entity]
	Players   Observed[[]Entity]
	RoomItems Observed[[]Item]
	Inventory Observed[[]Item]
	Equipment Observed[[]Item]
	Skills    Observed[[]string]
	Resources Observed[map[string]Resource]
}

type (
	// Entity is a visible creature or player; Name is untrusted display text.
	Entity struct {
		Keyword, Name string
		IsPlayer      bool
	}
	// Item is a visible room, inventory, or equipped item; Name is untrusted text.
	Item       struct{ Keyword, Name, Slot string }
	Resource   struct{ Current, Max int }
	TargetKind string
	CombatRule string
	ReasonCode string
	MenuStatus string
	// Grammar is the adapter's command vocabulary. GroupWords are extra
	// keywords that address several targets at once; "all" is always refused.
	Grammar struct {
		Verbs      []Verb
		GroupWords []string
	}
	Config struct{ MaxOptions int }
	// Verb defines one adapter-supplied command and its evidence requirements.
	Verb struct {
		Command, Description, RequiredSkill string
		Target                              TargetKind
		RequiredPostures                    []string
		Combat                              CombatRule
		MinResources                        map[string]int
		Attack                              bool
		// Source names the evidence for a TargetNone verb the adapter built
		// from an observation, such as a door. Empty uses the conditions met.
		Source string
	}
	Option struct {
		Command, Description, Source, Verb, Target string
		TargetKind                                 TargetKind
		Attack                                     bool
	}
	Reason struct {
		Code                ReasonCode
		Verb, Field, Detail string
	}
	Rule struct {
		Name     string
		Withhold func(obs Observation, opt Option) (bool, string)
	}
	WithheldOption struct {
		Option       Option
		Rule, Reason string
	}
	// Group is one first choice: a verb and the options that complete it.
	Group struct {
		Name    string
		Options []Option
	}
	Menu struct {
		Options                        []Option
		Withheld                       []WithheldOption
		Reasons                        []Reason
		Status                         MenuStatus
		Notice                         string
		Truncated                      bool
		TruncatedCount, TruncatedExits int
	}
)

const (
	TargetNone      TargetKind = "none"
	TargetExit      TargetKind = "exit"
	TargetCreature  TargetKind = "creature"
	TargetPlayer    TargetKind = "player"
	TargetRoomItem  TargetKind = "room_item"
	TargetInventory TargetKind = "inventory"
	TargetEquipment TargetKind = "equipment"
	TargetSkill     TargetKind = "skill"

	CombatForbidden CombatRule = "forbidden" // default when empty: out of combat only
	CombatOnly      CombatRule = "only"      // in combat only
	CombatAllowed   CombatRule = "allowed"   // allowed in or out of combat

	ReasonUnknownEvidence       ReasonCode = "unknown_evidence"
	ReasonInvalidKeyword        ReasonCode = "invalid_keyword"
	ReasonInvalidGrammar        ReasonCode = "invalid_grammar"
	ReasonPlayerAttackForbidden ReasonCode = "player_attack_forbidden"
	ReasonExitsTruncated        ReasonCode = "exits_truncated"

	StatusEmpty  MenuStatus = "empty"
	StatusSingle MenuStatus = "single"
	StatusReady  MenuStatus = "ready"
)
