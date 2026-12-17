// Package darkpawns provides a bounded, sanitized Dark Pawns MCP player adapter
// for Pawn Harness.
package darkpawns

import "github.com/zax0rz/pawn-harness/internal/harness"

const (
	// SessionID is the single MCP game session identifier used by this adapter.
	SessionID = "default"

	// Required environment variables for Connect.
	EnvMCPPath  = "PAWN_DP_MCP"
	EnvCharName = "DP_CHAR_NAME"
	EnvCharPass = "DP_CHAR_PASS"
	EnvHost     = "DP_HOST"
	EnvPort     = "DP_PORT"

	// AllowedHost is the sole permitted Dark Pawns server host.
	AllowedHost = "127.0.0.1"
)

// Result status values.
const (
	StatusSucceeded = "succeeded"
	StatusBlocked   = "blocked"
	StatusUnknown   = "unknown"
)

// Safe machine-readable reason codes reported in Result.Reason.
const (
	ReasonObjectiveCompleted    = harness.ReasonObjectiveCompleted
	ReasonUnknownGold           = harness.ReasonUnknownGold
	ReasonInsufficientGold      = harness.ReasonInsufficientGold
	ReasonDuplicateBuyPrevented = harness.ReasonDuplicateBuyPrevented
	ReasonModelNonBuyAction     = harness.ReasonModelNonBuyAction
	ReasonModelInvalidOutput    = harness.ReasonModelInvalidOutput
	ReasonModelProviderError    = harness.ReasonModelProviderError

	ReasonSessionClosed       = "session_closed"
	ReasonDuplicateShop       = "duplicate_shop_invocation"
	ReasonBeforeBuyRequired   = "before_buy_hook_missing"
	ReasonBeforeBuyFailed     = "before_buy_hook_failed"
	ReasonModelConfigMissing  = "model_config_unavailable"
	ReasonContextCancelled    = "context_cancelled"
	ReasonProtocolError       = "protocol_error"
	ReasonDisconnected        = "disconnected"
	ReasonMissingPrompt       = "missing_prompt"
	ReasonNonIncreasingSeq    = "non_increasing_seq"
	ReasonGMCPDisabled        = "gmcp_disabled"
	ReasonIncompleteGMCPState = "incomplete_gmcp_state"
	ReasonStaleGMCPState      = "stale_gmcp_state"
	ReasonRoomChanged         = "room_changed"
	ReasonShopItemNotFound    = "shop_item_not_found"
	ReasonShopListAmbiguous   = "shop_list_ambiguous"
	ReasonShopListMalformed   = "shop_list_malformed"
	ReasonBuyOutcomeUnknown   = "buy_outcome_unknown"
	ReasonReceiptUnconfirmed  = "receipt_unconfirmed"
	ReasonMissingReceiptText  = "missing_receipt_text"
)

// Result captures the sanitized outcome of a single one-shot Shop invocation.
// Known-presence booleans accompany numeric observations so callers can distinguish
// an observed zero from a missing or unconfirmed field.
type Result struct {
	Choice           *harness.ChoiceEvidence `json:"choice_evidence,omitempty"`
	Status           string                  `json:"status"`
	Reason           string                  `json:"reason"`
	Price            int                     `json:"price"`
	PriceKnown       bool                    `json:"price_known"`
	GoldBefore       int                     `json:"gold_before"`
	GoldBeforeKnown  bool                    `json:"gold_before_known"`
	GoldAfter        int                     `json:"gold_after"`
	GoldAfterKnown   bool                    `json:"gold_after_known"`
	BreadBefore      int                     `json:"bread_before"`
	BreadBeforeKnown bool                    `json:"bread_before_known"`
	BreadAfter       int                     `json:"bread_after"`
	BreadAfterKnown  bool                    `json:"bread_after_known"`
	RoomBefore       int                     `json:"room_before"`
	RoomBeforeKnown  bool                    `json:"room_before_known"`
	RoomAfter        int                     `json:"room_after"`
	RoomAfterKnown   bool                    `json:"room_after_known"`
	BuySent          bool                    `json:"buy_sent"`
	ModelInvoked     bool                    `json:"model_invoked"`
	ModelID          string                  `json:"model_id,omitempty"`
	Raw              string                  `json:"raw,omitempty"`
	ParsedKey        string                  `json:"parsed_key,omitempty"`
	PromptDigest     string                  `json:"prompt_digest,omitempty"`
	ModelError       string                  `json:"model_error,omitempty"`
	Commands         []string                `json:"commands"`
}
