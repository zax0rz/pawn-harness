package harness_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/harness"
)

func intPtr(v int) *int       { return &v }
func int64Ptr(v int64) *int64 { return &v }

func newTestService(t *testing.T) (*harness.Service, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	svc := harness.NewService(dbPath)
	t.Cleanup(func() { _ = svc.Close() })
	return svc, dbPath
}

func assertErrorCode(t *testing.T, err error, wantCode harness.ErrorCode, wantExit int) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error %q, got nil", wantCode)
	}
	var he *harness.Error
	if !errors.As(err, &he) {
		t.Fatalf("expected *harness.Error, got %T: %v", err, err)
	}
	if he.Code != wantCode {
		t.Fatalf("error code = %q, want %q (msg: %s)", he.Code, wantCode, he.Message)
	}
	if gotExit := harness.ExitCode(err); gotExit != wantExit {
		t.Fatalf("exit code = %d, want %d", gotExit, wantExit)
	}
}

func TestCapabilitiesDiscoveryAndNoFalseClaims(t *testing.T) {
	t.Setenv(harness.EnvGeminiKey, "")
	svc, _ := newTestService(t)
	caps, err := svc.Capabilities(context.Background(), harness.CapabilitiesRequest{})
	if err != nil {
		t.Fatalf("Capabilities error: %v", err)
	}
	if caps.SchemaVersion != 1 {
		t.Fatalf("schema_version = %d, want 1", caps.SchemaVersion)
	}
	if caps.Fixture != harness.FixtureName {
		t.Fatalf("fixture = %q, want %q", caps.Fixture, harness.FixtureName)
	}
	if !caps.OfflineOnly || !caps.Deterministic {
		t.Fatalf("expected offline_only=true and deterministic=true, got %+v", caps)
	}
	wantOps := []string{
		"capabilities", "assign", "observe", "intervene", "review", "events",
		"session.start", "session.list", "session.attach", "session.events",
		"session.pause", "session.resume", "session.stop", "session.shop",
		"objective.start", "objective.attach", "objective.pause",
		"objective.resume", "objective.stop", "objective.finish",
	}
	if !reflect.DeepEqual(caps.Operations, wantOps) {
		t.Fatalf("operations = %v, want %v", caps.Operations, wantOps)
	}
	if caps.Sessions.Version != harness.SessionVersion {
		t.Fatalf("sessions.version = %q, want %q", caps.Sessions.Version, harness.SessionVersion)
	}
	if caps.Limits.DefaultMaxDecisions != 3 {
		t.Fatalf("default_max_decisions = %d, want 3", caps.Limits.DefaultMaxDecisions)
	}
	raw, _ := json.Marshal(caps)
	lower := strings.ToLower(string(raw))
	for _, forbidden := range []string{"live", "wake", "learning"} {
		if strings.Contains(lower, forbidden) {
			t.Fatalf("capabilities JSON must not contain %q claim: %s", forbidden, raw)
		}
	}
}

