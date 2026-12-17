package harness

import "time"

const (
	SchemaVersion = 1
	FixtureName   = "synthetic_shop"
	FixtureMode   = "offline_synthetic"

	PolicyFixture = "fixture"
	PolicyModel   = "model"

	ObjectiveBuyBread = "buy bread"
	BreadItemName     = "bread"
	BreadPrice        = 2

	DefaultMaxDecisions  = 3
	MinMaxDecisions      = 1
	MaxMaxDecisions      = 10
	DefaultEventsLimit   = 100
	MaxEventsPerRead     = 100
	MaxRequestIDLength   = 128
	MaxCharacterIDLength = 64
	MaxRunIDLength       = 128
	MaxObjectiveLength   = 128
	MaxModelIDLength     = 128

	ModelEndpointKind      = "loopback_openai_chat_completions"
	ModelTemperature       = 0
	ModelMaxTokens         = 352
	ModelMaxResponseBytes  = 64 * 1024
	ModelMaxRawOutputBytes = 4096
	ModelDefaultTimeout    = 45 * time.Second
)

const (
	StatusBlocked   = "blocked"
	StatusSucceeded = "succeeded"
	StatusExhausted = "exhausted"
)

const (
	ReasonUnknownGold           = "unknown_gold"
	ReasonInsufficientGold      = "insufficient_gold"
	ReasonDuplicateBuyPrevented = "duplicate_buy_prevented"
	ReasonBudgetExhausted       = "budget_exhausted"
	ReasonObjectiveCompleted    = "objective_completed"
	ReasonModelNonBuyAction     = "model_non_buy_action"
	ReasonModelInvalidOutput    = "model_invalid_output"
	ReasonModelProviderError    = "model_provider_error"
)

const (
	ActorSupervisor = "supervisor"
	ActorHarness    = "harness"
	ActorPolicy     = "policy"
	ActorModel      = "model"
	ActorGuard      = "guard"
	ActorFixture    = "fixture"
)

const (
	OriginSupervisor = "supervisor"
	OriginModel      = "model"
	OriginGuard      = "guard"
	OriginOutcome    = "outcome"
)

const (
	EventRunAssigned        = "run.assigned"
	EventSupervisorObserved = "supervisor.observed"
	EventModelAttempt       = "model.attempt"
	EventDecisionMade       = "decision.made"
	EventGuardWithheld      = "guard.withheld"
	EventGuardAllowed       = "guard.allowed"
	EventCommandSent        = "command.sent"
	EventOutcomeRecorded    = "outcome.recorded"
	EventRunBlocked         = "run.blocked"
	EventRunCompleted       = "run.completed"
	EventRunExhausted       = "run.exhausted"
)

// CapabilitiesRequest is the empty input for the capabilities operation.
type CapabilitiesRequest struct{}

// Limits reports static operational bounds enforced by the harness.
type Limits struct {
	DefaultMaxDecisions  int `json:"default_max_decisions"`
	MinMaxDecisions      int `json:"min_max_decisions"`
	MaxMaxDecisions      int `json:"max_max_decisions"`
	MaxEventsPerRead     int `json:"max_events_per_read"`
	MaxRequestIDLength   int `json:"max_request_id_length"`
	MaxCharacterIDLength int `json:"max_character_id_length"`
}

// ModelCapabilities advertises opt-in local model inference availability without exposing URLs.
type ModelCapabilities struct {
	Configured       bool   `json:"configured"`
	ModelID          string `json:"model_id,omitempty"`
	EndpointKind     string `json:"endpoint_kind"`
	Deterministic    bool   `json:"deterministic"`
	Temperature      int    `json:"temperature"`
	MaxTokens        int    `json:"max_tokens"`
	TimeoutSeconds   int    `json:"timeout_seconds"`
	MaxResponseBytes int    `json:"max_response_bytes"`
	ConfigError      string `json:"config_error,omitempty"`
}

