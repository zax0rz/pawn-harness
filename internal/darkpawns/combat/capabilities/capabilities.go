package capabilities

import (
	"errors"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"github.com/zax0rz/pawn-harness/internal/darkpawns/combat"
)

// Band is the practiced-proficiency label the practice listing prints.
type Band string

const (
	BandNotLearned Band = "not learned"
	BandAwful      Band = "awful"
	BandBad        Band = "bad"
	BandPoor       Band = "poor"
	BandAverage    Band = "average"
	BandFair       Band = "fair"
	BandGood       Band = "good"
	BandVeryGood   Band = "very good"
	BandSuperb     Band = "superb"
	BandMaster     Band = "master"
)

// Learned reports positive practiced evidence. An empty band is unknown.
func (b Band) Learned() bool { return b != "" && b != BandNotLearned }

var bands = map[string]Band{
	"not learned": BandNotLearned, "awful": BandAwful, "bad": BandBad, "poor": BandPoor,
	"average": BandAverage, "fair": BandFair, "good": BandGood, "very good": BandVeryGood,
	"superb": BandSuperb, "master": BandMaster,
}

// ParseBand converts one listing label, without its parentheses.
func ParseBand(label string) (Band, bool) {
	b, ok := bands[strings.ToLower(strings.TrimSpace(label))]
	return b, ok
}

// PercentBand converts an exact percentage, when the adapter has one, to the
// label the listing would print for it.
func PercentBand(pct int) (Band, bool) {
	switch {
	case pct < 0 || pct > 100:
		return "", false
	case pct == 0:
		return BandNotLearned, true
	case pct <= 10:
		return BandAwful, true
	case pct <= 20:
		return BandBad, true
	case pct <= 40:
		return BandPoor, true
	case pct <= 55:
		return BandAverage, true
	case pct <= 70:
		return BandFair, true
	case pct <= 80:
		return BandGood, true
	case pct <= 85:
		return BandVeryGood, true
	case pct <= 98:
		return BandSuperb, true
	default:
		return BandMaster, true
	}
}

// Entry is one line of the practice listing.
type Entry struct {
	Name  string `json:"name"`
	Band  Band   `json:"band,omitempty"`
	Mana  int    `json:"mana,omitempty"`  // printed cost; zero when none was printed
	Exact *int   `json:"exact,omitempty"` // optional exact percentage; must agree with Band
}

// SkillList is the practice listing as the adapter parsed it.
type SkillList struct {
	Seq      uint64  `json:"seq"`      // observation sequence when rendered
	Class    string  `json:"class"`    // Char.Status.class at that sequence
	Level    int     `json:"level"`    // Char.Status.level at that sequence
	Kind     string  `json:"kind"`     // spell, skill or art from the header
	Complete bool    `json:"complete"` // header and every line seen; no overflow marker
	Entries  []Entry `json:"entries"`
}

// Targeting says whether an action takes a target keyword.
type Targeting int

const (
	TargetNone Targeting = iota
	TargetOptional
	TargetRequired
)

// Spec is what the package needs to know about one action beyond the
// listing: its command verb and its use conditions. Keys are listing names.
type Spec struct {
	Verb        string    `json:"verb"`
	Position    string    `json:"position"` // posture class: standing (upright), fighting or any
	Opener      bool      `json:"opener"`   // usable only outside a fight
	Weapon      bool      `json:"weapon"`   // needs a wielded weapon
	Targeting   Targeting `json:"targeting"`
	Cast        bool      `json:"cast"`         // invoked as cast '<name>' [target]
	CooldownObs uint64    `json:"cooldown_obs"` // observations to wait after use; adapter-tracked
}

// Catalog is the set of actions the package can evaluate.
type Catalog map[string]Spec

// DefaultCatalog covers the few verbs an offline pilot has rules for. It is
// deliberately small: class eligibility and learning come from evidence.
func DefaultCatalog() Catalog {
	return Catalog{
		"backstab":    {Verb: "backstab", Position: "standing", Opener: true, Weapon: true, Targeting: TargetRequired},
		"sneak":       {Verb: "sneak", Position: "standing", Opener: true},
		"hide":        {Verb: "hide", Position: "any", Opener: true},
		"kick":        {Verb: "kick", Position: "fighting"},
		"bash":        {Verb: "bash", Position: "fighting"},
		"flame arrow": {Verb: "cast", Position: "standing", Cast: true, Targeting: TargetRequired},
		"cure light":  {Verb: "cast", Position: "standing", Cast: true, Targeting: TargetNone},
		"armor":       {Verb: "cast", Position: "standing", Cast: true, Targeting: TargetNone},
	}
}

