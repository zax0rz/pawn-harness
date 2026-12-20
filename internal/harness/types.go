package harness

import "time"

const (
	SchemaVersion     = 1
	SessionVersion    = "sessions.v1"
	BackgroundVersion = "background.v1"
	FixtureName       = "synthetic_shop"
	FixtureDarkPawns  = "darkpawns_mcp"
	FixtureMode       = "offline_synthetic"

	PolicyFixture = "fixture"
	PolicyModel   = "model"

	ObjectiveBuyBread = "buy bread"
	BreadItemName     = "bread"
	BreadPrice        = 2

	DefaultMaxDecisions  = 3
	MinMaxDecisions      = 1
	MaxMaxDecisions      = 10
	MinBackgroundGold    = 0
	MaxBackgroundGold    = 1000000
	DefaultEventsLimit   = 100
	MaxEventsPerRead     = 100
	DefaultSessionsLimit = 50
	MaxSessionsPerRead   = 100
	MaxRequestIDLength   = 128
	MaxCharacterIDLength = 64
	MaxRunIDLength       = 128
	MaxSessionIDLength   = 128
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
	StatusQueued          = "queued"
	StatusClaimed         = "claimed"
	StatusPurchasePending = "purchase_pending"
	StatusBlocked         = "blocked"
	StatusSucceeded       = "succeeded"
	StatusExhausted       = "exhausted"
	StatusCancelled       = "cancelled"
	StatusUnknown         = "unknown"
)

const (
	SessionStatusIdle    = "idle"
	SessionStatusActive  = "active"
	SessionStatusPaused  = "paused"
	SessionStatusStopped = "stopped"
)

const (
	ReasonUnknownGold                = "unknown_gold"
	ReasonInsufficientGold           = "insufficient_gold"
	ReasonDuplicateBuyPrevented      = "duplicate_buy_prevented"
	ReasonBudgetExhausted            = "budget_exhausted"
	ReasonObjectiveCompleted         = "objective_completed"
	ReasonSessionStopped             = "session_stopped"
	ReasonModelNonBuyAction          = "model_non_buy_action"
	ReasonModelInvalidOutput         = "model_invalid_output"
	ReasonModelProviderError         = "model_provider_error"
	ReasonShopQueued                 = "shop_queued"
	ReasonShopClaimed                = "shop_claimed"
	ReasonPurchasePending            = "purchase_pending"
	ReasonCharacterMismatch          = "character_mismatch"
	ReasonConnectFailed              = "connect_failed"
	ReasonSessionPaused              = "session_paused"
	ReasonSessionStoppedInFlight     = "session_stopped_in_flight"
	ReasonSessionStoppedAfterPending = "session_stopped_after_purchase_pending"
	ReasonBuyOutcomeUnknown          = "buy_outcome_unknown"
	ReasonContextCancelled           = "context_cancelled"
)

const (
	ActorSupervisor = "supervisor"
	ActorWorker     = "worker"
	ActorHarness    = "harness"
	ActorPolicy     = "policy"
	ActorModel      = "model"
	ActorGuard      = "guard"
	ActorFixture    = "fixture"
)

const (
	OriginSupervisor = "supervisor"
	OriginWorker     = "worker"
	OriginModel      = "model"
	OriginGuard      = "guard"
	OriginOutcome    = "outcome"
)

