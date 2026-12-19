package main

import "testing"

func TestValidateEnv(t *testing.T) {
	resetEnv := func(t *testing.T) {
		t.Helper()
		t.Setenv("PAWN_DP_ROUTE", "")
		t.Setenv("PAWN_DP_EXPLORE", "")
		t.Setenv("PAWN_DP_OPEN_ACTIONS", "")
		t.Setenv("PAWN_DP_PROVIDER", "")
		t.Setenv("PAWN_DP_ALLOW_REMOTE", "")
	}

	resetEnv(t)
	if err := validateEnv(); err != nil {
		t.Fatalf("expected valid default env, got %v", err)
	}

	t.Setenv("PAWN_DP_EXPLORE", "1")
	t.Setenv("PAWN_DP_OPEN_ACTIONS", "1")
	t.Setenv("PAWN_DP_PROVIDER", "model")
	if err := validateEnv(); err != nil {
		t.Fatalf("expected valid explicit local env, got %v", err)
	}

	for _, provider := range []string{"jev", "openai", "gemini"} {
		t.Run("opted_in_remote_"+provider, func(t *testing.T) {
			resetEnv(t)
			t.Setenv("PAWN_DP_PROVIDER", provider)
			t.Setenv("PAWN_DP_ALLOW_REMOTE", "1")
			if err := validateEnv(); err != nil {
				t.Fatalf("expected valid opted-in remote provider %q, got %v", provider, err)
			}
		})
	}

	cases := []struct {
		name string
		env  map[string]string
	}{
		{"guided_route_disallowed", map[string]string{"PAWN_DP_ROUTE": "east north"}},
		{"bad_explore_value", map[string]string{"PAWN_DP_EXPLORE": "true"}},
		{"bad_open_actions_value", map[string]string{"PAWN_DP_OPEN_ACTIONS": "true"}},
		{"remote_jev_without_opt_in", map[string]string{"PAWN_DP_PROVIDER": "jev"}},
		{"remote_openai_without_opt_in", map[string]string{"PAWN_DP_PROVIDER": "openai"}},
		{"remote_gemini_without_opt_in", map[string]string{"PAWN_DP_PROVIDER": "gemini"}},
		{"bad_allow_remote_value", map[string]string{"PAWN_DP_PROVIDER": "jev", "PAWN_DP_ALLOW_REMOTE": "true"}},
		{"bad_allow_remote_zero", map[string]string{"PAWN_DP_PROVIDER": "openai", "PAWN_DP_ALLOW_REMOTE": "0"}},
		{"unknown_provider_with_opt_in", map[string]string{"PAWN_DP_PROVIDER": "bogus", "PAWN_DP_ALLOW_REMOTE": "1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetEnv(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			if err := validateEnv(); err == nil {
				t.Fatalf("expected error for case %s (%v)", tc.name, tc.env)
			}
		})
	}
}
