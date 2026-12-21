package harness

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Ordered objectives (objectives.v1). See docs/objectives.md.
//
// An objective is an ordered list of legs bound to one durable session. Legs are
// verified only from NavAdapter observations. Policy proposals and sent commands
// never establish arrival. Completion requires an explicit finish after every leg
// has evidence.

const (
	ObjectivesVersion = "objectives.v1"

	ObjectiveStatusActive    = "active"
	ObjectiveStatusPaused    = "paused"
	ObjectiveStatusCompleted = "completed"
	ObjectiveStatusStopped   = "stopped"
	ObjectiveStatusExhausted = "exhausted"

	MaxObjectiveLegs       = 8
	MaxLegFieldLength      = 64
	MaxObjectiveSteps      = 200
	MaxObjectiveCommands   = 200
	MaxObjectiveIDLength   = 128
	MaxObjectiveHistory    = 64
	ObjectiveHistoryInView = 16

	IntentReserved   = "reserved"
	IntentSent       = "sent"
	IntentUnknown    = "unknown"
	IntentReconciled = "reconciled"

	ReasonObjectiveStarted   = "objective_started"
	ReasonObjectiveFinished  = "finished_with_evidence"
	ReasonObjectiveStopped   = "objective_stopped"
	ReasonStepsExhausted     = "steps_exhausted"
	ReasonCommandsExhausted  = "commands_exhausted"
	ReasonLegsIncomplete     = "legs_incomplete"
	ReasonInvalidChoice      = "invalid_choice"
	ReasonPolicyError        = "policy_error"
	ReasonStaleObservation   = "stale_observation"
	ReasonNotActive          = "not_active"
	ReasonUnreconciledIntent = "unreconciled_intent"
	ReasonLeaseLost          = "lease_lost"

	// OriginPolicy attributes an objective decision to the configured NavPolicy,
	// whatever its kind; policy_kind says whether it was a mock or a model.
	OriginPolicy = "policy"
)

const (
	EventObjectiveStarted          = "objective.started"
	EventObjectiveObservation      = "objective.observation"
	EventObjectiveStaleObservation = "objective.stale_observation"
	EventObjectiveLegReached       = "objective.leg_reached"
	EventObjectiveOutOfOrder       = "objective.out_of_order"
	EventObjectiveDecision         = "objective.decision"
	EventObjectiveCommandReserved  = "objective.command_reserved"
	EventObjectiveCommandSent      = "objective.command_sent"
	EventObjectiveCommandUnknown   = "objective.command_unknown"
	EventObjectiveIntentReconciled = "objective.intent_reconciled"
	EventObjectiveFinishRequested  = "objective.finish_requested"
	EventObjectiveFinishRejected   = "objective.finish_rejected"
	EventObjectiveCompleted        = "objective.completed"
	EventObjectivePaused           = "objective.paused"
	EventObjectiveResumed          = "objective.resumed"
	EventObjectiveStopped          = "objective.stopped"
	EventObjectiveExhausted        = "objective.exhausted"
	EventObjectiveWithheld         = "objective.withheld"
	EventObjectiveCommandLate      = "objective.command_late"
)

// Step outcomes returned by ObjectiveStep.
const (
	StepTerminal        = "terminal"
	StepPaused          = "paused"
	StepStale           = "stale"
	StepHold            = "hold"
	StepInvalidChoice   = "invalid_choice"
	StepPolicyError     = "policy_error"
	StepSent            = "sent"
	StepSendUnknown     = "send_unknown"
	StepFinishCompleted = "finish_completed"
	StepFinishRejected  = "finish_rejected"
	StepExhausted       = "exhausted"
	StepWithheld        = "withheld"
)

const schemaV6ObjectivesSQL = `
CREATE TABLE IF NOT EXISTS objectives (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	objective_id TEXT NOT NULL UNIQUE,
	session_id TEXT NOT NULL,
	character_id TEXT NOT NULL,
	status TEXT NOT NULL CHECK (status IN ('active', 'paused', 'completed', 'stopped', 'exhausted')),
	revision INTEGER NOT NULL CHECK (revision >= 1),
	state_json TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	FOREIGN KEY (session_id) REFERENCES sessions(session_id)
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_objectives_one_open_per_session
	ON objectives(session_id)
	WHERE status IN ('active', 'paused');
`

func migrateObjectiveSchema(ctx context.Context, conn *sql.Conn) error {
	_, err := conn.ExecContext(ctx, schemaV6ObjectivesSQL)
	return err
}

// LegTarget identifies where a leg is satisfied. Every supplied field must match.
type LegTarget struct {
	RoomID   string `json:"room_id" jsonschema:"Opaque room identifier that must be observed"`
	RoomName string `json:"room_name,omitempty" jsonschema:"Optional visible room name that must also match"`
}

// ObjectiveLegSpec is one ordered leg in an objective.start request.
type ObjectiveLegSpec struct {
	Label  string    `json:"label" jsonschema:"Label shown to the policy for this leg"`
	Target LegTarget `json:"target" jsonschema:"Where arrival is verified"`
}

