package integration

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/zax0rz/pawn-harness/internal/harness"
)

func TestIncompleteOrMismatchedResponseCannotAuthorizePurchase(t *testing.T) {
	for _, tc := range []struct{ name, id, finish, content string }{
		{"cut short", "expected", "length", "buy_bread"},
		{"wrong model", "different", "stop", "buy_bread"},
		{"missing identity", "", "stop", "buy_bread"},
		{"missing stop", "expected", "", "buy_bread"},
		{"incomplete audit", "expected", "stop", strings.Repeat("x", 4097) + "\naction: buy_bread"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"model":%q,"choices":[{"message":{"role":"assistant","content":%q},"finish_reason":%q}]}`, tc.id, tc.content, tc.finish)
			}))
			defer local.Close()
			t.Setenv("PAWN_MODEL_URL", local.URL+"/v1/chat/completions")
			t.Setenv("PAWN_MODEL_ID", "expected")
			cfg, err := harness.LoadModelConfig()
			if err != nil {
				t.Fatal(err)
			}
			gold := 5
			attempt, err := harness.InvokeLocalModel(t.Context(), cfg, 2, harness.ShopState{GoldKnown: true, Gold: &gold, BreadPrice: 2}, time.Second*5)
			if err != nil {
				t.Fatal(err)
			}
			if attempt.Success || attempt.Error == "" || attempt.ParsedKey != "" {
				t.Fatalf("unsafe provider response accepted: %+v", attempt)
			}
		})
	}
}
