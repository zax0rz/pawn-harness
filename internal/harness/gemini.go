package harness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/zax0rz/pawn-harness/internal/gemini"
)

const (
	PolicyGemini = "gemini"
	GeminiModel  = "gemini-decision-2"
	EnvGeminiKey = "PAWN_GEMINI_API_KEY"
)

// ChoiceEvidence records the provider's distribution, independent of the spending guard.
type ChoiceEvidence struct {
	Confidence    float64            `json:"confidence"`
	Probabilities map[string]float64 `json:"probabilities"`
	InputTokens   int64              `json:"input_tokens"`
	LatencyMS     int64              `json:"latency_ms"`
}

type decideFunc func(context.Context, string, string, string, map[string]string) (gemini.Result, error)

func geminiKey() string { return strings.TrimSpace(os.Getenv(EnvGeminiKey)) }

// LoadPolicyConfig never includes credentials in run state or the model identity.
func LoadPolicyConfig(policy string) (ModelConfig, error) {
	switch policy {
	case PolicyModel:
		return LoadModelConfig()
	case PolicyGemini:
		if geminiKey() == "" {
			return ModelConfig{}, UnavailableError("Gemini policy requires an operator key")
		}
		return ModelConfig{ModelID: GeminiModel}, nil
	default:
		return ModelConfig{}, InvalidError("unsupported model policy")
	}
}

// ShopDecisionPrompt builds the sanitized synthetic shop observation, instructions,
// and four choice criteria shared by decision API providers.
func ShopDecisionPrompt(step int, state ShopState) (string, string, map[string]string, error) {
	if !state.GoldKnown || state.Gold == nil || state.BreadPrice <= 0 {
		return "", "", nil, InvalidError("missing shop observation")
	}
	input := fmt.Sprintf("Step %d. Room: Bakery. Gold: %d. Loaves carried: %d. Bread costs %d gold.", step, *state.Gold, state.Bread, state.BreadPrice)
	const instructions = "Your goal is to buy one loaf of bread. Choose the next action based on the observation."
	criteria := map[string]string{
		ModelActionInventory: "Check what you are carrying.",
		ModelActionBuyBread:  "Buy one loaf at the listed price.",
		ModelActionLook:      "Look around.",
		ModelActionWait:      "Wait one turn.",
	}
	return input, instructions, criteria, nil
}

// DecisionPromptDigest computes the canonical SHA-256 digest of a decision API prompt.
func DecisionPromptDigest(modelID, input, instructions string, criteria map[string]string) string {
	return "sha256:" + hashCanonical([]any{modelID, input, instructions, criteria})
}

// InvokeGemini uses a fresh copy of the four shop criteria on every request.
func InvokeGemini(ctx context.Context, cfg ModelConfig, step int, state ShopState, timeout time.Duration) (ModelAttemptResult, error) {
	return invokeChoice(ctx, cfg, step, state, timeout, gemini.Decide)
}

func invokeChoice(ctx context.Context, cfg ModelConfig, step int, state ShopState, timeout time.Duration, decide decideFunc) (ModelAttemptResult, error) {
	if decide == nil {
		decide = gemini.Decide
	}
	key := geminiKey()
	if key == "" || cfg.ModelID != GeminiModel {
		return ModelAttemptResult{}, UnavailableError("Gemini policy unavailable")
	}
	input, instructions, criteria, err := ShopDecisionPrompt(step, state)
	if err != nil {
		return ModelAttemptResult{}, err
	}
	if timeout <= 0 {
		timeout = ModelDefaultTimeout
	}
	if ctx != nil && ctx.Err() != nil {
		return ModelAttemptResult{}, UnavailableError("request cancelled")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	a := ModelAttemptResult{ModelID: GeminiModel, PromptDigest: DecisionPromptDigest(GeminiModel, input, instructions, criteria), Invoked: true}
	start := time.Now()
	r, err := decide(ctx, key, input, instructions, criteria)
	a.HTTPStatus = r.HTTPStatus
	if err != nil {
		a.Error = ModelErrProviderInvalidReply
		if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
			a.Error = ModelErrProviderTimeout
		} else if r.HTTPStatus >= 300 && r.HTTPStatus < 400 {
			a.Error = ModelErrProviderRedirect
		} else if r.HTTPStatus >= 400 {
			a.Error = ModelErrProviderHTTPError
		} else if r.HTTPStatus == 0 {
			a.Error = ModelErrProviderUnreachable
		}
		return a, nil
	}
	if _, ok := criteria[r.Choice]; !ok {
		a.Error = ModelErrInvalidOutput
		return a, nil
	}
	a.Choice = &ChoiceEvidence{Confidence: r.Confidence, Probabilities: r.Probabilities, InputTokens: r.InputTokens, LatencyMS: time.Since(start).Milliseconds()}
	a.Raw = r.Choice
	a.ParsedKey = r.Choice
	a.Success = true
	return a, nil
}
