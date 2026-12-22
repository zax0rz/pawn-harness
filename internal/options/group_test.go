package options

import (
	"reflect"
	"slices"
	"testing"
)

func TestGroupsHoldEveryOptionOnce(t *testing.T) {
	obs := Observation{
		Posture: Known("ready"), InCombat: Known(false), Exits: Known([]string{"left", "right"}),
		Inventory: Known([]Item{{Keyword: "cup"}, {Keyword: "rope"}, {Keyword: "lamp"}}),
	}
	g := Grammar{Verbs: []Verb{
		{Target: TargetExit}, {Command: "pause", Target: TargetNone},
		{Command: "use", Target: TargetInventory}, {Command: "peer left", Target: TargetNone}, {Command: "peer right", Target: TargetNone},
	}}
	m := Build(obs, g, Config{})
	groups := Groups(m)
	var names []string
	var all []Option
	for _, x := range groups {
		names = append(names, x.Name)
		all = append(all, x.Options...)
	}
	if want := []string{"left", "right", "pause", "peer", "use"}; !slices.Equal(names, want) {
		t.Fatalf("groups %v, want %v", names, want)
	}
	if len(all) != len(m.Options) {
		t.Fatalf("groups hold %d options, menu has %d", len(all), len(m.Options))
	}
	for _, o := range m.Options {
		if n := len(slices.DeleteFunc(slices.Clone(all), func(x Option) bool { return !reflect.DeepEqual(x, o) })); n != 1 {
			t.Errorf("%q appears %d times", o.Command, n)
		}
	}
	if Groups(Menu{}) != nil {
		t.Error("an empty menu has no groups")
	}
}

func TestVerbSourceNamesTheEvidence(t *testing.T) {
	m := Build(Observation{Posture: Known("ready")}, Grammar{Verbs: []Verb{{Command: "lift hatch up", Target: TargetNone, Combat: CombatAllowed, Source: "hatch up closed"}}}, Config{})
	if len(m.Options) != 1 || m.Options[0].Source != "hatch up closed" {
		t.Fatalf("%+v", m.Options)
	}
}