// Config bounds the validator.
type Config struct {
	Catalog        Catalog
	SafeTargets    []string // base mob keywords a targeted action may name
	MaxMortalLevel int      // levels above this are not mortal; default 30
	MaxListingAge  uint64   // observations a listing may be older than; default 1000
}

// DefaultConfig returns the starting bounds. SafeTargets must be supplied.
func DefaultConfig() Config {
	return Config{Catalog: DefaultCatalog(), MaxMortalLevel: 30, MaxListingAge: 1000}
}

// Evidence is one player-visible snapshot. It reuses the combat pilot's
// GMCP-shaped types so the information boundary is the same: no room numbers,
// item identifiers or opponent numbers. Skills is the parsed practice
// listing, which GMCP does not carry.
type Evidence struct {
	// Only positive, current player-visible evidence permits backstab.
	// A weapon name alone never proves its damage type.
	PiercingWielded bool
	OnFoot          bool
	Seq             uint64
	Fresh           bool
	Connected       bool
	Status          *combat.Status
	Vitals          *combat.Vitals
	Progression     *combat.Progression
	Combat          *combat.Combat
	Equipment       map[string]combat.Item
	Affects         []string
	Entities        *combat.Entities
	Skills          *SkillList
}

// Status of one action on the current evidence.
type Status string

const (
	StatusReady      Status = "ready" // approved if proposed
	StatusHeld       Status = "held"  // eligible and learned; a use condition fails now
	StatusNotLearned Status = "not_learned"
	StatusIneligible Status = "ineligible" // absent from a complete same-class same-level listing
	StatusUnverified Status = "unverified" // unknown to the catalog, or the listing cannot say
)

// Availability is one menu line.
type Availability struct {
	Action  string   `json:"action"`
	Status  Status   `json:"status"`
	Band    Band     `json:"band,omitempty"`
	Mana    int      `json:"mana,omitempty"`
	Reasons []string `json:"reasons,omitempty"`
}

// Menu lists every catalog action for one evidence sequence, sorted by name.
type Menu struct {
	Seq     uint64         `json:"seq"`
	Actions []Availability `json:"actions"`
}

// Ready returns the actions that would be approved right now.
func (m Menu) Ready() []Availability {
	var out []Availability
	for _, a := range m.Actions {
		if a.Status == StatusReady {
			out = append(out, a)
		}
	}
	return out
}

// Proposal is one policy choice bound to the evidence it was based on.
type Proposal struct {
	Seq    uint64
	Action string // exact catalog and listing name
	Target string // required when the spec requires a target, empty otherwise
}

