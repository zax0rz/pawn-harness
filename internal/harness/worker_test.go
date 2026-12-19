package harness

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func bgIntPtr(v int) *int       { return &v }
func bgInt64Ptr(v int64) *int64 { return &v }

func newWorkerTestService(t *testing.T) (*Service, string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "worker.db")
	svc := NewService(dbPath)
	t.Cleanup(func() { _ = svc.Close() })
	return svc, dbPath
}

func assertWorkerErrCode(t *testing.T, err error, want ErrorCode, wantExit int) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error %q, got nil", want)
	}
	var he *Error
	if !errors.As(err, &he) {
		t.Fatalf("expected *Error, got %T: %v", err, err)
	}
	if he.Code != want {
		t.Fatalf("error code = %q, want %q (%s)", he.Code, want, he.Message)
	}
	if got := ExitCode(err); got != wantExit {
		t.Fatalf("exit code = %d, want %d", got, wantExit)
	}
}

func countSessionEventsByType(evs []SessionEvent, typ string) int {
	n := 0
	for _, ev := range evs {
		if ev.Type == typ {
			n++
		}
	}
	return n
}

func countRunEventsByType(evs []TraceEvent, typ string) int {
	n := 0
	for _, ev := range evs {
		if ev.Type == typ {
			n++
		}
	}
	return n
}

func TestBackgroundCapabilitiesAndValidation(t *testing.T) {
	ctx := context.Background()
	svc, _ := newWorkerTestService(t)

	caps, err := svc.Capabilities(ctx, CapabilitiesRequest{})
	if err != nil {
		t.Fatalf("Capabilities: %v", err)
	}
	if caps.Background.Version != BackgroundVersion {
		t.Fatalf("background.version = %q, want %q", caps.Background.Version, BackgroundVersion)
	}
	if caps.Background.Profile != FixtureName || !caps.Background.OptInOnly || !caps.Background.SessionBound {
		t.Fatalf("unexpected background capabilities: %+v", caps.Background)
	}
	if !reflect.DeepEqual(caps.Background.AllowedPolicies, []string{PolicyFixture}) {
		t.Fatalf("background.allowed_policies = %v", caps.Background.AllowedPolicies)
	}
	if caps.Background.MinFixtureGold != 0 || caps.Background.MaxFixtureGold != 1000000 {
		t.Fatalf("unexpected gold bounds: %+v", caps.Background)
	}

	raw, _ := json.Marshal(caps)
	lower := strings.ToLower(string(raw))
	for _, forbidden := range []string{"live", "wake", "learning"} {
		if strings.Contains(lower, forbidden) {
			t.Fatalf("capabilities JSON must not contain %q: %s", forbidden, raw)
		}
	}

	sess, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "bv-start", CharacterID: "scout"})
	if err != nil {
		t.Fatalf("SessionStart: %v", err)
	}

	// Reject missing fixture_gold.
	_, err = svc.Assign(ctx, AssignRequest{
		RequestID:               "bv-missing-gold",
		CharacterID:             "scout",
		Objective:               ObjectiveBuyBread,
		SessionID:               sess.SessionID,
		ExpectedSessionRevision: bgIntPtr(1),
		Background:              &BackgroundConfig{},
	})
	assertWorkerErrCode(t, err, CodeInvalid, 2)

	// Reject negative fixture_gold.
	_, err = svc.Assign(ctx, AssignRequest{
		RequestID:               "bv-neg-gold",
		CharacterID:             "scout",
		Objective:               ObjectiveBuyBread,
		SessionID:               sess.SessionID,
		ExpectedSessionRevision: bgIntPtr(1),
		Background:              &BackgroundConfig{FixtureGold: bgIntPtr(-1)},
	})
	assertWorkerErrCode(t, err, CodeInvalid, 2)

	// Reject fixture_gold > 1000000.
	_, err = svc.Assign(ctx, AssignRequest{
		RequestID:               "bv-over-gold",
		CharacterID:             "scout",
		Objective:               ObjectiveBuyBread,
		SessionID:               sess.SessionID,
		ExpectedSessionRevision: bgIntPtr(1),
		Background:              &BackgroundConfig{FixtureGold: bgIntPtr(1000001)},
	})
	assertWorkerErrCode(t, err, CodeInvalid, 2)

	// Reject standalone use (no session_id).
	_, err = svc.Assign(ctx, AssignRequest{
		RequestID:   "bv-standalone",
		CharacterID: "scout",
		Objective:   ObjectiveBuyBread,
		Background:  &BackgroundConfig{FixtureGold: bgIntPtr(5)},
	})
	assertWorkerErrCode(t, err, CodeInvalid, 2)

	// Reject external/model policy (both session-bound and standalone).
	t.Setenv(EnvModelURL, "http://127.0.0.1:8080/v1/chat/completions")
	t.Setenv(EnvModelID, "test-model")
	_, err = svc.Assign(ctx, AssignRequest{
		RequestID:               "bv-model-sess",
		CharacterID:             "scout",
		Objective:               ObjectiveBuyBread,
		Policy:                  PolicyModel,
		SessionID:               sess.SessionID,
		ExpectedSessionRevision: bgIntPtr(1),
		Background:              &BackgroundConfig{FixtureGold: bgIntPtr(5)},
	})
	assertWorkerErrCode(t, err, CodeDenied, 3)

	_, err = svc.Assign(ctx, AssignRequest{
		RequestID:   "bv-model-standalone",
		CharacterID: "scout",
		Objective:   ObjectiveBuyBread,
		Policy:      PolicyModel,
		Background:  &BackgroundConfig{FixtureGold: bgIntPtr(5)},
	})
	assertWorkerErrCode(t, err, CodeDenied, 3)

	// Session must remain untouched after all rejected requests.
	att, err := svc.SessionAttach(ctx, SessionAttachRequest{SessionID: sess.SessionID})
	if err != nil || !reflect.DeepEqual(att, sess) {
		t.Fatalf("session mutated after invalid requests: err=%v got=%+v want=%+v", err, att, sess)
	}

	// Upper bound 1000000 is valid!
	runMax, err := svc.Assign(ctx, AssignRequest{
		RequestID:               "bv-max-gold",
		CharacterID:             "scout",
		Objective:               ObjectiveBuyBread,
		SessionID:               sess.SessionID,
		ExpectedSessionRevision: bgIntPtr(1),
		Background:              &BackgroundConfig{FixtureGold: bgIntPtr(1000000)},
	})
	if err != nil {
		t.Fatalf("Assign(fixture_gold=1000000): %v", err)
	}
	if runMax.Status != StatusBlocked || runMax.Reason != ReasonUnknownGold || runMax.Commands != 0 || runMax.Decisions != 1 {
		t.Fatalf("assign must return normal blocked run without running inline: %+v", runMax)
	}
	stats, err := svc.DrainBackground(ctx)
	if err != nil || stats.Consumed != 1 || stats.Suppressed != 0 {
		t.Fatalf("DrainBackground(1000000): stats=%+v err=%v", stats, err)
	}
	obs, err := svc.Observe(ctx, ObserveRequest{RunID: runMax.RunID})
	if err != nil || obs.Status != StatusSucceeded || obs.Commands != 1 || *obs.State.Gold != 999998 {
		t.Fatalf("unexpected run after 1000000 consumption: err=%v obs=%+v", err, obs)
	}
}