// CapabilitiesResult describes supported operations, offline fixture metadata, policies, and limits.
type CapabilitiesResult struct {
	SchemaVersion       int               `json:"schema_version"`
	Fixture             string            `json:"fixture"`
	Mode                string            `json:"mode"`
	Deterministic       bool              `json:"deterministic"`
	OfflineOnly         bool              `json:"offline_only"`
	DefaultPolicy       string            `json:"default_policy"`
	SupportedPolicies   []string          `json:"supported_policies"`
	ModelPolicy         ModelCapabilities `json:"model_policy"`
	Operations          []string          `json:"operations"`
	SupportedObjectives []string          `json:"supported_objectives"`
	Limits              Limits            `json:"limits"`
}

// AssignRequest starts a new synthetic shop run using the default deterministic fixture
// or the opt-in local model policy.
type AssignRequest struct {
	RequestID    string `json:"request_id" jsonschema:"Idempotency key for this assign request"`
	CharacterID  string `json:"character_id" jsonschema:"Character identifier"`
	Objective    string `json:"objective" jsonschema:"Objective to execute (only 'buy bread' is supported)"`
	MaxDecisions *int   `json:"max_decisions,omitempty" jsonschema:"Maximum decision budget (defaults to 3)"`
	Policy       string `json:"policy,omitempty" jsonschema:"Policy mode: 'fixture' (default deterministic) or 'model' (local) or 'gemini' (remote)"`
}

// ObserveRequest fetches the current persisted state of a run.
type ObserveRequest struct {
	RunID string `json:"run_id" jsonschema:"Run identifier"`
}

// InterveneRequest records a supervisor gold observation and resumes the run.
type InterveneRequest struct {
	RunID            string `json:"run_id" jsonschema:"Run identifier"`
	RequestID        string `json:"request_id" jsonschema:"Idempotency key for this intervene request"`
	ExpectedRevision *int   `json:"expected_revision" jsonschema:"Expected current run revision for optimistic concurrency"`
	Gold             *int   `json:"gold" jsonschema:"Observed gold amount (0 is valid; missing is invalid)"`
}

// ReviewRequest fetches the run state and complete ordered trace.
type ReviewRequest struct {
	RunID string `json:"run_id" jsonschema:"Run identifier"`
}

// EventsRequest performs a durable cursor read over run events.
type EventsRequest struct {
	RunID string `json:"run_id" jsonschema:"Run identifier"`
	After *int64 `json:"after,omitempty" jsonschema:"Return events with seq strictly greater than this cursor (default 0)"`
	Limit *int   `json:"limit,omitempty" jsonschema:"Maximum number of events to return (default 100)"`
}

// ShopState is the deterministic synthetic shop state for a run.
type ShopState struct {
	GoldKnown  bool `json:"gold_known"`
	Gold       *int `json:"gold,omitempty"`
	Bread      int  `json:"bread"`
	BreadPrice int  `json:"bread_price"`
}

// RunState is the canonical run snapshot returned by assign, observe, and intervene.
type RunState struct {
	RunID        string    `json:"run_id"`
	Revision     int       `json:"revision"`
	Status       string    `json:"status"`
	CharacterID  string    `json:"character_id"`
	Objective    string    `json:"objective"`
	Fixture      string    `json:"fixture"`
	Policy       string    `json:"policy"`
	ModelID      string    `json:"model_id,omitempty"`
	Decisions    int       `json:"decisions"`
	MaxDecisions int       `json:"max_decisions"`
	Commands     int       `json:"commands"`
	Reason       string    `json:"reason"`
	State        ShopState `json:"state"`
}

// TraceEvent is an immutable, ordered audit event recorded in the run trace.
type TraceEvent struct {
	Seq       int64          `json:"seq"`
	RunID     string         `json:"run_id"`
	Revision  int            `json:"revision"`
	Type      string         `json:"type"`
	Actor     string         `json:"actor"`
	Summary   string         `json:"summary"`
	Data      map[string]any `json:"data"`
	CreatedAt string         `json:"created_at"`
}

// ReviewResult returns the current run state together with its complete ordered trace.
type ReviewResult struct {
	Run    RunState     `json:"run"`
	Events []TraceEvent `json:"events"`
}

// EventsResult returns a cursor-bounded slice of strictly ordered events.
type EventsResult struct {
	RunID      string       `json:"run_id"`
	After      int64        `json:"after"`
	NextCursor int64        `json:"next_cursor"`
	HasMore    bool         `json:"has_more"`
	Events     []TraceEvent `json:"events"`
}
