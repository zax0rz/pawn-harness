package menu_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/darkpawns/combat/replay"
	"github.com/zax0rz/pawn-harness/internal/darkpawns/menu"
	"github.com/zax0rz/pawn-harness/internal/options"
)

func intPtr(n int) *int { return &n }

func baseSnapshot() replay.WireSnapshot {
	inv := []replay.WireItemEntry{
		{Name: "a rye biscuit", VNum: 91827},
		{Name: "a cedar waterskin", VNum: 91828},
	}
	eq := map[string]replay.WireItemEntry{
		"wield": {Name: "a bronze mace", VNum: 91829},
	}
	return replay.WireSnapshot{
		SessionID:      "synth-1",
		Seq:            10,
		Command:        "look",
		Text:           "A Stone Courtyard\r\n",
		PromptReceived: true,
		State: replay.WireStateSnapshot{
			Connected:   true,
			GMCPEnabled: true,
			EOREnabled:  true,
			Vitals: replay.WireTracked[replay.WireVitals]{
				Known: true, Fresh: true, Seq: 1,
				Value: &replay.WireVitals{HP: 80, MaxHP: 100, MP: 40, MaxMP: 50, MV: 60, MaxMV: 100},
			},
			Status: replay.WireTracked[replay.WireStatus]{
				Known: true, Fresh: true, Seq: 2,
				Value: &replay.WireStatus{Name: "Alden", Level: 3, Race: "Human", Class: "Warrior", Gold: 12},
			},
			Progression: replay.WireTracked[replay.WireProgression]{
				Known: true, Fresh: true, Seq: 3,
				Value: &replay.WireProgression{Exp: 500, TNL: 1500, Position: "standing", Fighting: false},
			},
			Combat: replay.WireTracked[replay.WireCombat]{
				Known: true, Fresh: true, Seq: 4,
				Value: &replay.WireCombat{Fighting: false},
			},
			Skills: replay.WireTracked[replay.WireSkills]{
				Known: true, Fresh: true, Seq: 5,
				Value: &replay.WireSkills{
					Practices: 1,
					Kind:      "skill",
					Skills: []replay.WireSkillEntry{
						{Name: "kick", Proficiency: "average"},
						{Name: "bash", Proficiency: "not learned"},
					},
				},
			},
			Inventory: replay.WireTracked[[]replay.WireItemEntry]{
				Known: true, Fresh: true, Seq: 6, Value: &inv,
			},
			Equipment: replay.WireTracked[map[string]replay.WireItemEntry]{
				Known: true, Fresh: true, Seq: 7, Value: &eq,
			},
			Room: replay.WireTracked[replay.WireRoomInfo]{
				Known: true, Fresh: true, Seq: 8,
				Value: &replay.WireRoomInfo{
					Num:         84729,
					Name:        "A Stone Courtyard",
					Area:        "Old Keep",
					Environment: "City",
					Exits:       map[string]int{"n": 84730, "s": 84731},
				},
			},
			Entities: replay.WireTracked[replay.WireRoomEntities]{
				Known: true, Fresh: true, Seq: 8,
				Value: &replay.WireRoomEntities{
					Num:     84729,
					Players: []replay.WireRoomPlayer{},
					Mobs:    []replay.WireRoomMob{{Name: "a gray beetle", Target: "beetle", Fighting: false}},
					Items:   []replay.WireRoomItem{{Name: "a stone basin", Target: "basin"}},
				},
			},
		},
	}
}

func commandSet(m options.Menu) map[string]bool {
	out := make(map[string]bool, len(m.Options))
	for _, o := range m.Options {
		out[o.Command] = true
	}
	return out
}

