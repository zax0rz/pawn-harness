package main

import "testing"

func TestParseMissionArgs(t *testing.T) {
	ok := [][]string{
		{"--mission", "m_1", "--mission-world", "synthetic"},
		{"--mission=m_1", "--mission-world=synthetic", "--mission-layout=loop", "--mission-steps=3"},
		{"--mission", "m_1", "--mission-world", "darkpawns", "--mission-steps", "5"},
		{"--mission", "m_1", "--mission-world", "synthetic", "--mission-follow", "30s", "--mission-pace=50ms"},
		{"--mission", "m_1", "--mission-world", "synthetic", "--mission-policy", "memento"},
		{"--mission", "m_1", "--mission-world", "synthetic", "--mission-policy=oracle"},
	}
	for _, a := range ok {
		if !isMissionInvocation(a) {
			t.Fatalf("%v not detected", a)
		}
		if _, err := parseMissionArgs(a); err != nil {
			t.Fatalf("%v: %v", a, err)
		}
	}
	bad := [][]string{
		{"--mission-world", "synthetic"},
		{"--mission", "m", "--mission-world", "other"},
		{"--mission", "m", "--mission-world", "synthetic", "--once"},
		{"--mission", "m", "--mission", "n", "--mission-world", "synthetic"},
		{"--mission", "m", "--mission-world", "synthetic", "--mission-steps", "0"},
		{"--mission", "m", "--mission-world", "synthetic", "--mission-layout", "map.json"},
		{"--mission", "m", "--mission-world", "darkpawns", "--mission-layout", "town"},
		{"--mission", "m", "--mission-world"},
		{"--mission", "m", "--mission-world", "synthetic", "--mission-follow", "48h"},
		{"--mission", "m", "--mission-world", "synthetic", "--mission-pace", "-1s"},
		{"--mission", "m", "--mission-world", "synthetic", "--mission-pace", "2m"},
		{"--mission", "m", "--mission-world", "synthetic", "--mission-policy", "gemini"},
		{"--mission", "m", "--mission-world", "darkpawns", "--mission-policy", "memento"},
		{"--mission", "m", "--mission-world", "synthetic", "--mission-policy", "memento", "--mission-policy", "oracle"},
	}
	if m, err := parseMissionArgs([]string{"--mission", "m", "--mission-world", "synthetic"}); err != nil || m.policy != "oracle" {
		t.Fatalf("default synthetic policy %q %v, want oracle", m.policy, err)
	}
	for _, a := range bad {
		if _, err := parseMissionArgs(a); err == nil {
			t.Fatalf("%v accepted", a)
		}
	}
	if isMissionInvocation([]string{"--once"}) || isMissionInvocation([]string{"--objective-steps", "2"}) {
		t.Fatal("existing flags routed to mission mode")
	}
}