func TestBackgroundWorkerConsumptionAttributionIdempotencyAndNormalUntouched(t *testing.T) {
	ctx := context.Background()
	svc, _ := newWorkerTestService(t)

	// Start two sessions: one opted-in to background, one normal S1 session.
	sBG, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "w-s1", CharacterID: "scout"})
	if err != nil {
		t.Fatalf("SessionStart(scout): %v", err)
	}
	sNormal, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "w-s2", CharacterID: "mage"})
	if err != nil {
		t.Fatalf("SessionStart(mage): %v", err)
	}

	// Normal non-opted-in assign.
	normalRun, err := svc.Assign(ctx, AssignRequest{
		RequestID:               "w-a-normal",
		CharacterID:             "mage",
		Objective:               ObjectiveBuyBread,
		SessionID:               sNormal.SessionID,
		ExpectedSessionRevision: bgIntPtr(1),
	})
	if err != nil {
		t.Fatalf("Assign(normal): %v", err)
	}

	// Opted-in assign with fixture_gold=5. Must NOT run inline!
	bgAssignReq := AssignRequest{
		RequestID:               "w-a-bg",
		CharacterID:             "scout",
		Objective:               ObjectiveBuyBread,
		SessionID:               sBG.SessionID,
		ExpectedSessionRevision: bgIntPtr(1),
		Background:              &BackgroundConfig{FixtureGold: bgIntPtr(5)},
	}
	bgRun, err := svc.Assign(ctx, bgAssignReq)
	if err != nil {
		t.Fatalf("Assign(bg): %v", err)
	}
	if bgRun.Status != StatusBlocked || bgRun.Reason != ReasonUnknownGold || bgRun.Decisions != 1 || bgRun.Commands != 0 || bgRun.Revision != 1 {
		t.Fatalf("bg assign must not execute inline: %+v", bgRun)
	}

	// Conflicting request_id reuse with changed fixture_gold or omitted background -> conflict.
	_, err = svc.Assign(ctx, AssignRequest{
		RequestID:               "w-a-bg",
		CharacterID:             "scout",
		Objective:               ObjectiveBuyBread,
		SessionID:               sBG.SessionID,
		ExpectedSessionRevision: bgIntPtr(1),
		Background:              &BackgroundConfig{FixtureGold: bgIntPtr(0)},
	})
	assertWorkerErrCode(t, err, CodeConflict, 4)

	_, err = svc.Assign(ctx, AssignRequest{
		RequestID:               "w-a-bg",
		CharacterID:             "scout",
		Objective:               ObjectiveBuyBread,
		SessionID:               sBG.SessionID,
		ExpectedSessionRevision: bgIntPtr(1),
	})
	assertWorkerErrCode(t, err, CodeConflict, 4)

	// Record idempotency_keys count before worker runs: worker must NOT insert into idempotency_keys!
	countIdem := func() int {
		t.Helper()
		var n int
		store, err := svc.ensureStore(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.withReadTx(ctx, func(conn *sql.Conn) error {
			return conn.QueryRowContext(ctx, `SELECT COUNT(1) FROM idempotency_keys`).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	idemBefore := countIdem()

	// Drain eligible observations.
	stats, err := svc.DrainBackground(ctx)
	if err != nil {
		t.Fatalf("DrainBackground: %v", err)
	}
	if stats.Consumed != 1 || stats.Suppressed != 0 {
		t.Fatalf("stats = %+v, want consumed=1 suppressed=0", stats)
	}
	if idemAfter := countIdem(); idemAfter != idemBefore {
		t.Fatalf("worker must not write to idempotency_keys: before=%d after=%d", idemBefore, idemAfter)
	}

	// Verify bg run succeeded and session returned to idle.
	attBG, err := svc.SessionAttach(ctx, SessionAttachRequest{SessionID: sBG.SessionID})
	if err != nil {
		t.Fatalf("SessionAttach(bg): %v", err)
	}
	if attBG.Status != SessionStatusIdle || attBG.RunID != bgRun.RunID || attBG.Run == nil {
		t.Fatalf("completed assignment must leave session idle: %+v", attBG)
	}
	if attBG.Run.Status != StatusSucceeded || attBG.Run.Commands != 1 || attBG.Run.Decisions != 2 || attBG.Run.State.Bread != 1 || *attBG.Run.State.Gold != 3 {
		t.Fatalf("unexpected completed bg run: %+v", attBG.Run)
	}

	// Verify attribution & events in both review and session.events.
	rev, err := svc.Review(ctx, ReviewRequest{RunID: bgRun.RunID})
	if err != nil {
		t.Fatalf("Review(bg): %v", err)
	}
	if countRunEventsByType(rev.Events, EventSupervisorObserved) != 0 {
		t.Fatalf("worker observation must not emit supervisor.observed: %+v", rev.Events)
	}
	if countRunEventsByType(rev.Events, EventWorkerObservation) != 1 {
		t.Fatalf("expected 1 worker.observation in review: %+v", rev.Events)
	}
	if countRunEventsByType(rev.Events, EventCommandSent) != 1 {
		t.Fatalf("expected 1 command.sent in review: %+v", rev.Events)
	}
	if countRunEventsByType(rev.Events, EventRunCompleted) != 1 {
		t.Fatalf("expected 1 run.completed in review: %+v", rev.Events)
	}

	sEvs, err := svc.SessionEvents(ctx, SessionEventsRequest{SessionID: sBG.SessionID, After: bgInt64Ptr(0)})
	if err != nil {
		t.Fatalf("SessionEvents(bg): %v", err)
	}
	if countSessionEventsByType(sEvs.Events, EventWorkerObservation) != 1 {
		t.Fatalf("expected exactly 1 worker.observation in session.events: %+v", sEvs.Events)
	}
	if countSessionEventsByType(sEvs.Events, EventSupervisorObserved) != 0 {
		t.Fatalf("must not attribute worker observation to supervisor: %+v", sEvs.Events)
	}
	if countSessionEventsByType(sEvs.Events, EventSessionIdle) != 1 {
		t.Fatalf("expected session.idle in session.events: %+v", sEvs.Events)
	}
	for _, ev := range sEvs.Events {
		if ev.Type == EventWorkerObservation {
			if ev.RunID != bgRun.RunID {
				t.Fatalf("worker.observation run_id = %q, want %q", ev.RunID, bgRun.RunID)
			}
			if ev.Actor != ActorWorker || ev.Data["origin"] != OriginWorker {
				t.Fatalf("worker.observation misattributed: actor=%q data=%+v", ev.Actor, ev.Data)
			}
		}
	}

	// Normal non-opted-in run must remain completely untouched!
	obsNormal, err := svc.Observe(ctx, ObserveRequest{RunID: normalRun.RunID})
	if err != nil || !reflect.DeepEqual(obsNormal, normalRun) {
		t.Fatalf("normal run was modified by worker: err=%v got=%+v want=%+v", err, obsNormal, normalRun)
	}
	attNormal, err := svc.SessionAttach(ctx, SessionAttachRequest{SessionID: sNormal.SessionID})
	if err != nil || attNormal.Status != SessionStatusActive {
		t.Fatalf("normal session status changed: err=%v got=%+v", err, attNormal)
	}

	// Idempotent retry of bg assign after worker consumed it returns original blocked RunState and does NOT re-queue!
	retryRun, err := svc.Assign(ctx, bgAssignReq)
	if err != nil || !reflect.DeepEqual(retryRun, bgRun) {
		t.Fatalf("idempotent retry mismatch: err=%v got=%+v want=%+v", err, retryRun, bgRun)
	}

	// Draining again does nothing.
	stats2, err := svc.DrainBackground(ctx)
	if err != nil || stats2.Consumed != 0 || stats2.Suppressed != 0 {
		t.Fatalf("second drain must be empty: stats=%+v err=%v", stats2, err)
	}
}

func TestBackgroundGuardSemanticsZeroShortfallAndExhaustion(t *testing.T) {
	ctx := context.Background()
	svc, _ := newWorkerTestService(t)

	// Case 1: fixture_gold=0 with max_decisions=3 -> blocked (insufficient_gold), NO automatic retry!
	s1, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "zg-s1", CharacterID: "scout"})
	if err != nil {
		t.Fatalf("SessionStart(s1): %v", err)
	}
	r1, err := svc.Assign(ctx, AssignRequest{
		RequestID:               "zg-a1",
		CharacterID:             "scout",
		Objective:               ObjectiveBuyBread,
		MaxDecisions:            bgIntPtr(3),
		SessionID:               s1.SessionID,
		ExpectedSessionRevision: bgIntPtr(1),
		Background:              &BackgroundConfig{FixtureGold: bgIntPtr(0)},
	})
	if err != nil {
		t.Fatalf("Assign(r1): %v", err)
	}

	stats, err := svc.DrainBackground(ctx)
	if err != nil || stats.Consumed != 1 {
		t.Fatalf("DrainBackground(r1): stats=%+v err=%v", stats, err)
	}
	att1, err := svc.SessionAttach(ctx, SessionAttachRequest{SessionID: s1.SessionID})
	if err != nil {
		t.Fatalf("SessionAttach(s1): %v", err)
	}
	if att1.Status != SessionStatusActive || att1.Run == nil {
		t.Fatalf("expected active session after known shortfall: %+v", att1)
	}
	if att1.Run.Status != StatusBlocked || att1.Run.Reason != ReasonInsufficientGold || att1.Run.Decisions != 2 || att1.Run.Commands != 0 || !att1.Run.State.GoldKnown || *att1.Run.State.Gold != 0 {
		t.Fatalf("unexpected run state after gold=0 worker observation: %+v", att1.Run)
	}

	// Second drain MUST NOT automatically retry on known shortfall!
	stats2, err := svc.DrainBackground(ctx)
	if err != nil || stats2.Consumed != 0 || stats2.Suppressed != 0 {
		t.Fatalf("worker must not retry on known shortfall: stats=%+v err=%v", stats2, err)
	}
	obs1Again, _ := svc.Observe(ctx, ObserveRequest{RunID: r1.RunID})
	if !reflect.DeepEqual(obs1Again, *att1.Run) {
		t.Fatalf("shortfall run changed on second drain: %+v vs %+v", obs1Again, *att1.Run)
	}

	// Supervisor can still manually intervene to finish on decision 3!
	done1, err := svc.Intervene(ctx, InterveneRequest{
		RunID:            r1.RunID,
		RequestID:        "zg-int-5",
		ExpectedRevision: bgIntPtr(2),
		Gold:             bgIntPtr(5),
	})
	if err != nil || done1.Status != StatusSucceeded || done1.Decisions != 3 || done1.Commands != 1 {
		t.Fatalf("manual intervene after worker shortfall failed: err=%v run=%+v", err, done1)
	}

	// Case 2: fixture_gold=1 with max_decisions=2 -> worker observation exhausts budget, session returns to idle!
	s2, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "zg-s2", CharacterID: "knight"})
	if err != nil {
		t.Fatalf("SessionStart(s2): %v", err)
	}
	r2, err := svc.Assign(ctx, AssignRequest{
		RequestID:               "zg-a2",
		CharacterID:             "knight",
		Objective:               ObjectiveBuyBread,
		MaxDecisions:            bgIntPtr(2),
		SessionID:               s2.SessionID,
		ExpectedSessionRevision: bgIntPtr(1),
		Background:              &BackgroundConfig{FixtureGold: bgIntPtr(1)},
	})
	if err != nil {
		t.Fatalf("Assign(r2): %v", err)
	}
	stats3, err := svc.DrainBackground(ctx)
	if err != nil || stats3.Consumed != 1 {
		t.Fatalf("DrainBackground(r2): stats=%+v err=%v", stats3, err)
	}
	att2, err := svc.SessionAttach(ctx, SessionAttachRequest{SessionID: s2.SessionID})
	if err != nil {
		t.Fatalf("SessionAttach(s2): %v", err)
	}
	if att2.Status != SessionStatusIdle || att2.Run == nil || att2.Run.RunID != r2.RunID {
		t.Fatalf("expected idle session after exhaustion: %+v", att2)
	}
	if att2.Run.Status != StatusExhausted || att2.Run.Reason != ReasonBudgetExhausted || att2.Run.Decisions != 2 || att2.Run.Commands != 0 {
		t.Fatalf("unexpected exhausted run: %+v", att2.Run)
	}

	// Case 3: max_decisions=1 with fixture_gold=5 -> exhausts on assign, worker never runs!
	s3, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "zg-s3", CharacterID: "cleric"})
	if err != nil {
		t.Fatalf("SessionStart(s3): %v", err)
	}
	r3, err := svc.Assign(ctx, AssignRequest{
		RequestID:               "zg-a3",
		CharacterID:             "cleric",
		Objective:               ObjectiveBuyBread,
		MaxDecisions:            bgIntPtr(1),
		SessionID:               s3.SessionID,
		ExpectedSessionRevision: bgIntPtr(1),
		Background:              &BackgroundConfig{FixtureGold: bgIntPtr(5)},
	})
	if err != nil {
		t.Fatalf("Assign(r3): %v", err)
	}
	if r3.Status != StatusExhausted || r3.Decisions != 1 || r3.Commands != 0 {
		t.Fatalf("expected immediate exhaustion on max_decisions=1: %+v", r3)
	}
	stats4, err := svc.DrainBackground(ctx)
	if err != nil || stats4.Consumed != 0 || stats4.Suppressed != 0 {
		t.Fatalf("worker must not touch immediately exhausted run: stats=%+v err=%v", stats4, err)
	}
}