func TestPostureAndCombatGrammarTable(t *testing.T) {
	cfg := options.Config{MaxOptions: 100}

	cases := []struct {
		name      string
		mutate    func(*replay.WireSnapshot)
		wantHas   []string
		wantNoHas []string
	}{
		{
			name: "standing out of combat",
			wantHas: []string{
				"north", "south",
				"look", "score", "inventory", "equipment", "exits", "list", "practice",
				"rest", "sit", "sleep",
				"kill beetle", "kick beetle", "examine beetle",
				"get basin", "drink basin", "examine basin",
				"drop biscuit", "eat biscuit", "wear biscuit", "wield biscuit", "examine biscuit",
				"drink waterskin", "drop waterskin",
				"remove mace", "examine mace",
			},
			wantNoHas: []string{
				"stand", "wake", "flee", "bash beetle",
			},
		},
		{
			name: "fighting in combat",
			mutate: func(s *replay.WireSnapshot) {
				s.State.Progression.Value.Position = "fighting"
				s.State.Progression.Value.Fighting = true
				s.State.Combat.Value.Fighting = true
				s.State.Skills.Value.Skills = []replay.WireSkillEntry{
					{Name: "kick", Proficiency: "good"},
					{Name: "bash", Proficiency: "fair"},
					{Name: "backstab", Proficiency: "good"},
					{Name: "disarm", Proficiency: "poor"},
					{Name: "parry", Proficiency: "average"},
					{Name: "retreat", Proficiency: "fair"},
					{Name: "escape of the mongoose", Proficiency: "good"},
					{Name: "berserk", Proficiency: "average"},
				}
			},
			wantHas: []string{
				"flee", "look", "score", "inventory", "equipment", "exits", "practice",
				"kick beetle", "bash beetle", "disarm", "parry", "retreat", "escape", "berserk",
			},
			wantNoHas: []string{
				"north", "south", "kill beetle", "backstab beetle",
				"rest", "sit", "sleep", "stand", "wake", "list",
			},
		},
		{
			name: "sitting during combat allows stand but not flee",
			mutate: func(s *replay.WireSnapshot) {
				s.State.Progression.Value.Position = "sitting"
				s.State.Progression.Value.Fighting = true
				s.State.Combat.Value.Fighting = true
			},
			wantHas:   []string{"stand", "look", "score", "inventory"},
			wantNoHas: []string{"flee", "north", "kill beetle", "kick beetle", "rest", "sit", "sleep"},
		},
		{
			name: "resting out of combat",
			mutate: func(s *replay.WireSnapshot) {
				s.State.Progression.Value.Position = "resting"
			},
			wantHas:   []string{"stand", "sit", "sleep", "look", "score", "inventory", "equipment", "exits", "practice", "eat biscuit"},
			wantNoHas: []string{"north", "south", "kill beetle", "kick beetle", "rest", "wake", "list", "flee"},
		},
		{
			name: "sleeping",
			mutate: func(s *replay.WireSnapshot) {
				s.State.Progression.Value.Position = "sleeping"
			},
			wantHas:   []string{"wake", "score", "inventory", "equipment"},
			wantNoHas: []string{"look", "stand", "sit", "rest", "sleep", "north", "kill beetle", "exits", "practice"},
		},
		{
			name: "stunned allows only POS_DEAD verbs",
			mutate: func(s *replay.WireSnapshot) {
				s.State.Progression.Value.Position = "stunned"
			},
			wantHas:   []string{"score", "inventory"},
			wantNoHas: []string{"equipment", "wake", "look", "stand", "north", "kill beetle", "flee"},
		},
		{
			name: "exhausted zero MV blocks movement and bash",
			mutate: func(s *replay.WireSnapshot) {
				s.State.Vitals.Value.MV = 0
				s.State.Skills.Value.Skills = []replay.WireSkillEntry{
					{Name: "bash", Proficiency: "good"},
					{Name: "kick", Proficiency: "good"},
				}
			},
			wantHas:   []string{"look", "rest", "kick beetle", "kill beetle"},
			wantNoHas: []string{"north", "south", "bash beetle"},
		},
		{
			name: "low MV (5) allows movement but blocks bash (10 MV)",
			mutate: func(s *replay.WireSnapshot) {
				s.State.Vitals.Value.MV = 5
				s.State.Skills.Value.Skills = []replay.WireSkillEntry{
					{Name: "bash", Proficiency: "good"},
				}
			},
			wantHas:   []string{"north", "south"},
			wantNoHas: []string{"bash beetle"},
		},
		{
			name: "multi-word combat skills and not learned filtering",
			mutate: func(s *replay.WireSnapshot) {
				s.State.Skills.Value.Skills = []replay.WireSkillEntry{
					{Name: "strike of revenge", Proficiency: "good"},
					{Name: "serpent kick", Proficiency: "not learned"},
					{Name: "dragon kick", Proficiency: "fair"},
					{Name: "tiger punch", Proficiency: "NOT LEARNED"},
					{Name: "backstab", Proficiency: "average"},
				}
			},
			wantHas:   []string{"strike beetle", "dragon beetle", "backstab beetle"},
			wantNoHas: []string{"serpent beetle", "tiger beetle", "kick beetle"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snap := baseSnapshot()
			if tc.mutate != nil {
				tc.mutate(&snap)
			}
			m := menu.FromSnapshot(snap, cfg)
			got := commandSet(m)
			for _, want := range tc.wantHas {
				if !got[want] {
					t.Errorf("missing expected command %q; got %v", want, slices.Sorted(func(yield func(string) bool) {
						for k := range got {
							if !yield(k) {
								return
							}
						}
					}))
				}
			}
			for _, bad := range tc.wantNoHas {
				if got[bad] {
					t.Errorf("unexpected command %q present", bad)
				}
			}
		})
	}
}

