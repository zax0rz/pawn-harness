// Package recovery is a pure post-flee recovery state machine for the offline
// combat pilot. It executes nothing. Step takes one player-visible observation
// and returns at most one suggested command for the adapter to pass through
// the parent package's guard and the harness command budget.
//
// Rules:
//   - A flee is inferred from evidence, not from our own request. A fight that
//     ends with a different visible room signature is a verified relocation,
//     whether or not we asked to flee (wimpy can fire on its own). A fight
//     that ends in the same room is only a fight end and is never reported as
//     an escape. A missing room signature leaves relocation unknown.
//   - No blind reverse. The flee direction is not observed, so the machine
//     never invents a movement. It moves only along configured routes keyed by
//     a visible room signature, one step per verified relocation.
//   - After a flee: look until room, entities and vitals are fresh, then rest
//     only at a configured safe location (or anywhere, if explicitly allowed)
//     whose entities are fully visible and contain no hostile or fighting
//     occupant. Anything else escalates.
//   - Recovery is verified by consecutive fresh vitals at or above the
//     threshold, not by elapsed time. Stalled healing escalates.
//   - Loops are bounded: revisiting a signature, returning to the room where
//     the fight happened, repeated flees and exhausted budgets all escalate.
//
// Room identity uses visible name, area, environment and exit directions. Two rooms can look
// alike; that ambiguity is a stated limit. World identifiers have no field.
package recovery

import (
	"errors"
	"strings"

	"github.com/zax0rz/pawn-harness/internal/darkpawns/combat"
)

// Phase is the recovery phase.
type Phase string

const (
	PhaseWatching  Phase = "watching"  // no flee in progress; observing
	PhaseReorient  Phase = "reorient"  // fled or fight ended; gather facts
	PhaseSeeking   Phase = "seeking"   // walking a configured route
	PhaseResting   Phase = "resting"   // at a safe place, healing
	PhaseRecovered Phase = "recovered" // verified; hand back to the pilot
	PhaseEscalated Phase = "escalated" // terminal; a supervisor decides
)

// Relocation is the evidence level that the character changed rooms.
type Relocation string

const (
	RelocationNone    Relocation = "none"    // same signature before and after
	RelocationUnknown Relocation = "unknown" // a signature was missing
	RelocationYes     Relocation = "yes"     // signature differs
)

// Cause records how the flee began, as far as the adapter knows.
type Cause string

const (
	CauseNone       Cause = ""
	CauseRequested  Cause = "requested"  // we sent flee and the room changed
	CauseUnexpected Cause = "unexpected" // room changed with no flee request
	CauseFightEnd   Cause = "fight_end"  // fight ended without a relocation
)

// Escalation reasons.
const (
	ReasonCharacterDown    = "character_down"
	ReasonSleeping         = "posture_unavailable"
	ReasonStaleInput       = "stale_input"
	ReasonUnverifiable     = "unverifiable_observations"
	ReasonThreat           = "threat_visible"
	ReasonReengaged        = "reengaged_during_recovery"
	ReasonRepeatFlee       = "repeat_flee"
	ReasonNoSafeLocation   = "no_known_safe_location"
	ReasonLoop             = "route_loop"
	ReasonReturnedToFight  = "returned_to_fight_room"
	ReasonRouteBudget      = "route_budget_exhausted"
	ReasonRouteStalled     = "route_step_unconfirmed"
	ReasonRestUnconfirmed  = "rest_unconfirmed"
	ReasonNoRecoveryGain   = "no_recovery_progress"
	ReasonReorientBudget   = "reorient_budget_exhausted"
	ReasonDuplicateOrOrder = "out_of_order_observation"
)

// Config bounds the machine. Zero numeric fields take defaults.
type Config struct {
	// SafeRooms are visible signatures (see Signature) where resting is
	// allowed. SafeMobs are mob keywords tolerated in them.
	SafeRooms []Location
	SafeMobs  []string
	// Routes maps a visible room signature to the single movement command
	// (for example "north") to send from there toward a safe room.
	Routes map[Location]string
	// AllowRestInPlace permits resting in an unlisted room with a fully
	// visible, empty-of-hostiles occupant list. Default false.
	AllowRestInPlace bool

	RecoverToPct   int // default 80
	RecoverConfirm int // consecutive recovered observations, default 2
	MaxReorientObs int // default 4
	MaxRouteSteps  int // default 6
	MaxStepObs     int // observations to confirm one step or rest, default 4
	MaxStaleObs    int // consecutive unusable observations, default 3
	MaxFlees       int // flees tolerated per machine, default 2
	MaxNoGainObs   int // resting observations without HP gain, default 8
}

