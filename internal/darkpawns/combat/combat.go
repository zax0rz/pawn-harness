package combat

import (
	"errors"
	"regexp"
	"strings"
)

// Phase is the pilot's situation after the latest accepted observation.
type Phase string

const (
	PhaseStart   Phase = "start"   // no observation accepted yet
	PhaseIdle    Phase = "idle"    // healthy, standing and not fighting; a kill may be approved
	PhasePending Phase = "pending" // kill approved; the game has not reported fighting yet
	PhaseEngaged Phase = "engaged" // fighting the approved target within the HP budget
	PhaseEscape  Phase = "escape"  // low HP or an unexpected opponent; only flee is approved
	PhaseRecover Phase = "recover" // not fighting; rest until recovered, then stand
	PhaseHalted  Phase = "halted"  // terminal; nothing further is approved
)

// Action is a policy proposal. Nothing here is executed by this package.
type Action string

const (
	ActionKill  Action = "kill"
	ActionFlee  Action = "flee"
	ActionRest  Action = "rest"
	ActionStand Action = "stand"
	ActionWait  Action = "wait"
)

// Reason codes for rejected observations and held proposals. A held proposal
// never carries a command.
const (
	ReasonInvalidConfig            = "invalid_config"
	ReasonHalted                   = "halted"
	ReasonNoObservation            = "no_observation"
	ReasonObservationRejected      = "observation_rejected"
	ReasonDisconnected             = "disconnected"
	ReasonStaleObservation         = "stale_observation"
	ReasonDuplicateObservation     = "duplicate_observation"
	ReasonUnknownVitals            = "unknown_vitals"
	ReasonInvalidVitals            = "invalid_vitals"
	ReasonUnknownStatus            = "unknown_status"
	ReasonInvalidStatus            = "invalid_status"
	ReasonUnknownProgression       = "unknown_progression"
	ReasonInvalidProgression       = "invalid_progression"
	ReasonUnknownPosition          = "unknown_position"
	ReasonUnknownCombat            = "unknown_combat"
	ReasonInvalidCombat            = "invalid_combat"
	ReasonContradictoryObservation = "contradictory_observation"
	ReasonUnknownRoom              = "unknown_room"
	ReasonStaleProposal            = "stale_proposal"
	ReasonInvalidProposal          = "invalid_proposal"
	ReasonDuplicateCommand         = "duplicate_command"
	ReasonPending                  = "pending"
	ReasonAlreadyFighting          = "already_fighting"
	ReasonFighting                 = "fighting"
	ReasonFleeRequired             = "flee_required"
	ReasonLowHPFleeRequired        = "low_hp_flee_required"
	ReasonFleeNotRequired          = "flee_not_required"
	ReasonRecovering               = "recovering"
	ReasonTooExhausted             = "too_exhausted"
	ReasonAlreadyResting           = "already_resting"
	ReasonUnnecessaryAction        = "unnecessary_action"
	ReasonTargetNotVisible         = "target_not_visible"
	ReasonUnsafeTarget             = "unsafe_target"
	ReasonMissingWeapon            = "missing_weapon"
	ReasonPostureNotStanding       = "posture_not_standing"
)

// Halt reasons. A halted state is terminal for the life of the pilot.
const (
	ReasonCharacterDead      = "character_dead"
	ReasonCharacterDown      = "character_down"
	ReasonLevelReached       = "level_reached"
	ReasonFleeExhausted      = "flee_exhausted"
	ReasonCombatStalled      = "combat_stalled"
	ReasonEngageUnconfirmed  = "engage_unconfirmed"
	ReasonRecoveryUnsafe     = "recovery_unsafe"
	ReasonPostureUnavailable = "posture_unavailable"
	ReasonUnexpectedCombat   = "unexpected_combat"
	ReasonNoProgress         = "no_progress"
	ReasonBudgetExhausted    = "budget_exhausted"
)

