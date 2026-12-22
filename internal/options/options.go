package options

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"
)

const (
	DefaultMaxOptions = 24
	MaxKeywordLen     = 64
	MaxVerbDescLen    = 64
	maxPrefixWords    = 3
	maxSkillWords     = 4
)

var targetMeta = map[TargetKind]struct {
	rank  int
	field string
}{
	TargetExit: {0, "exits"}, TargetNone: {1, "observation"}, TargetCreature: {2, "creatures"},
	TargetRoomItem: {3, "room_items"}, TargetInventory: {4, "inventory"},
	TargetEquipment: {5, "equipment"}, TargetSkill: {6, "skills"}, TargetPlayer: {7, "players"},
}

// ValidKeyword reports whether s is a strict single-token ASCII game keyword:
// optional 1..9999 index prefix with '.' plus [A-Za-z][A-Za-z0-9_-]*.
func ValidKeyword(s string) bool {
	if len(s) == 0 || len(s) > MaxKeywordLen {
		return false
	}
	i := 0
	if s[0] >= '1' && s[0] <= '9' {
		for i < len(s) && i < 4 && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i >= len(s) || s[i] != '.' {
			return false
		}
		i++
	}
	return validIdent(s[i:])
}

// validSkill reports whether s is one to four single-spaced identifiers. Skill
// names may contain spaces; every other target is a single keyword.
func validSkill(s string) bool {
	parts := strings.Split(s, " ")
	return len(s) <= MaxKeywordLen && len(parts) <= maxSkillWords && !slices.ContainsFunc(parts, func(p string) bool { return !validIdent(p) })
}

// groupWord reports whether any word of kw would address many targets instead
// of the observed one. "all" is always refused; an adapter can name others.
func groupWord(kw string, g Grammar) bool {
	return slices.ContainsFunc(strings.Fields(kw), func(part string) bool {
		base := baseKeyword(part)
		return base == "all" || slices.ContainsFunc(g.GroupWords, func(w string) bool { return strings.EqualFold(w, base) })
	})
}

// Build derives a bounded, deduplicated, deterministic Menu from observed
// evidence and an adapter-supplied Grammar.
func Build(obs Observation, grammar Grammar, cfg Config) Menu {
	limit := cfg.MaxOptions
	if limit <= 0 {
		limit = DefaultMaxOptions
	}
	var raw []Option
	var reasons []Reason
	var skills []string
	playerBases := map[string]bool{}
	for _, s := range obs.Skills.Value {
		if !obs.Skills.Known {
			break
		}
		if validSkill(s) {
			skills = append(skills, s)
		} else {
			reasons = append(reasons, Reason{Code: ReasonInvalidKeyword, Field: "skills", Detail: "rejected invalid keyword in skills"})
		}
	}
	for _, p := range obs.Players.Value {
		if obs.Players.Known && ValidKeyword(p.Keyword) {
			playerBases[baseKeyword(p.Keyword)] = true
		}
	}
	for _, v := range grammar.Verbs {
		verbID := "verb"
		if _, ok := targetMeta[v.Target]; ok {
			verbID = string(v.Target)
			if v.Command != "" && validVerbCmd(v.Command, v.Target) {
				verbID = v.Command
			}
		}
		if !validateVerb(v) {
			reasons = append(reasons, Reason{Code: ReasonInvalidGrammar, Verb: verbID, Detail: "invalid verb definition"})
		} else if v.Attack && v.Target == TargetPlayer {
			reasons = append(reasons, Reason{Code: ReasonPlayerAttackForbidden, Verb: verbID, Field: "players", Detail: "players cannot be attack targets"})
		} else if mc, knownFail, unknown := checkConditions(obs, v, verbID, skills); !knownFail && len(unknown) == 0 {
			raw = append(raw, emitVerb(obs, grammar, v, verbID, mc, playerBases, &reasons)...)
		} else if !knownFail {
			reasons = append(reasons, unknown...)
		}
	}
	opts := sortAndDedupe(raw)
	menu := Menu{Reasons: dedupeReasons(reasons)}
	if len(opts) > limit {
		menu.Truncated, menu.TruncatedCount = true, len(opts)-limit
		for _, d := range opts[limit:] {
			if d.TargetKind == TargetExit {
				menu.TruncatedExits++
			}
		}
		if menu.TruncatedExits > 0 {
			menu.Reasons = dedupeReasons(append(menu.Reasons, Reason{
				Code: ReasonExitsTruncated, Field: "exits",
				Detail: strconv.Itoa(menu.TruncatedExits) + " exit option(s) truncated by limit " + strconv.Itoa(limit),
			}))
		}
		opts = opts[:limit]
	}
	menu.Options = opts
	return withStatus(menu)
}

