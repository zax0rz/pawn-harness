package darkpawns

import (
	"github.com/zax0rz/pawn-harness/internal/harness"
	"os"
	"testing"
)

// Never let an operator's live provider settings affect simulated game tests.
func TestMain(m *testing.M) {
	os.Unsetenv("PAWN_DP_PROVIDER")
	os.Unsetenv(EnvAllowRemote)
	os.Unsetenv(EnvTypesafeKey)
	os.Unsetenv(EnvOpenAIKey)
	os.Unsetenv(harness.EnvGeminiKey)
	os.Exit(m.Run())
}

func TestBridgeRequiresExplicitProvider(t *testing.T) {
	t.Setenv(harness.EnvGeminiKey, "dummy")
	t.Setenv(harness.EnvModelURL, "http://127.0.0.1:3333/v1/chat/completions")
	t.Setenv(harness.EnvModelID, "local-test")
	for _, provider := range []string{"", "gemini", "unknown"} {
		t.Setenv("PAWN_DP_PROVIDER", provider)
		s := newSession(nil)
		cfg, err := s.loadModelConfig()
		if provider == "unknown" {
			if err == nil {
				t.Fatal("unknown provider accepted")
			}
			continue
		}
		want := "local-test"
		if provider == "gemini" {
			want = harness.GeminiModel
		}
		if err != nil || cfg.ModelID != want {
			t.Fatalf("provider %q: %s %v", provider, cfg.ModelID, err)
		}
	}
}
