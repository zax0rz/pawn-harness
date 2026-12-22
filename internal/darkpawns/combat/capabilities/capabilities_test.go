package capabilities

import (
	"reflect"
	"strings"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/darkpawns/combat"
)

// Synthetic listings in the format RenderSkillList prints. Every character,
// mob and percentage here is invented.
const (
	warriorList = "You have 3 practice sessions remaining.\r\nYou know of the following skills:\r\n" +
		"kick                  (poor) \r\n"
	thiefList = "You have no practice sessions remaining.\r\nYou know of the following skills:\r\n" +
		"backstab              (fair) \r\npeek                  (not learned) \r\nsneak                 (good) \r\n"
	thiefUnlearnedList = "You have no practice sessions remaining.\r\nYou know of the following skills:\r\n" +
		"backstab              (not learned) \r\n"
	mageList = "You have 1 practice session remaining.\r\nYou know of the following spells:\r\n" +
		"infravision           (superb) ( 5 mana )\r\nflame arrow         (fair) ( 5 mana )\r\n"
	clericList = "You have 1 practice session remaining.\r\nYou know of the following spells:\r\n" +
		"armor                 (not learned) ( 5 mana )\r\ncure light            (good) ( 5 mana )\r\n"
	overflowList = "You know of the following spells:\r\nflame arrow         (fair) ( 5 mana )\r\n**OVERFLOW**\r\n"
)

func listing(t *testing.T, text, class string, level int) *SkillList {
	t.Helper()
	sk, err := ParsePractice(text, 9, class, level)
	if err != nil {
		t.Fatal(err)
	}
	return sk
}

func evidence(class string, level int, sk *SkillList) Evidence {
	return Evidence{
		Seq: 10, Fresh: true, Connected: true, PiercingWielded: true, OnFoot: true,
		Status:      &combat.Status{Name: "Syn", Level: level, Class: class},
		Vitals:      &combat.Vitals{HP: 90, MaxHP: 100, MP: 20, MaxMP: 20, MV: 100, MaxMV: 100},
		Progression: &combat.Progression{Position: "standing"},
		Combat:      &combat.Combat{},
		Equipment:   map[string]combat.Item{"wield": {Name: "a dagger"}},
		Entities: &combat.Entities{
			Players: []combat.Player{{Name: "Walker"}},
			Mobs:    []combat.Mob{{Name: "a brown rat", Target: "rat"}},
		},
		Skills: sk,
	}
}