func TestBackgroundPauseResumeStopAndManualInterventionSuppression(t *testing.T) {
	ctx := context.Background()
	svc, _ := newWorkerTestService(t)

	// 1. Pause skips pending observation; resume makes it eligible again!
	sPause, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "pr-s1", CharacterID: "scout"})
	if err != nil {
		t.Fatalf("SessionStart(sPause): %v", err)
	}
	rPause, err := svc.Assign(ctx, AssignRequest{
		RequestID:               "pr-a1",
		CharacterID:             "scout",
		Objective:               ObjectiveBuyBread,
		SessionID:               sPause.SessionID,
		ExpectedSessionRevision: bgIntPtr(1),
		Background:              &BackgroundConfig{FixtureGold: bgIntPtr(5)},
	})
	if err != nil {
		t.Fatalf("Assign(rPause): %v", err)
	}
	if _, err := svc.SessionPause(ctx, SessionControlRequest{
		SessionID:        sPause.SessionID,
		RequestID:        "pr-pause",
		ExpectedRevision: bgIntPtr(2),
	}); err != nil {
		t.Fatalf("SessionPause: %v", err)
	}

	// Worker drains with only a paused session -> skips cleanly (0 consumed, 0 suppressed).
	stats, err := svc.DrainBackground(ctx)
	if err != nil || stats.Consumed != 0 || stats.Suppressed != 0 {
		t.Fatalf("paused session must be skipped cleanly: stats=%+v err=%v", stats, err)
	}
	obsPaused, _ := svc.Observe(ctx, ObserveRequest{RunID: rPause.RunID})
	if !reflect.DeepEqual(obsPaused, rPause) {
		t.Fatalf("paused run was modified: %+v vs %+v", obsPaused, rPause)
	}

	// Resume does not run commands inline, but makes pending observation eligible for worker.
	resumed, err := svc.SessionResume(ctx, SessionControlRequest{
		SessionID:        sPause.SessionID,
		RequestID:        "pr-resume",
		ExpectedRevision: bgIntPtr(3),
	})
	if err != nil || resumed.Status != SessionStatusActive || resumed.Run.Commands != 0 {
		t.Fatalf("resume must not run inline: err=%v resumed=%+v", err, resumed)
	}
	stats, err = svc.DrainBackground(ctx)
	if err != nil || stats.Consumed != 1 || stats.Suppressed != 0 {
		t.Fatalf("expected resumed session to be consumed: stats=%+v err=%v", stats, err)
	}
	attResumed, _ := svc.SessionAttach(ctx, SessionAttachRequest{SessionID: sPause.SessionID})
	if attResumed.Status != SessionStatusIdle || attResumed.Run.Status != StatusSucceeded || attResumed.Run.Commands != 1 {
		t.Fatalf("expected succeeded run after resume+drain: %+v", attResumed)
	}

	// 2. Permanent suppression after manual intervention with gold=0!
	sManual, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "pr-s2", CharacterID: "mage"})
	if err != nil {
		t.Fatalf("SessionStart(sManual): %v", err)
	}
	rManual, err := svc.Assign(ctx, AssignRequest{
		RequestID:               "pr-a2",
		CharacterID:             "mage",
		Objective:               ObjectiveBuyBread,
		MaxDecisions:            bgIntPtr(3),
		SessionID:               sManual.SessionID,
		ExpectedSessionRevision: bgIntPtr(1),
		Background:              &BackgroundConfig{FixtureGold: bgIntPtr(5)},
	})
	if err != nil {
		t.Fatalf("Assign(rManual): %v", err)
	}
	// Human intervenes with gold=0 before worker runs -> run stays blocked rev 2, session stays active!
	afterZero, err := svc.Intervene(ctx, InterveneRequest{
		RunID:            rManual.RunID,
		RequestID:        "pr-manual-0",
		ExpectedRevision: bgIntPtr(1),
		Gold:             bgIntPtr(0),
	})
	if err != nil || afterZero.Status != StatusBlocked || afterZero.Revision != 2 || *afterZero.State.Gold != 0 {
		t.Fatalf("manual intervene(0) unexpected: err=%v run=%+v", err, afterZero)
	}
	// Worker MUST NOT consume the queued fixture_gold=5!
	stats, err = svc.DrainBackground(ctx)
	if err != nil || stats.Consumed != 0 {
		t.Fatalf("worker must not consume after manual gold=0: stats=%+v err=%v", stats, err)
	}
	obsManual, _ := svc.Observe(ctx, ObserveRequest{RunID: rManual.RunID})
	if !reflect.DeepEqual(obsManual, afterZero) {
		t.Fatalf("run mutated after manual gold=0 suppression: %+v vs %+v", obsManual, afterZero)
	}
	sManualEvs, _ := svc.SessionEvents(ctx, SessionEventsRequest{SessionID: sManual.SessionID, After: bgInt64Ptr(0)})
	if countSessionEventsByType(sManualEvs.Events, EventWorkerObservation) != 0 {
		t.Fatalf("manual gold=0 must suppress worker.observation permanently: %+v", sManualEvs.Events)
	}

	// 3. Permanent suppression after session.stop!
	sStop, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "pr-s3", CharacterID: "rogue"})
	if err != nil {
		t.Fatalf("SessionStart(sStop): %v", err)
	}
	rStop, err := svc.Assign(ctx, AssignRequest{
		RequestID:               "pr-a3",
		CharacterID:             "rogue",
		Objective:               ObjectiveBuyBread,
		SessionID:               sStop.SessionID,
		ExpectedSessionRevision: bgIntPtr(1),
		Background:              &BackgroundConfig{FixtureGold: bgIntPtr(5)},
	})
	if err != nil {
		t.Fatalf("Assign(rStop): %v", err)
	}
	if _, err := svc.SessionStop(ctx, SessionControlRequest{
		SessionID:        sStop.SessionID,
		RequestID:        "pr-stop",
		ExpectedRevision: bgIntPtr(2),
	}); err != nil {
		t.Fatalf("SessionStop: %v", err)
	}
	stats, err = svc.DrainBackground(ctx)
	if err != nil || stats.Consumed != 0 {
		t.Fatalf("worker must not consume after session.stop: stats=%+v err=%v", stats, err)
	}
	obsStop, _ := svc.Observe(ctx, ObserveRequest{RunID: rStop.RunID})
	if obsStop.Status != StatusCancelled || obsStop.Commands != 0 {
		t.Fatalf("stopped run must remain cancelled with 0 commands: %+v", obsStop)
	}

	// 4. Defensive write-tx recheck suppresses stale expected_run_revision even if row remained pending!
	store, err := svc.ensureStore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.withWriteTx(ctx, func(conn *sql.Conn) error {
		_, err := conn.ExecContext(ctx,
			`UPDATE background_observations SET status = 'pending', suppressed_reason = '' WHERE run_id = ?`,
			rManual.RunID,
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	stats, err = svc.DrainBackground(ctx)
	if err != nil || stats.Consumed != 0 || stats.Suppressed != 1 {
		t.Fatalf("defensive recheck must suppress stale revision job: stats=%+v err=%v", stats, err)
	}
	obsManual2, _ := svc.Observe(ctx, ObserveRequest{RunID: rManual.RunID})
	if !reflect.DeepEqual(obsManual2, afterZero) {
		t.Fatalf("defensive suppression must not mutate run: %+v vs %+v", obsManual2, afterZero)
	}
}

func TestBackgroundWorkerCrashRollbackAndRestartRecovery(t *testing.T) {
	ctx := context.Background()
	svc, dbPath := newWorkerTestService(t)

	sess, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "cr-s1", CharacterID: "scout"})
	if err != nil {
		t.Fatalf("SessionStart: %v", err)
	}
	run, err := svc.Assign(ctx, AssignRequest{
		RequestID:               "cr-a1",
		CharacterID:             "scout",
		Objective:               ObjectiveBuyBread,
		SessionID:               sess.SessionID,
		ExpectedSessionRevision: bgIntPtr(1),
		Background:              &BackgroundConfig{FixtureGold: bgIntPtr(5)},
	})
	if err != nil {
		t.Fatalf("Assign: %v", err)
	}

	// Simulate a crash right before SQLite COMMIT inside the worker transaction.
	svc.beforeWorkerCommit = func(_ context.Context, _ *sql.Conn) error {
		return errors.New("simulated worker crash before commit")
	}
	if _, err := svc.DrainBackground(ctx); err == nil {
		t.Fatalf("expected simulated crash error")
	}

	// Close and reopen a fresh Service (simulating process restart after crash).
	if err := svc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	svc2 := NewService(dbPath)
	defer func() { _ = svc2.Close() }()

	// Nothing was partially applied: run is still rev 1 unknown_gold, commands=0, session still active rev 2!
	attAfterCrash, err := svc2.SessionAttach(ctx, SessionAttachRequest{SessionID: sess.SessionID})
	if err != nil {
		t.Fatalf("SessionAttach after crash: %v", err)
	}
	if attAfterCrash.Status != SessionStatusActive || attAfterCrash.Revision != 2 || attAfterCrash.Run == nil {
		t.Fatalf("session state corrupted by rolled-back tx: %+v", attAfterCrash)
	}
	if !reflect.DeepEqual(*attAfterCrash.Run, run) {
		t.Fatalf("run state corrupted by rolled-back tx:\ngot:  %+v\nwant: %+v", *attAfterCrash.Run, run)
	}
	evsAfterCrash, _ := svc2.SessionEvents(ctx, SessionEventsRequest{SessionID: sess.SessionID, After: bgInt64Ptr(0)})
	if countSessionEventsByType(evsAfterCrash.Events, EventWorkerObservation) != 0 {
		t.Fatalf("rolled-back tx leaked worker.observation: %+v", evsAfterCrash.Events)
	}

	// Restarted worker drains the preserved pending job cleanly!
	stats, err := svc2.DrainBackground(ctx)
	if err != nil || stats.Consumed != 1 || stats.Suppressed != 0 {
		t.Fatalf("restarted worker DrainBackground: stats=%+v err=%v", stats, err)
	}
	attCommitted, err := svc2.SessionAttach(ctx, SessionAttachRequest{SessionID: sess.SessionID})
	if err != nil {
		t.Fatalf("SessionAttach after commit: %v", err)
	}
	if attCommitted.Status != SessionStatusIdle || attCommitted.Run.Status != StatusSucceeded || attCommitted.Run.Commands != 1 {
		t.Fatalf("unexpected state after recovery commit: %+v", attCommitted)
	}

	// Restart a third Service after commit -> MUST NOT reapply!
	svc3 := NewService(dbPath)
	defer func() { _ = svc3.Close() }()
	stats3, err := svc3.DrainBackground(ctx)
	if err != nil || stats3.Consumed != 0 || stats3.Suppressed != 0 {
		t.Fatalf("restart after commit must not reapply: stats=%+v err=%v", stats3, err)
	}
	evsFinal, _ := svc3.SessionEvents(ctx, SessionEventsRequest{SessionID: sess.SessionID, After: bgInt64Ptr(0)})
	if countSessionEventsByType(evsFinal.Events, EventWorkerObservation) != 1 {
		t.Fatalf("expected exactly 1 worker.observation after restart: %+v", evsFinal.Events)
	}
}