func TestPolicyAndGuardAreDistinct(t *testing.T) {
	var policy harness.Policy
	var guard harness.Guard

	// Unknown gold: Policy still proposes buy_bread, Guard withholds it.
	unknownState := harness.NewInitialShopState()
	dec := policy.Decide(harness.ObjectiveBuyBread, unknownState)
	if dec.Action != harness.ActionBuyBread {
		t.Fatalf("policy action = %q, want %q", dec.Action, harness.ActionBuyBread)
	}
	v := guard.Evaluate(dec, unknownState)
	if v.Allowed || v.Reason != harness.ReasonUnknownGold {
		t.Fatalf("guard verdict = %+v, want withheld/unknown_gold", v)
	}

	// Zero gold: Policy proposes buy_bread, Guard withholds for insufficient_gold.
	zero := 0
	zeroState := harness.ShopState{GoldKnown: true, Gold: &zero, Bread: 0, BreadPrice: 2}
	dec = policy.Decide(harness.ObjectiveBuyBread, zeroState)
	if dec.Action != harness.ActionBuyBread {
		t.Fatalf("policy action = %q, want %q", dec.Action, harness.ActionBuyBread)
	}
	v = guard.Evaluate(dec, zeroState)
	if v.Allowed || v.Reason != harness.ReasonInsufficientGold {
		t.Fatalf("guard verdict = %+v, want withheld/insufficient_gold", v)
	}

	// Already has bread: Guard prevents duplicate buys even if given a buy_bread decision.
	five := 5
	hasBread := harness.ShopState{GoldKnown: true, Gold: &five, Bread: 1, BreadPrice: 2}
	v = guard.Evaluate(harness.Decision{Action: harness.ActionBuyBread, Command: harness.CommandShopBuy, Item: "bread", Quantity: 1, Cost: 2}, hasBread)
	if v.Allowed || v.Reason != harness.ReasonDuplicateBuyPrevented {
		t.Fatalf("guard duplicate buy verdict = %+v, want withheld/duplicate_buy_prevented", v)
	}
}