func start(t *testing.T) Validator {
	t.Helper()
	cfg := DefaultConfig()
	cfg.SafeTargets = []string{"rat"}
	cfg.MaxListingAge = 5
	v, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func statusOf(t *testing.T, m Menu, action string) Availability {
	t.Helper()
	for _, a := range m.Actions {
		if a.Action == action {
			return a
		}
	}
	t.Fatalf("%s missing from menu", action)
	return Availability{}
}

func TestParsePractice(t *testing.T) {
	sk := listing(t, mageList, "Magic User", 1)
	if !sk.Complete || sk.Kind != "spell" || len(sk.Entries) != 2 {
		t.Fatalf("%+v", sk)
	}
	if e := sk.Entries[1]; e.Name != "flame arrow" || e.Band != BandFair || e.Mana != 5 {
		t.Fatalf("%+v", e)
	}
	if sk := listing(t, overflowList, "Magic User", 1); sk.Complete || len(sk.Entries) != 1 {
		t.Fatalf("overflow must be incomplete: %+v", sk)
	}
	coloured := "You know of the following spells:\r\n\x1b[31mcure light\x1b[0m            (good) ( \x1b[31m5 mana\x1b[0m )\r\n"
	if sk := listing(t, coloured, "Cleric", 1); len(sk.Entries) != 1 || sk.Entries[0].Mana != 5 || sk.Entries[0].Band != BandGood {
		t.Fatalf("colour broke the parser: %+v", sk)
	}
	if _, err := ParsePractice("You can only practice skills in your guild.\r\n", 1, "Thief", 1); err == nil {
		t.Fatal("non-listing accepted")
	}
	if b, ok := PercentBand(0); !ok || b.Learned() {
		t.Fatal("zero percent is learned")
	}
	if b, ok := PercentBand(100); !ok || b != BandMaster {
		t.Fatal("master band")
	}
}

// TestWarriorCannotBackstab: the headline case, with the control that an
// incomplete listing yields unverified rather than ineligible.
func TestWarriorCannotBackstab(t *testing.T) {
	v := start(t)
	ev := evidence("Warrior", 1, listing(t, warriorList, "Warrior", 1))
	v, m, reason := v.Menu(ev)
	if reason != "" {
		t.Fatal(reason)
	}
	if a := statusOf(t, m, "backstab"); a.Status != StatusIneligible || a.Reasons[0] != ReasonNotListed {
		t.Fatalf("%+v", a)
	}
	if a := statusOf(t, m, "flame arrow"); a.Status != StatusIneligible {
		t.Fatalf("warrior eligible for a spell: %+v", a)
	}
	if a := statusOf(t, m, "kick"); a.Status != StatusHeld || a.Reasons[0] != ReasonNotFighting {
		t.Fatalf("kick outside a fight: %+v", a)
	}
	_, out := v.Validate(ev, Proposal{Seq: 10, Action: "backstab", Target: "rat"})
	if out.Approved || out.Command != "" || out.Reason != ReasonNotListed {
		t.Fatalf("%+v", out)
	}
	// Incomplete listing: absence proves nothing.
	ev2 := evidence("Warrior", 1, &SkillList{Seq: 9, Class: "Warrior", Level: 1, Kind: "skill"})
	_, m2, _ := v.Menu(ev2)
	if a := statusOf(t, m2, "backstab"); a.Status != StatusUnverified || a.Reasons[0] != ReasonListingIncomplete {
		t.Fatalf("%+v", a)
	}
	// Inside a fight kick becomes ready and approves exactly "kick".
	ev.Combat.Fighting, ev.Progression.Fighting, ev.Progression.Position = true, true, "fighting"
	v, m, _ = v.Menu(ev)
	if a := statusOf(t, m, "kick"); a.Status != StatusReady {
		t.Fatalf("%+v", a)
	}
	v2, out := v.Validate(ev, Proposal{Seq: 10, Action: "kick"})
	if !out.Approved || out.Command != "kick" {
		t.Fatalf("%+v", out)
	}
	if _, dup := v2.Validate(ev, Proposal{Seq: 10, Action: "kick"}); dup.Approved || dup.Reason != ReasonDuplicateCommand {
		t.Fatalf("second command on one snapshot: %+v", dup)
	}
}

// TestThiefConditional: class-eligible and learned, usable only when every
// use condition holds.
func TestThiefConditional(t *testing.T) {
	v := start(t)
	ev := evidence("Thief", 1, listing(t, thiefList, "Thief", 1))
	v, m, reason := v.Menu(ev)
	if reason != "" {
		t.Fatal(reason)
	}
	if a := statusOf(t, m, "backstab"); a.Status != StatusReady || a.Band != BandFair {
		t.Fatalf("%+v", a)
	}
	// An exact percentage that agrees with the printed band is accepted.
	sixty := 60
	ev.Skills.Entries[0].Exact = &sixty
	v, m, reason = v.Menu(ev)
	if reason != "" || statusOf(t, m, "backstab").Status != StatusReady {
		t.Fatalf("agreeing exact percentage rejected: %s", reason)
	}
	// Mutating the held snapshot afterwards is caught as stale evidence, so a
	// validator never approves against facts it did not evaluate.
	ninety := 90
	ev.Skills.Entries[0].Exact = &ninety
	if _, out := v.Validate(ev, Proposal{Seq: 10, Action: "backstab", Target: "rat"}); out.Approved || out.Reason != ReasonStaleEvidence {
		t.Fatalf("%+v", out)
	}
	ev.Skills.Entries[0].Exact = &sixty
	if a := statusOf(t, m, "peek"); a.Status != StatusNotLearned {
		t.Fatalf("eligibility without learning must not be usable: %+v", a)
	}
	// A skill with no printed cost is never mana-gated.
	if a := statusOf(t, m, "sneak"); a.Status != StatusReady || a.Mana != 0 {
		t.Fatalf("%+v", a)
	}
	_, out := v.Validate(ev, Proposal{Seq: 10, Action: "backstab", Target: "rat"})
	if !out.Approved || out.Command != "backstab rat" {
		t.Fatalf("%+v", out)
	}
	_, out = v.Validate(ev, Proposal{Seq: 10, Action: "backstab"})
	if out.Approved || out.Reason != ReasonTargetRequired {
		t.Fatalf("%+v", out)
	}
	// Conditions one at a time.
	cases := []struct {
		name   string
		mutate func(*Evidence)
		reason string
	}{
		{"fighting", func(e *Evidence) {
			e.Combat.Fighting, e.Progression.Fighting, e.Progression.Position = true, true, "fighting"
		}, ReasonAlreadyFighting},
		{"sitting", func(e *Evidence) { e.Progression.Position = "sitting" }, ReasonPosition},
		{"unknown weapon type", func(e *Evidence) { e.PiercingWielded = false }, ReasonPiercingUnknown},
		{"mounted or unknown", func(e *Evidence) { e.OnFoot = false }, ReasonOnFootUnknown},
		{"no weapon", func(e *Evidence) { e.Equipment = map[string]combat.Item{} }, ReasonMissingWeapon},
		{"target gone", func(e *Evidence) { e.Entities.Mobs = nil }, ReasonTargetNotVisible},
		{"target busy", func(e *Evidence) { e.Entities.Mobs[0].Fighting = true }, ReasonTargetFighting},
		{"target unsafe", func(e *Evidence) { e.Entities.Mobs[0].Target = "cityguard" }, ReasonUnsafeTarget},
		{"target is player", func(e *Evidence) { e.Entities.Mobs[0].Target = "walker" }, ReasonUnsafeTarget},
	}
	for _, c := range cases {
		e := evidence("Thief", 1, listing(t, thiefList, "Thief", 1))
		c.mutate(&e)
		_, m, reason := v.Menu(e)
		if reason != "" {
			t.Fatalf("%s: %s", c.name, reason)
		}
		if a := statusOf(t, m, "backstab"); a.Status != StatusHeld || a.Reasons[0] != c.reason {
			t.Fatalf("%s: %+v", c.name, a)
		}
		_, out := v.Validate(e, Proposal{Seq: 10, Action: "backstab", Target: "rat"})
		if out.Approved || out.Command != "" {
			t.Fatalf("%s approved: %+v", c.name, out)
		}
	}
	// A different thief never practiced it.
	_, m, _ = v.Menu(evidence("Thief", 1, listing(t, thiefUnlearnedList, "Thief", 1)))
	if a := statusOf(t, m, "backstab"); a.Status != StatusNotLearned {
		t.Fatalf("%+v", a)
	}
}

// TestMageVersusCleric: each class may cast only its own spells, with mana.
func TestMageVersusCleric(t *testing.T) {
	v := start(t)
	// The operator adds a higher-level spell to the catalog; only the listing
	// can say whether this mage may use it.
	v.cfg.catalog["fireball"] = Spec{Verb: "cast", Position: "standing", Cast: true, Targeting: TargetOptional}
	mage := evidence("Magic User", 1, listing(t, mageList, "Magic User", 1))
	v, m, reason := v.Menu(mage)
	if reason != "" {
		t.Fatal(reason)
	}
	if a := statusOf(t, m, "cure light"); a.Status != StatusIneligible {
		t.Fatalf("mage eligible for a cleric spell: %+v", a)
	}
	if a := statusOf(t, m, "flame arrow"); a.Status != StatusReady || a.Mana != 5 {
		t.Fatalf("%+v", a)
	}
	if a := statusOf(t, m, "fireball"); a.Status != StatusIneligible || a.Reasons[0] != ReasonNotListed {
		t.Fatalf("level-15 spell for a level-1 mage: %+v", a)
	}
	_, out := v.Validate(mage, Proposal{Seq: 10, Action: "flame arrow"})
	if out.Approved || out.Reason != ReasonTargetRequired {
		t.Fatalf("%+v", out)
	}
	_, out = v.Validate(mage, Proposal{Seq: 10, Action: "flame arrow", Target: "rat"})
	if !out.Approved || out.Command != "cast 'flame arrow' rat" {
		t.Fatalf("%+v", out)
	}
	_, out = v.Validate(mage, Proposal{Seq: 10, Action: "cure light"})
	if out.Approved || out.Reason != ReasonNotListed {
		t.Fatalf("%+v", out)
	}
	low := evidence("Magic User", 1, listing(t, mageList, "Magic User", 1))
	low.Vitals.MP = 4
	_, m, _ = v.Menu(low)
	if a := statusOf(t, m, "flame arrow"); a.Status != StatusHeld || a.Reasons[0] != ReasonInsufficientMana {
		t.Fatalf("%+v", a)
	}
	// Listed and learned, but with no catalog rules: unverified, with the
	// printed cost and band carried as evidence.
	if a := statusOf(t, m, "infravision"); a.Status != StatusUnverified || a.Band != BandSuperb || a.Mana != 5 {
		t.Fatalf("%+v", a)
	}

	cleric := evidence("Cleric", 1, listing(t, clericList, "Cleric", 1))
	v, m, _ = v.Menu(cleric)
	if a := statusOf(t, m, "flame arrow"); a.Status != StatusIneligible {
		t.Fatalf("cleric eligible for a mage spell: %+v", a)
	}
	if a := statusOf(t, m, "armor"); a.Status != StatusNotLearned {
		t.Fatalf("%+v", a)
	}
	if a := statusOf(t, m, "cure light"); a.Status != StatusReady {
		t.Fatalf("%+v", a)
	}
	if _, out := v.Validate(cleric, Proposal{Seq: 10, Action: "cure light"}); !out.Approved || out.Command != "cast 'cure light'" {
		t.Fatal(out)
	}
	if _, out := v.Validate(cleric, Proposal{Seq: 10, Action: "cure light", Target: "rat"}); out.Approved {
		t.Fatal("must not heal opponent")
	}
	v, _, _ = v.Menu(mage)
	// A numbered keyword must be the one the room reports; the package never
	// invents a disambiguation prefix.
	if _, out := v.Validate(mage, Proposal{Seq: 10, Action: "flame arrow", Target: "2.rat"}); out.Approved || out.Reason != ReasonTargetNotVisible {
		t.Fatalf("%+v", out)
	}
	mage.Entities.Mobs[0].Target = "2.rat"
	v, _, _ = v.Menu(mage)
	if _, out := v.Validate(mage, Proposal{Seq: 10, Action: "flame arrow", Target: "2.rat"}); !out.Approved || out.Command != "cast 'flame arrow' 2.rat" {
		t.Fatalf("%+v", out)
	}
}

func TestInjectionAndUnknownActions(t *testing.T) {
	v := start(t)
	ev := evidence("Thief", 1, listing(t, thiefList, "Thief", 1))
	v, _, _ = v.Menu(ev)
	bad := []Proposal{
		{Seq: 10, Action: "backstab", Target: "rat;quit"},
		{Seq: 10, Action: "backstab", Target: "rat\nquit"},
		{Seq: 10, Action: "backstab", Target: "rat $-"},
		{Seq: 10, Action: "backstab", Target: "0.rat"},
		{Seq: 10, Action: "backstab;quit", Target: "rat"},
		{Seq: 10, Action: "Backstab", Target: "rat"},
		{Seq: 10, Action: "backstab", Target: "someone"},
		{Seq: 10, Action: "sneak", Target: "rat"},
		{Seq: 9, Action: "backstab", Target: "rat"},
		{Seq: 11, Action: "backstab", Target: "rat"},
	}
	for _, p := range bad {
		if _, out := v.Validate(ev, p); out.Approved || out.Command != "" {
			t.Fatalf("%+v approved: %+v", p, out)
		}
	}
	// Case variants are normalised to the validated lowercase keyword, never
	// echoed.
	if _, out := v.Validate(ev, Proposal{Seq: 10, Action: "backstab", Target: "Rat"}); !out.Approved || out.Command != "backstab rat" {
		t.Fatalf("%+v", out)
	}
	// Listed but outside the catalog: the listing still says it is not
	// learned, which is a fact; it is never approved.
	peek := Proposal{Seq: 10, Action: "peek"}
	if _, out := v.Validate(ev, peek); out.Approved || out.Reason != ReasonNotLearned {
		t.Fatalf("%+v", out)
	}
	// Listed, learned, outside the catalog: unknown.
	delete(v.cfg.catalog, "backstab")
	if _, out := v.Validate(ev, Proposal{Seq: 10, Action: "backstab", Target: "rat"}); out.Approved || out.Reason != ReasonUnknownAction {
		t.Fatalf("%+v", out)
	}
}

func TestStaleAndVaryingEvidence(t *testing.T) {
	v := start(t)
	cases := []struct {
		name   string
		mutate func(*Evidence)
		reason string
	}{
		{"disconnected", func(e *Evidence) { e.Connected = false }, ReasonDisconnected},
		{"not fresh", func(e *Evidence) { e.Fresh = false }, ReasonStaleEvidence},
		{"no listing", func(e *Evidence) { e.Skills = nil }, ReasonUnknownSkills},
		{"listing from the future", func(e *Evidence) { e.Skills.Seq = 11 }, ReasonStaleSkills}, {"listing too old", func(e *Evidence) { e.Skills.Seq = 1 }, ReasonStaleSkills},
		{"level changed since listing", func(e *Evidence) { e.Skills.Level = 2 }, ReasonStaleSkills},
		{"class changed since listing", func(e *Evidence) { e.Skills.Class = "Warrior" }, ReasonStaleSkills},
		{"immortal", func(e *Evidence) { e.Status.Level = 31 }, ReasonNotMortal},
		{"no class", func(e *Evidence) { e.Status.Class = "" }, ReasonInvalidStatus},
		{"dead", func(e *Evidence) { e.Progression.Position = "dead" }, ReasonUnknownProgression},
		{"position and combat disagree", func(e *Evidence) { e.Combat.Fighting = true }, ReasonContradictoryEvidence},
		{"mana out of range", func(e *Evidence) { e.Vitals.MP = 99 }, ReasonInvalidStatus},
		{"entry contradicts exact", func(e *Evidence) { zero := 0; e.Skills.Entries[0].Exact = &zero }, ReasonContradictorySkills},
	}
	for _, c := range cases {
		e := evidence("Thief", 1, listing(t, thiefList, "Thief", 1))
		c.mutate(&e)
		nv, m, reason := v.Menu(e)
		if reason != c.reason || len(m.Actions) != 0 {
			t.Fatalf("%s: reason %q, %d actions", c.name, reason, len(m.Actions))
		}
		if _, out := nv.Validate(e, Proposal{Seq: 10, Action: "backstab", Target: "rat"}); out.Approved || out.Command != "" {
			t.Fatalf("%s approved after rejection: %+v", c.name, out)
		}
	}
	// A rejected snapshot blocks proposals until a good one arrives.
	nv, _, _ := v.Menu(evidence("Thief", 1, listing(t, thiefList, "Thief", 1)))
	bad := evidence("Thief", 1, listing(t, thiefList, "Thief", 1))
	bad.Connected = false
	nv, _, _ = nv.Menu(bad)
	if _, out := nv.Validate(bad, Proposal{Seq: 10, Action: "backstab", Target: "rat"}); out.Approved {
		t.Fatal("approved on rejected evidence")
	}
	// Evidence that differs from what the validator holds is not the held snapshot.
	good := evidence("Thief", 1, listing(t, thiefList, "Thief", 1))
	nv, _, _ = nv.Menu(good)
	other := evidence("Thief", 1, listing(t, thiefList, "Thief", 1))
	other.Vitals.MP = 5
	if _, out := nv.Validate(other, Proposal{Seq: 10, Action: "backstab", Target: "rat"}); out.Approved || out.Reason != ReasonStaleEvidence {
		t.Fatalf("%+v", out)
	}
	if _, out := (Validator{}).Validate(good, Proposal{Seq: 10, Action: "backstab", Target: "rat"}); out.Reason != ReasonInvalidConfig {
		t.Fatalf("zero validator: %+v", out)
	}
}

func TestCooldownAndConfig(t *testing.T) {
	cfg := DefaultConfig()
	cfg.SafeTargets = []string{"rat"}
	cat := DefaultCatalog()
	sp := cat["kick"]
	sp.CooldownObs = 3
	cat["kick"] = sp
	cfg.Catalog = cat
	v, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ev := evidence("Warrior", 1, listing(t, warriorList, "Warrior", 1))
	ev.Combat.Fighting, ev.Progression.Fighting, ev.Progression.Position = true, true, "fighting"
	v, _, _ = v.Menu(ev)
	v2, out := v.Validate(ev, Proposal{Seq: 10, Action: "kick"})
	if !out.Approved {
		t.Fatalf("%+v", out)
	}
	for seq := uint64(11); seq < 14; seq++ {
		e := ev
		e.Seq, e.Skills = seq, &SkillList{Seq: 1, Class: "Warrior", Level: 1, Kind: "skill", Complete: true, Entries: ev.Skills.Entries}
		var m Menu
		var reason string
		v2, m, reason = v2.Menu(e)
		if reason != "" {
			t.Fatal(reason)
		}
		if a := statusOf(t, m, "kick"); a.Status != StatusHeld || a.Reasons[0] != ReasonCooldown {
			t.Fatalf("seq %d: %+v", seq, a)
		}
	}
	e := ev
	e.Seq = 14
	v2, m, _ := v2.Menu(e)
	if a := statusOf(t, m, "kick"); a.Status != StatusReady {
		t.Fatalf("cooldown did not expire: %+v", a)
	}
	// Pure: the receiver and inputs are untouched.
	if v.usedAt["kick"] != 0 || v.approved != 0 || v2.usedAt["kick"] != 10 {
		t.Fatalf("validator mutated: %v %v", v.usedAt, v2.usedAt)
	}

	// Config validation.
	cfg0 := DefaultConfig()
	cfg0.SafeTargets = []string{"rat"}
	bad := []func(Config) Config{
		func(c Config) Config { c.SafeTargets = nil; return c },
		func(c Config) Config { c.SafeTargets = []string{"a rat"}; return c },
		func(c Config) Config { c.Catalog = nil; return c },
		func(c Config) Config { c.Catalog = Catalog{"rat;quit": {Verb: "kick", Position: "any"}}; return c },
		func(c Config) Config { c.Catalog = Catalog{"kick": {Verb: "kick;quit", Position: "any"}}; return c },
		func(c Config) Config { c.Catalog = Catalog{"kick": {Verb: "kick", Position: "flying"}}; return c },
		func(c Config) Config { c.Catalog = Catalog{"x": {Verb: "flee", Cast: true}}; return c },
		func(c Config) Config { c.MaxMortalLevel = -1; return c },
	}
	for i, f := range bad {
		if _, err := New(f(cfg0)); err == nil {
			t.Fatalf("case %d accepted", i)
		}
	}
	if !strings.Contains(strings.ToLower(DefaultCatalog()["backstab"].Position), "stand") {
		t.Fatal("backstab spec")
	}
	if !reflect.DeepEqual(ReadyNames(m), []string{"kick"}) {
		t.Fatal("ready helper")
	}
}

// ReadyNames is a test helper listing ready action names.
func ReadyNames(m Menu) []string {
	var out []string
	for _, a := range m.Ready() {
		out = append(out, a.Action)
	}
	return out
}

func TestReadyMenuRejectsRolledBackObservation(t *testing.T) {
	ev := evidence("Warrior", 1, listing(t, warriorList, "Warrior", 1))
	ev.Combat.Fighting, ev.Progression.Fighting, ev.Progression.Position = true, true, "fighting"
	v, m, reason := start(t).Menu(ev)
	if reason != "" || !reflect.DeepEqual(ReadyNames(m), []string{"kick"}) {
		t.Fatal(reason, m)
	}
	ev.Seq--
	_, m, reason = v.Menu(ev)
	if reason != ReasonStaleEvidence || len(m.Ready()) != 0 {
		t.Fatal(reason, m)
	}
}