// Filter applies named safety rules in order without mutating menu, returning
// kept options, accumulated withheld options, and updated status.
func Filter(menu Menu, obs Observation, rules ...Rule) Menu {
	out := Menu{
		Withheld: slices.Clone(menu.Withheld), Reasons: slices.Clone(menu.Reasons),
		Truncated: menu.Truncated, TruncatedCount: menu.TruncatedCount, TruncatedExits: menu.TruncatedExits,
	}
	kept := make([]Option, 0, len(menu.Options))
next:
	for _, opt := range menu.Options {
		for _, r := range rules {
			if r.Withhold != nil {
				if drop, why := r.Withhold(obs, opt); drop {
					out.Withheld = append(out.Withheld, WithheldOption{Option: opt, Rule: cmp.Or(cleanText(r.Name), "unnamed_rule"), Reason: cleanText(why)})
					continue next
				}
			}
		}
		kept = append(kept, opt)
	}
	out.Options = kept
	return withStatus(out)
}

type matchedConds struct{ posture, combat, skill, resource string }

func checkConditions(o Observation, v Verb, verbID string, skills []string) (matchedConds, bool, []Reason) {
	var mc matchedConds
	var unknown []Reason
	knownFail := false
	unk := func(f, d string) {
		unknown = append(unknown, Reason{Code: ReasonUnknownEvidence, Verb: verbID, Field: f, Detail: d})
	}
	if len(v.RequiredPostures) > 0 {
		if !o.Posture.Known || strings.TrimSpace(o.Posture.Value) == "" {
			unk("posture", "posture unknown")
		} else if i := slices.IndexFunc(v.RequiredPostures, func(s string) bool { return strings.EqualFold(s, o.Posture.Value) }); i >= 0 {
			mc.posture = v.RequiredPostures[i]
		} else {
			knownFail = true
		}
	}
	if cr := cmp.Or(v.Combat, CombatForbidden); cr != CombatAllowed {
		if !o.InCombat.Known {
			unk("in_combat", "combat state unknown")
		} else if (cr == CombatForbidden && o.InCombat.Value) || (cr == CombatOnly && !o.InCombat.Value) {
			knownFail = true
		} else {
			mc.combat = strconv.FormatBool(o.InCombat.Value)
		}
	}
	if v.RequiredSkill != "" {
		if !o.Skills.Known {
			unk("skills", "skills unknown")
		} else if i := slices.IndexFunc(skills, func(s string) bool { return strings.EqualFold(s, v.RequiredSkill) }); i >= 0 {
			mc.skill = skills[i]
		} else {
			knownFail = true
		}
	}
	if len(v.MinResources) > 0 && !o.Resources.Known {
		unk("resources", "resources unknown")
	} else {
		for _, name := range slices.Sorted(maps.Keys(v.MinResources)) {
			if res, ok := o.Resources.Value[name]; !ok {
				unk("resource:"+name, "resource "+name+" unknown")
			} else if res.Current < v.MinResources[name] {
				knownFail = true
			} else if mc.resource == "" {
				mc.resource = name
			}
		}
	}
	if !map[TargetKind]bool{
		TargetNone: (o.Posture.Known && strings.TrimSpace(o.Posture.Value) != "") || o.InCombat.Known || o.Exits.Known ||
			o.Creatures.Known || o.Players.Known || o.RoomItems.Known || o.Inventory.Known || o.Equipment.Known || o.Skills.Known || o.Resources.Known,
		TargetExit: o.Exits.Known, TargetCreature: o.Creatures.Known, TargetPlayer: o.Players.Known,
		TargetRoomItem: o.RoomItems.Known, TargetInventory: o.Inventory.Known, TargetEquipment: o.Equipment.Known, TargetSkill: o.Skills.Known,
	}[v.Target] {
		f := targetMeta[v.Target].field
		unk(f, f+" unknown")
	}
	return mc, knownFail, unknown
}