// Config bounds the pilot. Every Max field is an upper bound on a tolerated
// count; reaching past it halts the pilot.
type Config struct {
	// SafeTargets lists base mob keywords, matched case-insensitively against
	// Room.Entities mobs[].target without its numeric prefix. Anything else is
	// an unsafe target. The list must be nonempty.
	SafeTargets []string
	// RestNear lists idle mob keywords tolerated during recovery only.
	// A nil slice keeps the pilot default of trusting SafeTargets.
	RestNear []string
	// GoalLevel halts with level_reached once Char.Status.level reaches it.
	GoalLevel int
	// FleeBelowPct: at or below this HP percent while fighting, only flee is
	// approved.
	FleeBelowPct int
	// RecoverToPct: rest until HP percent reaches this, then stand.
	RecoverToPct int
	// MinMovement holds a new fight, and asks for rest, below this many
	// movement points. The game refuses to flee or walk without them. Zero
	// disables the reserve.
	MinMovement int
	// RequireWeapon refuses kill while Char.Items.Eq has no wield slot.
	RequireWeapon bool
	// AllowEarlyFlee lets the policy leave a fight above FleeBelowPct. Off by
	// default. An approved early flee is a commitment: if it fails, the pilot
	// stays in escape and MaxFleeAttempts applies.
	AllowEarlyFlee bool
	// MaxFleeAttempts is the most flee commands approved in one fight. The
	// observation that shows the last one failed halts with flee_exhausted.
	MaxFleeAttempts int
	// MaxFightingObs bounds observations in one fight (combat_stalled).
	MaxFightingObs int
	// MaxPendingObs bounds observations after an approved kill that still do
	// not show fighting or any experience gain (engage_unconfirmed).
	MaxPendingObs int
	// MaxUnverifiedEnds bounds fights that end with no visible experience
	// gain (no_progress).
	MaxUnverifiedEnds int
	// MaxCommands bounds approved commands (budget_exhausted).
	MaxCommands int
	// MaxObservations bounds accepted observations (budget_exhausted).
	MaxObservations int
}

// DefaultConfig returns the pilot's starting bounds. SafeTargets is empty and
// must be supplied by the operator; New rejects an empty list.
func DefaultConfig() Config {
	return Config{
		GoalLevel:         2,
		FleeBelowPct:      25,
		RecoverToPct:      90,
		MinMovement:       20,
		RequireWeapon:     true,
		MaxFleeAttempts:   3,
		MaxFightingObs:    60,
		MaxPendingObs:     3,
		MaxUnverifiedEnds: 3,
		MaxCommands:       40,
		MaxObservations:   500,
	}
}

var errInvalidConfig = errors.New("combat: invalid config")

// keywordPattern accepts an optional numeric disambiguation prefix and one
// lowercase keyword. Nothing else can reach a command.
var keywordPattern = regexp.MustCompile(`^(?:[1-9][0-9]{0,2}\.)?([a-z][a-z0-9_]{0,31})$`)

// keyword returns the base keyword of a target string.
func keyword(s string) (string, bool) {
	m := keywordPattern.FindStringSubmatch(strings.ToLower(s))
	if m == nil {
		return "", false
	}
	return m[1], true
}

type config struct {
	restNear          map[string]bool
	safe              map[string]bool
	goalLevel         int
	fleeBelowPct      int
	recoverToPct      int
	minMovement       int
	requireWeapon     bool
	allowEarlyFlee    bool
	maxFleeAttempts   int
	maxFightingObs    int
	maxPendingObs     int
	maxUnverifiedEnds int
	maxCommands       int
	maxObservations   int
}