func TestDoorsBehavior(t *testing.T) {
	cfg := options.Config{MaxOptions: 100}

	t.Run("closed, open, locked, and unnamed doors in current room", func(t *testing.T) {
		snap := baseSnapshot()
		snap.State.Room.Value.Exits = map[string]int{"n": 84730, "e": 84731, "s": 84732, "w": 84733, "u": 84734}
		snap.State.Doors = replay.WireTracked[replay.WireRoomDoors]{
			Known: true, Fresh: true, Seq: 9,
			Value: &replay.WireRoomDoors{
				Num: 84729,
				Doors: map[string]replay.WireRoomDoor{
					"n": {Name: "gate", State: "closed"},
					"e": {Name: "door", State: "open"},
					"s": {Name: "hatch", State: "locked"},
					"w": {Name: "", State: "closed"},
				},
			},
		}

		m := menu.FromSnapshot(snap, cfg)
		got := commandSet(m)

		// Closed and locked doors remove their direction from exits; open and unblocked remain.
		for _, want := range []string{"east", "up", "open gate north", "close door east", "open door west"} {
			if !got[want] {
				t.Errorf("missing expected command %q", want)
			}
		}
		for _, bad := range []string{"north", "south", "west", "open hatch south", "close hatch south", "open  west"} {
			if got[bad] {
				t.Errorf("unexpected command %q", bad)
			}
		}
	})

	t.Run("doors require POS_SITTING or above", func(t *testing.T) {
		snap := baseSnapshot()
		snap.State.Doors = replay.WireTracked[replay.WireRoomDoors]{
			Known: true, Fresh: true, Seq: 9,
			Value: &replay.WireRoomDoors{
				Num:   84729,
				Doors: map[string]replay.WireRoomDoor{"n": {Name: "gate", State: "closed"}},
			},
		}

		snap.State.Progression.Value.Position = "resting"
		if commandSet(menu.FromSnapshot(snap, cfg))["open gate north"] {
			t.Fatal("resting character should not be offered open door")
		}
		snap.State.Progression.Value.Position = "sitting"
		if !commandSet(menu.FromSnapshot(snap, cfg))["open gate north"] {
			t.Fatal("sitting character should be offered open door")
		}
	})

	t.Run("negative control: doors for another room are Unknown", func(t *testing.T) {
		snap := baseSnapshot()
		snap.State.Doors = replay.WireTracked[replay.WireRoomDoors]{
			Known: true, Fresh: true, Seq: 9,
			Value: &replay.WireRoomDoors{
				Num:   99999, // different from room 84729
				Doors: map[string]replay.WireRoomDoor{"n": {Name: "gate", State: "closed"}},
			},
		}
		obs, doors := menu.Observe(snap.State)
		if doors.Known {
			t.Fatalf("doors for another room should be Unknown, got %+v", doors)
		}
		if !obs.Exits.Known || !slices.Contains(obs.Exits.Value, "north") {
			t.Fatalf("foreign room door should not block current room exit: %+v", obs.Exits)
		}
		got := commandSet(menu.FromSnapshot(snap, cfg))
		if got["open gate north"] {
			t.Fatal("foreign room door emitted an open command")
		}
	})
}