func TestBackgroundConcurrentWorkersAndWorkerVsManualRace(t *testing.T) {
	ctx := context.Background()
	svc, dbPath := newWorkerTestService(t)

	// 1. 8 concurrent worker instances racing on one pending observation -> exactly 1 consumes.
	s1, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "cw-s1", CharacterID: "scout"})
	if err != nil {
		t.Fatalf("SessionStart(s1): %v", err)
	}
	r1, err := svc.Assign(ctx, AssignRequest{
		RequestID:               "cw-a1",
		CharacterID:             "scout",
		Objective:               ObjectiveBuyBread,
		SessionID:               s1.SessionID,
		ExpectedSessionRevision: bgIntPtr(1),
		Background:              &BackgroundConfig{FixtureGold: bgIntPtr(5)},
	})
	if err != nil {
		t.Fatalf("Assign(r1): %v", err)
	}

	const nWorkers = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	totalConsumed := 0
	for i := 0; i < nWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			wSvc := NewService(dbPath)
			defer func() { _ = wSvc.Close() }()
			st, err := wSvc.DrainBackground(ctx)
			if err != nil {
				t.Errorf("concurrent DrainBackground error: %v", err)
				return
			}
			mu.Lock()
			totalConsumed += st.Consumed
			mu.Unlock()
		}()
	}
	wg.Wait()
	if totalConsumed != 1 {
		t.Fatalf("concurrent workers totalConsumed = %d, want 1", totalConsumed)
	}
	rev1, _ := svc.Review(ctx, ReviewRequest{RunID: r1.RunID})
	if countRunEventsByType(rev1.Events, EventCommandSent) != 1 || countRunEventsByType(rev1.Events, EventWorkerObservation) != 1 {
		t.Fatalf("duplicate commands or observations under worker concurrency: %+v", rev1.Events)
	}

	// 2. Worker racing with manual intervene(gold=0): exactly one wins!
	s2, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "cw-s2", CharacterID: "mage"})
	if err != nil {
		t.Fatalf("SessionStart(s2): %v", err)
	}
	r2, err := svc.Assign(ctx, AssignRequest{
		RequestID:               "cw-a2",
		CharacterID:             "mage",
		Objective:               ObjectiveBuyBread,
		SessionID:               s2.SessionID,
		ExpectedSessionRevision: bgIntPtr(1),
		Background:              &BackgroundConfig{FixtureGold: bgIntPtr(5)},
	})
	if err != nil {
		t.Fatalf("Assign(r2): %v", err)
	}

	var workerStats WorkerDrainStats
	var workerErr, intErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		wSvc := NewService(dbPath)
		defer func() { _ = wSvc.Close() }()
		workerStats, workerErr = wSvc.DrainBackground(ctx)
	}()
	go func() {
		defer wg.Done()
		cSvc := NewService(dbPath)
		defer func() { _ = cSvc.Close() }()
		_, intErr = cSvc.Intervene(ctx, InterveneRequest{
			RunID:            r2.RunID,
			RequestID:        "cw-int-0",
			ExpectedRevision: bgIntPtr(1),
			Gold:             bgIntPtr(0),
		})
	}()
	wg.Wait()
	if workerErr != nil {
		t.Fatalf("workerErr: %v", workerErr)
	}
	obs2, _ := svc.Observe(ctx, ObserveRequest{RunID: r2.RunID})
	if intErr == nil {
		// Manual gold=0 won: worker must NOT have consumed!
		if workerStats.Consumed != 0 || obs2.Status != StatusBlocked || obs2.Commands != 0 || *obs2.State.Gold != 0 {
			t.Fatalf("inconsistent state when manual gold=0 won: stats=%+v obs=%+v", workerStats, obs2)
		}
	} else {
		// Worker won: manual intervene must have conflicted!
		assertWorkerErrCode(t, intErr, CodeConflict, 4)
		if workerStats.Consumed != 1 || obs2.Status != StatusSucceeded || obs2.Commands != 1 {
			t.Fatalf("inconsistent state when worker won: stats=%+v obs=%+v", workerStats, obs2)
		}
	}
}

