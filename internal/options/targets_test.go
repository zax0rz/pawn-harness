package options_test

import (
	"slices"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/options"
)

// An item can carry any keyword its author chose. One named "all" must not turn
// "drop this" into "drop everything".
func TestGroupWordsNeverBecomeTargets(t *testing.T) {
	obs := options.Observation{
		InCombat:  options.Known(false),
		Inventory: options.Known([]options.Item{{Keyword: "all"}, {Keyword: "ALL"}, {Keyword: "2.all"}, {Keyword: "each"}, {Keyword: "ball"}}),
	}
	verbs := []options.Verb{{Command: "drop", Target: options.TargetInventory}}

	got := commands(options.Build(obs, options.Grammar{Verbs: verbs}, options.Config{}).Options)
	if want := []string{"drop ball", "drop each"}; !slices.Equal(got, want) {
		t.Fatalf("default group words: got %q, want %q", got, want)
	}
	m := options.Build(obs, options.Grammar{Verbs: verbs, GroupWords: []string{"Each"}}, options.Config{})
	if got, want := commands(m.Options), []string{"drop ball"}; !slices.Equal(got, want) {
		t.Fatalf("adapter group words: got %q, want %q", got, want)
	}
	if !hasReason(m.Reasons, options.ReasonInvalidKeyword, "inventory") {
		t.Fatalf("refusal not recorded: %+v", m.Reasons)
	}
}

func TestSkillNamesMayContainSpaces(t *testing.T) {
	g := options.Grammar{Verbs: []options.Verb{
		{Command: "train", Target: options.TargetSkill},
		{Command: "pulse", Target: options.TargetNone, RequiredSkill: "ion burst"},
	}}
	obs := options.Observation{
		InCombat: options.Known(false),
		Skills:   options.Known([]string{"ion burst", "weld", "ion  burst", "ion; quit", "ion\nquit", " weld", "a b c d e", "weld all"}),
	}
	got := commands(options.Build(obs, g, options.Config{}).Options)
	if want := []string{"pulse", "train ion burst", "train weld"}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	obs.Skills = options.Known([]string{"weld"})
	got = commands(options.Build(obs, g, options.Config{}).Options)
	if want := []string{"train weld"}; !slices.Equal(got, want) {
		t.Fatalf("without the skill: got %q, want %q", got, want)
	}
	// With no verb in front, a two-word name would be a whole command.
	bare := options.Grammar{Verbs: []options.Verb{{Target: options.TargetSkill}}}
	obs.Skills = options.Known([]string{"weld", "drop gold"})
	if got, want := commands(options.Build(obs, bare, options.Config{}).Options), []string{"weld"}; !slices.Equal(got, want) {
		t.Fatalf("bare skills: got %q, want %q", got, want)
	}
	// Spaces stay illegal everywhere else.
	exits := options.Observation{InCombat: options.Known(false), Exits: options.Known([]string{"east quit"})}
	if m := options.Build(exits, options.Grammar{Verbs: []options.Verb{{Command: "go", Target: options.TargetExit}}}, options.Config{}); len(m.Options) != 0 {
		t.Fatalf("spaced exit accepted: %+v", m.Options)
	}
}
