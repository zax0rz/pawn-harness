package options_test

import (
	"reflect"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/options"
)

// TestGenericOrbitalGrammar exercises internal/options with an invented sci-fi
// orbital salvage MUD grammar, proving zero coupling to Dark Pawns vocabulary.
func TestGenericOrbitalGrammar(t *testing.T) {
	orbitalGrammar := options.Grammar{
		Verbs: []options.Verb{
			{
				Command: "thruster", Description: "Burn thruster toward",
				Target: options.TargetExit, RequiredPostures: []string{"anchored", "floating"},
				Combat: options.CombatForbidden, MinResources: map[string]int{"power": 2},
			},
			{
				Command: "zap", Description: "Fire arc emitter at",
				Target: options.TargetCreature, RequiredPostures: []string{"anchored"},
				Combat: options.CombatAllowed, MinResources: map[string]int{"power": 5}, Attack: true,
			},
			{
				Command: "emp", Description: "Discharge pulse at",
				Target: options.TargetCreature, RequiredPostures: []string{"anchored"},
				Combat: options.CombatAllowed, RequiredSkill: "emp-pulse",
				MinResources: map[string]int{"power": 15}, Attack: true,
			},
			{
				Command: "hail", Description: "Open comms with",
				Target: options.TargetPlayer, Combat: options.CombatAllowed,
			},
			{
				Command: "salvage", Description: "Collect",
				Target: options.TargetRoomItem, RequiredPostures: []string{"anchored", "floating"},
				Combat: options.CombatForbidden,
			},
			{
				Command: "jettison", Description: "Eject",
				Target: options.TargetInventory, Combat: options.CombatForbidden,
			},
			{
				Command: "unclip", Description: "Unclip",
				Target: options.TargetEquipment, Combat: options.CombatForbidden,
			},
			{
				Command: "disengage", Description: "Break contact",
				Target: options.TargetNone, Combat: options.CombatOnly, MinResources: map[string]int{"power": 1},
			},
			{
				Command: "scan", Description: "Run deck sensor sweep",
				Target: options.TargetNone, Combat: options.CombatAllowed,
			},
		},
	}

	// Out of combat, anchored, enough power for thruster/zap but NOT emp (power=10 < 15).
	obs := options.Observation{
		Posture:   options.Known("anchored"),
		InCombat:  options.Known(false),
		Exits:     options.Known([]string{"aft", "airlock-a"}),
		Creatures: options.Known([]options.Entity{{Keyword: "2.sentry", Name: "a damaged hull sentry"}}),
		Players:   options.Known([]options.Entity{{Keyword: "vega", Name: "Pilot Vega"}}),
		RoomItems: options.Known([]options.Item{{Keyword: "cell-9", Name: "a cracked battery"}}),
		Inventory: options.Known([]options.Item{{Keyword: "wrench", Name: "a torque wrench"}}),
		Equipment: options.Known([]options.Item{{Keyword: "mag-boots", Slot: "feet"}}),
		Skills:    options.Known([]string{"emp-pulse", "weld"}),
		Resources: options.Known(map[string]options.Resource{
			"oxygen": {Current: 80, Max: 100},
			"power":  {Current: 10, Max: 50},
		}),
	}

	menu := options.Build(obs, orbitalGrammar, options.Config{MaxOptions: 12})
	want := []string{
		"thruster aft",
		"thruster airlock-a",
		"scan",
		"zap 2.sentry",
		"salvage cell-9",
		"jettison wrench",
		"unclip mag-boots",
		"hail vega",
	}
	if got := commands(menu.Options); !reflect.DeepEqual(got, want) {
		t.Fatalf("out-of-combat commands = %v, want %v", got, want)
	}
	if menu.Status != options.StatusReady || len(menu.Reasons) != 0 {
		t.Fatalf("unexpected status=%q reasons=%+v", menu.Status, menu.Reasons)
	}

	// Verify factual Source fields match observed evidence.
	if menu.Options[0].Source != "exit aft" || menu.Options[3].Source != "creature 2.sentry" {
		t.Fatalf("unexpected sources: %+v, %+v", menu.Options[0], menu.Options[3])
	}

	// Apply domain safety rule protecting mag-boots in vacuum.
	filtered := options.Filter(menu, obs, options.Rule{
		Name: "keep_mag_boots",
		Withhold: func(_ options.Observation, opt options.Option) (bool, string) {
			return opt.TargetKind == options.TargetEquipment && opt.Target == "mag-boots", "mag-boots required for hull anchorage"
		},
	})
	if len(filtered.Withheld) != 1 || filtered.Withheld[0].Option.Command != "unclip mag-boots" || filtered.Withheld[0].Rule != "keep_mag_boots" {
		t.Fatalf("unexpected withheld: %+v", filtered.Withheld)
	}

	// Switch to combat with higher power (20): disengage and emp appear, out-of-combat verbs disappear.
	obsCombat := obs
	obsCombat.InCombat = options.Known(true)
	obsCombat.Resources = options.Known(map[string]options.Resource{
		"oxygen": {Current: 80, Max: 100},
		"power":  {Current: 20, Max: 50},
	})
	inCombat := options.Build(obsCombat, orbitalGrammar, options.Config{MaxOptions: 12})
	wantCombat := []string{"disengage", "scan", "emp 2.sentry", "zap 2.sentry", "hail vega"}
	if got := commands(inCombat.Options); !reflect.DeepEqual(got, wantCombat) {
		t.Fatalf("in-combat commands = %v, want %v", got, wantCombat)
	}
	if inCombat.Options[2].Source != "creature 2.sentry, skill emp-pulse" {
		t.Fatalf("expected skill evidence in emp source, got %q", inCombat.Options[2].Source)
	}
}