func TestAssignObserveInterveneReviewEventsLifecycle(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)

	// Assign with omitted max_decisions -> defaults to 3.
	assigned, err := svc.Assign(ctx, harness.AssignRequest{
		RequestID:   "a1",
		CharacterID: "scout",
		Objective:   "buy bread",
	})
	if err != nil {
		t.Fatalf("Assign error: %v", err)
	}
	if assigned.RunID == "" || assigned.Revision != 1 || assigned.Status != harness.StatusBlocked {
		t.Fatalf("unexpected assign state: %+v", assigned)
	}
	if assigned.Decisions != 1 || assigned.MaxDecisions != 3 || assigned.Commands != 0 {
		t.Fatalf("unexpected counters: %+v", assigned)
	}
	if assigned.Reason != harness.ReasonUnknownGold || assigned.State.GoldKnown || assigned.State.Gold != nil {
		t.Fatalf("unexpected gold/reason: %+v", assigned)
	}

	// Observe must return identical state.
	observed, err := svc.Observe(ctx, harness.ObserveRequest{RunID: assigned.RunID})
	if err != nil {
		t.Fatalf("Observe error: %v", err)
	}
	if !reflect.DeepEqual(observed, assigned) {
		t.Fatalf("observe mismatch:\ngot:  %+v\nwant: %+v", observed, assigned)
	}

	// Verify initial events include run.blocked and NO command.sent.
	ev1, err := svc.Events(ctx, harness.EventsRequest{RunID: assigned.RunID, After: int64Ptr(0)})
	if err != nil {
		t.Fatalf("Events error: %v", err)
	}
	if len(ev1.Events) != 4 || ev1.NextCursor != 4 || ev1.HasMore {
		t.Fatalf("unexpected initial events: %+v", ev1)
	}
	wantInitialTypes := []string{
		harness.EventRunAssigned,
		harness.EventDecisionMade,
		harness.EventGuardWithheld,
		harness.EventRunBlocked,
	}
	for i, want := range wantInitialTypes {
		if ev1.Events[i].Type != want {
			t.Fatalf("event[%d].Type = %q, want %q", i, ev1.Events[i].Type, want)
		}
		if ev1.Events[i].Seq != int64(i+1) {
			t.Fatalf("event[%d].Seq = %d, want %d", i, ev1.Events[i].Seq, i+1)
		}
	}

	// Intervene with gold=0 (valid! must block, not send command).
	afterZero, err := svc.Intervene(ctx, harness.InterveneRequest{
		RunID:            assigned.RunID,
		RequestID:        "a2-zero",
		ExpectedRevision: intPtr(1),
		Gold:             intPtr(0),
	})
	if err != nil {
		t.Fatalf("Intervene(gold=0) error: %v", err)
	}
	if afterZero.Revision != 2 || afterZero.Status != harness.StatusBlocked || afterZero.Decisions != 2 || afterZero.Commands != 0 {
		t.Fatalf("unexpected state after gold=0: %+v", afterZero)
	}
	if afterZero.Reason != harness.ReasonInsufficientGold || !afterZero.State.GoldKnown || afterZero.State.Gold == nil || *afterZero.State.Gold != 0 {
		t.Fatalf("unexpected shop state after gold=0: %+v", afterZero)
	}

	// Intervene with gold=5 -> affordable, buys 1 bread costing 2, succeeds!
	succeeded, err := svc.Intervene(ctx, harness.InterveneRequest{
		RunID:            assigned.RunID,
		RequestID:        "a3-five",
		ExpectedRevision: intPtr(2),
		Gold:             intPtr(5),
	})
	if err != nil {
		t.Fatalf("Intervene(gold=5) error: %v", err)
	}
	if succeeded.Revision != 3 || succeeded.Status != harness.StatusSucceeded || succeeded.Decisions != 3 || succeeded.Commands != 1 {
		t.Fatalf("unexpected succeeded state: %+v", succeeded)
	}
	if succeeded.Reason != harness.ReasonObjectiveCompleted || succeeded.State.Bread != 1 || succeeded.State.Gold == nil || *succeeded.State.Gold != 3 {
		t.Fatalf("unexpected succeeded shop state: %+v", succeeded)
	}

	// Observe after success matches succeeded state identically.
	obsFinal, err := svc.Observe(ctx, harness.ObserveRequest{RunID: assigned.RunID})
	if err != nil {
		t.Fatalf("Observe final error: %v", err)
	}
	if !reflect.DeepEqual(obsFinal, succeeded) {
		t.Fatalf("final observe mismatch:\ngot:  %+v\nwant: %+v", obsFinal, succeeded)
	}

	// Durable cursor read from after=4 should return events 5..14 with run.completed at the end.
	ev2, err := svc.Events(ctx, harness.EventsRequest{RunID: assigned.RunID, After: int64Ptr(ev1.NextCursor)})
	if err != nil {
		t.Fatalf("Events cursor read error: %v", err)
	}
	if len(ev2.Events) == 0 || ev2.Events[len(ev2.Events)-1].Type != harness.EventRunCompleted {
		t.Fatalf("expected run.completed at end of events, got %+v", ev2.Events)
	}

	// Review returns complete ordered trace with strictly increasing sequences and distinct actors.
	rev, err := svc.Review(ctx, harness.ReviewRequest{RunID: assigned.RunID})
	if err != nil {
		t.Fatalf("Review error: %v", err)
	}
	if !reflect.DeepEqual(rev.Run, succeeded) {
		t.Fatalf("review run mismatch")
	}
	if len(rev.Events) != len(ev1.Events)+len(ev2.Events) {
		t.Fatalf("review events count = %d, want %d", len(rev.Events), len(ev1.Events)+len(ev2.Events))
	}

	seenTypes := map[string]string{}
	var prevSeq int64
	for _, ev := range rev.Events {
		if ev.Seq <= prevSeq {
			t.Fatalf("non-increasing seq %d after %d", ev.Seq, prevSeq)
		}
		prevSeq = ev.Seq
		if ev.Actor == "" {
			t.Fatalf("event seq %d missing actor", ev.Seq)
		}
		seenTypes[ev.Type] = ev.Actor
	}
	for eventType, wantActor := range map[string]string{
		harness.EventRunAssigned:        harness.ActorSupervisor,
		harness.EventSupervisorObserved: harness.ActorSupervisor,
		harness.EventDecisionMade:       harness.ActorPolicy,
		harness.EventGuardWithheld:      harness.ActorGuard,
		harness.EventGuardAllowed:       harness.ActorGuard,
		harness.EventCommandSent:        harness.ActorHarness,
		harness.EventOutcomeRecorded:    harness.ActorFixture,
		harness.EventRunBlocked:         harness.ActorHarness,
		harness.EventRunCompleted:       harness.ActorHarness,
	} {
		if got := seenTypes[eventType]; got != wantActor {
			t.Fatalf("event %q actor = %q, want %q", eventType, got, wantActor)
		}
	}

	// Pagination with limit works cleanly.
	page1, err := svc.Events(ctx, harness.EventsRequest{RunID: assigned.RunID, After: int64Ptr(0), Limit: intPtr(3)})
	if err != nil {
		t.Fatalf("Events page1 error: %v", err)
	}
	if len(page1.Events) != 3 || !page1.HasMore || page1.NextCursor != 3 {
		t.Fatalf("unexpected page1: %+v", page1)
	}
}

