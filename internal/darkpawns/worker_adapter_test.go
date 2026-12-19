package darkpawns

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/harness"
)

func TestNewWorkerAdapterFromEnvOptInAndValidation(t *testing.T) {
	dir := t.TempDir()
	execPath := filepath.Join(dir, "dp-play-mcp")
	if err := os.WriteFile(execPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	setValidEnv := func() {
		t.Setenv(EnvWorkerOptIn, "1")
		t.Setenv(EnvMCPPath, execPath)
		t.Setenv(EnvCharName, "Scout")
		t.Setenv(EnvCharPass, "super-secret-pass")
		t.Setenv(EnvHost, "127.0.0.1")
		t.Setenv(EnvPort, "4000")
		t.Setenv(harness.EnvModelURL, "http://127.0.0.1:18080/v1/chat/completions")
		t.Setenv(harness.EnvModelID, "local-model-1")
		t.Setenv(EnvProvider, "")
		t.Setenv(harness.EnvGeminiKey, "")
		// Explicitly ensure PAWN_DP_RUN is NOT required for SQLite worker path.
		t.Setenv("PAWN_DP_RUN", "")
	}

	// Missing or non-"1" opt-in disables shop execution without error.
	for _, val := range []string{"", "0", "false", "true", "yes"} {
		t.Run("opt_in_"+val, func(t *testing.T) {
			setValidEnv()
			t.Setenv(EnvWorkerOptIn, val)
			adapter, enabled, err := NewWorkerAdapterFromEnv()
			if err != nil || enabled || adapter != nil {
				t.Fatalf("PAWN_DP_WORKER=%q: expected (nil, false, nil), got (%v, %v, %v)", val, adapter, enabled, err)
			}
		})
	}

	// Valid opt-in without PAWN_DP_RUN succeeds and exposes DP_CHAR_NAME.
	setValidEnv()
	adapter, enabled, err := NewWorkerAdapterFromEnv()
	if err != nil || !enabled || adapter == nil {
		t.Fatalf("expected valid adapter, got adapter=%v enabled=%v err=%v", adapter, enabled, err)
	}
	if adapter.CharacterName() != "Scout" {
		t.Fatalf("CharacterName() = %q, want Scout", adapter.CharacterName())
	}

	// Explicit local provider "model" is also accepted.
	t.Setenv(EnvProvider, harness.PolicyModel)
	adapter, enabled, err = NewWorkerAdapterFromEnv()
	if err != nil || !enabled || adapter == nil {
		t.Fatalf("PAWN_DP_PROVIDER=model: expected valid adapter, got adapter=%v enabled=%v err=%v", adapter, enabled, err)
	}

	// Missing/invalid darkpawns, provider, or model env fails closed with sanitized errors (no secret/URL leaks).
	badCases := []struct {
		name string
		key  string
		val  string
	}{
		{"missing_mcp", EnvMCPPath, ""},
		{"bad_host", EnvHost, "darkpawns.com"},
		{"bad_port", EnvPort, "0"},
		{"missing_char_name", EnvCharName, ""},
		{"missing_char_pass", EnvCharPass, ""},
		{"missing_model_url", harness.EnvModelURL, ""},
		{"non_loopback_model_url", harness.EnvModelURL, "https://api.example.com/v1/chat/completions"},
		{"missing_model_id", harness.EnvModelID, ""},
		{"remote_gemini_provider", EnvProvider, harness.PolicyGemini},
		{"remote_jev_provider", EnvProvider, ProviderJev},
		{"remote_openai_provider", EnvProvider, ProviderOpenAI},
		{"unknown_provider", EnvProvider, "unsupported-provider"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			setValidEnv()
			t.Setenv(EnvAllowRemote, "1")
			t.Setenv(EnvTypesafeKey, "super-secret-typesafe-key")
			t.Setenv(EnvOpenAIKey, "super-secret-openai-key")
			t.Setenv(harness.EnvGeminiKey, "super-secret-gemini-key")
			t.Setenv(tc.key, tc.val)
			adapter, enabled, err := NewWorkerAdapterFromEnv()
			if err == nil || !enabled || adapter != nil {
				t.Fatalf("case %s: expected error with enabled=true, got adapter=%v enabled=%v err=%v", tc.name, adapter, enabled, err)
			}
			msg := err.Error()
			for _, secret := range []string{"super-secret-pass", "super-secret-gemini-key", "super-secret-typesafe-key", "super-secret-openai-key", execPath, "18080", "api.example.com"} {
				if strings.Contains(msg, secret) {
					t.Fatalf("case %s leaked secret %q in error %q", tc.name, secret, msg)
				}
			}
		})
	}
}

func TestToHarnessShopResultDropsRawModelText(t *testing.T) {
	in := Result{
		Status:           StatusSucceeded,
		Reason:           ReasonObjectiveCompleted,
		Price:            3,
		PriceKnown:       true,
		GoldBefore:       28,
		GoldBeforeKnown:  true,
		GoldAfter:        25,
		GoldAfterKnown:   true,
		BreadBefore:      0,
		BreadBeforeKnown: true,
		BreadAfter:       1,
		BreadAfterKnown:  true,
		BuySent:          true,
		ModelInvoked:     true,
		ModelID:          "m1",
		Raw:              "SENSITIVE RAW MODEL OUTPUT",
		ParsedKey:        harness.ActionBuyBread,
		Commands:         []string{"look", "list", "look", "buy bread", "inventory", "score"},
	}
	out := toHarnessShopResult(in)
	if out.Status != StatusSucceeded || out.Price != 3 || out.GoldAfter != 25 || out.BreadAfter != 1 || !out.BuySent || !out.ModelInvoked {
		t.Fatalf("unexpected converted result: %+v", out)
	}
	// Mutating original slice must not mutate converted slice.
	in.Commands[0] = "mutated"
	if out.Commands[0] != "look" {
		t.Fatalf("expected cloned commands slice, got %v", out.Commands)
	}

	// False ModelInvoked is preserved even if Commands and ModelID are populated.
	noModel := toHarnessShopResult(Result{
		Status:       StatusBlocked,
		Reason:       ReasonShopItemNotFound,
		ModelInvoked: false,
		ModelID:      "m1",
		Commands:     []string{"look", "list"},
	})
	if noModel.ModelInvoked {
		t.Fatalf("expected ModelInvoked=false to be preserved, got %+v", noModel)
	}
}