// ObjectiveBudgetRequest bounds an objective. Both fields are required.
type ObjectiveBudgetRequest struct {
	MaxSteps    *int `json:"max_steps" jsonschema:"Maximum policy decision cycles (1-200)"`
	MaxCommands *int `json:"max_commands" jsonschema:"Maximum command send reservations (1-200)"`
}

// ObjectiveStartRequest creates an ordered objective on an idle session.
type ObjectiveStartRequest struct {
	RecallFrom              string                 `json:"recall_from,omitempty" jsonschema:"Completed objective supplying spatial memory for this character"`
	SessionID               string                 `json:"session_id" jsonschema:"Session identifier"`
	RequestID               string                 `json:"request_id" jsonschema:"Idempotency key"`
	ExpectedSessionRevision *int                   `json:"expected_session_revision" jsonschema:"Expected current session revision"`
	Legs                    []ObjectiveLegSpec     `json:"legs" jsonschema:"Ordered legs (1-8)"`
	Budget                  ObjectiveBudgetRequest `json:"budget" jsonschema:"Step and command limits"`
}

// ObjectiveAttachRequest reads an objective snapshot.
type ObjectiveAttachRequest struct {
	ObjectiveID string `json:"objective_id" jsonschema:"Objective identifier"`
}

// ObjectiveControlRequest is used by objective.pause, objective.resume, objective.stop and objective.finish.
type ObjectiveControlRequest struct {
	ObjectiveID      string `json:"objective_id" jsonschema:"Objective identifier"`
	RequestID        string `json:"request_id" jsonschema:"Idempotency key"`
	ExpectedRevision *int   `json:"expected_revision" jsonschema:"Expected current objective revision"`
}

// LegEvidence is the observation that satisfied a leg.
type LegEvidence struct {
	ObservationSeq uint64 `json:"observation_seq"`
	RoomID         string `json:"room_id"`
	RoomName       string `json:"room_name"`
	ObservedAt     string `json:"observed_at"`
	Step           int    `json:"step"`
}

// ObjectiveLeg is a leg with its verification state.
type ObjectiveLeg struct {
	Label    string       `json:"label"`
	Target   LegTarget    `json:"target"`
	Evidence *LegEvidence `json:"evidence,omitempty"`
}

// ObjectiveBudget is the enforced limit set.
type ObjectiveBudget struct {
	MaxSteps    int `json:"max_steps"`
	MaxCommands int `json:"max_commands"`
}

// ObjectiveUsage is charged from the durable ledger.
type ObjectiveUsage struct {
	Steps    int `json:"steps"`
	Commands int `json:"commands"`
}

// ObjectiveIntent is a command reserved before send. It is never resent; a fresh
// observation reconciles it.
type ObjectiveIntent struct {
	IntentID     string `json:"intent_id"`
	Step         int    `json:"step"`
	Command      string `json:"command"`
	FromRoomID   string `json:"from_room_id"`
	FromRoomName string `json:"from_room_name"`
	ObsSeqBefore uint64 `json:"obs_seq_before"`
	Status       string `json:"status"`
}

// ObjectiveFinish counts explicit finish requests.
type ObjectiveFinish struct {
	Requests int `json:"requests"`
	Rejected int `json:"rejected"`
}

// ObjectiveSnapshot is returned identically by CLI and MCP.
type ObjectiveSnapshot struct {
	ObjectiveID       string           `json:"objective_id"`
	SessionID         string           `json:"session_id"`
	CharacterID       string           `json:"character_id"`
	Status            string           `json:"status"`
	Reason            string           `json:"reason"`
	Revision          int              `json:"revision"`
	SessionStatus     string           `json:"session_status"`
	SessionRevision   int              `json:"session_revision"`
	Cursor            int64            `json:"cursor"`
	CurrentLeg        int              `json:"current_leg"`
	Legs              []ObjectiveLeg   `json:"legs"`
	Budget            ObjectiveBudget  `json:"budget"`
	Used              ObjectiveUsage   `json:"used"`
	Pending           *ObjectiveIntent `json:"pending,omitempty"`
	Finish            ObjectiveFinish  `json:"finish"`
	LastObservation   *NavObservation  `json:"last_observation,omitempty"`
	History           []NavMove        `json:"history"`
	StaleObservations int              `json:"stale_observations"`
	OutOfOrder        int              `json:"out_of_order"`
	Uncertain         bool             `json:"uncertain,omitempty"`
	DriverLeaseUntil  string           `json:"driver_lease_until,omitempty"`
}

type objectiveState struct {
	Map               *travelMap       `json:"memento_v2,omitempty"`
	Reason            string           `json:"reason"`
	CurrentLeg        int              `json:"current_leg"`
	Legs              []ObjectiveLeg   `json:"legs"`
	Budget            ObjectiveBudget  `json:"budget"`
	Used              ObjectiveUsage   `json:"used"`
	Pending           *ObjectiveIntent `json:"pending,omitempty"`
	Finish            ObjectiveFinish  `json:"finish"`
	LastObservation   *NavObservation  `json:"last_observation,omitempty"`
	History           []NavMove        `json:"history"`
	StaleObservations int              `json:"stale_observations"`
	OutOfOrder        int              `json:"out_of_order"`
	Uncertain         bool             `json:"uncertain,omitempty"`
	Lease             *objectiveLease  `json:"lease,omitempty"`
}