func (c Config) validate() (config, error) {
	out := config{
		safe:              make(map[string]bool, len(c.SafeTargets)),
		goalLevel:         c.GoalLevel,
		fleeBelowPct:      c.FleeBelowPct,
		recoverToPct:      c.RecoverToPct,
		minMovement:       c.MinMovement,
		requireWeapon:     c.RequireWeapon,
		allowEarlyFlee:    c.AllowEarlyFlee,
		maxFleeAttempts:   c.MaxFleeAttempts,
		maxFightingObs:    c.MaxFightingObs,
		maxPendingObs:     c.MaxPendingObs,
		maxUnverifiedEnds: c.MaxUnverifiedEnds,
		maxCommands:       c.MaxCommands,
		maxObservations:   c.MaxObservations,
	}
	if len(c.SafeTargets) == 0 || c.GoalLevel < 2 ||
		c.FleeBelowPct <= 0 || c.FleeBelowPct >= 100 ||
		c.RecoverToPct <= c.FleeBelowPct || c.RecoverToPct > 100 || c.MinMovement < 0 ||
		c.MaxFleeAttempts < 1 || c.MaxFightingObs < 1 || c.MaxPendingObs < 1 ||
		c.MaxUnverifiedEnds < 1 || c.MaxCommands < 1 || c.MaxObservations < 1 {
		return config{}, errInvalidConfig
	}
	for _, t := range c.SafeTargets {
		k, ok := keyword(t)
		if !ok || k != t {
			return config{}, errInvalidConfig
		}
		out.safe[k] = true
	}
	out.restNear = out.safe
	if c.RestNear != nil {
		out.restNear = map[string]bool{}
		for _, t := range c.RestNear {
			k, ok := keyword(t)
			if !ok || k != t {
				return config{}, errInvalidConfig
			}
			out.restNear[k] = true
		}
	}
	return out, nil
}

// Vitals mirrors GMCP Char.Vitals.
type Vitals struct {
	HP    int `json:"hp"`
	MaxHP int `json:"maxhp"`
	MP    int `json:"mp"`
	MaxMP int `json:"maxmp"`
	MV    int `json:"mv"`
	MaxMV int `json:"maxmv"`
}

// Status mirrors GMCP Char.Status.
type Status struct {
	Name  string `json:"name"`
	Level int    `json:"level"`
	Race  string `json:"race"`
	Class string `json:"class"`
	Gold  int    `json:"gold"`
}

// Progression mirrors GMCP Char.Progression. TNL is experience remaining to
// the next level.
type Progression struct {
	Exp       int    `json:"exp"`
	TNL       int    `json:"tnl"`
	BankGold  int    `json:"bank_gold"`
	Alignment int    `json:"alignment"`
	Position  string `json:"position"`
	Fighting  bool   `json:"fighting"`
}

// Combat mirrors GMCP Char.Combat. HealthBucket is the server's qualitative
// 0-7 band and Condition its text. The server never sends exact opponent hit
// points and this package has no field for them. The pilot records both for
// evidence and makes no decision from them.
type Combat struct {
	Fighting     bool   `json:"fighting"`
	Target       string `json:"target,omitempty"`
	Condition    string `json:"condition,omitempty"`
	HealthBucket *int   `json:"health_bucket,omitempty"`
}

// Item mirrors one GMCP Char.Items.Inv entry or equipment slot.
type Item struct {
	Name string `json:"name"`
}

// Room mirrors the player-visible parts of GMCP Room.Info. The room number
// and exit destinations are world identifiers and are deliberately absent.
type Room struct {
	// Directions contains only visible exit labels in canonical order.
	// Doors can change, so compare it as relocation evidence only in context.
	Directions  string `json:"directions,omitempty"`
	Name        string `json:"name"`
	Area        string `json:"area"`
	Environment string `json:"environment"`
}

// Player mirrors one GMCP Room.Entities players entry.
type Player struct {
	Name     string `json:"name"`
	Position string `json:"position"`
	Fighting bool   `json:"fighting"`
}