func TestZeroMissingNegativeAndLimitsNoChargeOnRejection(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)

	// Unsupported objective -> denied (exit 3).
	_, err := svc.Assign(ctx, harness.AssignRequest{
		RequestID:   "bad-obj",
		CharacterID: "scout",
		Objective:   "steal crown",
	})
	assertErrorCode(t, err, harness.CodeDenied, 3)

	// Invalid budgets -> invalid (exit 2).
	for _, badBudget := range []int{-5, 0, 11} {
		_, err := svc.Assign(ctx, harness.AssignRequest{
			RequestID:    "bad-budget",
			CharacterID:  "scout",
			Objective:    "buy bread",
			MaxDecisions: intPtr(badBudget),
		})
		assertErrorCode(t, err, harness.CodeInvalid, 2)
	}

	// Create a valid run with max_decisions=2.
	run, err := svc.Assign(ctx, harness.AssignRequest{
		RequestID:    "r-lim",
		CharacterID:  "scout",
		Objective:    "buy bread",
		MaxDecisions: intPtr(2),
	})
	if err != nil {
		t.Fatalf("Assign error: %v", err)
	}

	// Missing gold -> invalid (exit 2), no charge!
	_, err = svc.Intervene(ctx, harness.InterveneRequest{
		RunID:            run.RunID,
		RequestID:        "miss-gold",
		ExpectedRevision: intPtr(1),
		Gold:             nil,
	})
	assertErrorCode(t, err, harness.CodeInvalid, 2)

	// Negative gold -> invalid (exit 2), no charge!
	_, err = svc.Intervene(ctx, harness.InterveneRequest{
		RunID:            run.RunID,
		RequestID:        "neg-gold",
		ExpectedRevision: intPtr(1),
		Gold:             intPtr(-1),
	})
	assertErrorCode(t, err, harness.CodeInvalid, 2)

	// Negative / zero / missing expected_revision -> invalid (exit 2), no charge!
	for _, rev := range []*int{nil, intPtr(0), intPtr(-2)} {
		_, err = svc.Intervene(ctx, harness.InterveneRequest{
			RunID:            run.RunID,
			RequestID:        "bad-rev",
			ExpectedRevision: rev,
			Gold:             intPtr(5),
		})
		assertErrorCode(t, err, harness.CodeInvalid, 2)
	}

	// Stale expected_revision -> conflict (exit 4), no charge!
	_, err = svc.Intervene(ctx, harness.InterveneRequest{
		RunID:            run.RunID,
		RequestID:        "stale-rev",
		ExpectedRevision: intPtr(9),
		Gold:             intPtr(5),
	})
	assertErrorCode(t, err, harness.CodeConflict, 4)

	// Negative after cursor -> invalid (exit 2).
	_, err = svc.Events(ctx, harness.EventsRequest{RunID: run.RunID, After: int64Ptr(-1)})
	assertErrorCode(t, err, harness.CodeInvalid, 2)

	// Verify ZERO charge occurred on all rejected operations.
	obs, err := svc.Observe(ctx, harness.ObserveRequest{RunID: run.RunID})
	if err != nil {
		t.Fatalf("Observe error: %v", err)
	}
	if !reflect.DeepEqual(obs, run) {
		t.Fatalf("rejected operations mutated run state:\ngot:  %+v\nwant: %+v", obs, run)
	}
	rev, err := svc.Review(ctx, harness.ReviewRequest{RunID: run.RunID})
	if err != nil {
		t.Fatalf("Review error: %v", err)
	}
	if len(rev.Events) != 4 {
		t.Fatalf("rejected operations emitted events: count=%d, want 4", len(rev.Events))
	}

	// Now exhaust budget: decision 2 of 2 with gold=1 -> exhausted!
	exhausted, err := svc.Intervene(ctx, harness.InterveneRequest{
		RunID:            run.RunID,
		RequestID:        "exhaust-2",
		ExpectedRevision: intPtr(1),
		Gold:             intPtr(1),
	})
	if err != nil {
		t.Fatalf("Intervene(gold=1) error: %v", err)
	}
	if exhausted.Status != harness.StatusExhausted || exhausted.Decisions != 2 || exhausted.Commands != 0 {
		t.Fatalf("expected exhausted at 2/2 decisions, got %+v", exhausted)
	}

	// Further intervene on exhausted run MUST reject with conflict (no budget overrun!).
	_, err = svc.Intervene(ctx, harness.InterveneRequest{
		RunID:            run.RunID,
		RequestID:        "overrun-attempt",
		ExpectedRevision: intPtr(2),
		Gold:             intPtr(10),
	})
	assertErrorCode(t, err, harness.CodeConflict, 4)

	// Verify max_decisions=1 also prevents budget overrun immediately.
	oneBudget, err := svc.Assign(ctx, harness.AssignRequest{
		RequestID:    "budget-1",
		CharacterID:  "scout",
		Objective:    "buy bread",
		MaxDecisions: intPtr(1),
	})
	if err != nil {
		t.Fatalf("Assign(max_decisions=1) error: %v", err)
	}
	if oneBudget.Status != harness.StatusExhausted || oneBudget.Decisions != 1 || oneBudget.Commands != 0 {
		t.Fatalf("expected exhausted at 1/1, got %+v", oneBudget)
	}
	_, err = svc.Intervene(ctx, harness.InterveneRequest{
		RunID:            oneBudget.RunID,
		RequestID:        "budget-1-intervene",
		ExpectedRevision: intPtr(1),
		Gold:             intPtr(5),
	})
	assertErrorCode(t, err, harness.CodeConflict, 4)
}