// Location is a player-visible room signature.
type Location struct{ Name, Area, Environment, Directions string }

// Signature normalises a visible room. It is empty when the name is missing.
func Signature(r *combat.Room) Location {
	if r == nil || strings.TrimSpace(r.Name) == "" {
		return Location{}
	}
	n := func(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
	return Location{n(r.Name), n(r.Area), n(r.Environment), n(r.Directions)}
}

type config struct {
	Config
	safeRoom map[Location]bool
	safeMob  map[string]bool
}

func (c Config) validate() (config, error) {
	d := func(p *int, v int) {
		if *p == 0 {
			*p = v
		}
	}
	d(&c.RecoverToPct, 80)
	d(&c.RecoverConfirm, 2)
	d(&c.MaxReorientObs, 4)
	d(&c.MaxRouteSteps, 6)
	d(&c.MaxStepObs, 4)
	d(&c.MaxStaleObs, 3)
	d(&c.MaxFlees, 2)
	d(&c.MaxNoGainObs, 8)
	if c.RecoverToPct < 1 || c.RecoverToPct > 100 || c.RecoverConfirm < 1 ||
		c.MaxReorientObs < 1 || c.MaxRouteSteps < 0 || c.MaxStepObs < 1 ||
		c.MaxStaleObs < 1 || c.MaxFlees < 1 || c.MaxNoGainObs < 1 {
		return config{}, errors.New("recovery: config bound out of range")
	}
	out := config{Config: c, safeRoom: map[Location]bool{}, safeMob: map[string]bool{}}
	for _, l := range c.SafeRooms {
		if l == (Location{}) {
			return config{}, errors.New("recovery: empty safe room")
		}
		out.safeRoom[l] = true
	}
	for l, dir := range c.Routes {
		if l == (Location{}) || strings.TrimSpace(dir) == "" || strings.ContainsAny(dir, " \t\r\n") {
			return config{}, errors.New("recovery: bad route")
		}
	}
	for _, m := range c.SafeMobs {
		m = strings.ToLower(strings.TrimSpace(m))
		if m == "" {
			return config{}, errors.New("recovery: empty safe mob")
		}
		out.safeMob[m] = true
	}
	return out, nil
}

// Observation is a combat.Observation plus whether the adapter has a flee
// command outstanding. Nothing else is read.
type Observation struct {
	combat.Observation
	FleeRequested bool
}

// Decision is the machine's output. Command is empty when nothing should be
// sent. It is a suggestion to the guard, never an instruction to the socket.
type Decision struct {
	Command  string
	Reason   string
	Escalate bool
}

// State is the whole machine. The zero value is not usable; call New.
type State struct {
	Phase      Phase
	Cause      Cause
	Relocation Relocation
	Flees      int
	Reason     string // escalation reason

	cfg config

	seen     bool
	lastSeq  uint64
	staleObs int

	prevFighting bool
	fightRoom    Location
	fightSeen    bool

	reorientObs int
	routeSteps  int
	stepObs     int
	visited     map[Location]bool
	pendingMove bool
	moveFrom    Location

	restSent   bool
	recoveredN int
	noGainObs  int
	bestHP     int
}

// New returns a watching machine.
func New(cfg Config) (State, error) {
	c, err := cfg.validate()
	if err != nil {
		return State{}, err
	}
	return State{Phase: PhaseWatching, cfg: c, Relocation: RelocationNone}, nil
}

func usable(o Observation) bool {
	return o.Fresh && o.Connected && o.Vitals != nil && o.Vitals.MaxHP > 0 &&
		o.Progression != nil && o.Combat != nil && o.Room != nil
}

func fighting(o Observation) bool {
	return o.Progression.Fighting || o.Combat.Fighting
}

func (s State) escalate(reason string) (State, Decision) {
	s.Phase, s.Reason = PhaseEscalated, reason
	return s, Decision{Reason: reason, Escalate: true}
}

// Step consumes one observation.
func (s State) Step(o Observation) (State, Decision) {
	if s.Phase == PhaseEscalated {
		return s, Decision{Reason: s.Reason, Escalate: true}
	}
	if s.Phase == PhaseRecovered {
		return s, Decision{Reason: "recovered"}
	}
	if s.seen && o.Seq <= s.lastSeq {
		return s, Decision{Reason: ReasonDuplicateOrOrder}
	}
	if !usable(o) {
		s.staleObs++
		if s.staleObs > s.cfg.MaxStaleObs {
			return s.escalate(ReasonStaleInput)
		}
		if o.Seq > s.lastSeq {
			s.lastSeq, s.seen = o.Seq, true
		}
		return s, Decision{Reason: ReasonStaleInput}
	}
	s.staleObs, s.seen, s.lastSeq = 0, true, o.Seq

	if o.Vitals.HP <= 0 || down(o.Progression.Position) {
		return s.escalate(ReasonCharacterDown)
	}
	sig := Signature(o.Room)
	f := fighting(o)

	switch s.Phase {
	case PhaseWatching:
		return s.watch(o, sig, f)
	}
	// Active recovery: any fight is a failure of recovery, not a new plan.
	if f {
		if s.Flees >= s.cfg.MaxFlees {
			return s.escalate(ReasonRepeatFlee)
		}
		return s.escalate(ReasonReengaged)
	}
	if s.fightSeen && sig != (Location{}) && sig == s.fightRoom && s.Relocation == RelocationYes {
		return s.escalate(ReasonReturnedToFight)
	}
	switch s.Phase {
	case PhaseReorient:
		return s.reorient(o, sig)
	case PhaseSeeking:
		return s.seek(o, sig)
	case PhaseResting:
		return s.rest(o, sig)
	}
	return s, Decision{}
}

func down(pos string) bool {
	switch strings.ToLower(pos) {
	case "dead", "mortally wounded", "incapacitated", "stunned":
		return true
	}
	return false
}

func (s State) watch(o Observation, sig Location, f bool) (State, Decision) {
	if f {
		s.prevFighting = true
		if sig != (Location{}) {
			s.fightRoom, s.fightSeen = sig, true
		} else {
			s.fightRoom, s.fightSeen = Location{}, false
		}
		return s, Decision{Reason: "in_fight"}
	}
	if !s.prevFighting {
		return s, Decision{Reason: "no_recent_fight"}
	}
	// The fight just ended. Classify by evidence only.
	s.prevFighting = false
	switch {
	case !s.fightSeen || sig == (Location{}):
		s.Relocation, s.Cause = RelocationUnknown, CauseFightEnd
	case sig != s.fightRoom:
		s.Relocation = RelocationYes
		s.Cause = CauseUnexpected
		if o.FleeRequested {
			s.Cause = CauseRequested
		}
		s.Flees++
		if s.Flees > s.cfg.MaxFlees {
			return s.escalate(ReasonRepeatFlee)
		}
	default:
		s.Relocation, s.Cause = RelocationNone, CauseFightEnd
	}
	s.Phase = PhaseReorient
	s.reorientObs, s.routeSteps, s.stepObs = 0, 0, 0
	s.visited = map[Location]bool{}
	s.pendingMove, s.restSent, s.recoveredN, s.noGainObs = false, false, 0, 0
	s.bestHP = o.Vitals.HP
	return s.reorient(o, sig)
}

// roomCheck returns "" when the visible occupants are fully known and safe.
func (s State) roomCheck(o Observation) string {
	if o.Entities == nil {
		return ReasonUnverifiable
	}
	for _, p := range o.Entities.Players {
		if p.Fighting {
			return ReasonThreat
		}
	}
	for _, m := range o.Entities.Mobs {
		k := strings.ToLower(strings.TrimSpace(m.Target))
		if i := strings.LastIndexByte(k, '.'); i >= 0 {
			k = k[i+1:]
		}
		if m.Fighting || !s.cfg.safeMob[k] {
			return ReasonThreat
		}
	}
	return ""
}

func (s State) recovered(o Observation) bool {
	return o.Vitals.HP*100 >= o.Vitals.MaxHP*s.cfg.RecoverToPct
}

func (s State) reorient(o Observation, sig Location) (State, Decision) {
	if strings.ToLower(o.Progression.Position) == "sleeping" {
		return s.escalate(ReasonSleeping)
	}
	s.reorientObs++
	if sig == (Location{}) || o.Entities == nil {
		if s.reorientObs > s.cfg.MaxReorientObs {
			return s.escalate(ReasonReorientBudget)
		}
		return s, Decision{Command: "look", Reason: "reorient"}
	}
	if check := s.roomCheck(o); check != "" {
		return s.escalate(check)
	}
	s.visited[sig] = true
	if s.cfg.safeRoom[sig] || (s.cfg.AllowRestInPlace && s.cfg.Routes[sig] == "") {
		// Healthy enough already? Verify before handing back.
		s.Phase = PhaseResting
		return s.rest(o, sig)
	}
	dir := s.cfg.Routes[sig]
	if dir == "" {
		return s.escalate(ReasonNoSafeLocation)
	}
	// A fight that ended in the same room is not an escape: moving away along
	// a route is still allowed, but reversing is never inferred.
	s.Phase = PhaseSeeking
	return s.seek(o, sig)
}

func (s State) seek(o Observation, sig Location) (State, Decision) {
	if s.pendingMove {
		if sig == (Location{}) || sig == s.moveFrom {
			s.stepObs++
			if s.stepObs > s.cfg.MaxStepObs {
				return s.escalate(ReasonRouteStalled)
			}
			return s, Decision{Reason: "awaiting_move"}
		}
		s.pendingMove, s.stepObs = false, 0
		if s.visited[sig] {
			return s.escalate(ReasonLoop)
		}
		if s.fightSeen && sig == s.fightRoom {
			return s.escalate(ReasonReturnedToFight)
		}
		if o.Entities == nil {
			s.Phase = PhaseReorient
			s.reorientObs = 0
			return s, Decision{Command: "look", Reason: "reorient"}
		}
	}
	if check := s.roomCheck(o); check != "" {
		return s.escalate(check)
	}
	s.visited[sig] = true
	if s.cfg.safeRoom[sig] {
		s.Phase = PhaseResting
		return s.rest(o, sig)
	}
	dir := s.cfg.Routes[sig]
	if dir == "" {
		return s.escalate(ReasonNoSafeLocation)
	}
	if s.routeSteps >= s.cfg.MaxRouteSteps {
		return s.escalate(ReasonRouteBudget)
	}
	s.routeSteps++
	s.pendingMove, s.moveFrom, s.stepObs = true, sig, 0
	return s, Decision{Command: dir, Reason: "route_step"}
}

func (s State) rest(o Observation, sig Location) (State, Decision) {
	if check := s.roomCheck(o); check != "" {
		return s.escalate(check)
	}
	pos := strings.ToLower(o.Progression.Position)
	if pos == "sleeping" {
		return s.escalate(ReasonSleeping)
	}
	if s.recovered(o) {
		s.recoveredN++
		if s.recoveredN >= s.cfg.RecoverConfirm {
			if pos == "standing" {
				s.Phase = PhaseRecovered
				return s, Decision{Reason: "recovered_verified"}
			}
			s.stepObs++
			if s.stepObs > s.cfg.MaxStepObs+s.cfg.RecoverConfirm {
				return s.escalate(ReasonRestUnconfirmed)
			}
			return s, Decision{Command: "stand", Reason: "stand_after_recovery"}
		}
		return s, Decision{Reason: "confirming_recovery"}
	}
	s.recoveredN = 0
	if o.Vitals.HP > s.bestHP {
		s.bestHP, s.noGainObs = o.Vitals.HP, 0
	} else if s.noGainObs++; s.noGainObs > s.cfg.MaxNoGainObs {
		return s.escalate(ReasonNoRecoveryGain)
	}
	if pos == "resting" {
		s.restSent, s.stepObs = false, 0
		return s, Decision{Command: "wait", Reason: "healing"}
	}
	if s.restSent {
		s.stepObs++
		if s.stepObs > s.cfg.MaxStepObs {
			return s.escalate(ReasonRestUnconfirmed)
		}
		return s, Decision{Reason: "awaiting_rest"}
	}
	s.restSent, s.stepObs = true, 0
	return s, Decision{Command: "rest", Reason: "rest_at_safe_location"}
}