// Mob mirrors one GMCP Room.Entities mobs entry. Target is the disambiguated
// keyword the game accepts, for example "2.rat".
type Mob struct {
	Name     string `json:"name"`
	Target   string `json:"target"`
	Fighting bool   `json:"fighting"`
}

// Entities mirrors GMCP Room.Entities.
type Entities struct {
	Players []Player `json:"players"`
	Mobs    []Mob    `json:"mobs"`
}

// Observation is one player-visible snapshot handed to the pilot by the
// adapter. Pointer and map fields are nil when the adapter has no current
// value; the pilot fails closed on every one of them. Seq must increase,
// Fresh means the adapter considers the snapshot current, and Connected that
// the game link is up. Only values a mortal character can see belong here.
type Observation struct {
	// ServerEscape requires both the automatic flee messages and refreshed
	// evidence of relocation and combat ending in the same observation.
	ServerEscape bool
	Seq          uint64
	Fresh        bool
	Connected    bool
	Vitals       *Vitals
	Status       *Status
	Progression  *Progression
	Affects      []string
	Combat       *Combat
	Equipment    map[string]Item
	Inventory    []Item
	Room         *Room
	Entities     *Entities
}

// Proposal is one policy decision bound to the observation it was based on.
// Target is required for kill and must be empty otherwise.
type Proposal struct {
	Seq    uint64
	Action Action
	Target string
}

// EffectKind distinguishes the two event kinds in Effect.
type EffectKind string

const (
	EffectObservation EffectKind = "observation"
	EffectProposal    EffectKind = "proposal"
)

// Effect is the outcome of one reducer step. For an observation, Accepted
// means it replaced the pilot's view; a halt reason appears in Reason and
// Halt while Accepted stays true. For a proposal, Accepted means approved and
// Command is the exact game command the adapter may send; a held proposal has
// Reason set and no Command. Wait is approved with an empty Command.
type Effect struct {
	Kind     EffectKind
	Accepted bool
	Reason   string
	Halt     string
	Action   Action
	Command  string
	Phase    Phase
}

// Event is a sealed reducer input. Use Observed or Proposed.
type Event interface{ isEvent() }

type observedEvent struct{ Observation }
type proposedEvent struct{ Proposal }

// Observed wraps an observation snapshot.
func Observed(o Observation) Event { return observedEvent{o} }

// Proposed wraps a policy proposal.
func Proposed(p Proposal) Event { return proposedEvent{p} }

func (observedEvent) isEvent() {}
func (proposedEvent) isEvent() {}

// State is the pilot's complete state. It is a value: every step returns a new
// State and leaves the input untouched. The zero State is invalid and holds
// everything. Construct with New.
type State struct {
	cfg   config
	valid bool

	Phase      Phase
	HaltReason string
	LastSeq    uint64

	// ready is false until an observation is accepted and after any rejected
	// observation other than an exact duplicate of the current one.
	ready    bool
	view     view
	obsCount int

	// Engagement record.
	TargetKeyword string // approved keyword, or empty when the mob engaged first
	TargetName    string // Char.Combat target name the pilot is fighting
	engageExp     int
	engageTNL     int
	engageLevel   int

	pendingObs      int
	fightingObs     int
	fleeOutstanding bool
	roomAtFlee      Room
	unexpected      bool
	approvedSeq     uint64

	// GoalReached records that an accepted observation showed the goal level,
	// even if the pilot is still fighting or later halts for another reason.
	GoalReached bool

	// Counters for the report.
	FleeAttempts   int
	EarlyFlees     int
	FailedFlees    int
	Kills          int
	ServerEscapes  int
	Escapes        int
	UnverifiedEnds int
	FleeMoved      bool
	Commands       int
}

// New validates cfg and returns a pilot in PhaseStart.
func New(cfg Config) (State, error) {
	c, err := cfg.validate()
	if err != nil {
		return State{}, err
	}
	return State{cfg: c, valid: true, Phase: PhaseStart}, nil
}