// objectiveLease fences one driver step. Only the holder may observe, decide or
// reserve. A crashed holder's lease expires after its TTL.
type objectiveLease struct {
	Token   string `json:"token"`
	Expires string `json:"expires"`
}

type objectiveRow struct {
	ID          int64
	ObjectiveID string
	SessionID   string
	CharacterID string
	Status      string
	Revision    int
	State       objectiveState
}

func isObjectiveOpen(status string) bool {
	return status == ObjectiveStatusActive || status == ObjectiveStatusPaused
}

func getObjective(ctx context.Context, conn *sql.Conn, objectiveID string) (*objectiveRow, error) {
	var row objectiveRow
	var stateJSON string
	err := conn.QueryRowContext(ctx,
		`SELECT id, objective_id, session_id, character_id, status, revision, state_json
		 FROM objectives WHERE objective_id = ?`, objectiveID,
	).Scan(&row.ID, &row.ObjectiveID, &row.SessionID, &row.CharacterID, &row.Status, &row.Revision, &stateJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(stateJSON), &row.State); err != nil {
		return nil, err
	}
	return &row, nil
}

func getOpenObjectiveForSession(ctx context.Context, conn *sql.Conn, sessionID string) (*objectiveRow, error) {
	var id string
	err := conn.QueryRowContext(ctx,
		`SELECT objective_id FROM objectives WHERE session_id = ? AND status IN ('active', 'paused')`, sessionID,
	).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return getObjective(ctx, conn, id)
}