func TestItemKeywordGuessingAndCollisions(t *testing.T) {
	cfg := options.Config{MaxOptions: 100}

	t.Run("colliding guessed keywords between different visible items are skipped", func(t *testing.T) {
		snap := baseSnapshot()
		inv := []replay.WireItemEntry{
			{Name: "a rusty blade", VNum: 5001},
			{Name: "a polished blade", VNum: 5002},
			{Name: "a copper lantern (glowing)", VNum: 5003},
			{Name: "a loaf of oat bread", VNum: 5004},
			{Name: "a loaf of oat bread", VNum: 5004}, // identical item, not two different items
		}
		eq := map[string]replay.WireItemEntry{
			"finger": {Name: "a silver ring", VNum: 5005},
			"neck":   {Name: "a brass ring", VNum: 5006},
			"body":   {Name: "a wool cloak", VNum: 5007},
		}
		snap.State.Inventory.Value = &inv
		snap.State.Equipment.Value = &eq

		m := menu.FromSnapshot(snap, cfg)
		got := commandSet(m)

		for _, want := range []string{"drop lantern", "eat bread", "remove cloak"} {
			if !got[want] {
				t.Errorf("missing expected non-colliding item command %q", want)
			}
		}
		for _, bad := range []string{"drop blade", "wield blade", "examine blade", "remove ring", "examine ring"} {
			if got[bad] {
				t.Errorf("colliding guessed keyword emitted %q", bad)
			}
		}
	})

	t.Run("collision across inventory and room item skips guessed inventory item", func(t *testing.T) {
		snap := baseSnapshot()
		inv := []replay.WireItemEntry{
			{Name: "a carved clay basin", VNum: 6001},
			{Name: "a tin cup", VNum: 6002},
		}
		snap.State.Inventory.Value = &inv
		// Room already has "a stone basin" with target "basin".

		obs, _ := menu.Observe(snap.State)
		if !obs.Inventory.Known || len(obs.Inventory.Value) != 1 || obs.Inventory.Value[0].Keyword != "cup" {
			t.Fatalf("expected only non-colliding cup in inventory, got %+v", obs.Inventory)
		}
	})
}

