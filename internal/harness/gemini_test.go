package harness

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/gemini"
)

func TestGeminiGuardAndReplay(t *testing.T) {
	ctx := context.Background()
	svc := NewService(filepath.Join(t.TempDir(), "test.db"))
	defer svc.Close()
	const secret = "dummy-key-do-not-log"
	t.Setenv(EnvGeminiKey, "")
	t.Setenv("GEMINI_API_KEY", secret)
	req := AssignRequest{RequestID: "a", CharacterID: "scout", Objective: ObjectiveBuyBread, Policy: PolicyGemini}
	if _, err := svc.Assign(ctx, req); err == nil {
		t.Fatal("ambient credentials enabled cloud")
	}
	t.Setenv(EnvGeminiKey, secret)
	caps, _ := svc.Capabilities(ctx, CapabilitiesRequest{})
	if caps.OfflineOnly {
		t.Fatal("misreported offline")
	}
	calls := 0
	svc.decide = func(ctx context.Context, key, input, instructions string, opts map[string]string) (gemini.Result, error) {
		calls++
		if key != secret || len(opts) != 4 || strings.Contains(input, "scout") || strings.Contains(input, secret) || instructions == "" {
			t.Fatal("unexpected decision input")
		}
		return gemini.Result{Choice: "buy_bread", Confidence: 0.75, Probabilities: map[string]float64{"buy_bread": 0.75, "look": 0.15, "inventory": 0.05, "wait": 0.05}, InputTokens: 72, HTTPStatus: 200}, nil
	}
	run, err := svc.Assign(ctx, req)
	if err != nil || run.ModelID != GeminiModel || run.Policy != PolicyGemini || calls != 0 || run.Reason != ReasonUnknownGold {
		t.Fatalf("assignment: %+v %v", run, err)
	}
	in := InterveneRequest{RunID: run.RunID, RequestID: "zero", ExpectedRevision: intPtr(1), Gold: intPtr(0)}
	for range 2 {
		after, err := svc.Intervene(ctx, in)
		if err != nil || after.Commands != 0 || after.Reason != ReasonInsufficientGold || calls != 1 {
			t.Fatalf("guard: %+v %v calls %d", after, err, calls)
		}
		run = after
	}
	in.RequestID = "funded"
	in.ExpectedRevision = intPtr(run.Revision)
	in.Gold = intPtr(5)
	run, err = svc.Intervene(ctx, in)
	if err != nil || run.Commands != 1 || calls != 2 {
		t.Fatalf("funded: %+v %v", run, err)
	}
	review, err := svc.Review(ctx, ReviewRequest{RunID: run.RunID})
	data, _ := json.Marshal(review)
	if err != nil || strings.Contains(string(data), secret) || strings.Count(string(data), `"input_tokens":72`) != 2 {
		t.Fatal("trace missing billing evidence or leaked key")
	}
}

func TestGeminiSuppressesProviderErrors(t *testing.T) {
	t.Setenv(EnvGeminiKey, "dummy")
	f := func(context.Context, string, string, string, map[string]string) (gemini.Result, error) {
		return gemini.Result{HTTPStatus: 400}, errors.New("private")
	}
	a, err := invokeChoice(context.Background(), ModelConfig{ModelID: GeminiModel}, 1, ShopState{GoldKnown: true, Gold: intPtr(1), BreadPrice: 2}, 0, f)
	if err != nil || a.Success || a.Error != ModelErrProviderHTTPError || a.Raw != "" || a.ParsedKey != "" {
		t.Fatal("unexpected provider error")
	}
}