func TestLegacyV3DatabaseSafeUpgradeToV4Background(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "legacy-v3.db")

	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, schemaV1SQL); err != nil {
		t.Fatalf("v1 schema: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `
		ALTER TABLE runs ADD COLUMN policy TEXT NOT NULL DEFAULT 'fixture';
		ALTER TABLE runs ADD COLUMN model_id TEXT NOT NULL DEFAULT '';
		ALTER TABLE runs ADD COLUMN session_id TEXT NOT NULL DEFAULT '';
	`); err != nil {
		t.Fatalf("v2/v3 run cols: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, schemaV3SessionsSQL); err != nil {
		t.Fatalf("v3 sessions: %v", err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := rawDB.ExecContext(ctx, `
		INSERT INTO sessions(session_id, character_id, status, revision, current_run_id, created_at, updated_at)
		VALUES ('ses_legacy_v3', 'scout', 'idle', 1, '', ?, ?);
		INSERT INTO session_events(session_id, seq, session_revision, run_id, type, actor, summary, data_json, created_at)
		VALUES ('ses_legacy_v3', 1, 1, '', 'session.started', 'supervisor', 'session started', '{}', ?);
		INSERT INTO schema_meta(key, value) VALUES ('schema_version', '3');
		PRAGMA user_version = 3;
	`, now, now, now); err != nil {
		t.Fatalf("seed v3: %v", err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close rawDB: %v", err)
	}

	svc := NewService(dbPath)
	defer func() { _ = svc.Close() }()

	// Existing v3 session survives upgrade and accepts background assign!
	att, err := svc.SessionAttach(ctx, SessionAttachRequest{SessionID: "ses_legacy_v3"})
	if err != nil || att.Status != SessionStatusIdle || att.Revision != 1 {
		t.Fatalf("SessionAttach legacy v3: err=%v att=%+v", err, att)
	}
	run, err := svc.Assign(ctx, AssignRequest{
		RequestID:               "v4-bg-1",
		CharacterID:             "scout",
		Objective:               ObjectiveBuyBread,
		SessionID:               "ses_legacy_v3",
		ExpectedSessionRevision: bgIntPtr(1),
		Background:              &BackgroundConfig{FixtureGold: bgIntPtr(5)},
	})
	if err != nil {
		t.Fatalf("Assign on upgraded v3 DB: %v", err)
	}
	stats, err := svc.DrainBackground(ctx)
	if err != nil || stats.Consumed != 1 {
		t.Fatalf("DrainBackground on upgraded v3 DB: stats=%+v err=%v", stats, err)
	}
	obs, err := svc.Observe(ctx, ObserveRequest{RunID: run.RunID})
	if err != nil || obs.Status != StatusSucceeded || obs.Commands != 1 {
		t.Fatalf("Observe after upgraded v3 drain: err=%v obs=%+v", err, obs)
	}
}

// A continuous worker terminated while it is still opening storage must exit
// cleanly rather than report "storage unavailable" (exit 5).
func TestRunWorkerContinuousCancelledBeforeStoreOpenExitsCleanly(t *testing.T) {
	svc, _ := newWorkerTestService(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := svc.RunWorker(ctx, WorkerOptions{Once: false}); err != nil {
		t.Fatalf("continuous worker cancelled during startup must return nil, got %v", err)
	}
}

func TestRunWorkerContinuousAndGracefulCancel(t *testing.T) {
	svc, dbPath := newWorkerTestService(t)
	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan error, 1)
	go func() {
		done <- svc.RunWorker(ctx, WorkerOptions{
			Once:            false,
			MinPollInterval: 10 * time.Millisecond,
			MaxPollInterval: 40 * time.Millisecond,
		})
	}()

	// Independent client service enqueues work while continuous worker is running.
	clientSvc := NewService(dbPath)
	defer func() { _ = clientSvc.Close() }()
	sess, err := clientSvc.SessionStart(context.Background(), SessionStartRequest{RequestID: "rw-s1", CharacterID: "scout"})
	if err != nil {
		t.Fatalf("SessionStart: %v", err)
	}
	run, err := clientSvc.Assign(context.Background(), AssignRequest{
		RequestID:               "rw-a1",
		CharacterID:             "scout",
		Objective:               ObjectiveBuyBread,
		SessionID:               sess.SessionID,
		ExpectedSessionRevision: bgIntPtr(1),
		Background:              &BackgroundConfig{FixtureGold: bgIntPtr(5)},
	})
	if err != nil {
		t.Fatalf("Assign: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		obs, err := clientSvc.Observe(context.Background(), ObserveRequest{RunID: run.RunID})
		if err == nil && obs.Status == StatusSucceeded {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("continuous worker did not process queued observation in time: err=%v obs=%+v", err, obs)
		}
		time.Sleep(15 * time.Millisecond)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunWorker returned error on graceful cancel: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("RunWorker did not exit promptly after context cancel")
	}
}

func TestRunWorkerStartupFailuresRemainVisible(t *testing.T) {
	t.Run("once cancelled", func(t *testing.T) {
		svc, _ := newWorkerTestService(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		assertWorkerErrCode(t, svc.RunWorker(ctx, WorkerOptions{Once: true}), CodeUnavailable, 5)
	})
	t.Run("expired deadline", func(t *testing.T) {
		svc, _ := newWorkerTestService(t)
		ctx, cancel := context.WithTimeout(context.Background(), 0)
		defer cancel()
		assertWorkerErrCode(t, svc.RunWorker(ctx, WorkerOptions{}), CodeUnavailable, 5)
	})
	t.Run("invalid database path", func(t *testing.T) {
		svc := NewService(t.TempDir())
		defer svc.Close()
		assertWorkerErrCode(t, svc.RunWorker(context.Background(), WorkerOptions{}), CodeUnavailable, 5)
	})
}