func TestPersistenceAndIdempotencyRetryAfterAdvancement(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "persist.db")

	svc1 := harness.NewService(dbPath)
	assigned, err := svc1.Assign(ctx, harness.AssignRequest{
		RequestID:    "a1",
		CharacterID:  "scout",
		Objective:    "buy bread",
		MaxDecisions: intPtr(3),
	})
	if err != nil {
		t.Fatalf("Assign error: %v", err)
	}
	intervenedZero, err := svc1.Intervene(ctx, harness.InterveneRequest{
		RunID:            assigned.RunID,
		RequestID:        "a2",
		ExpectedRevision: intPtr(1),
		Gold:             intPtr(0),
	})
	if err != nil {
		t.Fatalf("Intervene(a2) error: %v", err)
	}
	succeeded, err := svc1.Intervene(ctx, harness.InterveneRequest{
		RunID:            assigned.RunID,
		RequestID:        "a3",
		ExpectedRevision: intPtr(2),
		Gold:             intPtr(2), // exact cost of bread!
	})
	if err != nil {
		t.Fatalf("Intervene(a3) error: %v", err)
	}
	if succeeded.Status != harness.StatusSucceeded || succeeded.State.Bread != 1 || *succeeded.State.Gold != 0 {
		t.Fatalf("expected exact-cost purchase success with 0 gold left, got %+v", succeeded)
	}
	if err := svc1.Close(); err != nil {
		t.Fatalf("Close error: %v", err)
	}

	// Reopen a brand new Service instance against the persisted DB.
	svc2 := harness.NewService(dbPath)
	defer func() { _ = svc2.Close() }()

	// Exact retry of assign a1 AFTER run completed returns ORIGINAL assign snapshot!
	retryA1, err := svc2.Assign(ctx, harness.AssignRequest{
		RequestID:    "a1",
		CharacterID:  "scout",
		Objective:    "buy bread",
		MaxDecisions: intPtr(3),
	})
	if err != nil {
		t.Fatalf("Assign retry error: %v", err)
	}
	if !reflect.DeepEqual(retryA1, assigned) {
		t.Fatalf("assign exact retry mismatch:\ngot:  %+v\nwant: %+v", retryA1, assigned)
	}

	// Exact retry of intervene a2 AFTER run succeeded returns ORIGINAL a2 snapshot (rev 2, blocked)!
	retryA2, err := svc2.Intervene(ctx, harness.InterveneRequest{
		RunID:            assigned.RunID,
		RequestID:        "a2",
		ExpectedRevision: intPtr(1),
		Gold:             intPtr(0),
	})
	if err != nil {
		t.Fatalf("Intervene a2 retry error: %v", err)
	}
	if !reflect.DeepEqual(retryA2, intervenedZero) {
		t.Fatalf("intervene a2 retry mismatch:\ngot:  %+v\nwant: %+v", retryA2, intervenedZero)
	}

	// Exact retry of intervene a3 returns succeeded snapshot.
	retryA3, err := svc2.Intervene(ctx, harness.InterveneRequest{
		RunID:            assigned.RunID,
		RequestID:        "a3",
		ExpectedRevision: intPtr(2),
		Gold:             intPtr(2),
	})
	if err != nil {
		t.Fatalf("Intervene a3 retry error: %v", err)
	}
	if !reflect.DeepEqual(retryA3, succeeded) {
		t.Fatalf("intervene a3 retry mismatch")
	}

	// Conflicting reuse of a1 (different character_id) -> conflict!
	_, err = svc2.Assign(ctx, harness.AssignRequest{
		RequestID:    "a1",
		CharacterID:  "knight",
		Objective:    "buy bread",
		MaxDecisions: intPtr(3),
	})
	assertErrorCode(t, err, harness.CodeConflict, 4)

	// Conflicting reuse of a2 (different gold) -> conflict!
	_, err = svc2.Intervene(ctx, harness.InterveneRequest{
		RunID:            assigned.RunID,
		RequestID:        "a2",
		ExpectedRevision: intPtr(1),
		Gold:             intPtr(5),
	})
	assertErrorCode(t, err, harness.CodeConflict, 4)

	// Cross-operation reuse of a1 on intervene -> conflict!
	_, err = svc2.Intervene(ctx, harness.InterveneRequest{
		RunID:            assigned.RunID,
		RequestID:        "a1",
		ExpectedRevision: intPtr(3),
		Gold:             intPtr(5),
	})
	assertErrorCode(t, err, harness.CodeConflict, 4)

	// New request on completed run -> conflict (no duplicate buy)!
	_, err = svc2.Intervene(ctx, harness.InterveneRequest{
		RunID:            assigned.RunID,
		RequestID:        "a4-dup",
		ExpectedRevision: intPtr(3),
		Gold:             intPtr(10),
	})
	assertErrorCode(t, err, harness.CodeConflict, 4)
}