func TestNegativeControlsStaleAndUnknownSlots(t *testing.T) {
	t.Run("stale slots become Unknown not empty", func(t *testing.T) {
		snap := baseSnapshot()
		snap.State.Vitals.Fresh = false
		snap.State.Progression.Fresh = false
		snap.State.Combat.Fresh = false
		snap.State.Skills.Fresh = false
		snap.State.Inventory.Fresh = false
		snap.State.Equipment.Fresh = false
		snap.State.Room.Fresh = false
		snap.State.Entities.Fresh = false
		snap.State.Doors = replay.WireTracked[replay.WireRoomDoors]{
			Known: true, Fresh: false, Seq: 9,
			Value: &replay.WireRoomDoors{Num: 84729, Doors: map[string]replay.WireRoomDoor{"n": {Name: "gate", State: "closed"}}},
		}

		obs, doors := menu.Observe(snap.State)
		if obs.Posture.Known || obs.InCombat.Known || obs.Exits.Known ||
			obs.Creatures.Known || obs.Players.Known || obs.RoomItems.Known ||
			obs.Inventory.Known || obs.Equipment.Known || obs.Skills.Known ||
			obs.Resources.Known || doors.Known {
			t.Fatalf("stale slots leaked into Known state: obs=%+v doors=%+v", obs, doors)
		}
		m := menu.FromSnapshot(snap, options.Config{})
		if len(m.Options) != 0 || m.Status != options.StatusEmpty {
			t.Fatalf("all-stale state should produce empty menu, got %+v", m)
		}
	})

	t.Run("unknown, nil-value, contradictory, and disconnected states become Unknown", func(t *testing.T) {
		// Known slot with nil value (missing on wire).
		snap := baseSnapshot()
		snap.State.Room.Value.Exits = nil
		snap.State.Inventory.Value = nil
		snap.State.Combat.Value.Fighting = true // contradicts progression.fighting=false
		snap.State.Progression.Value.Position = "floating_in_void"
		snap.State.Vitals.Value.MaxHP = 0
		snap.State.Entities.Value.Num = 99999 // mismatched room

		obs, _ := menu.Observe(snap.State)
		if obs.Exits.Known || obs.Inventory.Known || obs.InCombat.Known ||
			obs.Posture.Known || obs.Resources.Known ||
			obs.Creatures.Known || obs.Players.Known || obs.RoomItems.Known {
			t.Fatalf("malformed/contradictory slots became Known: %+v", obs)
		}

		// Disconnected snapshot -> everything Unknown.
		disc := baseSnapshot()
		disc.State.Connected = false
		obsDisc, doorsDisc := menu.Observe(disc.State)
		if obsDisc.Posture.Known || obsDisc.Exits.Known || obsDisc.Resources.Known || doorsDisc.Known {
			t.Fatalf("disconnected snapshot produced Known fields: %+v", obsDisc)
		}
	})
}

func TestNegativeControlOtherPlayerNeverAttackable(t *testing.T) {
	cfg := options.Config{MaxOptions: 100}
	snap := baseSnapshot()
	snap.State.Entities.Value.Players = []replay.WireRoomPlayer{
		{Name: "Bram", Position: "standing", Fighting: false},
		{Name: "Beetle", Position: "standing", Fighting: false}, // collides with mob keyword "beetle"
	}
	snap.State.Skills.Value.Skills = []replay.WireSkillEntry{
		{Name: "kick", Proficiency: "good"},
		{Name: "backstab", Proficiency: "good"},
		{Name: "rescue", Proficiency: "good"},
	}

	m := menu.FromSnapshot(snap, cfg)
	for _, opt := range m.Options {
		if opt.Attack && (strings.Contains(strings.ToLower(opt.Command), "bram") ||
			strings.Contains(strings.ToLower(opt.Command), "beetle")) {
			t.Fatalf("player-targeting or player-colliding attack emitted: %+v", opt)
		}
	}
	// Non-attack rescue for visible player Bram is allowed.
	if !commandSet(m)["rescue bram"] {
		t.Fatalf("expected non-attack rescue bram, got %+v", m.Options)
	}
}