// view is the pilot's copy of the last accepted observation. It holds only
// player-visible values and no world identifiers.
type view struct {
	hp, maxHP int
	mv        int
	position  string
	fighting  bool
	target    string
	condition string
	room      Room
	level     int
	tnl       int
	exp       int
	wielding  bool
	mobs      []Mob
	players   []Player
}

func snapshot(o Observation) view {
	v := view{
		hp:        o.Vitals.HP,
		maxHP:     o.Vitals.MaxHP,
		mv:        o.Vitals.MV,
		position:  canonical(o.Progression.Position),
		fighting:  o.Combat.Fighting,
		target:    o.Combat.Target,
		condition: o.Combat.Condition,
		room:      *o.Room,
		level:     o.Status.Level,
		tnl:       o.Progression.TNL,
		exp:       o.Progression.Exp,
		wielding:  strings.TrimSpace(o.Equipment["wield"].Name) != "",
	}
	v.mobs = append([]Mob(nil), o.Entities.Mobs...)
	v.players = append([]Player(nil), o.Entities.Players...)
	return v
}

var positions = map[string]bool{
	"dead": true, "mortally wounded": true, "incapacitated": true, "stunned": true,
	"sleeping": true, "resting": true, "sitting": true, "fighting": true, "standing": true,
}

func canonical(raw string) string {
	p := strings.ToLower(strings.TrimSpace(raw))
	if p == "mortally_wounded" {
		p = "mortally wounded"
	}
	if positions[p] {
		return p
	}
	return ""
}

// Reduce applies one event. It is pure: no I/O, clock, randomness or shared
// state, and the inputs are never modified.
func Reduce(s State, ev Event) (State, Effect) {
	switch e := ev.(type) {
	case observedEvent:
		return Observe(s, e.Observation)
	case proposedEvent:
		return Guard(s, e.Proposal)
	}
	return s, Effect{Kind: EffectObservation, Reason: ReasonInvalidProposal, Phase: s.Phase}
}

// Observe folds one snapshot into the state or rejects it without change
// other than marking the state not ready for proposals.
func Observe(s State, o Observation) (State, Effect) {
	eff := Effect{Kind: EffectObservation, Phase: s.Phase}
	if s.Phase == PhaseHalted {
		eff.Reason, eff.Halt = ReasonHalted, s.HaltReason
		return s, eff
	}
	if !s.valid {
		eff.Reason = ReasonInvalidConfig
		return s, eff
	}
	reason, duplicate := s.reject(o)
	if reason != "" {
		eff.Reason = reason
		if !duplicate {
			s.ready = false
		}
		return s, eff
	}
	if s.obsCount >= s.cfg.maxObservations {
		return s.halt(ReasonBudgetExhausted, eff, true)
	}
	s.obsCount++
	s.LastSeq = o.Seq
	s.ready = true
	previousRoom := s.view.room
	s.view = snapshot(o)
	s.GoalReached = s.GoalReached || s.view.level >= s.cfg.goalLevel
	if o.ServerEscape && !s.view.fighting && !s.fleeOutstanding && previousRoom.Name != "" && previousRoom != s.view.room &&
		(s.Phase == PhaseEngaged || s.Phase == PhasePending || s.Phase == PhaseEscape) {
		s.ServerEscapes++
		s.FleeMoved = true
		if s.unexpected {
			return s.halt(ReasonUnexpectedCombat, eff, true)
		}
		s = s.clearEngagement()
		s.Phase = PhaseRecover
	}
	eff.Accepted = true

	// Settle fight evidence first so the kill that reaches the goal counts,
	// then let a downed character, or the goal once out of combat, override
	// any other halt.
	s, reason = s.step()
	if t := s.terminal(); t != "" {
		return s.halt(t, eff, true)
	}
	if reason != "" {
		return s.halt(reason, eff, true)
	}
	eff.Phase = s.Phase
	return s, eff
}