func TestDefaultDBPathAndSanitizedStorageErrors(t *testing.T) {
	// DefaultDBPath uses PAWN_DB when set.
	custom := filepath.Join(t.TempDir(), "custom.db")
	t.Setenv("PAWN_DB", custom)
	got, err := harness.DefaultDBPath()
	if err != nil || got != custom {
		t.Fatalf("DefaultDBPath with PAWN_DB = (%q, %v), want %q", got, err, custom)
	}

	// DefaultDBPath uses user config dir and not repo when PAWN_DB unset.
	t.Setenv("PAWN_DB", "")
	cfgBase := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgBase)
	gotDefault, err := harness.DefaultDBPath()
	if err != nil {
		t.Fatalf("DefaultDBPath unset error: %v", err)
	}
	if !strings.HasPrefix(gotDefault, cfgBase) {
		t.Fatalf("expected DefaultDBPath under user config %q, got %q", cfgBase, gotDefault)
	}
	cwd, _ := os.Getwd()
	if strings.HasPrefix(gotDefault, cwd) {
		t.Fatalf("DefaultDBPath must not be inside repo %q, got %q", cwd, gotDefault)
	}

	// Directory path as DB must return unavailable without exposing path or SQL internals.
	dirPath := t.TempDir()
	badSvc := harness.NewService(dirPath)
	defer func() { _ = badSvc.Close() }()
	_, err = badSvc.Assign(context.Background(), harness.AssignRequest{
		RequestID:   "x1",
		CharacterID: "scout",
		Objective:   "buy bread",
	})
	assertErrorCode(t, err, harness.CodeUnavailable, 5)
	errJSON := string(harness.MarshalErrorJSON(err))
	for _, leak := range []string{dirPath, "sqlite", "SQL", "is a directory"} {
		if strings.Contains(errJSON, leak) {
			t.Fatalf("error JSON leaked internal detail %q: %s", leak, errJSON)
		}
	}
}