func TestNegativeControlShellAndNewlineInjection(t *testing.T) {
	cfg := options.Config{MaxOptions: 100}
	snap := baseSnapshot()
	inv := []replay.WireItemEntry{
		{Name: "a blade; rm -rf /", VNum: 7001},
		{Name: "a potion\nquit", VNum: 7002},
		{Name: "a staff | sh", VNum: 7003},
		{Name: "a scroll $(id)", VNum: 7004},
		{Name: "a ring `whoami`", VNum: 7005},
		{Name: "a plain apple", VNum: 7006},
	}
	eq := map[string]replay.WireItemEntry{
		"wield": {Name: "a club; quit\r\n", VNum: 7007},
	}
	snap.State.Inventory.Value = &inv
	snap.State.Equipment.Value = &eq
	snap.State.Entities.Value.Mobs = []replay.WireRoomMob{
		{Name: "a mimic; quit\nkill self", Target: "mimic;quit"},
		{Name: "a goblin\ndrop all", Target: "goblin\nquit"},
	}
	snap.State.Entities.Value.Items = []replay.WireRoomItem{
		{Name: "a chest; quit", Target: "chest;quit"},
	}
	snap.State.Entities.Value.Players = []replay.WireRoomPlayer{
		{Name: "Eve; quit\n", Position: "standing"},
	}
	snap.State.Doors = replay.WireTracked[replay.WireRoomDoors]{
		Known: true, Fresh: true, Seq: 9,
		Value: &replay.WireRoomDoors{
			Num: 84729,
			Doors: map[string]replay.WireRoomDoor{
				"n": {Name: "gate;quit", State: "closed"},
				"s": {Name: "door\nquit", State: "open"},
			},
		},
	}
	snap.State.Skills.Value.Skills = []replay.WireSkillEntry{
		{Name: "kick; quit", Proficiency: "good"},
		{Name: "bash\nquit", Proficiency: "good"},
	}

	m := menu.FromSnapshot(snap, cfg)
	for _, opt := range m.Options {
		for _, field := range []string{opt.Command, opt.Description, opt.Source, opt.Verb, opt.Target} {
			if strings.ContainsAny(field, ";|&$`\r\n") {
				t.Fatalf("injection characters leaked into option %+v", opt)
			}
			if strings.Contains(strings.ToLower(field), "quit") || strings.Contains(strings.ToLower(field), "whoami") {
				t.Fatalf("injected payload leaked into option %+v", opt)
			}
		}
	}
	// Clean apple still works.
	if !commandSet(m)["eat apple"] {
		t.Fatalf("safe item eat apple should still be offered")
	}
}

func TestNegativeControlNoWorldIdentifiersLeak(t *testing.T) {
	// Sentinel room numbers and item vnums must never appear anywhere in
	// Observation, Menu, Option, Description, Reason, or decode errors.
	sentinels := []string{"84729", "84730", "84731", "91827", "91828", "91829"}
	snap := baseSnapshot()
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}

	obs, doors := menu.Observe(snap.State)
	obsDump := fmt.Sprintf("%+v %+v", obs, doors)
	for _, s := range sentinels {
		if strings.Contains(obsDump, s) {
			t.Fatalf("world identifier %s leaked into observation: %s", s, obsDump)
		}
	}

	m, err := menu.FromRow(raw)
	if err != nil {
		t.Fatalf("FromRow valid: %v", err)
	}
	menuBytes, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sentinels {
		if strings.Contains(string(menuBytes), s) {
			t.Fatalf("world identifier %s leaked into menu: %s", s, menuBytes)
		}
	}

	// Malformed rows carrying room numbers or vnums must never leak them in errors.
	badRows := []string{
		`{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"doors":{"known":true,"fresh":true,"value":{"num":"84729","doors":{}}}}}`,
		`{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"room":{"known":true,"fresh":true,"value":{"num":"84729","name":"Hall"}}}}`,
		`{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"inventory":{"known":true,"fresh":true,"value":[{"name":"a cup","vnum":"91827"}]}}}`,
	}
	for _, bad := range badRows {
		_, err := menu.FromRow([]byte(bad))
		if err == nil {
			t.Fatalf("expected error for malformed row %s", bad)
		}
		if !errors.Is(err, menu.ErrInvalidRow) {
			t.Fatalf("expected ErrInvalidRow, got %v", err)
		}
		for _, s := range sentinels {
			if strings.Contains(err.Error(), s) {
				t.Fatalf("world identifier %s leaked into error: %v", s, err)
			}
		}
	}
}