func latestObjectiveIDForSession(ctx context.Context, conn *sql.Conn, sessionID string) (string, error) {
	var id string
	err := conn.QueryRowContext(ctx,
		`SELECT objective_id FROM objectives WHERE session_id = ? ORDER BY id DESC LIMIT 1`, sessionID,
	).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

func insertObjective(ctx context.Context, conn *sql.Conn, row objectiveRow, now string) error {
	b, err := json.Marshal(row.State)
	if err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx,
		`INSERT INTO objectives(objective_id, session_id, character_id, status, revision, state_json, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		row.ObjectiveID, row.SessionID, row.CharacterID, row.Status, row.Revision, string(b), now, now)
	return err
}

func updateObjective(ctx context.Context, conn *sql.Conn, row objectiveRow, expectedPrev int, now string) error {
	b, err := json.Marshal(row.State)
	if err != nil {
		return err
	}
	res, err := conn.ExecContext(ctx,
		`UPDATE objectives SET status = ?, revision = ?, state_json = ?, updated_at = ?
		 WHERE objective_id = ? AND revision = ?`,
		row.Status, row.Revision, string(b), now, row.ObjectiveID, expectedPrev)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ConflictError("stale objective revision")
	}
	return nil
}

func objectiveSnapshot(ctx context.Context, conn *sql.Conn, row objectiveRow) (ObjectiveSnapshot, error) {
	sess, err := getSession(ctx, conn, row.SessionID)
	if err != nil {
		return ObjectiveSnapshot{}, err
	}
	if sess == nil {
		return ObjectiveSnapshot{}, UnavailableError("storage unavailable")
	}
	cursor, err := getLastSessionEventSeq(ctx, conn, row.SessionID)
	if err != nil {
		return ObjectiveSnapshot{}, err
	}
	st := row.State
	legs := make([]ObjectiveLeg, len(st.Legs))
	copy(legs, st.Legs)
	hist := append([]NavMove(nil), st.History...)
	for i := range hist {
		switch hist[i].Outcome {
		case MoveOutcomeMoved, MoveOutcomeStayed:
		default:
			hist[i].Outcome = MoveOutcomeUnconfirmed
		}
	}
	if hist == nil {
		hist = []NavMove{}
	}
	return ObjectiveSnapshot{
		ObjectiveID:       row.ObjectiveID,
		SessionID:         row.SessionID,
		CharacterID:       row.CharacterID,
		Status:            row.Status,
		Reason:            st.Reason,
		Revision:          row.Revision,
		SessionStatus:     sess.Status,
		SessionRevision:   sess.Revision,
		Cursor:            cursor,
		CurrentLeg:        st.CurrentLeg,
		Legs:              legs,
		Budget:            st.Budget,
		Used:              st.Used,
		Pending:           st.Pending,
		Finish:            st.Finish,
		LastObservation:   st.LastObservation,
		History:           hist,
		StaleObservations: st.StaleObservations,
		OutOfOrder:        st.OutOfOrder,
		Uncertain:         st.Uncertain,
		DriverLeaseUntil:  leaseUntil(st.Lease),
	}, nil
}

func newObjectiveID() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "obj_" + hex.EncodeToString(b[:]), nil
}

func newIntentID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "int_" + hex.EncodeToString(b[:]), nil
}

func nowStamp() string { return time.Now().UTC().Format(time.RFC3339Nano) }

func leaseToken(l *objectiveLease) string {
	if l == nil {
		return ""
	}
	return l.Token
}

// stateDigest fingerprints objective state excluding the driver lease.
func stateDigest(st objectiveState) string {
	st.Lease = nil
	b, _ := json.Marshal(st)
	return string(b)
}

func leaseUntil(l *objectiveLease) string {
	if l == nil {
		return ""
	}
	return l.Expires
}

// leaseHeldByOther reports whether a different, unexpired driver holds the lease.
func leaseHeldByOther(l *objectiveLease, token string, now time.Time) bool {
	if l == nil || l.Token == token {
		return false
	}
	exp, err := time.Parse(time.RFC3339Nano, l.Expires)
	if err != nil {
		return false
	}
	return now.Before(exp)
}

func validLegField(s string, required bool) bool {
	if strings.TrimSpace(s) != s {
		return false
	}
	if s == "" {
		return !required
	}
	return len(s) <= MaxLegFieldLength
}

// ObjectiveStart validates and durably creates an ordered objective on an idle session.
func (s *Service) ObjectiveStart(ctx context.Context, req ObjectiveStartRequest) (ObjectiveSnapshot, error) {
	sessionID := strings.TrimSpace(req.SessionID)
	if sessionID == "" || len(sessionID) > MaxSessionIDLength {
		return ObjectiveSnapshot{}, InvalidError("session_id is required")
	}
	reqID := strings.TrimSpace(req.RequestID)
	if reqID == "" || len(reqID) > MaxRequestIDLength {
		return ObjectiveSnapshot{}, InvalidError("request_id is required and must be within length limits")
	}
	if req.ExpectedSessionRevision == nil || *req.ExpectedSessionRevision < 1 {
		return ObjectiveSnapshot{}, InvalidError("expected_session_revision must be >= 1")
	}
	if len(req.Legs) < 1 || len(req.Legs) > MaxObjectiveLegs {
		return ObjectiveSnapshot{}, InvalidError("legs must contain 1 to 8 entries")
	}
	for _, leg := range req.Legs {
		if !validLegField(leg.Label, true) || !validLegField(leg.Target.RoomID, true) || !validLegField(leg.Target.RoomName, false) {
			return ObjectiveSnapshot{}, InvalidError("each leg needs a label and target.room_id of at most 64 characters without surrounding spaces")
		}
		if labelNamesRoomID(leg.Label, req.Legs) {
			return ObjectiveSnapshot{}, InvalidError("a leg label must not contain any target room_id: labels are shown to the policy, room ids are verification only")
		}
	}
	if req.Budget.MaxSteps == nil || *req.Budget.MaxSteps < 1 || *req.Budget.MaxSteps > MaxObjectiveSteps {
		return ObjectiveSnapshot{}, InvalidError("budget.max_steps must be 1 to 200")
	}
	if req.Budget.MaxCommands == nil || *req.Budget.MaxCommands < 1 || *req.Budget.MaxCommands > MaxObjectiveCommands {
		return ObjectiveSnapshot{}, InvalidError("budget.max_commands must be 1 to 200")
	}
	expected := *req.ExpectedSessionRevision
	budget := ObjectiveBudget{MaxSteps: *req.Budget.MaxSteps, MaxCommands: *req.Budget.MaxCommands}

	store, err := s.ensureStore(ctx)
	if err != nil {
		return ObjectiveSnapshot{}, err
	}
	const op = "objective.start"
	reqHash := hashCanonical(struct {
		Operation  string             `json:"operation"`
		SessionID  string             `json:"session_id"`
		Expected   int                `json:"expected_session_revision"`
		Legs       []ObjectiveLegSpec `json:"legs"`
		Budget     ObjectiveBudget    `json:"budget"`
		RecallFrom string             `json:"recall_from,omitempty"`
	}{op, sessionID, expected, req.Legs, budget, req.RecallFrom})

	var result ObjectiveSnapshot
	err = store.withWriteTx(ctx, func(conn *sql.Conn) error {
		if done, err := replayIdempotent(ctx, conn, reqID, op, sessionID, reqHash, &result); done || err != nil {
			return err
		}
		sess, err := getSession(ctx, conn, sessionID)
		if err != nil {
			return err
		}
		if sess == nil {
			return InvalidError("session not found")
		}
		if sess.Status != SessionStatusIdle {
			return ConflictError("session is not idle")
		}
		if sess.Revision != expected {
			return ConflictError("stale expected_session_revision")
		}
		busy, err := hasNonterminalRunForSession(ctx, conn, sessionID)
		if err != nil {
			return err
		}
		if busy {
			return ConflictError("session has a nonterminal run")
		}
		open, err := getOpenObjectiveForSession(ctx, conn, sessionID)
		if err != nil {
			return err
		}
		if open != nil {
			return ConflictError("session already has an open objective")
		}
		if err := refuseWhileObjectiveDriverLive(ctx, conn, sessionID); err != nil {
			return err
		}
		objID, err := newObjectiveID()
		if err != nil {
			return UnavailableError("storage unavailable")
		}
		now := nowStamp()
		legs := make([]ObjectiveLeg, len(req.Legs))
		labels := make([]string, len(req.Legs))
		for i, l := range req.Legs {
			legs[i] = ObjectiveLeg{Label: l.Label, Target: l.Target}
			labels[i] = l.Label
		}
		row := objectiveRow{
			ObjectiveID: objID,
			SessionID:   sessionID,
			CharacterID: sess.CharacterID,
			Status:      ObjectiveStatusActive,
			Revision:    1,
			State: objectiveState{
				Reason:  ReasonObjectiveStarted,
				Legs:    legs,
				Budget:  budget,
				History: []NavMove{},
			},
		}
		if req.RecallFrom != "" {
			source, err := getObjective(ctx, conn, req.RecallFrom)
			if err != nil {
				return err
			}
			if source == nil || source.CharacterID != sess.CharacterID || source.Status != ObjectiveStatusCompleted || source.State.Map == nil || len(source.State.Map.Rooms) == 0 {
				return InvalidError("completed map unavailable for character")
			}
			// getObjective decoded a private copy. Logout breaks motion continuity
			// for cycle detection, while the separate loop-erased walk from the
			// observed origin and character-local room aliases persist through
			// explicit same-character recall.
			row.State.Map = &travelMap{
				Rooms:     source.State.Map.Rooms,
				Walk:      cloneOriginWalk(source.State.Map.Walk),
				NextAlias: source.State.Map.NextAlias,
			}
		}
		if err := insertObjective(ctx, conn, row, now); err != nil {
			return err
		}
		newRev := sess.Revision + 1
		if err := updateSession(ctx, conn, sessionID, SessionStatusActive, newRev, sess.CurrentRunID, sess.Revision, now); err != nil {
			return err
		}
		last, err := getLastSessionEventSeq(ctx, conn, sessionID)
		if err != nil {
			return err
		}
		if _, err := insertSessionEvents(ctx, conn, sessionID, newRev, last, []pendingSessionEvent{{
			Type: EventObjectiveStarted, Actor: ActorSupervisor, Summary: "objective started",
			Data: map[string]any{
				"origin": OriginSupervisor, "objective_id": objID, "legs": labels,
				"max_steps": budget.MaxSteps, "max_commands": budget.MaxCommands, "recalled": req.RecallFrom != "",
			},
		}}, now); err != nil {
			return err
		}
		snap, err := objectiveSnapshot(ctx, conn, row)
		if err != nil {
			return err
		}
		if err := storeIdempotent(ctx, conn, reqID, op, sessionID, reqHash, snap, now); err != nil {
			return err
		}
		result = snap
		return nil
	})
	if err != nil {
		return ObjectiveSnapshot{}, SanitizeError(err)
	}
	return result, nil
}

func replayIdempotent(ctx context.Context, conn *sql.Conn, reqID, op, key, reqHash string, out any) (bool, error) {
	existing, err := getIdempotencyRecord(ctx, conn, reqID)
	if err != nil {
		return false, err
	}
	if existing == nil {
		return false, nil
	}
	if existing.Operation == op && existing.RunID == key && existing.RequestHash == reqHash {
		if uErr := json.Unmarshal([]byte(existing.ResponseJSON), out); uErr != nil {
			return true, UnavailableError("storage unavailable")
		}
		return true, nil
	}
	return true, ConflictError("conflicting reuse of request_id")
}

func storeIdempotent(ctx context.Context, conn *sql.Conn, reqID, op, key, reqHash string, resp any, now string) error {
	b, err := json.Marshal(resp)
	if err != nil {
		return UnavailableError("storage unavailable")
	}
	return insertIdempotencyRecord(ctx, conn, idempotencyRecord{
		RequestID: reqID, Operation: op, RunID: key, RequestHash: reqHash, ResponseJSON: string(b),
	}, now)
}

// ObjectiveAttach returns a consistent read-only snapshot.
func (s *Service) ObjectiveAttach(ctx context.Context, req ObjectiveAttachRequest) (ObjectiveSnapshot, error) {
	id := strings.TrimSpace(req.ObjectiveID)
	if id == "" || len(id) > MaxObjectiveIDLength {
		return ObjectiveSnapshot{}, InvalidError("objective_id is required")
	}
	store, err := s.ensureStore(ctx)
	if err != nil {
		return ObjectiveSnapshot{}, err
	}
	var result ObjectiveSnapshot
	err = store.withReadTx(ctx, func(conn *sql.Conn) error {
		row, err := getObjective(ctx, conn, id)
		if err != nil {
			return err
		}
		if row == nil {
			return InvalidError("objective not found")
		}
		result, err = objectiveSnapshot(ctx, conn, *row)
		return err
	})
	if err != nil {
		return ObjectiveSnapshot{}, SanitizeError(err)
	}
	return result, nil
}

// objectiveTx runs fn against a freshly loaded objective and its session inside one
// write transaction, persists the objective with a revision bump, ends the session
// assignment when the objective becomes terminal, and appends events. When reqID is
// non-empty the operation is idempotent; internal worker mutations pass "".
func (s *Service) objectiveTx(
	ctx context.Context, op, objectiveID, reqID, reqHash string, expectedRev *int,
	fn func(conn *sql.Conn, row *objectiveRow, sess *sessionRecord, now string) ([]pendingSessionEvent, error),
) (ObjectiveSnapshot, error) {
	store, err := s.ensureStore(ctx)
	if err != nil {
		return ObjectiveSnapshot{}, err
	}
	var result ObjectiveSnapshot
	err = store.withWriteTx(ctx, func(conn *sql.Conn) error {
		if reqID != "" {
			if done, err := replayIdempotent(ctx, conn, reqID, op, objectiveID, reqHash, &result); done || err != nil {
				return err
			}
		}
		row, err := getObjective(ctx, conn, objectiveID)
		if err != nil {
			return err
		}
		if row == nil {
			return InvalidError("objective not found")
		}
		if expectedRev != nil && row.Revision != *expectedRev {
			return ConflictError("stale expected_revision")
		}
		sess, err := getSession(ctx, conn, row.SessionID)
		if err != nil {
			return err
		}
		if sess == nil {
			return UnavailableError("storage unavailable")
		}
		now := nowStamp()
		prevRev := row.Revision
		prevStatus := row.Status
		prevState := stateDigest(row.State)
		prevLease := leaseUntil(row.State.Lease) + "|" + leaseToken(row.State.Lease)
		events, err := fn(conn, row, sess, now)
		if err != nil {
			return err
		}
		leaseChanged := leaseUntil(row.State.Lease)+"|"+leaseToken(row.State.Lease) != prevLease
		if row.Status == prevStatus && stateDigest(row.State) == prevState {
			// No state change: lease bookkeeping and audit events only. The
			// revision is not bumped, so supervisors racing a worker are not
			// refused for changes that do not affect them.
			if leaseChanged {
				if err := updateObjective(ctx, conn, *row, prevRev, now); err != nil {
					return err
				}
			}
			if len(events) > 0 {
				for i := range events {
					if events[i].Data == nil {
						events[i].Data = map[string]any{}
					}
					events[i].Data["objective_id"] = row.ObjectiveID
					events[i].Data["objective_revision"] = row.Revision
				}
				last, err := getLastSessionEventSeq(ctx, conn, sess.SessionID)
				if err != nil {
					return err
				}
				if _, err := insertSessionEvents(ctx, conn, sess.SessionID, sess.Revision, last, events, now); err != nil {
					return err
				}
			}
			result, err = objectiveSnapshot(ctx, conn, *row)
			if err == nil && reqID != "" {
				err = storeIdempotent(ctx, conn, reqID, op, objectiveID, reqHash, result, now)
			}
			return err
		}
		row.Revision = prevRev + 1
		if err := updateObjective(ctx, conn, *row, prevRev, now); err != nil {
			return err
		}
		sessRev := sess.Revision
		if isObjectiveOpen(prevStatus) && !isObjectiveOpen(row.Status) &&
			(sess.Status == SessionStatusActive || sess.Status == SessionStatusPaused) {
			sessRev = sess.Revision + 1
			if err := updateSession(ctx, conn, sess.SessionID, SessionStatusIdle, sessRev, sess.CurrentRunID, sess.Revision, now); err != nil {
				return err
			}
			events = append(events, pendingSessionEvent{
				Type: EventSessionIdle, Actor: ActorHarness, Summary: "session idle: objective ended",
				Data: map[string]any{"objective_id": row.ObjectiveID, "objective_status": row.Status, "previous_status": sess.Status},
			})
		}
		for i := range events {
			if events[i].Data == nil {
				events[i].Data = map[string]any{}
			}
			events[i].Data["objective_id"] = row.ObjectiveID
			events[i].Data["objective_revision"] = row.Revision
		}
		last, err := getLastSessionEventSeq(ctx, conn, sess.SessionID)
		if err != nil {
			return err
		}
		if _, err := insertSessionEvents(ctx, conn, sess.SessionID, sessRev, last, events, now); err != nil {
			return err
		}
		snap, err := objectiveSnapshot(ctx, conn, *row)
		if err != nil {
			return err
		}
		if reqID != "" {
			if err := storeIdempotent(ctx, conn, reqID, op, objectiveID, reqHash, snap, now); err != nil {
				return err
			}
		}
		result = snap
		return nil
	})
	if err != nil {
		return ObjectiveSnapshot{}, SanitizeError(err)
	}
	return result, nil
}

func validateObjectiveControl(req ObjectiveControlRequest) (string, string, int, error) {
	id := strings.TrimSpace(req.ObjectiveID)
	if id == "" || len(id) > MaxObjectiveIDLength {
		return "", "", 0, InvalidError("objective_id is required")
	}
	reqID := strings.TrimSpace(req.RequestID)
	if reqID == "" || len(reqID) > MaxRequestIDLength {
		return "", "", 0, InvalidError("request_id is required and must be within length limits")
	}
	if req.ExpectedRevision == nil || *req.ExpectedRevision < 1 {
		return "", "", 0, InvalidError("expected_revision must be >= 1")
	}
	return id, reqID, *req.ExpectedRevision, nil
}

func controlHash(op, id string, rev int) string {
	return hashCanonical(struct {
		Operation string `json:"operation"`
		ID        string `json:"objective_id"`
		Rev       int    `json:"expected_revision"`
	}{op, id, rev})
}

// ObjectivePause stops new decisions and sends for an active objective.
func (s *Service) ObjectivePause(ctx context.Context, req ObjectiveControlRequest) (ObjectiveSnapshot, error) {
	return s.objectiveControl(ctx, "objective.pause", req)
}

// ObjectiveResume makes a paused objective eligible again. It sends nothing by itself.
func (s *Service) ObjectiveResume(ctx context.Context, req ObjectiveControlRequest) (ObjectiveSnapshot, error) {
	return s.objectiveControl(ctx, "objective.resume", req)
}

// ObjectiveStop ends an open objective and returns the session to idle.
func (s *Service) ObjectiveStop(ctx context.Context, req ObjectiveControlRequest) (ObjectiveSnapshot, error) {
	return s.objectiveControl(ctx, "objective.stop", req)
}

// ObjectiveFinish is an explicit supervisor finish. It completes only when every leg has evidence.
func (s *Service) ObjectiveFinish(ctx context.Context, req ObjectiveControlRequest) (ObjectiveSnapshot, error) {
	return s.objectiveControl(ctx, "objective.finish", req)
}

func (s *Service) objectiveControl(ctx context.Context, op string, req ObjectiveControlRequest) (ObjectiveSnapshot, error) {
	id, reqID, rev, err := validateObjectiveControl(req)
	if err != nil {
		return ObjectiveSnapshot{}, err
	}
	return s.objectiveTx(ctx, op, id, reqID, controlHash(op, id, rev), &rev,
		func(conn *sql.Conn, row *objectiveRow, sess *sessionRecord, now string) ([]pendingSessionEvent, error) {
			if !isObjectiveOpen(row.Status) {
				return nil, ConflictError("objective is not open")
			}
			switch op {
			case "objective.pause":
				if row.Status != ObjectiveStatusActive {
					return nil, ConflictError("only active objectives can be paused")
				}
				row.Status = ObjectiveStatusPaused
				return []pendingSessionEvent{{Type: EventObjectivePaused, Actor: ActorSupervisor, Summary: "objective paused",
					Data: map[string]any{"origin": OriginSupervisor, "pending": pendingStatus(row.State.Pending)}}}, nil
			case "objective.resume":
				if row.Status != ObjectiveStatusPaused {
					return nil, ConflictError("only paused objectives can be resumed")
				}
				row.Status = ObjectiveStatusActive
				return []pendingSessionEvent{{Type: EventObjectiveResumed, Actor: ActorSupervisor, Summary: "objective resumed",
					Data: map[string]any{"origin": OriginSupervisor}}}, nil
			case "objective.stop":
				return stopObjective(row, OriginSupervisor, ReasonObjectiveStopped), nil
			case "objective.finish":
				return finishObjective(row, OriginSupervisor), nil
			}
			return nil, InvalidError("unknown operation")
		})
}

func pendingStatus(p *ObjectiveIntent) string {
	if p == nil {
		return ""
	}
	return p.Status
}

func stopObjective(row *objectiveRow, origin, reason string) []pendingSessionEvent {
	row.Status = ObjectiveStatusStopped
	row.State.Reason = reason
	data := map[string]any{"origin": origin, "reason": reason, "legs_reached": row.State.CurrentLeg}
	if p := row.State.Pending; p != nil && p.Status != IntentReconciled {
		// The command may or may not have reached the world. Keep it visible.
		row.State.Uncertain = true
		data["uncertain"] = true
		data["pending_intent"] = p.IntentID
		data["pending_status"] = p.Status
	}
	return []pendingSessionEvent{{Type: EventObjectiveStopped, Actor: actorForOrigin(origin), Summary: "objective stopped", Data: data}}
}

func actorForOrigin(origin string) string {
	switch origin {
	case OriginSupervisor:
		return ActorSupervisor
	case OriginModel, OriginPolicy:
		return ActorPolicy
	}
	return ActorHarness
}

func allLegsReached(st *objectiveState) bool {
	return st.CurrentLeg >= len(st.Legs)
}

func finishObjective(row *objectiveRow, origin string) []pendingSessionEvent {
	st := &row.State
	st.Finish.Requests++
	missing := []string{}
	for _, l := range st.Legs {
		if l.Evidence == nil {
			missing = append(missing, l.Label)
		}
	}
	events := []pendingSessionEvent{{Type: EventObjectiveFinishRequested, Actor: actorForOrigin(origin), Summary: "finish requested",
		Data: map[string]any{"origin": origin, "legs_reached": st.CurrentLeg, "legs_total": len(st.Legs)}}}
	if len(missing) > 0 || (st.Pending != nil && st.Pending.Status != IntentReconciled) {
		st.Finish.Rejected++
		reason := ReasonLegsIncomplete
		if len(missing) == 0 {
			reason = ReasonUnreconciledIntent
		}
		events = append(events, pendingSessionEvent{Type: EventObjectiveFinishRejected, Actor: ActorHarness, Summary: "finish rejected",
			Data: map[string]any{"origin": origin, "reason": reason, "missing_legs": missing}})
		return events
	}
	row.Status = ObjectiveStatusCompleted
	st.Reason = ReasonObjectiveFinished
	evidence := make([]map[string]any, 0, len(st.Legs))
	for _, l := range st.Legs {
		evidence = append(evidence, map[string]any{"label": l.Label, "observation_seq": l.Evidence.ObservationSeq, "room_id": l.Evidence.RoomID, "step": l.Evidence.Step})
	}
	events = append(events, pendingSessionEvent{Type: EventObjectiveCompleted, Actor: ActorHarness, Summary: "objective completed with evidence",
		Data: map[string]any{"origin": origin, "evidence": evidence, "steps": st.Used.Steps, "commands": st.Used.Commands}})
	return events
}

// stopOpenObjectiveForSession is called from session.stop inside its transaction.
func stopOpenObjectiveForSession(ctx context.Context, conn *sql.Conn, sessionID, now string) ([]pendingSessionEvent, error) {
	row, err := getOpenObjectiveForSession(ctx, conn, sessionID)
	if err != nil || row == nil {
		return nil, err
	}
	prev := row.Revision
	events := stopObjective(row, OriginSupervisor, ReasonSessionStopped)
	row.Revision = prev + 1
	if err := updateObjective(ctx, conn, *row, prev, now); err != nil {
		return nil, err
	}
	for i := range events {
		events[i].Data["objective_id"] = row.ObjectiveID
		events[i].Data["objective_revision"] = row.Revision
	}
	return events, nil
}

// refuseWhileObjectiveDriverLive refuses new work on a session whose most recent
// objective still has a live driver lease: a stopped objective's driver may
// still be inside Send.
func refuseWhileObjectiveDriverLive(ctx context.Context, conn *sql.Conn, sessionID string) error {
	prevID, err := latestObjectiveIDForSession(ctx, conn, sessionID)
	if err != nil || prevID == "" {
		return err
	}
	prev, err := getObjective(ctx, conn, prevID)
	if err != nil {
		return err
	}
	if prev != nil && leaseHeldByOther(prev.State.Lease, "", time.Now().UTC()) {
		return ConflictError("previous objective driver is still active")
	}
	return nil
}

// NextRunnableObjective returns the oldest active objective whose session is active.
func (s *Service) NextRunnableObjective(ctx context.Context) (string, bool, error) {
	store, err := s.ensureStore(ctx)
	if err != nil {
		return "", false, err
	}
	var id string
	err = store.withReadTx(ctx, func(conn *sql.Conn) error {
		rows, qerr := conn.QueryContext(ctx,
			`SELECT o.objective_id FROM objectives o JOIN sessions s ON s.session_id = o.session_id
			 WHERE o.status = 'active' AND s.status = 'active' ORDER BY o.id ASC LIMIT 100`)
		if qerr != nil {
			return qerr
		}
		var ids []string
		for rows.Next() {
			var oid string
			if err := rows.Scan(&oid); err != nil {
				_ = rows.Close()
				return err
			}
			ids = append(ids, oid)
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		// Skip objectives another live driver is stepping, so one busy or
		// crashed driver cannot starve other sessions.
		now := time.Now().UTC()
		for _, oid := range ids {
			row, err := getObjective(ctx, conn, oid)
			if err != nil {
				return err
			}
			if row != nil && !leaseHeldByOther(row.State.Lease, "", now) {
				id = oid
				return nil
			}
		}
		return nil
	})
	if err != nil {
		return "", false, SanitizeError(err)
	}
	return id, id != "", nil
}

// labelNamesRoomID reports whether label names a target room id of any leg:
// as a whole word (case-insensitive, any non-alphanumeric separator), or as a
// substring when the id itself contains separators. Labels reach the policy;
// room ids must not.
func labelNamesRoomID(label string, legs []ObjectiveLegSpec) bool {
	split := func(v string) []string {
		return strings.FieldsFunc(strings.ToLower(v), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	}
	words := split(label)
	lower := strings.ToLower(label)
	for _, l := range legs {
		id := split(l.Target.RoomID)
		switch {
		case len(id) == 1 && slices.Contains(words, id[0]):
			return true
		case len(id) != 1 && strings.Contains(lower, strings.ToLower(l.Target.RoomID)):
			return true
		}
	}
	return false
}