func TestConcurrentGoroutinesNoDuplicateBuys(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)

	// 16 goroutines racing the same assign request_id must all receive the identical run_id.
	const workers = 16
	var wg sync.WaitGroup
	runIDs := make([]string, workers)
	errs := make([]error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			res, err := svc.Assign(ctx, harness.AssignRequest{
				RequestID:   "race-assign",
				CharacterID: "scout",
				Objective:   "buy bread",
			})
			runIDs[idx] = res.RunID
			errs[idx] = err
		}(i)
	}
	wg.Wait()

	var sharedRunID string
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d assign error: %v", i, errs[i])
		}
		if i == 0 {
			sharedRunID = runIDs[i]
		} else if runIDs[i] != sharedRunID {
			t.Fatalf("worker %d got run_id %q, want %q", i, runIDs[i], sharedRunID)
		}
	}

	// 16 goroutines racing distinct intervene requests on the same run at revision 1:
	// exactly ONE must succeed (1 bread bought), and 15 must fail with conflict.
	var succeededCount, conflictCount int
	var mu sync.Mutex
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			res, err := svc.Intervene(ctx, harness.InterveneRequest{
				RunID:            sharedRunID,
				RequestID:        "race-int-" + string(rune('a'+idx)),
				ExpectedRevision: intPtr(1),
				Gold:             intPtr(5),
			})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				if res.Status != harness.StatusSucceeded || res.Commands != 1 || res.State.Bread != 1 {
					t.Errorf("unexpected winner state: %+v", res)
				}
				succeededCount++
			} else {
				var he *harness.Error
				if !errors.As(err, &he) || he.Code != harness.CodeConflict {
					t.Errorf("worker %d expected conflict, got %v", idx, err)
				}
				conflictCount++
			}
		}(i)
	}
	wg.Wait()

	if succeededCount != 1 || conflictCount != workers-1 {
		t.Fatalf("succeeded=%d conflict=%d, want 1 and %d", succeededCount, conflictCount, workers-1)
	}

	final, err := svc.Observe(ctx, harness.ObserveRequest{RunID: sharedRunID})
	if err != nil {
		t.Fatalf("final Observe error: %v", err)
	}
	if final.Commands != 1 || final.State.Bread != 1 || *final.State.Gold != 3 {
		t.Fatalf("final state violated no-duplicate-buy invariant: %+v", final)
	}
}