// reject classifies a snapshot the pilot must not use. duplicate reports an
// exact repeat of the current sequence, which carries no new information.
func (s State) reject(o Observation) (reason string, duplicate bool) {
	switch {
	case o.Seq == s.LastSeq && s.LastSeq != 0:
		return ReasonDuplicateObservation, true
	case !o.Connected:
		return ReasonDisconnected, false
	case o.Seq == 0 || o.Seq < s.LastSeq:
		return ReasonStaleObservation, false
	case !o.Fresh:
		return ReasonStaleObservation, false
	case o.Vitals == nil:
		return ReasonUnknownVitals, false
	case o.Status == nil:
		return ReasonUnknownStatus, false
	case o.Progression == nil:
		return ReasonUnknownProgression, false
	case o.Combat == nil:
		return ReasonUnknownCombat, false
	case o.Room == nil || o.Entities == nil:
		return ReasonUnknownRoom, false
	}
	v, st, pr, cb := o.Vitals, o.Status, o.Progression, o.Combat
	switch {
	case v.MaxHP <= 0 || v.HP < 0 || v.HP > v.MaxHP ||
		v.MaxMP < 0 || v.MP < 0 || v.MP > v.MaxMP ||
		v.MaxMV < 0 || v.MV < 0 || v.MV > v.MaxMV:
		return ReasonInvalidVitals, false
	case st.Level < 1:
		return ReasonInvalidStatus, false
	case pr.Exp < 0 || pr.TNL < 0:
		return ReasonInvalidProgression, false
	case canonical(pr.Position) == "":
		return ReasonUnknownPosition, false
	}
	if down(canonical(pr.Position)) {
		// A downed character halts the pilot regardless of any other field.
		return "", false
	}
	switch {
	case cb.Fighting != pr.Fighting || cb.Fighting != (canonical(pr.Position) == "fighting"):
		return ReasonContradictoryObservation, false
	case cb.HealthBucket != nil && (*cb.HealthBucket < 0 || *cb.HealthBucket > 7):
		return ReasonInvalidCombat, false
	case cb.Fighting && strings.TrimSpace(cb.Target) == "":
		return ReasonUnknownCombat, false
	}
	return "", false
}

func (s State) halt(reason string, eff Effect, accepted bool) (State, Effect) {
	s.Phase = PhaseHalted
	s.HaltReason = reason
	s.ready = false
	eff.Accepted = accepted
	eff.Reason = reason
	eff.Halt = reason
	eff.Phase = PhaseHalted
	eff.Command = ""
	return s, eff
}

func down(pos string) bool {
	switch pos {
	case "dead", "mortally wounded", "incapacitated", "stunned":
		return true
	}
	return false
}

// terminal reports conditions that end the pilot regardless of phase.
func (s State) terminal() string {
	switch s.view.position {
	case "dead":
		return ReasonCharacterDead
	case "mortally wounded", "incapacitated", "stunned":
		return ReasonCharacterDown
	}
	if s.view.hp <= 0 {
		return ReasonCharacterDown
	}
	// Reaching the goal mid-fight must not strip the character's guard: a
	// halted pilot cannot flee. Halt for success once the fight has ended.
	if !s.view.fighting && s.view.level >= s.cfg.goalLevel {
		return ReasonLevelReached
	}
	return ""
}

func (s State) lowHP() bool { return s.view.hp*100 <= s.view.maxHP*s.cfg.fleeBelowPct }
func (s State) tired() bool { return s.view.mv < s.cfg.minMovement }
func (s State) recovered() bool {
	return !s.tired() && s.view.hp*100 >= s.view.maxHP*s.cfg.recoverToPct
}

// step applies the phase rules for an accepted, non-terminal snapshot.
func (s State) step() (State, string) {
	if s.view.fighting {
		return s.inFight()
	}
	return s.outOfFight()
}