const (
	EventRunAssigned        = "run.assigned"
	EventSupervisorObserved = "supervisor.observed"
	EventWorkerObservation  = "worker.observation"
	EventModelAttempt       = "model.attempt"
	EventDecisionMade       = "decision.made"
	EventGuardWithheld      = "guard.withheld"
	EventGuardAllowed       = "guard.allowed"
	EventCommandSent        = "command.sent"
	EventOutcomeRecorded    = "outcome.recorded"
	EventRunBlocked         = "run.blocked"
	EventRunCompleted       = "run.completed"
	EventRunExhausted       = "run.exhausted"
	EventRunCancelled       = "run.cancelled"

	EventSessionStarted = "session.started"
	EventSessionIdle    = "session.idle"
	EventSessionPaused  = "session.paused"
	EventSessionResumed = "session.resumed"
	EventSessionStopped = "session.stopped"

	EventShopQueued          = "shop.queued"
	EventShopClaimed         = "shop.claimed"
	EventShopPurchasePending = "shop.purchase_pending"
	EventShopSucceeded       = "shop.succeeded"
	EventShopBlocked         = "shop.blocked"
	EventShopUnknown         = "shop.unknown"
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

// SessionCapabilities advertises additive local durable session support (sessions.v1).
type SessionCapabilities struct {
	Version            string   `json:"version"`
	Profile            string   `json:"profile"`
	Operations         []string `json:"operations"`
	AllowedPolicies    []string `json:"allowed_policies"`
	Statuses           []string `json:"statuses"`
	DefaultListLimit   int      `json:"default_list_limit"`
	MaxListLimit       int      `json:"max_list_limit"`
	MaxEventsPerRead   int      `json:"max_events_per_read"`
	MaxSessionIDLength int      `json:"max_session_id_length"`
}

// BackgroundCapabilities advertises additive local background worker support (background.v1).
type BackgroundCapabilities struct {
	Version         string   `json:"version"`
	Profile         string   `json:"profile"`
	OptInOnly       bool     `json:"opt_in_only"`
	SessionBound    bool     `json:"session_bound"`
	AllowedPolicies []string `json:"allowed_policies"`
	MinFixtureGold  int      `json:"min_fixture_gold"`
	MaxFixtureGold  int      `json:"max_fixture_gold"`
}

// CapabilitiesResult describes supported operations, offline fixture metadata, policies, sessions, background execution, and limits.
type CapabilitiesResult struct {
	SchemaVersion       int                    `json:"schema_version"`
	Fixture             string                 `json:"fixture"`
	Mode                string                 `json:"mode"`
	Deterministic       bool                   `json:"deterministic"`
	OfflineOnly         bool                   `json:"offline_only"`
	DefaultPolicy       string                 `json:"default_policy"`
	SupportedPolicies   []string               `json:"supported_policies"`
	ModelPolicy         ModelCapabilities      `json:"model_policy"`
	Sessions            SessionCapabilities    `json:"sessions"`
	Background          BackgroundCapabilities `json:"background"`
	Objectives          ObjectiveCapabilities  `json:"objectives"`
	Operations          []string               `json:"operations"`
	SupportedObjectives []string               `json:"supported_objectives"`
	Limits              Limits                 `json:"limits"`
}

// BackgroundConfig opts a session-bound deterministic fixture assignment into a single
// delayed synthetic shop gold observation processed by pawn-worker.
type BackgroundConfig struct {
	FixtureGold *int `json:"fixture_gold" jsonschema:"Delayed synthetic shop gold observation (0 to 1000000)"`
}

// AssignRequest starts a new synthetic shop run using the default deterministic fixture
// or the opt-in local model policy. Optional session_id and expected_session_revision bind
// the run to an idle durable session (deterministic fixture policy only). Optional background
// configures a single delayed synthetic shop observation for session-bound fixture runs.
type AssignRequest struct {
	RequestID               string            `json:"request_id" jsonschema:"Idempotency key for this assign request"`
	CharacterID             string            `json:"character_id" jsonschema:"Character identifier"`
	Objective               string            `json:"objective" jsonschema:"Objective to execute (only 'buy bread' is supported)"`
	MaxDecisions            *int              `json:"max_decisions,omitempty" jsonschema:"Maximum decision budget (defaults to 3)"`
	Policy                  string            `json:"policy,omitempty" jsonschema:"Policy mode: 'fixture' (default deterministic) or 'model' (local) or 'gemini' (remote); session assignments require 'fixture'"`
	SessionID               string            `json:"session_id,omitempty" jsonschema:"Optional durable session identifier to bind this assignment to"`
	ExpectedSessionRevision *int              `json:"expected_session_revision,omitempty" jsonschema:"Expected current session revision (required when session_id is set)"`
	Background              *BackgroundConfig `json:"background,omitempty" jsonschema:"Optional delayed synthetic shop observation for session-bound fixture runs"`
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

// SessionStartRequest creates a new local durable session for a character.
type SessionStartRequest struct {
	RequestID   string `json:"request_id" jsonschema:"Idempotency key for this session.start request"`
	CharacterID string `json:"character_id" jsonschema:"Character identifier"`
}

// SessionListRequest lists persisted sessions (including stopped) with bounded cursor pagination.
type SessionListRequest struct {
	After *int64 `json:"after,omitempty" jsonschema:"Return sessions strictly after this list cursor (default 0)"`
	Limit *int   `json:"limit,omitempty" jsonschema:"Maximum number of sessions to return (1-100, default 50)"`
}

// SessionAttachRequest fetches a consistent snapshot of an existing session.
type SessionAttachRequest struct {
	SessionID string `json:"session_id" jsonschema:"Session identifier"`
}

// SessionEventsRequest performs a durable cursor read over per-session events across runs.
type SessionEventsRequest struct {
	SessionID string `json:"session_id" jsonschema:"Session identifier"`
	After     *int64 `json:"after,omitempty" jsonschema:"Return events with seq strictly greater than this cursor (0 from start)"`
	Limit     *int   `json:"limit,omitempty" jsonschema:"Maximum number of events to return (1-100, default 100)"`
}

// SessionControlRequest mutates a session lifecycle state (session.pause, session.resume, session.stop).
type SessionControlRequest struct {
	SessionID        string `json:"session_id" jsonschema:"Session identifier"`
	RequestID        string `json:"request_id" jsonschema:"Idempotency key for this session control request"`
	ExpectedRevision *int   `json:"expected_revision" jsonschema:"Expected current session revision for optimistic concurrency"`
}

// SessionShopRequest queues one bounded Dark Pawns bread-purchase job for an idle session.
type SessionShopRequest struct {
	SessionID        string `json:"session_id" jsonschema:"Session identifier"`
	RequestID        string `json:"request_id" jsonschema:"Idempotency key for this session.shop request"`
	ExpectedRevision *int   `json:"expected_revision" jsonschema:"Expected current session revision for optimistic concurrency"`
}

// SessionSnapshot is the canonical persisted state snapshot of a local durable session.
type SessionSnapshot struct {
	SessionID   string    `json:"session_id"`
	CharacterID string    `json:"character_id"`
	Status      string    `json:"status"`
	Revision    int       `json:"revision"`
	Cursor      int64     `json:"cursor"`
	RunID       string    `json:"run_id,omitempty"`
	Run         *RunState `json:"run,omitempty"`
	ObjectiveID string    `json:"objective_id,omitempty"`
}

// SessionListResult returns a paginated list of persisted session snapshots (including stopped).
type SessionListResult struct {
	After      int64             `json:"after"`
	NextCursor int64             `json:"next_cursor"`
	HasMore    bool              `json:"has_more"`
	Sessions   []SessionSnapshot `json:"sessions"`
}

// SessionEvent is an immutable, ordered audit event recorded in a session's cross-run log.
type SessionEvent struct {
	Seq             int64          `json:"seq"`
	SessionID       string         `json:"session_id"`
	SessionRevision int            `json:"session_revision"`
	RunID           string         `json:"run_id,omitempty"`
	RunSeq          *int64         `json:"run_seq,omitempty"`
	RunRevision     *int           `json:"run_revision,omitempty"`
	Type            string         `json:"type"`
	Actor           string         `json:"actor"`
	Summary         string         `json:"summary"`
	Data            map[string]any `json:"data"`
	CreatedAt       string         `json:"created_at"`
}

// SessionEventsResult returns a cursor-bounded slice of strictly ascending per-session events.
type SessionEventsResult struct {
	SessionID  string         `json:"session_id"`
	After      int64          `json:"after"`
	NextCursor int64          `json:"next_cursor"`
	HasMore    bool           `json:"has_more"`
	Events     []SessionEvent `json:"events"`
}
