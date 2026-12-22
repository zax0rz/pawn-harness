package options_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/options"
)

func checkMenuInvariants(t *testing.T, obs options.Observation, g options.Grammar, cfg options.Config, m options.Menu) {
	t.Helper()
	limit := cfg.MaxOptions
	if limit <= 0 {
		limit = options.DefaultMaxOptions
	}
	if len(m.Options) > limit {
		t.Fatalf("option count %d exceeds limit %d", len(m.Options), limit)
	}
	switch len(m.Options) {
	case 0:
		if m.Status != options.StatusEmpty || m.Notice == "" {
			t.Fatalf("empty menu missing status/notice: %+v", m)
		}
	case 1:
		if m.Status != options.StatusSingle || m.Notice == "" {
			t.Fatalf("single menu missing status/notice: %+v", m)
		}
	default:
		if m.Status != options.StatusReady || m.Notice != "" {
			t.Fatalf("ready menu bad status/notice: %+v", m)
		}
	}

	seen := map[string]bool{}
	for _, opt := range m.Options {
		if opt.Command == "" || strings.TrimSpace(opt.Command) != opt.Command || strings.Contains(opt.Command, "  ") {
			t.Fatalf("malformed command %q", opt.Command)
		}
		for i := 0; i < len(opt.Command); i++ {
			b := opt.Command[i]
			ok := (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == ' ' || b == '.' || b == '-' || b == '_'
			if !ok {
				t.Fatalf("unsafe byte 0x%02x in command %q", b, opt.Command)
			}
		}
		for _, field := range []string{opt.Description, opt.Source} {
			for i := 0; i < len(field); i++ {
				if field[i] < 0x20 || field[i] > 0x7e {
					t.Fatalf("non-printable byte 0x%02x in %q", field[i], field)
				}
			}
		}
		if target := strings.ToLower(opt.Target); target == "all" || strings.HasSuffix(target, ".all") {
			t.Fatalf("group target emitted: %q", opt.Command)
		}
		if opt.Attack && opt.TargetKind == options.TargetPlayer {
			t.Fatalf("player attack option emitted: %+v", opt)
		}
		key := strings.ToLower(opt.Command)
		if seen[key] {
			t.Fatalf("duplicate command %q", opt.Command)
		}
		seen[key] = true
	}

	// Determinism under reversed observation slices.
	rev := obs
	if obs.Exits.Known {
		s := slices.Clone(obs.Exits.Value)
		slices.Reverse(s)
		rev.Exits = options.Known(s)
	}
	if obs.Creatures.Known {
		s := slices.Clone(obs.Creatures.Value)
		slices.Reverse(s)
		rev.Creatures = options.Known(s)
	}
	if obs.RoomItems.Known {
		s := slices.Clone(obs.RoomItems.Value)
		slices.Reverse(s)
		rev.RoomItems = options.Known(s)
	}
	mRev := options.Build(rev, g, cfg)
	if !reflect.DeepEqual(m.Options, mRev.Options) {
		t.Fatalf("order depended on input slice order:\n forward=%+v\n reverse=%+v", m.Options, mRev.Options)
	}
}

func FuzzBuildCommandInjection(f *testing.F) {
	seeds := []string{
		"east",
		"2.rat",
		"rat; quit",
		"rat\nkill king",
		"rat\r\ndrop all",
		"\x1b[31mrat",
		"3001",
		"0.rat",
		"-rf",
		"$(whoami)",
		"`id`",
		"a|b&c",
		"rat\x00quit",
		"r\u00e9t",
		strings.Repeat("x", 80),
	}
	for _, s := range seeds {
		f.Add(s, s, s, 8)
	}

	f.Fuzz(func(t *testing.T, a, b, c string, maxOpts int) {
		obs := options.Observation{
			Posture:   options.Known(a),
			InCombat:  options.Known(false),
			Exits:     options.Known([]string{a, b, "east"}),
			Creatures: options.Known([]options.Entity{{Keyword: a, Name: c}, {Keyword: b, Name: a, IsPlayer: len(c)%2 == 1}}),
			Players:   options.Known([]options.Entity{{Keyword: c, Name: a}}),
			RoomItems: options.Known([]options.Item{{Keyword: b, Name: c}}),
			Inventory: options.Known([]options.Item{{Keyword: c, Name: b}}),
			Equipment: options.Known([]options.Item{{Keyword: a, Name: b}}),
			Skills:    options.Known([]string{a, b}),
			Resources: options.Known(map[string]options.Resource{"stamina": {Current: 10, Max: 10}}),
		}
		g := options.Grammar{Verbs: []options.Verb{
			{Command: "", Description: "Move", Target: options.TargetExit},
			{Command: "attack", Description: "Attack", Target: options.TargetCreature, Attack: true},
			{Command: "attack", Description: "Attack", Target: options.TargetPlayer, Attack: true},
			{Command: "greet", Description: "Greet", Target: options.TargetPlayer},
			{Command: "take", Description: "Take", Target: options.TargetRoomItem},
			{Command: "drop", Description: "Drop", Target: options.TargetInventory},
			{Command: "remove", Description: "Remove", Target: options.TargetEquipment},
			{Command: "use", Description: "Use", Target: options.TargetSkill},
			{Command: a, Description: b, Target: options.TargetNone, Combat: options.CombatAllowed},
		}}
		cfg := options.Config{MaxOptions: maxOpts % 32}
		m := options.Build(obs, g, cfg)
		checkMenuInvariants(t, obs, g, cfg, m)
	})
}

func TestPropertyCommandInjection(t *testing.T) {
	payloads := []string{
		"", " ", "   ", "\n", "\r\n", "\t", "\x00", "\x1b[2J",
		"rat;quit", "rat; quit", "rat\nquit", "rat\rquit", "rat && drop all",
		"rat | sh", "rat $(id)", "rat `id`", "'rat'", "\"rat\"", "rat\\quit",
		"rat all", "east west", "north\u00a0south", "r\u00e9t", "rat\u202equit",
		"3001", "0", "0.rat", "12345.rat", "2.", ".rat", "..", "2..rat", "-flag",
		"--all", "a/b", "a:b", "a@b", "a#b", "a$b", "a%b", "a*b", "a?b",
		strings.Repeat("a", 65), "2." + strings.Repeat("a", 63),
	}
	g := options.Grammar{Verbs: []options.Verb{
		{Command: "", Description: "Move", Target: options.TargetExit},
		{Command: "strike", Description: "Strike", Target: options.TargetCreature, Attack: true},
		{Command: "take", Description: "Take", Target: options.TargetRoomItem},
		{Command: "drop", Description: "Drop", Target: options.TargetInventory},
		{Command: "remove", Description: "Remove", Target: options.TargetEquipment},
		{Command: "greet", Description: "Greet", Target: options.TargetPlayer},
		{Command: "use", Description: "Use", Target: options.TargetSkill},
	}}

	for _, p := range payloads {
		obs := options.Observation{
			Posture:   options.Known("upright"),
			InCombat:  options.Known(false),
			Exits:     options.Known([]string{p}),
			Creatures: options.Known([]options.Entity{{Keyword: p, Name: p}}),
			Players:   options.Known([]options.Entity{{Keyword: p, Name: p}}),
			RoomItems: options.Known([]options.Item{{Keyword: p, Name: p}}),
			Inventory: options.Known([]options.Item{{Keyword: p, Name: p}}),
			Equipment: options.Known([]options.Item{{Keyword: p, Name: p}}),
			Skills:    options.Known([]string{p}),
		}
		if p == "east west" { // a legal two-word skill name, illegal for every other target
			obs.Skills = options.Known([]string{})
		}
		m := options.Build(obs, g, options.Config{MaxOptions: 10})
		if len(m.Options) != 0 {
			t.Fatalf("adversarial payload %q produced options: %+v", p, m.Options)
		}
		checkMenuInvariants(t, obs, g, options.Config{MaxOptions: 10}, m)
	}
}