func (s State) fightStart() State {
	s.fightingObs = 1
	s.FleeAttempts = 0
	s.FailedFlees = 0
	s.fleeOutstanding = false
	return s
}

func (s State) beginEngagement() State {
	s.engageExp, s.engageTNL, s.engageLevel = s.view.exp, s.view.tnl, s.view.level
	return s
}

func (s State) toEscape() State {
	s.Phase = PhaseEscape
	return s
}

// kindOf returns the base keyword of an allow-listed visible mob with that
// name. Unseen, unnamed and unlisted mobs return false.
func (s State) kindOf(name string) (string, bool) {
	if name == "" || strings.EqualFold(name, "someone") || s.isPlayerName(name) {
		return "", false
	}
	for _, m := range s.view.mobs {
		if !strings.EqualFold(m.Name, name) {
			continue
		}
		if k, ok := keyword(m.Target); ok && s.cfg.safe[k] {
			return k, true
		}
	}
	return "", false
}

// A different allowed opponent still changes the risk of this engagement.
func (s State) targetMatches(name string) bool {
	return s.TargetName != "" && strings.EqualFold(name, s.TargetName) && !s.isPlayerName(name)
}

func (s State) inFight() (State, string) {
	switch s.Phase {
	case PhasePending:
		s = s.fightStart()
		if s.targetMatches(s.view.target) {
			s.Phase, s.TargetName = PhaseEngaged, s.view.target
		} else {
			s = s.toEscape()
			s.unexpected = true
		}
	case PhaseEngaged:
		s.fightingObs++
		if !s.targetMatches(s.view.target) {
			s = s.toEscape()
			s.unexpected = true
		} else {
			s.TargetName = s.view.target
		}
	case PhaseEscape:
		s.fightingObs++
		if s.fleeOutstanding {
			s.fleeOutstanding = false
			s.FailedFlees++
			if s.FailedFlees >= s.cfg.maxFleeAttempts {
				return s, ReasonFleeExhausted
			}
		}
	default: // start, idle, recover: something attacked without an approved kill
		s = s.fightStart().beginEngagement()
		if _, ok := s.kindOf(s.view.target); ok {
			// A listed mob engaged first; adopt the fight unless HP is already low.
			s.TargetName = s.view.target
			if s.lowHP() {
				s = s.toEscape()
			} else {
				s.Phase = PhaseEngaged
			}
		} else {
			s = s.toEscape()
			s.unexpected = true
		}
	}
	if s.Phase == PhaseEngaged && s.lowHP() {
		s = s.toEscape()
	}
	if s.fightingObs > s.cfg.maxFightingObs {
		return s, ReasonCombatStalled
	}
	return s, ""
}

// xpGained reports player-visible experience evidence since engagement.
func (s State) xpGained() bool {
	return s.view.level > s.engageLevel || s.view.tnl < s.engageTNL || s.view.exp > s.engageExp
}

func (s State) clearEngagement() State {
	s.TargetKeyword, s.TargetName = "", ""
	s.unexpected = false
	s.fleeOutstanding = false
	return s
}

// roomSafeForRecovery reports whether every visible mob is allow-listed and
// nobody in the room is fighting.
func (s State) roomSafeForRecovery() bool {
	for _, player := range s.view.players {
		if player.Fighting {
			return false
		}
	}
	for _, m := range s.view.mobs {
		k, ok := keyword(m.Target)
		if m.Fighting || !ok || !s.cfg.restNear[k] {
			return false
		}
	}
	return true
}

