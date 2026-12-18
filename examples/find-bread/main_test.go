package main

import "testing"

func TestValidateEnv(t *testing.T) {
	t.Setenv("PAWN_DP_ROUTE", "")
	t.Setenv("PAWN_DP_EXPLORE", "")
	t.Setenv("PAWN_DP_OPEN_ACTIONS", "")
	t.Setenv("PAWN_DP_PROVIDER", "")
	if err := validateEnv(); err != nil {
		t.Fatalf("expected valid default env, got %v", err)
	}

	t.Setenv("PAWN_DP_EXPLORE", "1")
	t.Setenv("PAWN_DP_OPEN_ACTIONS", "1")
	t.Setenv("PAWN_DP_PROVIDER", "model")
	if err := validateEnv(); err != nil {
		t.Fatalf("expected valid explicit local env, got %v", err)
	}

	cases := []struct {
		name string
		key  string
		val  string
	}{
		{"guided_route_disallowed", "PAWN_DP_ROUTE", "east north"},
		{"bad_explore_value", "PAWN_DP_EXPLORE", "true"},
		{"bad_open_actions_value", "PAWN_DP_OPEN_ACTIONS", "true"},
		{"remote_provider_disallowed", "PAWN_DP_PROVIDER", "gemini"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PAWN_DP_ROUTE", "")
			t.Setenv("PAWN_DP_EXPLORE", "")
			t.Setenv("PAWN_DP_OPEN_ACTIONS", "")
			t.Setenv("PAWN_DP_PROVIDER", "")
			t.Setenv(tc.key, tc.val)
			if err := validateEnv(); err == nil {
				t.Fatalf("expected error for %s=%q", tc.key, tc.val)
			}
		})
	}
}
