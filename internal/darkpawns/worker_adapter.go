package darkpawns

import (
	"context"
	"os"

	"github.com/zax0rz/pawn-harness/internal/harness"
)

// EnvWorkerOptIn is the explicit environment variable required to enable
// Dark Pawns shop execution inside pawn-worker. Any value other than "1"
// leaves shop execution disabled.
const EnvWorkerOptIn = "PAWN_DP_WORKER"

// EnvProvider selects the decision provider for the interactive Dark Pawns bridge.
// pawn-worker is strictly local-only and rejects non-local providers such as "gemini".
const EnvProvider = "PAWN_DP_PROVIDER"

type workerAdapter struct {
	charName string
}

type workerSession struct {
	sess *Session
}

// NewWorkerAdapterFromEnv checks the explicit PAWN_DP_WORKER=1 opt-in flag.
// When PAWN_DP_WORKER is not "1", it returns (nil, false, nil) so the worker
// never executes a Dark Pawns shop job. When PAWN_DP_WORKER == "1", it
// validates that PAWN_DP_PROVIDER is unset or "model" (failing closed on remote
// or unsupported providers), validates the existing Dark Pawns worker
// environment variables (PAWN_DP_MCP, DP_HOST, DP_PORT, DP_CHAR_NAME,
// DP_CHAR_PASS; not PAWN_DP_RUN) and local model environment variables
// (PAWN_MODEL_URL, PAWN_MODEL_ID), failing closed on any missing or invalid
// configuration.
func NewWorkerAdapterFromEnv() (harness.DarkPawnsAdapter, bool, error) {
	if os.Getenv(EnvWorkerOptIn) != "1" {
		return nil, false, nil
	}
	if err := validateWorkerProviderEnv(); err != nil {
		return nil, true, harness.SanitizeError(err)
	}
	cfg, err := loadEnvConfig()
	if err != nil {
		return nil, true, harness.SanitizeError(err)
	}
	if _, err := harness.LoadModelConfig(); err != nil {
		return nil, true, harness.SanitizeError(err)
	}
	return &workerAdapter{charName: cfg.charName}, true, nil
}

func validateWorkerProviderEnv() error {
	switch os.Getenv(EnvProvider) {
	case "", harness.PolicyModel:
		return nil
	default:
		return harness.InvalidError("worker shop only supports local model provider")
	}
}

func (a *workerAdapter) CharacterName() string {
	return a.charName
}

func (a *workerAdapter) Connect(ctx context.Context) (harness.DarkPawnsSession, error) {
	if err := validateWorkerProviderEnv(); err != nil {
		return nil, harness.SanitizeError(err)
	}
	sess, err := Connect(ctx)
	if err != nil {
		return nil, err
	}
	// Pin worker execution to the local loopback model policy regardless of later env mutation.
	sess.loadModelConfig = harness.LoadModelConfig
	sess.invokeModel = harness.InvokeLocalModel
	return &workerSession{sess: sess}, nil
}

func (w *workerSession) SetBeforeBuy(fn func() error) {
	w.sess.SetBeforeBuy(fn)
}

func (w *workerSession) PreBuyDecisionEvidence() harness.DarkPawnsShopDecisionEvidence {
	return w.sess.preBuyDecisionEvidence()
}

func (w *workerSession) Shop(ctx context.Context) (harness.DarkPawnsShopResult, error) {
	res, err := w.sess.Shop(ctx)
	return toHarnessShopResult(res), err
}

func (w *workerSession) Close() error {
	return w.sess.Close()
}

// toHarnessShopResult converts a darkpawns.Result into a sanitized harness
// result, explicitly dropping Raw so raw model output never reaches SQLite.
func toHarnessShopResult(res Result) harness.DarkPawnsShopResult {
	cmds := make([]string, len(res.Commands))
	copy(cmds, res.Commands)
	return harness.DarkPawnsShopResult{
		Status:           res.Status,
		Reason:           res.Reason,
		Price:            res.Price,
		PriceKnown:       res.PriceKnown,
		GoldBefore:       res.GoldBefore,
		GoldBeforeKnown:  res.GoldBeforeKnown,
		GoldAfter:        res.GoldAfter,
		GoldAfterKnown:   res.GoldAfterKnown,
		BreadBefore:      res.BreadBefore,
		BreadBeforeKnown: res.BreadBeforeKnown,
		BreadAfter:       res.BreadAfter,
		BreadAfterKnown:  res.BreadAfterKnown,
		RoomBefore:       res.RoomBefore,
		RoomBeforeKnown:  res.RoomBeforeKnown,
		RoomAfter:        res.RoomAfter,
		RoomAfterKnown:   res.RoomAfterKnown,
		BuySent:          res.BuySent,
		ModelInvoked:     res.ModelInvoked,
		ModelID:          res.ModelID,
		ParsedKey:        res.ParsedKey,
		PromptDigest:     res.PromptDigest,
		ModelError:       res.ModelError,
		Commands:         cmds,
	}
}