func (s State) outOfFight() (State, string) {
	if s.Phase == PhasePending && s.xpGained() {
		// The opening blow can end the fight before the game ever reports one.
		// Experience since the kill was sent shows the fight happened.
		s.Phase = PhaseEngaged
	}
	switch s.Phase {
	case PhasePending:
		// The kill was sent but the game has not shown fighting yet. Keep
		// waiting within budget rather than sending another command.
		s.pendingObs++
		if s.pendingObs > s.cfg.maxPendingObs {
			return s, ReasonEngageUnconfirmed
		}
		return s, ""
	case PhaseEngaged:
		if s.xpGained() {
			s.Kills++
		} else {
			s.UnverifiedEnds++
		}
		s = s.clearEngagement()
		s.Phase = PhaseRecover
	case PhaseEscape:
		if s.fleeOutstanding {
			s.fleeOutstanding = false
			s.Escapes++
			s.FleeMoved = s.FleeMoved || (s.roomAtFlee.Name != "" && s.view.room != s.roomAtFlee)
		}
		// Damage grants XP before combat ends. An escape never proves a kill.
		if s.unexpected {
			return s, ReasonUnexpectedCombat
		}
		s = s.clearEngagement()
		s.Phase = PhaseRecover
	}

	if s.view.position == "sleeping" {
		return s, ReasonPostureUnavailable
	}
	if !s.recovered() {
		if !s.roomSafeForRecovery() {
			return s, ReasonRecoveryUnsafe
		}
		s.Phase = PhaseRecover
	} else if s.view.position == "standing" {
		s.Phase = PhaseIdle
	} else {
		s.Phase = PhaseRecover // healthy but resting or sitting; stand first
	}
	if s.UnverifiedEnds > s.cfg.maxUnverifiedEnds {
		return s, ReasonNoProgress
	}
	return s, ""
}

// Report is the player-visible summary a supervisor may read. It carries no
// world identifiers, no opponent numbers and nothing the character cannot see.
type Report struct {
	Phase                Phase  `json:"phase"`
	HaltReason           string `json:"halt_reason,omitempty"`
	GoalReached          bool   `json:"goal_reached,omitempty"`
	Level                int    `json:"level"`
	TNL                  int    `json:"tnl"`
	HP                   int    `json:"hp"`
	MaxHP                int    `json:"maxhp"`
	Position             string `json:"position,omitempty"`
	Fighting             bool   `json:"fighting"`
	Target               string `json:"target,omitempty"`
	TargetCondition      string `json:"target_condition,omitempty"`
	RoomChangedAfterFlee bool   `json:"room_changed_after_flee,omitempty"`
	Kills                int    `json:"kills"`
	ServerEscapes        int    `json:"server_escapes"`
	Escapes              int    `json:"escapes"`
	FleeAttempts         int    `json:"flee_attempts"`
	EarlyFlees           int    `json:"early_flees,omitempty"`
	FailedFlees          int    `json:"failed_flees"`
	UnverifiedEnds       int    `json:"unverified_ends"`
	Commands             int    `json:"commands"`
	Observations         int    `json:"observations"`
}

// Report returns the current summary. A State that never accepted an
// observation reports zero vitals.
func (s State) Report() Report {
	r := Report{
		Phase:                s.Phase,
		HaltReason:           s.HaltReason,
		GoalReached:          s.GoalReached,
		Target:               s.TargetKeyword,
		Kills:                s.Kills,
		ServerEscapes:        s.ServerEscapes,
		Escapes:              s.Escapes,
		FleeAttempts:         s.FleeAttempts,
		EarlyFlees:           s.EarlyFlees,
		FailedFlees:          s.FailedFlees,
		UnverifiedEnds:       s.UnverifiedEnds,
		RoomChangedAfterFlee: s.FleeMoved,
		Commands:             s.Commands,
		Observations:         s.obsCount,
	}
	if s.LastSeq != 0 || s.Phase == PhaseHalted {
		r.Level, r.TNL = s.view.level, s.view.tnl
		r.HP, r.MaxHP, r.Position, r.Fighting = s.view.hp, s.view.maxHP, s.view.position, s.view.fighting
		r.TargetCondition = s.view.condition
		if s.TargetKeyword == "" {
			r.Target = s.TargetName
		}
	}
	return r
}