// Verdict is the outcome. An approved proposal carries the exact command;
// anything else carries a reason and no command.
type Verdict struct {
	Approved bool   `json:"approved"`
	Command  string `json:"command,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Action   string `json:"action,omitempty"`
	Status   Status `json:"status,omitempty"`
}

// Evidence and proposal rejection reasons.
const (
	ReasonInvalidConfig         = "invalid_config"
	ReasonNoEvidence            = "no_evidence"
	ReasonDisconnected          = "disconnected"
	ReasonStaleEvidence         = "stale_evidence"
	ReasonUnknownStatus         = "unknown_status"
	ReasonUnknownVitals         = "unknown_vitals"
	ReasonUnknownProgression    = "unknown_progression"
	ReasonUnknownCombat         = "unknown_combat"
	ReasonUnknownRoom           = "unknown_room"
	ReasonInvalidStatus         = "invalid_status"
	ReasonNotMortal             = "not_mortal"
	ReasonUnknownSkills         = "unknown_skills"
	ReasonStaleSkills           = "stale_skills"
	ReasonContradictorySkills   = "contradictory_skills"
	ReasonContradictoryEvidence = "contradictory_evidence"
	ReasonStaleProposal         = "stale_proposal"
	ReasonInvalidProposal       = "invalid_proposal"
	ReasonDuplicateCommand      = "duplicate_command"
	ReasonUnknownAction         = "unknown_action"
	ReasonTargetRequired        = "target_required"
	ReasonTargetNotWanted       = "target_not_wanted"
)

// Per-action hold reasons.
const (
	ReasonNotListed         = "not_listed"
	ReasonListingIncomplete = "listing_incomplete"
	ReasonNotLearned        = "not_learned"
	ReasonPosition          = "position"
	ReasonAlreadyFighting   = "already_fighting"
	ReasonNotFighting       = "not_fighting"
	ReasonPiercingUnknown   = "piercing_weapon_unverified"
	ReasonOnFootUnknown     = "on_foot_unverified"
	ReasonMissingWeapon     = "missing_weapon"
	ReasonTargetNotVisible  = "target_not_visible"
	ReasonUnsafeTarget      = "unsafe_target"
	ReasonTargetFighting    = "target_fighting"
	ReasonInsufficientMana  = "insufficient_mana"
	ReasonCooldown          = "cooldown"
)

var errInvalidConfig = errors.New("capabilities: invalid config")

var (
	namePattern   = regexp.MustCompile(`^[a-z]{1,20}(?: [a-z]{1,20}){0,3}$`)
	verbPattern   = regexp.MustCompile(`^[a-z]{1,20}$`)
	ansiPattern   = regexp.MustCompile("\x1b\\[[0-9;]*m")
	keywordP      = regexp.MustCompile(`^(?:[1-9][0-9]{0,2}\.)?([a-z][a-z0-9_]{0,31})$`)
	entryPattern  = regexp.MustCompile(`^([a-z][a-z ]{0,60}?)\s+\((not learned|awful|bad|poor|average|fair|good|very good|superb|MASTER)\)(?:\s+\(\s*([0-9]{1,5})\s+(?:mana|psi pts)\s*\))?$`)
	headerPattern = regexp.MustCompile(`^You know of the following (spell|skill|art)s:`)
)

// keyword returns the base keyword of a target string.
func keyword(s string) (string, bool) {
	m := keywordP.FindStringSubmatch(strings.ToLower(s))
	if m == nil {
		return "", false
	}
	return m[1], true
}

type config struct {
	catalog    Catalog
	safe       map[string]bool
	maxMortal  int
	maxListAge uint64
}

func (c Config) validate() (config, error) {
	out := config{catalog: Catalog{}, safe: map[string]bool{}, maxMortal: c.MaxMortalLevel, maxListAge: c.MaxListingAge}
	if c.MaxMortalLevel == 0 {
		out.maxMortal = 30
	}
	if c.MaxListingAge == 0 {
		out.maxListAge = 1000
	}
	if out.maxMortal < 1 || len(c.Catalog) == 0 || len(c.SafeTargets) == 0 {
		return config{}, errInvalidConfig
	}
	for _, t := range c.SafeTargets {
		k, ok := keyword(t)
		if !ok || k != t {
			return config{}, errInvalidConfig
		}
		out.safe[k] = true
	}
	for name, sp := range c.Catalog {
		if !namePattern.MatchString(name) || !verbPattern.MatchString(sp.Verb) {
			return config{}, errInvalidConfig
		}
		switch sp.Position {
		case "standing", "fighting", "any":
		default:
			return config{}, errInvalidConfig
		}
		if sp.Targeting < TargetNone || sp.Targeting > TargetRequired || (sp.Cast && sp.Verb != "cast") {
			return config{}, errInvalidConfig
		}
		out.catalog[name] = sp
	}
	return out, nil
}

// Validator evaluates evidence and proposals. The zero value is invalid.
type Validator struct {
	cfg     config
	valid   bool
	LastSeq uint64

	ready    bool
	evidence Evidence
	approved uint64
	usedAt   map[string]uint64 // action -> sequence of last approved use
}

// New validates cfg and returns a Validator with no evidence.
func New(cfg Config) (Validator, error) {
	c, err := cfg.validate()
	if err != nil {
		return Validator{}, err
	}
	return Validator{cfg: c, valid: true, usedAt: map[string]uint64{}}, nil
}

// Menu evaluates the catalog against ev. A rejected snapshot returns an empty
// menu, the reason, and a Validator that holds every proposal until good
// evidence arrives.
func (v Validator) Menu(ev Evidence) (Validator, Menu, string) {
	m := Menu{Seq: ev.Seq}
	if !v.valid {
		return v, m, ReasonInvalidConfig
	}
	if reason := v.reject(ev); reason != "" {
		v.ready = false
		return v, m, reason
	}
	ev = copyEvidence(ev)
	v.ready, v.evidence, v.LastSeq = true, ev, ev.Seq
	names := make([]string, 0, len(v.cfg.catalog))
	for n := range v.cfg.catalog {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		m.Actions = append(m.Actions, v.evaluate(n, ""))
	}
	// Listed abilities the catalog has no rules for: a not-learned band is
	// still a fact; anything else is unverified.
	for _, e := range ev.Skills.Entries {
		if _, ok := v.cfg.catalog[e.Name]; ok {
			continue
		}
		a := Availability{Action: e.Name, Status: StatusUnverified, Band: e.Band, Mana: e.Mana, Reasons: []string{ReasonUnknownAction}}
		if !e.Band.Learned() {
			a.Status, a.Reasons = StatusNotLearned, []string{ReasonNotLearned}
		}
		m.Actions = append(m.Actions, a)
	}
	sort.Slice(m.Actions, func(i, j int) bool { return m.Actions[i].Action < m.Actions[j].Action })
	return v, m, ""
}

// Validate rules on one proposal. It never mutates its receiver.
func (v Validator) Validate(ev Evidence, p Proposal) (Validator, Verdict) {
	out := Verdict{Action: p.Action}
	if !v.valid {
		out.Reason = ReasonInvalidConfig
		return v, out
	}
	if !v.ready || ev.Seq != v.LastSeq || !sameEvidence(ev, v.evidence) {
		out.Reason = ReasonStaleEvidence
		if !v.ready {
			out.Reason = ReasonNoEvidence
		}
		return v, out
	}
	if p.Seq != v.LastSeq {
		out.Reason = ReasonStaleProposal
		return v, out
	}
	if !namePattern.MatchString(p.Action) {
		out.Reason = ReasonInvalidProposal
		return v, out
	}
	sp, inCatalog := v.cfg.catalog[p.Action]
	if !inCatalog {
		// Only the listing can speak for an action without rules: not learned
		// is a fact; anything else is unknown.
		if e, listed := v.find(p.Action); listed && !e.Band.Learned() {
			out.Status, out.Reason = StatusNotLearned, ReasonNotLearned
		} else {
			out.Status, out.Reason = StatusUnverified, ReasonUnknownAction
		}
		return v, out
	}
	if p.Target != "" {
		if _, ok := keyword(p.Target); !ok {
			out.Reason = ReasonInvalidProposal
			return v, out
		}
		if sp.Targeting == TargetNone {
			out.Reason = ReasonTargetNotWanted
			return v, out
		}
	} else if sp.Targeting == TargetRequired {
		out.Reason = ReasonTargetRequired
		return v, out
	}
	if v.approved == v.LastSeq {
		out.Reason = ReasonDuplicateCommand
		return v, out
	}
	a := v.evaluate(p.Action, p.Target)
	out.Status = a.Status
	if a.Status != StatusReady {
		out.Reason = a.Reasons[0]
		return v, out
	}
	cmd := sp.Verb
	if sp.Cast {
		cmd += " " + quoteName(p.Action)
	}
	if p.Target != "" {
		cmd += " " + strings.ToLower(p.Target)
	}
	next := v
	next.usedAt = make(map[string]uint64, len(v.usedAt)+1)
	for k, s := range v.usedAt {
		next.usedAt[k] = s
	}
	next.usedAt[p.Action] = v.LastSeq
	next.approved = v.LastSeq
	out.Approved, out.Command = true, cmd
	return next, out
}

// evaluate applies the three gates in order and stops at the first failure.
func (v Validator) evaluate(name, target string) Availability {
	a := Availability{Action: name}
	sp := v.cfg.catalog[name]
	entry, listed := v.find(name)
	switch {
	case !listed && v.evidence.Skills.Complete:
		a.Status, a.Reasons = StatusIneligible, []string{ReasonNotListed}
		return a
	case !listed:
		a.Status, a.Reasons = StatusUnverified, []string{ReasonListingIncomplete}
		return a
	}
	a.Band, a.Mana = entry.Band, entry.Mana
	if !entry.Band.Learned() {
		a.Status, a.Reasons = StatusNotLearned, []string{ReasonNotLearned}
		return a
	}
	var reasons []string
	pos := position(v.evidence)
	fighting := v.evidence.Combat.Fighting
	if sp.Position != "fighting" && !postureOK(pos, sp.Position) {
		reasons = append(reasons, ReasonPosition)
	}
	if sp.Opener && fighting {
		reasons = append(reasons, ReasonAlreadyFighting)
	}
	if sp.Position == "fighting" && !fighting {
		reasons = append(reasons, ReasonNotFighting)
	}
	if sp.Weapon && strings.TrimSpace(v.evidence.Equipment["wield"].Name) == "" {
		reasons = append(reasons, ReasonMissingWeapon)
	}
	if name == "backstab" {
		if !v.evidence.PiercingWielded {
			reasons = append(reasons, ReasonPiercingUnknown)
		}
		if !v.evidence.OnFoot {
			reasons = append(reasons, ReasonOnFootUnknown)
		}
	}
	if sp.Cast && entry.Mana == 0 {
		reasons = append(reasons, ReasonContradictorySkills)
	}
	if sp.Targeting == TargetRequired && target == "" {
		// The menu must not call an opener ready when nothing is there to open
		// on; it names the best candidate's fault when one is visible.
		if r := v.openTargetReason(); r != "" {
			reasons = append(reasons, r)
		}
	}
	if target != "" {
		if r := v.targetReason(target); r != "" {
			reasons = append(reasons, r)
		}
	}
	if entry.Mana > v.evidence.Vitals.MP {
		reasons = append(reasons, ReasonInsufficientMana)
	}
	if sp.CooldownObs > 0 {
		if at := v.usedAt[name]; at != 0 && at+sp.CooldownObs >= v.evidence.Seq {
			reasons = append(reasons, ReasonCooldown)
		}
	}
	if len(reasons) > 0 {
		a.Status, a.Reasons = StatusHeld, reasons
		return a
	}
	a.Status = StatusReady
	return a
}

func (v Validator) find(name string) (Entry, bool) {
	for _, e := range v.evidence.Skills.Entries {
		if e.Name == name {
			return e, true
		}
	}
	return Entry{}, false
}

// openTargetReason returns empty when some visible mob is a valid target,
// otherwise the reason the first visible mob fails, or target_not_visible
// when the room shows none.
func (v Validator) openTargetReason() string {
	first := ""
	for _, m := range v.evidence.Entities.Mobs {
		r := v.targetReason(m.Target)
		if r == "" {
			return ""
		}
		if first == "" && r != ReasonInvalidProposal {
			first = r
		}
	}
	if first != "" {
		return first
	}
	return ReasonTargetNotVisible
}

// targetReason checks a target keyword against visible allow-listed mobs.
func (v Validator) targetReason(target string) string {
	t := strings.ToLower(target)
	k, ok := keyword(t)
	if !ok {
		return ReasonInvalidProposal
	}
	if !v.cfg.safe[k] {
		return ReasonUnsafeTarget
	}
	for _, p := range v.evidence.Entities.Players {
		if strings.EqualFold(p.Name, t) || strings.EqualFold(p.Name, k) {
			return ReasonUnsafeTarget
		}
	}
	for _, m := range v.evidence.Entities.Mobs {
		if !strings.EqualFold(m.Target, t) {
			continue
		}
		if m.Fighting || m.Name == "" || strings.EqualFold(m.Name, "someone") {
			return ReasonTargetFighting
		}
		for _, p := range v.evidence.Entities.Players {
			if strings.EqualFold(p.Name, m.Name) {
				return ReasonUnsafeTarget
			}
		}
		return ""
	}
	return ReasonTargetNotVisible
}

var positions = map[string]bool{
	"dead": true, "mortally wounded": true, "incapacitated": true, "stunned": true,
	"sleeping": true, "resting": true, "sitting": true, "fighting": true, "standing": true,
}

// postureOK reports whether the character's position satisfies the spec's
// posture class: standing means upright (standing or fighting), fighting
// means only while fighting, any accepts every position that is not down.
// Per-spell position minimums are not printed in the listing, so this is the
// package's own coarse rule and not the server's.
func postureOK(pos, min string) bool {
	switch min {
	case "any":
		return true
	case "fighting":
		return pos == "fighting"
	case "standing":
		return pos == "standing" || pos == "fighting"
	}
	return false
}

func position(ev Evidence) string {
	p := strings.ToLower(strings.TrimSpace(ev.Progression.Position))
	if p == "mortally_wounded" {
		p = "mortally wounded"
	}
	return p
}

// quoteName quotes a multiword listing name so the spell parser cannot read a
// target keyword as another word of the name. Single-word names stay bare.
// This is an assumption to confirm against a recorded session.
func quoteName(name string) string {
	if strings.Contains(name, " ") {
		return "'" + name + "'"
	}
	return name
}

// reject classifies evidence the validator must not use.
func (v Validator) reject(ev Evidence) string {
	switch {
	case ev.Seq == 0 || ev.Seq < v.LastSeq:
		return ReasonStaleEvidence
	case !ev.Connected:
		return ReasonDisconnected
	case !ev.Fresh:
		return ReasonStaleEvidence
	case ev.Status == nil:
		return ReasonUnknownStatus
	case ev.Vitals == nil:
		return ReasonUnknownVitals
	case ev.Progression == nil:
		return ReasonUnknownProgression
	case ev.Combat == nil:
		return ReasonUnknownCombat
	case ev.Entities == nil:
		return ReasonUnknownRoom
	case ev.Skills == nil:
		return ReasonUnknownSkills
	}
	st, vit, pr, cb, sk := ev.Status, ev.Vitals, ev.Progression, ev.Combat, ev.Skills
	switch {
	case st.Level < 1 || st.Level > v.cfg.maxMortal:
		return ReasonNotMortal
	case strings.TrimSpace(st.Class) == "":
		return ReasonInvalidStatus
	case vit.MaxMP < 0 || vit.MP < 0 || vit.MP > vit.MaxMP || vit.MaxHP <= 0 || vit.HP < 0 || vit.HP > vit.MaxHP:
		return ReasonInvalidStatus
	}
	if !positions[position(ev)] || down(position(ev)) {
		return ReasonUnknownProgression
	}
	if cb.Fighting != pr.Fighting || cb.Fighting != (position(ev) == "fighting") {
		return ReasonContradictoryEvidence
	}
	switch {
	case sk.Seq == 0 || sk.Seq > ev.Seq || ev.Seq-sk.Seq > v.cfg.maxListAge:
		return ReasonStaleSkills
	case !strings.EqualFold(strings.TrimSpace(sk.Class), strings.TrimSpace(st.Class)) || sk.Level != st.Level:
		return ReasonStaleSkills
	}
	for _, e := range sk.Entries {
		if !namePattern.MatchString(e.Name) || e.Mana < 0 {
			return ReasonContradictorySkills
		}
		// An exact percentage, when the adapter has one, must print as the band
		// the listing shows.
		if e.Exact != nil {
			if b, ok := PercentBand(*e.Exact); !ok || b != e.Band {
				return ReasonContradictorySkills
			}
		}
	}
	return ""
}

func down(pos string) bool {
	switch pos {
	case "dead", "mortally wounded", "incapacitated", "stunned":
		return true
	}
	return false
}

func copyEvidence(ev Evidence) Evidence {
	ev.Affects = append([]string(nil), ev.Affects...)
	eq := make(map[string]combat.Item, len(ev.Equipment))
	for k, it := range ev.Equipment {
		eq[k] = it
	}
	ev.Equipment = eq
	en := *ev.Entities
	en.Players = append([]combat.Player(nil), en.Players...)
	en.Mobs = append([]combat.Mob(nil), en.Mobs...)
	ev.Entities = &en
	sk := *ev.Skills
	sk.Entries = append([]Entry(nil), sk.Entries...)
	ev.Skills = &sk
	return ev
}

// sameEvidence reports whether ev is the snapshot the validator holds. The
// held copy is normalised by copyEvidence, so the comparison normalises the
// incoming snapshot the same way before comparing every field.
func sameEvidence(a, b Evidence) bool {
	if b.Skills == nil || b.Entities == nil || a.Skills == nil || a.Entities == nil {
		return false
	}
	return reflect.DeepEqual(copyEvidence(a), b)
}

// ParsePractice converts the text of one `practice` listing into evidence.
// seq, class and level are the Char.Status values at the moment the listing
// was rendered. ANSI colour is tolerated. An overflow marker yields a list
// with Complete false rather than an error, so present entries stay usable
// and absence stays unverified.
func ParsePractice(text string, seq uint64, class string, level int) (*SkillList, error) {
	sk := &SkillList{Seq: seq, Class: class, Level: level}
	for _, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line := strings.TrimRight(ansiPattern.ReplaceAllString(raw, ""), " \t")
		if strings.HasPrefix(line, "**OVERFLOW**") {
			return sk, nil
		}
		if h := headerPattern.FindStringSubmatch(line); h != nil {
			sk.Kind = h[1]
			continue
		}
		m := entryPattern.FindStringSubmatch(line)
		if m == nil || sk.Kind == "" {
			continue
		}
		b, _ := ParseBand(m[2])
		e := Entry{Name: strings.ToLower(strings.Join(strings.Fields(m[1]), " ")), Band: b}
		if m[3] != "" {
			n := 0
			for _, d := range m[3] {
				n = n*10 + int(d-'0')
			}
			e.Mana = n
		}
		sk.Entries = append(sk.Entries, e)
	}
	if sk.Kind == "" {
		return nil, errors.New("capabilities: no practice header")
	}
	sk.Complete = true
	return sk, nil
}