func emitVerb(o Observation, g Grammar, v Verb, verbID string, mc matchedConds, playerBases map[string]bool, reasons *[]Reason) []Option {
	desc := cmp.Or(v.Description, verbID)
	if v.Target == TargetNone {
		var parts []string
		for _, kv := range [][2]string{{"skill ", mc.skill}, {"posture ", mc.posture}, {"combat ", mc.combat}, {"resource ", mc.resource}} {
			if kv[1] != "" {
				parts = append(parts, kv[0]+kv[1])
			}
		}
		return []Option{{Command: v.Command, Description: desc, Source: cmp.Or(cleanText(v.Source), strings.Join(parts, ", "), "observation"), Verb: verbID, TargetKind: TargetNone, Attack: v.Attack}}
	}
	field := targetMeta[v.Target].field
	var out []Option
	emit := func(kw string, isPlayer bool) {
		valid := ValidKeyword(kw)
		if v.Target == TargetSkill && v.Command != "" { // a bare skill name is itself the command: one word only
			valid = validSkill(kw)
		}
		if !valid || groupWord(kw, g) {
			*reasons = append(*reasons, Reason{Code: ReasonInvalidKeyword, Field: field, Detail: "rejected invalid keyword in " + field})
		} else if v.Attack && (isPlayer || playerBases[baseKeyword(kw)]) {
			*reasons = append(*reasons, Reason{Code: ReasonPlayerAttackForbidden, Verb: verbID, Field: field, Detail: "player target excluded from attack"})
		} else {
			cmd, src := strings.TrimSpace(v.Command+" "+kw), string(v.Target)+" "+kw
			if mc.skill != "" {
				src += ", skill " + mc.skill
			}
			out = append(out, Option{Command: cmd, Description: desc + " " + kw, Source: src, Verb: verbID, TargetKind: v.Target, Target: kw, Attack: v.Attack})
		}
	}
	for _, s := range map[TargetKind][]string{TargetExit: o.Exits.Value, TargetSkill: o.Skills.Value}[v.Target] {
		emit(s, false)
	}
	for _, e := range map[TargetKind][]Entity{TargetCreature: o.Creatures.Value, TargetPlayer: o.Players.Value}[v.Target] {
		emit(e.Keyword, e.IsPlayer || v.Target == TargetPlayer)
	}
	for _, it := range map[TargetKind][]Item{TargetRoomItem: o.RoomItems.Value, TargetInventory: o.Inventory.Value, TargetEquipment: o.Equipment.Value}[v.Target] {
		emit(it.Keyword, false)
	}
	return out
}

func validateVerb(v Verb) bool {
	if _, ok := targetMeta[v.Target]; !ok || !validVerbCmd(v.Command, v.Target) || (v.RequiredSkill != "" && !validSkill(v.RequiredSkill)) ||
		(v.Combat != "" && v.Combat != CombatForbidden && v.Combat != CombatOnly && v.Combat != CombatAllowed) ||
		slices.ContainsFunc(v.RequiredPostures, func(p string) bool { return !validIdent(p) }) {
		return false
	}
	if v.Description != "" && (len(v.Description) > MaxVerbDescLen || strings.TrimSpace(v.Description) != v.Description ||
		strings.Contains(v.Description, "  ") || strings.ContainsFunc(v.Description, func(r rune) bool { return r < 0x20 || r > 0x7e })) {
		return false
	}
	return !slices.ContainsFunc(slices.Collect(maps.Keys(v.MinResources)), func(n string) bool { return !validIdent(n) })
}

func validVerbCmd(s string, target TargetKind) bool {
	if s == "" {
		return target == TargetExit || target == TargetSkill
	}
	parts := strings.Split(s, " ")
	return len(s) <= MaxKeywordLen && len(parts) <= maxPrefixWords && !slices.ContainsFunc(parts, func(p string) bool { return !validIdent(p) })
}

func validIdent(s string) bool {
	isAZ := func(b byte) bool { return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') }
	if len(s) == 0 || !isAZ(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if b := s[i]; !isAZ(b) && (b < '0' || b > '9') && b != '-' && b != '_' {
			return false
		}
	}
	return true
}

func sortAndDedupe(opts []Option) []Option {
	slices.SortFunc(opts, func(a, b Option) int {
		return cmp.Or(cmp.Compare(targetMeta[a.TargetKind].rank, targetMeta[b.TargetKind].rank),
			cmp.Compare(strings.ToLower(a.Command), strings.ToLower(b.Command)), cmp.Compare(a.Command, b.Command), cmp.Compare(a.Source, b.Source))
	})
	seen, out := make(map[string]bool, len(opts)), make([]Option, 0, len(opts))
	for _, o := range opts {
		if k := strings.ToLower(o.Command); !seen[k] {
			seen[k] = true
			out = append(out, o)
		}
	}
	return out
}

func dedupeReasons(r []Reason) []Reason {
	slices.SortFunc(r, func(a, b Reason) int {
		return cmp.Or(cmp.Compare(a.Code, b.Code), cmp.Compare(a.Verb, b.Verb), cmp.Compare(a.Field, b.Field), cmp.Compare(a.Detail, b.Detail))
	})
	return slices.Compact(r)
}

func withStatus(m Menu) Menu {
	m.Status, m.Notice = StatusReady, ""
	if len(m.Options) == 0 {
		m.Status, m.Notice = StatusEmpty, "no options remain"
	} else if len(m.Options) == 1 {
		m.Status, m.Notice = StatusSingle, "only one option remains"
	}
	return m
}

func baseKeyword(kw string) string {
	if _, after, ok := strings.Cut(kw, "."); ok {
		return strings.ToLower(after)
	}
	return strings.ToLower(kw)
}

func cleanText(s string) string {
	var b strings.Builder
	for i := 0; i < len(s) && b.Len() < 128; i++ {
		if s[i] >= 0x20 && s[i] <= 0x7e {
			b.WriteByte(s[i])
		}
	}
	return strings.TrimSpace(b.String())
}