func TestMultiProcessConcurrencySafety(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "multiproc.db")

	// Seed a run first.
	svc := harness.NewService(dbPath)
	run, err := svc.Assign(ctx, harness.AssignRequest{
		RequestID:   "mp-seed",
		CharacterID: "scout",
		Objective:   "buy bread",
	})
	if err != nil {
		t.Fatalf("seed Assign error: %v", err)
	}
	_ = svc.Close()

	// Spawn 8 concurrent OS processes racing distinct intervene requests on the same run
	// plus an idempotent assign retry on the same DB file.
	const procs = 8
	type procOutcome struct {
		code int
		out  string
	}
	outcomes := make([]procOutcome, procs)
	var wg sync.WaitGroup
	for i := 0; i < procs; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			cmd := exec.Command(os.Args[0], "-test.run=^TestMultiProcessWorkerHelper$")
			cmd.Env = append(os.Environ(),
				"PAWN_MP_HELPER=1",
				"PAWN_DB="+dbPath,
				"PAWN_MP_RUN_ID="+run.RunID,
				"PAWN_MP_REQ_ID=mp-int-"+string(rune('0'+idx)),
			)
			out, err := cmd.CombinedOutput()
			exitCode := 0
			if err != nil {
				var ee *exec.ExitError
				if errors.As(err, &ee) {
					exitCode = ee.ExitCode()
				} else {
					exitCode = -1
				}
			}
			outcomes[idx] = procOutcome{code: exitCode, out: string(out)}
		}(i)
	}
	wg.Wait()

	okCount := 0
	conflictCount := 0
	for i, o := range outcomes {
		switch o.code {
		case 0:
			okCount++
		case 4:
			conflictCount++
		default:
			t.Fatalf("proc %d unexpected exit %d: %s", i, o.code, o.out)
		}
	}
	if okCount != 1 || conflictCount != procs-1 {
		t.Fatalf("multi-process ok=%d conflict=%d, want 1 and %d", okCount, conflictCount, procs-1)
	}

	// Verify final DB integrity and strictly increasing event sequences.
	verifySvc := harness.NewService(dbPath)
	defer func() { _ = verifySvc.Close() }()
	rev, err := verifySvc.Review(ctx, harness.ReviewRequest{RunID: run.RunID})
	if err != nil {
		t.Fatalf("Review error: %v", err)
	}
	if rev.Run.Status != harness.StatusSucceeded || rev.Run.Commands != 1 || rev.Run.State.Bread != 1 {
		t.Fatalf("unexpected final run state: %+v", rev.Run)
	}
	for i, ev := range rev.Events {
		if ev.Seq != int64(i+1) {
			t.Fatalf("event[%d].Seq = %d, want %d", i, ev.Seq, i+1)
		}
	}
}

func TestMultiProcessWorkerHelper(t *testing.T) {
	if os.Getenv("PAWN_MP_HELPER") != "1" {
		return
	}
	ctx := context.Background()
	svc := harness.NewService(os.Getenv("PAWN_DB"))
	defer func() { _ = svc.Close() }()

	// First exercise concurrent idempotent retry of seed assign.
	if _, err := svc.Assign(ctx, harness.AssignRequest{
		RequestID:   "mp-seed",
		CharacterID: "scout",
		Objective:   "buy bread",
	}); err != nil {
		os.Exit(harness.ExitCode(err))
	}

	// Then race intervene on the shared run.
	_, err := svc.Intervene(ctx, harness.InterveneRequest{
		RunID:            os.Getenv("PAWN_MP_RUN_ID"),
		RequestID:        os.Getenv("PAWN_MP_REQ_ID"),
		ExpectedRevision: intPtr(1),
		Gold:             intPtr(5),
	})
	if err != nil {
		os.Exit(harness.ExitCode(err))
	}
	os.Exit(0)
}
