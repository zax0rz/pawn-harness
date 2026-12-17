package harness_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zax0rz/pawn-harness/internal/harness"
	_ "modernc.org/sqlite"
)

func TestSessionCapabilitiesAndWireContract(t *testing.T) {
	svc, _ := newTestService(t)
	caps, err := svc.Capabilities(context.Background(), harness.CapabilitiesRequest{})
	if err != nil {
		t.Fatalf("Capabilities error: %v", err)
	}
	if caps.Sessions.Version != "sessions.v1" {
		t.Fatalf("sessions.version = %q, want sessions.v1", caps.Sessions.Version)
	}
	if caps.Sessions.Profile != harness.FixtureName {
		t.Fatalf("sessions.profile = %q, want %q", caps.Sessions.Profile, harness.FixtureName)
	}
	wantPolicies := []string{harness.PolicyFixture}
	if !reflect.DeepEqual(caps.Sessions.AllowedPolicies, wantPolicies) {
		t.Fatalf("sessions.allowed_policies = %v, want %v", caps.Sessions.AllowedPolicies, wantPolicies)
	}
	wantStatuses := []string{
		harness.SessionStatusIdle,
		harness.SessionStatusActive,
		harness.SessionStatusPaused,
		harness.SessionStatusStopped,
	}
	if !reflect.DeepEqual(caps.Sessions.Statuses, wantStatuses) {
		t.Fatalf("sessions.statuses = %v, want %v", caps.Sessions.Statuses, wantStatuses)
	}
	wantSessionOps := []string{
		"session.start", "session.list", "session.attach", "session.events",
		"session.pause", "session.resume", "session.stop", "session.shop",
	}
	if !reflect.DeepEqual(caps.Sessions.Operations, wantSessionOps) {
		t.Fatalf("sessions.operations = %v, want %v", caps.Sessions.Operations, wantSessionOps)
	}
}

func TestSessionFullLifecycleSequentialRunsAndNoCarryover(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)

	// Start session for scout -> idle, rev 1, cursor 1, no run.
	started, err := svc.SessionStart(ctx, harness.SessionStartRequest{
		RequestID:   "s-start-1",
		CharacterID: "scout",
	})
	if err != nil {
		t.Fatalf("SessionStart error: %v", err)
	}
	if !strings.HasPrefix(started.SessionID, "ses_") {
		t.Fatalf("expected ses_ prefix, got %q", started.SessionID)
	}
	if started.CharacterID != "scout" || started.Status != harness.SessionStatusIdle || started.Revision != 1 || started.Cursor != 1 {
		t.Fatalf("unexpected start snapshot: %+v", started)
	}
	if started.RunID != "" || started.Run != nil {
		t.Fatalf("expected empty run_id/run on fresh session, got %+v", started)
	}

	// Reject another open session for the same character while idle.
	_, err = svc.SessionStart(ctx, harness.SessionStartRequest{
		RequestID:   "s-start-dup-char",
		CharacterID: "scout",
	})
	assertErrorCode(t, err, harness.CodeConflict, 4)

	// Different character may open its own session concurrently.
	otherChar, err := svc.SessionStart(ctx, harness.SessionStartRequest{
		RequestID:   "s-start-mage",
		CharacterID: "mage",
	})
	if err != nil {
		t.Fatalf("SessionStart(mage) error: %v", err)
	}
	if otherChar.SessionID == started.SessionID {
		t.Fatalf("distinct sessions must have distinct IDs")
	}

	// Assign Run 1 to scout's idle session.
	run1, err := svc.Assign(ctx, harness.AssignRequest{
		RequestID:               "s-assign-1",
		CharacterID:             "scout",
		Objective:               harness.ObjectiveBuyBread,
		MaxDecisions:            intPtr(3),
		SessionID:               started.SessionID,
		ExpectedSessionRevision: intPtr(1),
	})
	if err != nil {
		t.Fatalf("Assign(run1) error: %v", err)
	}
	if run1.RunID == started.SessionID || !strings.HasPrefix(run1.RunID, "run_") {
		t.Fatalf("run_id must be distinct from session_id: run=%q session=%q", run1.RunID, started.SessionID)
	}
	if run1.Status != harness.StatusBlocked || run1.Reason != harness.ReasonUnknownGold || run1.Commands != 0 {
		t.Fatalf("unexpected run1 state: %+v", run1)
	}

	// Attach returns consistent active snapshot matching run1.
	attached, err := svc.SessionAttach(ctx, harness.SessionAttachRequest{SessionID: started.SessionID})
	if err != nil {
		t.Fatalf("SessionAttach error: %v", err)
	}
	if attached.Status != harness.SessionStatusActive || attached.Revision != 2 || attached.RunID != run1.RunID {
		t.Fatalf("unexpected attached snapshot: %+v", attached)
	}
	if attached.Run == nil || !reflect.DeepEqual(*attached.Run, run1) {
		t.Fatalf("attached.Run mismatch:\ngot:  %+v\nwant: %+v", attached.Run, run1)
	}
	if attached.Cursor <= started.Cursor {
		t.Fatalf("expected cursor to advance: start=%d attached=%d", started.Cursor, attached.Cursor)
	}

	// Reject second open session while active, and reject second assignment while active.
	_, err = svc.SessionStart(ctx, harness.SessionStartRequest{
		RequestID:   "s-start-dup-active",
		CharacterID: "scout",
	})
	assertErrorCode(t, err, harness.CodeConflict, 4)

	_, err = svc.Assign(ctx, harness.AssignRequest{
		RequestID:               "s-assign-overlap",
		CharacterID:             "scout",
		Objective:               harness.ObjectiveBuyBread,
		SessionID:               started.SessionID,
		ExpectedSessionRevision: intPtr(attached.Revision),
	})
	assertErrorCode(t, err, harness.CodeConflict, 4)

	// Intervene with gold=0 -> run1 remains blocked, session remains active with bumped revision.
	run1Zero, err := svc.Intervene(ctx, harness.InterveneRequest{
		RunID:            run1.RunID,
		RequestID:        "s-int-1-zero",
		ExpectedRevision: intPtr(1),
		Gold:             intPtr(0),
	})
	if err != nil {
		t.Fatalf("Intervene(gold=0) error: %v", err)
	}
	if run1Zero.Status != harness.StatusBlocked || run1Zero.Reason != harness.ReasonInsufficientGold {
		t.Fatalf("unexpected run1Zero: %+v", run1Zero)
	}
	afterZeroSnap, err := svc.SessionAttach(ctx, harness.SessionAttachRequest{SessionID: started.SessionID})
	if err != nil {
		t.Fatalf("SessionAttach after gold=0 error: %v", err)
	}
	if afterZeroSnap.Status != harness.SessionStatusActive || afterZeroSnap.Revision != 3 || afterZeroSnap.Cursor <= attached.Cursor {
		t.Fatalf("unexpected snapshot after gold=0: %+v", afterZeroSnap)
	}

	// Intervene with gold=5 -> run1 succeeds, session returns to idle while retaining run1 as last assignment.
	run1Done, err := svc.Intervene(ctx, harness.InterveneRequest{
		RunID:            run1.RunID,
		RequestID:        "s-int-1-five",
		ExpectedRevision: intPtr(2),
		Gold:             intPtr(5),
	})
	if err != nil {
		t.Fatalf("Intervene(gold=5) error: %v", err)
	}
	if run1Done.Status != harness.StatusSucceeded || run1Done.Commands != 1 || run1Done.State.Bread != 1 || *run1Done.State.Gold != 3 {
		t.Fatalf("unexpected run1Done: %+v", run1Done)
	}
	idleAfterRun1, err := svc.SessionAttach(ctx, harness.SessionAttachRequest{SessionID: started.SessionID})
	if err != nil {
		t.Fatalf("SessionAttach after run1 succeeded error: %v", err)
	}
	if idleAfterRun1.Status != harness.SessionStatusIdle || idleAfterRun1.Revision != 4 || idleAfterRun1.RunID != run1.RunID {
		t.Fatalf("expected idle session with last run1: %+v", idleAfterRun1)
	}
	if idleAfterRun1.Run == nil || !reflect.DeepEqual(*idleAfterRun1.Run, run1Done) {
		t.Fatalf("expected last run snapshot to match run1Done")
	}

	// Assign Run 2 on the same session: MUST be a fresh independent fixture run (no bread/gold carryover!).
	run2, err := svc.Assign(ctx, harness.AssignRequest{
		RequestID:               "s-assign-2",
		CharacterID:             "scout",
		Objective:               harness.ObjectiveBuyBread,
		MaxDecisions:            intPtr(2),
		SessionID:               started.SessionID,
		ExpectedSessionRevision: intPtr(idleAfterRun1.Revision),
	})
	if err != nil {
		t.Fatalf("Assign(run2) error: %v", err)
	}
	if run2.RunID == run1.RunID {
		t.Fatalf("run2 must have a distinct run_id from run1")
	}
	if run2.State.GoldKnown || run2.State.Gold != nil || run2.State.Bread != 0 || run2.Commands != 0 || run2.Reason != harness.ReasonUnknownGold {
		t.Fatalf("run2 must not carry over inventory/gold from run1: %+v", run2)
	}

	// Exhaust Run 2 -> session returns to idle.
	run2Exhausted, err := svc.Intervene(ctx, harness.InterveneRequest{
		RunID:            run2.RunID,
		RequestID:        "s-int-2-exhaust",
		ExpectedRevision: intPtr(1),
		Gold:             intPtr(1),
	})
	if err != nil {
		t.Fatalf("Intervene(run2 exhaust) error: %v", err)
	}
	if run2Exhausted.Status != harness.StatusExhausted {
		t.Fatalf("expected exhausted run2, got %+v", run2Exhausted)
	}
	idleAfterRun2, err := svc.SessionAttach(ctx, harness.SessionAttachRequest{SessionID: started.SessionID})
	if err != nil {
		t.Fatalf("SessionAttach after run2 error: %v", err)
	}
	if idleAfterRun2.Status != harness.SessionStatusIdle || idleAfterRun2.Revision != 6 || idleAfterRun2.RunID != run2.RunID {
		t.Fatalf("expected idle session after exhausted run2: %+v", idleAfterRun2)
	}

	// Assign Run 3 with max_decisions=1 -> exhausts immediately during assign and session returns directly to idle!
	run3, err := svc.Assign(ctx, harness.AssignRequest{
		RequestID:               "s-assign-3",
		CharacterID:             "scout",
		Objective:               harness.ObjectiveBuyBread,
		MaxDecisions:            intPtr(1),
		SessionID:               started.SessionID,
		ExpectedSessionRevision: intPtr(idleAfterRun2.Revision),
	})
	if err != nil {
		t.Fatalf("Assign(run3) error: %v", err)
	}
	if run3.Status != harness.StatusExhausted {
		t.Fatalf("expected immediate exhaustion for max_decisions=1, got %+v", run3)
	}
	idleAfterRun3, err := svc.SessionAttach(ctx, harness.SessionAttachRequest{SessionID: started.SessionID})
	if err != nil {
		t.Fatalf("SessionAttach after run3 error: %v", err)
	}
	if idleAfterRun3.Status != harness.SessionStatusIdle || idleAfterRun3.Revision != 7 || idleAfterRun3.RunID != run3.RunID {
		t.Fatalf("expected session directly in idle after max_decisions=1 assign: %+v", idleAfterRun3)
	}

	// Session events across all 3 runs: strictly ascending seq starting at 1, preserving run references.
	allEvents, err := svc.SessionEvents(ctx, harness.SessionEventsRequest{
		SessionID: started.SessionID,
		After:     int64Ptr(0),
	})
	if err != nil {
		t.Fatalf("SessionEvents error: %v", err)
	}
	if allEvents.NextCursor != idleAfterRun3.Cursor || allEvents.HasMore {
		t.Fatalf("cursor mismatch: events.next_cursor=%d attach.cursor=%d has_more=%v", allEvents.NextCursor, idleAfterRun3.Cursor, allEvents.HasMore)
	}
	seenRuns := map[string]int{}
	var prevSeq int64
	for _, ev := range allEvents.Events {
		if ev.Seq != prevSeq+1 {
			t.Fatalf("non-contiguous/non-ascending seq %d after %d", ev.Seq, prevSeq)
		}
		prevSeq = ev.Seq
		if ev.RunID != "" {
			seenRuns[ev.RunID]++
		}
	}
	if allEvents.Events[0].Type != harness.EventSessionStarted {
		t.Fatalf("first event type = %q, want session.started", allEvents.Events[0].Type)
	}
	for _, rid := range []string{run1.RunID, run2.RunID, run3.RunID} {
		if seenRuns[rid] == 0 {
			t.Fatalf("missing session events referencing run %q", rid)
		}
	}

	// Paginated read matches full event list.
	var paged []harness.SessionEvent
	cursor := int64(0)
	for {
		page, err := svc.SessionEvents(ctx, harness.SessionEventsRequest{
			SessionID: started.SessionID,
			After:     int64Ptr(cursor),
			Limit:     intPtr(5),
		})
		if err != nil {
			t.Fatalf("paged SessionEvents error: %v", err)
		}
		paged = append(paged, page.Events...)
		cursor = page.NextCursor
		if !page.HasMore {
			break
		}
	}
	if !reflect.DeepEqual(paged, allEvents.Events) {
		t.Fatalf("paginated events mismatch: got %d want %d", len(paged), len(allEvents.Events))
	}

	// Caught-up cursor returns empty array (not nil), no error.
	caughtUp, err := svc.SessionEvents(ctx, harness.SessionEventsRequest{
		SessionID: started.SessionID,
		After:     int64Ptr(idleAfterRun3.Cursor),
	})
	if err != nil {
		t.Fatalf("caught-up SessionEvents error: %v", err)
	}
	if caughtUp.Events == nil || len(caughtUp.Events) != 0 || caughtUp.HasMore || caughtUp.NextCursor != idleAfterRun3.Cursor {
		t.Fatalf("unexpected caught-up response: %+v", caughtUp)
	}

	// Impossible future cursor MUST be rejected!
	_, err = svc.SessionEvents(ctx, harness.SessionEventsRequest{
		SessionID: started.SessionID,
		After:     int64Ptr(idleAfterRun3.Cursor + 1),
	})
	assertErrorCode(t, err, harness.CodeInvalid, 2)

	// Negative cursor MUST be rejected!
	_, err = svc.SessionEvents(ctx, harness.SessionEventsRequest{
		SessionID: started.SessionID,
		After:     int64Ptr(-1),
	})
	assertErrorCode(t, err, harness.CodeInvalid, 2)
}

func TestSessionPauseResumeStopAndNoStandaloneBypass(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)

	sess, err := svc.SessionStart(ctx, harness.SessionStartRequest{
		RequestID:   "ctl-start",
		CharacterID: "scout",
	})
	if err != nil {
		t.Fatalf("SessionStart error: %v", err)
	}

	// Cannot pause or resume an idle session.
	_, err = svc.SessionPause(ctx, harness.SessionControlRequest{
		SessionID:        sess.SessionID,
		RequestID:        "ctl-pause-idle",
		ExpectedRevision: intPtr(1),
	})
	assertErrorCode(t, err, harness.CodeConflict, 4)

	_, err = svc.SessionResume(ctx, harness.SessionControlRequest{
		SessionID:        sess.SessionID,
		RequestID:        "ctl-resume-idle",
		ExpectedRevision: intPtr(1),
	})
	assertErrorCode(t, err, harness.CodeConflict, 4)

	// Assign a run -> active (rev 2).
	run, err := svc.Assign(ctx, harness.AssignRequest{
		RequestID:               "ctl-assign",
		CharacterID:             "scout",
		Objective:               harness.ObjectiveBuyBread,
		SessionID:               sess.SessionID,
		ExpectedSessionRevision: intPtr(1),
	})
	if err != nil {
		t.Fatalf("Assign error: %v", err)
	}

	// Pause active -> paused (rev 3).
	paused, err := svc.SessionPause(ctx, harness.SessionControlRequest{
		SessionID:        sess.SessionID,
		RequestID:        "ctl-pause-1",
		ExpectedRevision: intPtr(2),
	})
	if err != nil {
		t.Fatalf("SessionPause error: %v", err)
	}
	if paused.Status != harness.SessionStatusPaused || paused.Revision != 3 || paused.RunID != run.RunID {
		t.Fatalf("unexpected paused snapshot: %+v", paused)
	}

	// Reject another open session while paused.
	_, err = svc.SessionStart(ctx, harness.SessionStartRequest{
		RequestID:   "ctl-dup-paused",
		CharacterID: "scout",
	})
	assertErrorCode(t, err, harness.CodeConflict, 4)

	// Reject pause again while already paused.
	_, err = svc.SessionPause(ctx, harness.SessionControlRequest{
		SessionID:        sess.SessionID,
		RequestID:        "ctl-pause-again",
		ExpectedRevision: intPtr(3),
	})
	assertErrorCode(t, err, harness.CodeConflict, 4)

	// Reject assign while paused.
	_, err = svc.Assign(ctx, harness.AssignRequest{
		RequestID:               "ctl-assign-paused",
		CharacterID:             "scout",
		Objective:               harness.ObjectiveBuyBread,
		SessionID:               sess.SessionID,
		ExpectedSessionRevision: intPtr(3),
	})
	assertErrorCode(t, err, harness.CodeConflict, 4)

	// No standalone mutation bypass of pause!
	_, err = svc.Intervene(ctx, harness.InterveneRequest{
		RunID:            run.RunID,
		RequestID:        "ctl-bypass-pause",
		ExpectedRevision: intPtr(1),
		Gold:             intPtr(5),
	})
	assertErrorCode(t, err, harness.CodeConflict, 4)

	// Verify run state was completely untouched by rejected bypass attempt.
	obsAfterBypass, err := svc.Observe(ctx, harness.ObserveRequest{RunID: run.RunID})
	if err != nil {
		t.Fatalf("Observe error: %v", err)
	}
	if !reflect.DeepEqual(obsAfterBypass, run) {
		t.Fatalf("pause bypass mutated run: %+v vs %+v", obsAfterBypass, run)
	}

	// Resume paused -> active (rev 4) with NO new commands or decisions!
	resumed, err := svc.SessionResume(ctx, harness.SessionControlRequest{
		SessionID:        sess.SessionID,
		RequestID:        "ctl-resume-1",
		ExpectedRevision: intPtr(3),
	})
	if err != nil {
		t.Fatalf("SessionResume error: %v", err)
	}
	if resumed.Status != harness.SessionStatusActive || resumed.Revision != 4 || resumed.Run == nil {
		t.Fatalf("unexpected resumed snapshot: %+v", resumed)
	}
	if resumed.Run.Commands != 0 || resumed.Run.Decisions != 1 || resumed.Run.Revision != 1 || resumed.Run.Status != harness.StatusBlocked {
		t.Fatalf("resume alone must not execute commands or decisions: %+v", resumed.Run)
	}

	// Reject resume again while already active.
	_, err = svc.SessionResume(ctx, harness.SessionControlRequest{
		SessionID:        sess.SessionID,
		RequestID:        "ctl-resume-again",
		ExpectedRevision: intPtr(4),
	})
	assertErrorCode(t, err, harness.CodeConflict, 4)

	// Now intervene works again (gold=0 -> blocked, run rev 2, session rev 5).
	afterZero, err := svc.Intervene(ctx, harness.InterveneRequest{
		RunID:            run.RunID,
		RequestID:        "ctl-int-zero",
		ExpectedRevision: intPtr(1),
		Gold:             intPtr(0),
	})
	if err != nil {
		t.Fatalf("Intervene after resume error: %v", err)
	}
	if afterZero.Revision != 2 || afterZero.Status != harness.StatusBlocked {
		t.Fatalf("unexpected afterZero: %+v", afterZero)
	}

	// Pause (rev 6), then stop from paused (rev 7) -> cancels pending work!
	paused2, err := svc.SessionPause(ctx, harness.SessionControlRequest{
		SessionID:        sess.SessionID,
		RequestID:        "ctl-pause-2",
		ExpectedRevision: intPtr(5),
	})
	if err != nil {
		t.Fatalf("SessionPause 2 error: %v", err)
	}
	stopped, err := svc.SessionStop(ctx, harness.SessionControlRequest{
		SessionID:        sess.SessionID,
		RequestID:        "ctl-stop-1",
		ExpectedRevision: intPtr(paused2.Revision),
	})
	if err != nil {
		t.Fatalf("SessionStop error: %v", err)
	}
	if stopped.Status != harness.SessionStatusStopped || stopped.Revision != 7 || stopped.RunID != run.RunID || stopped.Run == nil {
		t.Fatalf("unexpected stopped snapshot: %+v", stopped)
	}
	if stopped.Run.Status != harness.StatusCancelled || stopped.Run.Reason != harness.ReasonSessionStopped || stopped.Run.Commands != 0 {
		t.Fatalf("stop must cancel pending run without sending commands: %+v", stopped.Run)
	}

	// Review on the cancelled run confirms run.cancelled event persisted.
	rev, err := svc.Review(ctx, harness.ReviewRequest{RunID: run.RunID})
	if err != nil {
		t.Fatalf("Review cancelled run error: %v", err)
	}
	if rev.Run.Status != harness.StatusCancelled || rev.Events[len(rev.Events)-1].Type != harness.EventRunCancelled {
		t.Fatalf("expected run.cancelled in run trace, got %+v", rev)
	}

	// No standalone mutation bypass of stop!
	_, err = svc.Intervene(ctx, harness.InterveneRequest{
		RunID:            run.RunID,
		RequestID:        "ctl-bypass-stop",
		ExpectedRevision: intPtr(stopped.Run.Revision),
		Gold:             intPtr(5),
	})
	assertErrorCode(t, err, harness.CodeConflict, 4)

	// Fail closed on stopped session for pause, resume, stop, and assign.
	for _, tc := range []struct {
		name string
		fn   func() error
	}{
		{"pause_stopped", func() error {
			_, err := svc.SessionPause(ctx, harness.SessionControlRequest{SessionID: sess.SessionID, RequestID: "fc-p", ExpectedRevision: intPtr(stopped.Revision)})
			return err
		}},
		{"resume_stopped", func() error {
			_, err := svc.SessionResume(ctx, harness.SessionControlRequest{SessionID: sess.SessionID, RequestID: "fc-r", ExpectedRevision: intPtr(stopped.Revision)})
			return err
		}},
		{"stop_stopped", func() error {
			_, err := svc.SessionStop(ctx, harness.SessionControlRequest{SessionID: sess.SessionID, RequestID: "fc-s", ExpectedRevision: intPtr(stopped.Revision)})
			return err
		}},
		{"assign_stopped", func() error {
			_, err := svc.Assign(ctx, harness.AssignRequest{RequestID: "fc-a", CharacterID: "scout", Objective: harness.ObjectiveBuyBread, SessionID: sess.SessionID, ExpectedSessionRevision: intPtr(stopped.Revision)})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertErrorCode(t, tc.fn(), harness.CodeConflict, 4)
		})
	}

	// Stopped session remains stored and readable via attach, list, and events.
	attStopped, err := svc.SessionAttach(ctx, harness.SessionAttachRequest{SessionID: sess.SessionID})
	if err != nil || !reflect.DeepEqual(attStopped, stopped) {
		t.Fatalf("attach stopped mismatch: err=%v got=%+v want=%+v", err, attStopped, stopped)
	}

	// Starting a new session for the same character is now allowed once previous is stopped!
	sess2, err := svc.SessionStart(ctx, harness.SessionStartRequest{
		RequestID:   "ctl-start-2",
		CharacterID: "scout",
	})
	if err != nil {
		t.Fatalf("SessionStart after stop error: %v", err)
	}
	if sess2.SessionID == sess.SessionID || sess2.Status != harness.SessionStatusIdle {
		t.Fatalf("unexpected second session: %+v", sess2)
	}

	// Stop from idle (never assigned) -> stopped with no run.
	stoppedIdle, err := svc.SessionStop(ctx, harness.SessionControlRequest{
		SessionID:        sess2.SessionID,
		RequestID:        "ctl-stop-idle",
		ExpectedRevision: intPtr(1),
	})
	if err != nil {
		t.Fatalf("SessionStop(idle) error: %v", err)
	}
	if stoppedIdle.Status != harness.SessionStatusStopped || stoppedIdle.RunID != "" || stoppedIdle.Run != nil {
		t.Fatalf("unexpected stoppedIdle: %+v", stoppedIdle)
	}

	// Stop from idle after a completed run keeps the completed run status as succeeded (not cancelled).
	sess3, err := svc.SessionStart(ctx, harness.SessionStartRequest{RequestID: "ctl-start-3", CharacterID: "scout"})
	if err != nil {
		t.Fatalf("SessionStart 3 error: %v", err)
	}
	r3, err := svc.Assign(ctx, harness.AssignRequest{
		RequestID: "ctl-assign-3", CharacterID: "scout", Objective: harness.ObjectiveBuyBread,
		SessionID: sess3.SessionID, ExpectedSessionRevision: intPtr(1),
	})
	if err != nil {
		t.Fatalf("Assign 3 error: %v", err)
	}
	if _, err := svc.Intervene(ctx, harness.InterveneRequest{
		RunID: r3.RunID, RequestID: "ctl-int-3", ExpectedRevision: intPtr(1), Gold: intPtr(5),
	}); err != nil {
		t.Fatalf("Intervene 3 error: %v", err)
	}
	stoppedAfterWin, err := svc.SessionStop(ctx, harness.SessionControlRequest{
		SessionID: sess3.SessionID, RequestID: "ctl-stop-3", ExpectedRevision: intPtr(3),
	})
	if err != nil {
		t.Fatalf("SessionStop after completed run error: %v", err)
	}
	if stoppedAfterWin.Status != harness.SessionStatusStopped || stoppedAfterWin.Run == nil || stoppedAfterWin.Run.Status != harness.StatusSucceeded {
		t.Fatalf("stopping idle session must preserve completed run: %+v", stoppedAfterWin)
	}

	// Stop directly from active cancels pending work.
	sess4, err := svc.SessionStart(ctx, harness.SessionStartRequest{RequestID: "ctl-start-4", CharacterID: "scout"})
	if err != nil {
		t.Fatalf("SessionStart 4 error: %v", err)
	}
	r4, err := svc.Assign(ctx, harness.AssignRequest{
		RequestID: "ctl-assign-4", CharacterID: "scout", Objective: harness.ObjectiveBuyBread,
		SessionID: sess4.SessionID, ExpectedSessionRevision: intPtr(1),
	})
	if err != nil {
		t.Fatalf("Assign 4 error: %v", err)
	}
	stoppedActive, err := svc.SessionStop(ctx, harness.SessionControlRequest{
		SessionID: sess4.SessionID, RequestID: "ctl-stop-4", ExpectedRevision: intPtr(2),
	})
	if err != nil {
		t.Fatalf("SessionStop(active) error: %v", err)
	}
	if stoppedActive.Run == nil || stoppedActive.Run.RunID != r4.RunID || stoppedActive.Run.Status != harness.StatusCancelled {
		t.Fatalf("stopping active session must cancel pending run: %+v", stoppedActive)
	}
}

func TestSessionValidationAndRejectExternalPolicy(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)

	// Even if local model env vars are set, session-bound assign MUST reject policy="model".
	t.Setenv(harness.EnvModelURL, "http://127.0.0.1:8080/v1/chat/completions")
	t.Setenv(harness.EnvModelID, "test-model")

	sess, err := svc.SessionStart(ctx, harness.SessionStartRequest{
		RequestID:   "val-start",
		CharacterID: "scout",
	})
	if err != nil {
		t.Fatalf("SessionStart error: %v", err)
	}

	_, err = svc.Assign(ctx, harness.AssignRequest{
		RequestID:               "val-model-sess",
		CharacterID:             "scout",
		Objective:               harness.ObjectiveBuyBread,
		Policy:                  harness.PolicyModel,
		SessionID:               sess.SessionID,
		ExpectedSessionRevision: intPtr(1),
	})
	assertErrorCode(t, err, harness.CodeDenied, 3)

	// Character mismatch -> conflict.
	_, err = svc.Assign(ctx, harness.AssignRequest{
		RequestID:               "val-mismatch-char",
		CharacterID:             "knight",
		Objective:               harness.ObjectiveBuyBread,
		SessionID:               sess.SessionID,
		ExpectedSessionRevision: intPtr(1),
	})
	assertErrorCode(t, err, harness.CodeConflict, 4)

	// Stale expected_session_revision -> conflict.
	_, err = svc.Assign(ctx, harness.AssignRequest{
		RequestID:               "val-stale-rev",
		CharacterID:             "scout",
		Objective:               harness.ObjectiveBuyBread,
		SessionID:               sess.SessionID,
		ExpectedSessionRevision: intPtr(9),
	})
	assertErrorCode(t, err, harness.CodeConflict, 4)

	// Missing expected_session_revision when session_id is set -> invalid.
	_, err = svc.Assign(ctx, harness.AssignRequest{
		RequestID:   "val-miss-rev",
		CharacterID: "scout",
		Objective:   harness.ObjectiveBuyBread,
		SessionID:   sess.SessionID,
	})
	assertErrorCode(t, err, harness.CodeInvalid, 2)

	// Missing session_id when expected_session_revision is set -> invalid.
	_, err = svc.Assign(ctx, harness.AssignRequest{
		RequestID:               "val-miss-sid",
		CharacterID:             "scout",
		Objective:               harness.ObjectiveBuyBread,
		ExpectedSessionRevision: intPtr(1),
	})
	assertErrorCode(t, err, harness.CodeInvalid, 2)

	// Non-positive expected_session_revision -> invalid.
	_, err = svc.Assign(ctx, harness.AssignRequest{
		RequestID:               "val-zero-rev",
		CharacterID:             "scout",
		Objective:               harness.ObjectiveBuyBread,
		SessionID:               sess.SessionID,
		ExpectedSessionRevision: intPtr(0),
	})
	assertErrorCode(t, err, harness.CodeInvalid, 2)

	// Non-existent session_id -> invalid.
	_, err = svc.Assign(ctx, harness.AssignRequest{
		RequestID:               "val-nosess",
		CharacterID:             "scout",
		Objective:               harness.ObjectiveBuyBread,
		SessionID:               "ses_doesnotexist",
		ExpectedSessionRevision: intPtr(1),
	})
	assertErrorCode(t, err, harness.CodeInvalid, 2)

	// Standalone fixture run for same character remains usable without interfering with session!
	standalone, err := svc.Assign(ctx, harness.AssignRequest{
		RequestID:   "val-standalone",
		CharacterID: "scout",
		Objective:   harness.ObjectiveBuyBread,
	})
	if err != nil {
		t.Fatalf("standalone Assign error: %v", err)
	}
	if standalone.Status != harness.StatusBlocked {
		t.Fatalf("unexpected standalone run: %+v", standalone)
	}

	// Session state remained completely untouched after all rejections and standalone assign.
	att, err := svc.SessionAttach(ctx, harness.SessionAttachRequest{SessionID: sess.SessionID})
	if err != nil || !reflect.DeepEqual(att, sess) {
		t.Fatalf("session unexpectedly mutated: err=%v got=%+v want=%+v", err, att, sess)
	}

	// Missing/invalid args on session endpoints.
	_, err = svc.SessionStart(ctx, harness.SessionStartRequest{RequestID: "", CharacterID: "scout"})
	assertErrorCode(t, err, harness.CodeInvalid, 2)
	_, err = svc.SessionStart(ctx, harness.SessionStartRequest{RequestID: "r1", CharacterID: ""})
	assertErrorCode(t, err, harness.CodeInvalid, 2)
	_, err = svc.SessionAttach(ctx, harness.SessionAttachRequest{SessionID: "ses_missing"})
	assertErrorCode(t, err, harness.CodeInvalid, 2)
	_, err = svc.SessionEvents(ctx, harness.SessionEventsRequest{SessionID: "ses_missing", After: int64Ptr(0)})
	assertErrorCode(t, err, harness.CodeInvalid, 2)
	_, err = svc.SessionPause(ctx, harness.SessionControlRequest{SessionID: sess.SessionID, RequestID: "p1", ExpectedRevision: nil})
	assertErrorCode(t, err, harness.CodeInvalid, 2)
	_, err = svc.SessionPause(ctx, harness.SessionControlRequest{SessionID: sess.SessionID, RequestID: "p2", ExpectedRevision: intPtr(0)})
	assertErrorCode(t, err, harness.CodeInvalid, 2)
}

func TestSessionPersistenceIdempotencyBeforeStaleAndPayloadConflict(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "session-idem.db")

	svc1 := harness.NewService(dbPath)
	started, err := svc1.SessionStart(ctx, harness.SessionStartRequest{RequestID: "id-start", CharacterID: "scout"})
	if err != nil {
		t.Fatalf("SessionStart error: %v", err)
	}
	run1, err := svc1.Assign(ctx, harness.AssignRequest{
		RequestID: "id-assign", CharacterID: "scout", Objective: harness.ObjectiveBuyBread,
		SessionID: started.SessionID, ExpectedSessionRevision: intPtr(1),
	})
	if err != nil {
		t.Fatalf("Assign error: %v", err)
	}
	paused, err := svc1.SessionPause(ctx, harness.SessionControlRequest{
		SessionID: started.SessionID, RequestID: "id-pause", ExpectedRevision: intPtr(2),
	})
	if err != nil {
		t.Fatalf("SessionPause error: %v", err)
	}
	// Close svc1 while paused: closing client MUST NOT stop the session!
	if err := svc1.Close(); err != nil {
		t.Fatalf("Close svc1 error: %v", err)
	}

	// Reopen brand new Service instance.
	svc2 := harness.NewService(dbPath)
	defer func() { _ = svc2.Close() }()

	attached, err := svc2.SessionAttach(ctx, harness.SessionAttachRequest{SessionID: started.SessionID})
	if err != nil {
		t.Fatalf("SessionAttach after restart error: %v", err)
	}
	if !reflect.DeepEqual(attached, paused) {
		t.Fatalf("session state did not survive restart:\ngot:  %+v\nwant: %+v", attached, paused)
	}

	resumed, err := svc2.SessionResume(ctx, harness.SessionControlRequest{
		SessionID: started.SessionID, RequestID: "id-resume", ExpectedRevision: intPtr(3),
	})
	if err != nil {
		t.Fatalf("SessionResume error: %v", err)
	}
	done, err := svc2.Intervene(ctx, harness.InterveneRequest{
		RunID: run1.RunID, RequestID: "id-int", ExpectedRevision: intPtr(1), Gold: intPtr(5),
	})
	if err != nil {
		t.Fatalf("Intervene error: %v", err)
	}
	stopped, err := svc2.SessionStop(ctx, harness.SessionControlRequest{
		SessionID: started.SessionID, RequestID: "id-stop", ExpectedRevision: intPtr(5),
	})
	if err != nil {
		t.Fatalf("SessionStop error: %v", err)
	}

	// Idempotency BEFORE stale/stopped checks: exact retries of EVERY mutation succeed even after session is stopped!
	rStart, err := svc2.SessionStart(ctx, harness.SessionStartRequest{RequestID: "id-start", CharacterID: "scout"})
	if err != nil || !reflect.DeepEqual(rStart, started) {
		t.Fatalf("retry session.start mismatch: err=%v got=%+v want=%+v", err, rStart, started)
	}
	rAssign, err := svc2.Assign(ctx, harness.AssignRequest{
		RequestID: "id-assign", CharacterID: "scout", Objective: harness.ObjectiveBuyBread,
		SessionID: started.SessionID, ExpectedSessionRevision: intPtr(1),
	})
	if err != nil || !reflect.DeepEqual(rAssign, run1) {
		t.Fatalf("retry session assign mismatch: err=%v got=%+v want=%+v", err, rAssign, run1)
	}
	rPause, err := svc2.SessionPause(ctx, harness.SessionControlRequest{
		SessionID: started.SessionID, RequestID: "id-pause", ExpectedRevision: intPtr(2),
	})
	if err != nil || !reflect.DeepEqual(rPause, paused) {
		t.Fatalf("retry session.pause mismatch: err=%v got=%+v want=%+v", err, rPause, paused)
	}
	rResume, err := svc2.SessionResume(ctx, harness.SessionControlRequest{
		SessionID: started.SessionID, RequestID: "id-resume", ExpectedRevision: intPtr(3),
	})
	if err != nil || !reflect.DeepEqual(rResume, resumed) {
		t.Fatalf("retry session.resume mismatch: err=%v got=%+v want=%+v", err, rResume, resumed)
	}
	rInt, err := svc2.Intervene(ctx, harness.InterveneRequest{
		RunID: run1.RunID, RequestID: "id-int", ExpectedRevision: intPtr(1), Gold: intPtr(5),
	})
	if err != nil || !reflect.DeepEqual(rInt, done) {
		t.Fatalf("retry intervene mismatch: err=%v got=%+v want=%+v", err, rInt, done)
	}
	rStop, err := svc2.SessionStop(ctx, harness.SessionControlRequest{
		SessionID: started.SessionID, RequestID: "id-stop", ExpectedRevision: intPtr(5),
	})
	if err != nil || !reflect.DeepEqual(rStop, stopped) {
		t.Fatalf("retry session.stop mismatch: err=%v got=%+v want=%+v", err, rStop, stopped)
	}

	// Conflicting reuse of request_id with changed payload or different operation -> conflict!
	_, err = svc2.SessionStart(ctx, harness.SessionStartRequest{RequestID: "id-start", CharacterID: "other"})
	assertErrorCode(t, err, harness.CodeConflict, 4)

	_, err = svc2.Assign(ctx, harness.AssignRequest{
		RequestID: "id-assign", CharacterID: "scout", Objective: harness.ObjectiveBuyBread,
		SessionID: started.SessionID, ExpectedSessionRevision: intPtr(2),
	})
	assertErrorCode(t, err, harness.CodeConflict, 4)

	_, err = svc2.SessionPause(ctx, harness.SessionControlRequest{
		SessionID: started.SessionID, RequestID: "id-pause", ExpectedRevision: intPtr(99),
	})
	assertErrorCode(t, err, harness.CodeConflict, 4)

	_, err = svc2.SessionStop(ctx, harness.SessionControlRequest{
		SessionID: started.SessionID, RequestID: "id-pause", ExpectedRevision: intPtr(2),
	})
	assertErrorCode(t, err, harness.CodeConflict, 4)
}

func TestSessionListIncludesStoppedAndBoundedPagination(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)

	// Empty list returns non-nil empty slice.
	empty, err := svc.SessionList(ctx, harness.SessionListRequest{})
	if err != nil {
		t.Fatalf("SessionList(empty) error: %v", err)
	}
	if empty.Sessions == nil || len(empty.Sessions) != 0 || empty.HasMore || empty.NextCursor != 0 {
		t.Fatalf("unexpected empty list: %+v", empty)
	}

	// Create 5 sessions across statuses: stopped, idle, active, paused, stopped (same char as first).
	s1, err := svc.SessionStart(ctx, harness.SessionStartRequest{RequestID: "ls-1", CharacterID: "alpha"})
	if err != nil {
		t.Fatalf("start s1: %v", err)
	}
	if _, err := svc.SessionStop(ctx, harness.SessionControlRequest{SessionID: s1.SessionID, RequestID: "ls-1-stop", ExpectedRevision: intPtr(1)}); err != nil {
		t.Fatalf("stop s1: %v", err)
	}
	s2, err := svc.SessionStart(ctx, harness.SessionStartRequest{RequestID: "ls-2", CharacterID: "beta"})
	if err != nil {
		t.Fatalf("start s2: %v", err)
	}
	s3, err := svc.SessionStart(ctx, harness.SessionStartRequest{RequestID: "ls-3", CharacterID: "gamma"})
	if err != nil {
		t.Fatalf("start s3: %v", err)
	}
	if _, err := svc.Assign(ctx, harness.AssignRequest{
		RequestID: "ls-3-a", CharacterID: "gamma", Objective: harness.ObjectiveBuyBread,
		SessionID: s3.SessionID, ExpectedSessionRevision: intPtr(1),
	}); err != nil {
		t.Fatalf("assign s3: %v", err)
	}
	s4, err := svc.SessionStart(ctx, harness.SessionStartRequest{RequestID: "ls-4", CharacterID: "delta"})
	if err != nil {
		t.Fatalf("start s4: %v", err)
	}
	if _, err := svc.Assign(ctx, harness.AssignRequest{
		RequestID: "ls-4-a", CharacterID: "delta", Objective: harness.ObjectiveBuyBread,
		SessionID: s4.SessionID, ExpectedSessionRevision: intPtr(1),
	}); err != nil {
		t.Fatalf("assign s4: %v", err)
	}
	if _, err := svc.SessionPause(ctx, harness.SessionControlRequest{SessionID: s4.SessionID, RequestID: "ls-4-p", ExpectedRevision: intPtr(2)}); err != nil {
		t.Fatalf("pause s4: %v", err)
	}
	s5, err := svc.SessionStart(ctx, harness.SessionStartRequest{RequestID: "ls-5", CharacterID: "alpha"})
	if err != nil {
		t.Fatalf("start s5: %v", err)
	}

	full, err := svc.SessionList(ctx, harness.SessionListRequest{})
	if err != nil {
		t.Fatalf("SessionList full error: %v", err)
	}
	if len(full.Sessions) != 5 || full.HasMore {
		t.Fatalf("expected 5 sessions including stopped, got %+v", full)
	}
	wantIDs := []string{s1.SessionID, s2.SessionID, s3.SessionID, s4.SessionID, s5.SessionID}
	wantStatuses := []string{
		harness.SessionStatusStopped,
		harness.SessionStatusIdle,
		harness.SessionStatusActive,
		harness.SessionStatusPaused,
		harness.SessionStatusIdle,
	}
	for i := range wantIDs {
		if full.Sessions[i].SessionID != wantIDs[i] || full.Sessions[i].Status != wantStatuses[i] {
			t.Fatalf("session[%d] = (%s,%s), want (%s,%s)", i, full.Sessions[i].SessionID, full.Sessions[i].Status, wantIDs[i], wantStatuses[i])
		}
	}

	// Paginate with limit=2.
	var collected []harness.SessionSnapshot
	cursor := int64(0)
	pages := 0
	for {
		page, err := svc.SessionList(ctx, harness.SessionListRequest{After: int64Ptr(cursor), Limit: intPtr(2)})
		if err != nil {
			t.Fatalf("SessionList page error: %v", err)
		}
		pages++
		collected = append(collected, page.Sessions...)
		cursor = page.NextCursor
		if !page.HasMore {
			break
		}
	}
	if pages != 3 || !reflect.DeepEqual(collected, full.Sessions) {
		t.Fatalf("pagination mismatch: pages=%d collected=%d want=%d", pages, len(collected), len(full.Sessions))
	}

	// Invalid bounds rejected.
	_, err = svc.SessionList(ctx, harness.SessionListRequest{Limit: intPtr(0)})
	assertErrorCode(t, err, harness.CodeInvalid, 2)
	_, err = svc.SessionList(ctx, harness.SessionListRequest{Limit: intPtr(101)})
	assertErrorCode(t, err, harness.CodeInvalid, 2)
	_, err = svc.SessionList(ctx, harness.SessionListRequest{After: int64Ptr(-1)})
	assertErrorCode(t, err, harness.CodeInvalid, 2)
}

func TestLegacyV2DatabaseSafeUpgradeToV3Sessions(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "legacy-v2.db")

	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	v2Schema := `
CREATE TABLE schema_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE runs (
	run_id TEXT PRIMARY KEY,
	revision INTEGER NOT NULL CHECK (revision >= 1),
	status TEXT NOT NULL,
	character_id TEXT NOT NULL,
	objective TEXT NOT NULL,
	fixture TEXT NOT NULL,
	policy TEXT NOT NULL DEFAULT 'fixture',
	model_id TEXT NOT NULL DEFAULT '',
	decisions INTEGER NOT NULL CHECK (decisions >= 0 AND decisions <= max_decisions),
	max_decisions INTEGER NOT NULL CHECK (max_decisions >= 1),
	commands INTEGER NOT NULL CHECK (commands >= 0),
	reason TEXT NOT NULL,
	gold_known INTEGER NOT NULL CHECK (gold_known IN (0, 1)),
	gold INTEGER CHECK (gold IS NULL OR gold >= 0),
	bread INTEGER NOT NULL CHECK (bread >= 0 AND bread <= 1),
	bread_price INTEGER NOT NULL CHECK (bread_price >= 0),
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE TABLE events (
	run_id TEXT NOT NULL,
	seq INTEGER NOT NULL CHECK (seq >= 1),
	revision INTEGER NOT NULL CHECK (revision >= 1),
	type TEXT NOT NULL,
	actor TEXT NOT NULL,
	summary TEXT NOT NULL,
	data_json TEXT NOT NULL,
	created_at TEXT NOT NULL,
	PRIMARY KEY (run_id, seq),
	FOREIGN KEY (run_id) REFERENCES runs(run_id)
);
CREATE TABLE idempotency_keys (
	request_id TEXT PRIMARY KEY,
	operation TEXT NOT NULL,
	run_id TEXT NOT NULL,
	request_hash TEXT NOT NULL,
	response_json TEXT NOT NULL,
	created_at TEXT NOT NULL
);
INSERT INTO schema_meta(key, value) VALUES ('schema_version', '2');
PRAGMA user_version = 2;
`
	if _, err := rawDB.ExecContext(ctx, v2Schema); err != nil {
		t.Fatalf("exec v2 schema: %v", err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	legacyRunID := "run_legacy_v2_0001"
	if _, err := rawDB.ExecContext(ctx, `
		INSERT INTO runs(
			run_id, revision, status, character_id, objective, fixture, policy, model_id,
			decisions, max_decisions, commands, reason,
			gold_known, gold, bread, bread_price, created_at, updated_at
		) VALUES (?, 1, 'blocked', 'scout', 'buy bread', 'synthetic_shop', 'fixture', '', 1, 3, 0, 'unknown_gold', 0, NULL, 0, 2, ?, ?)`,
		legacyRunID, now, now,
	); err != nil {
		t.Fatalf("insert v2 run: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `
		INSERT INTO events(run_id, seq, revision, type, actor, summary, data_json, created_at)
		VALUES (?, 1, 1, 'run.assigned', 'supervisor', 'assigned objective to character', '{}', ?)`,
		legacyRunID, now,
	); err != nil {
		t.Fatalf("insert v2 event: %v", err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close raw db: %v", err)
	}

	svc := harness.NewService(dbPath)
	defer func() { _ = svc.Close() }()

	// Old persisted v2 run remains observable and completable.
	obs, err := svc.Observe(ctx, harness.ObserveRequest{RunID: legacyRunID})
	if err != nil || obs.RunID != legacyRunID || obs.Status != harness.StatusBlocked {
		t.Fatalf("Observe legacy v2 run failed: err=%v obs=%+v", err, obs)
	}
	done, err := svc.Intervene(ctx, harness.InterveneRequest{
		RunID: legacyRunID, RequestID: "v2-int-1", ExpectedRevision: intPtr(1), Gold: intPtr(5),
	})
	if err != nil || done.Status != harness.StatusSucceeded || done.Commands != 1 {
		t.Fatalf("Intervene legacy v2 run failed: err=%v done=%+v", err, done)
	}

	// New durable sessions work cleanly in the same upgraded DB.
	sess, err := svc.SessionStart(ctx, harness.SessionStartRequest{RequestID: "v3-sess-1", CharacterID: "scout"})
	if err != nil || sess.Status != harness.SessionStatusIdle || sess.Revision != 1 {
		t.Fatalf("SessionStart in upgraded DB failed: err=%v sess=%+v", err, sess)
	}
}

func TestSessionConcurrencySingleOpenAndInterveneVsStop(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)

	// 1. 12 goroutines racing distinct session.start for the same character -> exactly 1 winner.
	const workers = 12
	var wg sync.WaitGroup
	var mu sync.Mutex
	var winners []harness.SessionSnapshot
	conflicts := 0
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			snap, err := svc.SessionStart(ctx, harness.SessionStartRequest{
				RequestID:   fmt.Sprintf("race-start-%d", idx),
				CharacterID: "scout",
			})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				winners = append(winners, snap)
			} else {
				var he *harness.Error
				if !errors.As(err, &he) || he.Code != harness.CodeConflict {
					t.Errorf("worker %d expected conflict, got %v", idx, err)
				}
				conflicts++
			}
		}(i)
	}
	wg.Wait()
	if len(winners) != 1 || conflicts != workers-1 {
		t.Fatalf("session.start race: winners=%d conflicts=%d", len(winners), conflicts)
	}
	sess := winners[0]

	// 2. 12 goroutines racing assign on the same idle session -> exactly 1 winner.
	var assignWinners []harness.RunState
	conflicts = 0
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			run, err := svc.Assign(ctx, harness.AssignRequest{
				RequestID:               fmt.Sprintf("race-assign-%d", idx),
				CharacterID:             "scout",
				Objective:               harness.ObjectiveBuyBread,
				SessionID:               sess.SessionID,
				ExpectedSessionRevision: intPtr(1),
			})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				assignWinners = append(assignWinners, run)
			} else {
				var he *harness.Error
				if !errors.As(err, &he) || he.Code != harness.CodeConflict {
					t.Errorf("assign worker %d expected conflict, got %v", idx, err)
				}
				conflicts++
			}
		}(i)
	}
	wg.Wait()
	if len(assignWinners) != 1 || conflicts != workers-1 {
		t.Fatalf("session assign race: winners=%d conflicts=%d", len(assignWinners), conflicts)
	}
	activeRun := assignWinners[0]

	// 3. Race intervene vs session.stop on the active session:
	// Either intervene wins (run succeeded, commands=1, stop fails stale rev)
	// OR stop wins (run cancelled, commands=0, intervene fails conflict) — NEVER both!
	var intErr, stopErr error
	var intRes harness.RunState
	var stopRes harness.SessionSnapshot
	wg.Add(2)
	go func() {
		defer wg.Done()
		intRes, intErr = svc.Intervene(ctx, harness.InterveneRequest{
			RunID:            activeRun.RunID,
			RequestID:        "race-int-vs-stop",
			ExpectedRevision: intPtr(1),
			Gold:             intPtr(5),
		})
	}()
	go func() {
		defer wg.Done()
		stopRes, stopErr = svc.SessionStop(ctx, harness.SessionControlRequest{
			SessionID:        sess.SessionID,
			RequestID:        "race-stop-vs-int",
			ExpectedRevision: intPtr(2),
		})
	}()
	wg.Wait()

	if (intErr == nil && stopErr == nil) || (intErr != nil && stopErr != nil) {
		t.Fatalf("expected exactly one winner between intervene and stop: intErr=%v stopErr=%v", intErr, stopErr)
	}
	att, err := svc.SessionAttach(ctx, harness.SessionAttachRequest{SessionID: sess.SessionID})
	if err != nil {
		t.Fatalf("final SessionAttach error: %v", err)
	}
	if intErr == nil {
		assertErrorCode(t, stopErr, harness.CodeConflict, 4)
		if intRes.Status != harness.StatusSucceeded || att.Status != harness.SessionStatusIdle || att.Run.Commands != 1 {
			t.Fatalf("inconsistent state when intervene won: int=%+v att=%+v", intRes, att)
		}
	} else {
		assertErrorCode(t, intErr, harness.CodeConflict, 4)
		if stopRes.Status != harness.SessionStatusStopped || att.Status != harness.SessionStatusStopped || att.Run.Status != harness.StatusCancelled || att.Run.Commands != 0 {
			t.Fatalf("inconsistent state when stop won: stop=%+v att=%+v", stopRes, att)
		}
	}
}

func TestSessionMultiProcessConcurrency(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "session-mp.db")

	svc := harness.NewService(dbPath)
	sess, err := svc.SessionStart(ctx, harness.SessionStartRequest{RequestID: "smp-start", CharacterID: "scout"})
	if err != nil {
		t.Fatalf("SessionStart: %v", err)
	}
	run, err := svc.Assign(ctx, harness.AssignRequest{
		RequestID: "smp-assign", CharacterID: "scout", Objective: harness.ObjectiveBuyBread,
		SessionID: sess.SessionID, ExpectedSessionRevision: intPtr(1),
	})
	if err != nil {
		t.Fatalf("Assign: %v", err)
	}
	_ = svc.Close()

	// Spawn 4 processes racing intervene + 4 processes racing session.pause on the same active session.
	const total = 8
	type outcome struct {
		role string
		code int
		out  string
	}
	outcomes := make([]outcome, total)
	var wg sync.WaitGroup
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			role := "intervene"
			if idx%2 == 1 {
				role = "pause"
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestSessionMultiProcessWorkerHelper$")
			cmd.Env = append(os.Environ(),
				"PAWN_SMP_HELPER=1",
				"PAWN_DB="+dbPath,
				"PAWN_SMP_ROLE="+role,
				"PAWN_SMP_SESSION_ID="+sess.SessionID,
				"PAWN_SMP_RUN_ID="+run.RunID,
				fmt.Sprintf("PAWN_SMP_REQ_ID=smp-%s-%d", role, idx),
			)
			out, err := cmd.CombinedOutput()
			code := 0
			if err != nil {
				var ee *exec.ExitError
				if errors.As(err, &ee) {
					code = ee.ExitCode()
				} else {
					code = -1
				}
			}
			outcomes[idx] = outcome{role: role, code: code, out: string(out)}
		}(i)
	}
	wg.Wait()

	okCount := 0
	conflictCount := 0
	winnerRole := ""
	for i, o := range outcomes {
		switch o.code {
		case 0:
			okCount++
			winnerRole = o.role
		case 4:
			conflictCount++
		default:
			t.Fatalf("proc %d (%s) unexpected exit %d: %s", i, o.role, o.code, o.out)
		}
	}
	if okCount != 1 || conflictCount != total-1 {
		t.Fatalf("multi-process session race: ok=%d conflict=%d want 1 and %d", okCount, conflictCount, total-1)
	}

	verifySvc := harness.NewService(dbPath)
	defer func() { _ = verifySvc.Close() }()
	att, err := verifySvc.SessionAttach(ctx, harness.SessionAttachRequest{SessionID: sess.SessionID})
	if err != nil {
		t.Fatalf("final attach: %v", err)
	}
	evs, err := verifySvc.SessionEvents(ctx, harness.SessionEventsRequest{SessionID: sess.SessionID, After: int64Ptr(0)})
	if err != nil {
		t.Fatalf("final session events: %v", err)
	}
	if att.Cursor != evs.NextCursor {
		t.Fatalf("cursor mismatch: attach=%d events=%d", att.Cursor, evs.NextCursor)
	}
	for i, ev := range evs.Events {
		if ev.Seq != int64(i+1) {
			t.Fatalf("session event[%d].Seq = %d, want %d", i, ev.Seq, i+1)
		}
	}
	if winnerRole == "intervene" {
		if att.Status != harness.SessionStatusIdle || att.Run.Status != harness.StatusSucceeded || att.Run.Commands != 1 {
			t.Fatalf("unexpected state when intervene won: %+v", att)
		}
	} else {
		if att.Status != harness.SessionStatusPaused || att.Run.Status != harness.StatusBlocked || att.Run.Commands != 0 {
			t.Fatalf("unexpected state when pause won: %+v", att)
		}
	}
	// Verify JSON marshals cleanly.
	if _, err := json.Marshal(att); err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
}

func TestSessionMultiProcessWorkerHelper(t *testing.T) {
	if os.Getenv("PAWN_SMP_HELPER") != "1" {
		return
	}
	ctx := context.Background()
	svc := harness.NewService(os.Getenv("PAWN_DB"))
	defer func() { _ = svc.Close() }()

	role := os.Getenv("PAWN_SMP_ROLE")
	var err error
	if role == "pause" {
		_, err = svc.SessionPause(ctx, harness.SessionControlRequest{
			SessionID:        os.Getenv("PAWN_SMP_SESSION_ID"),
			RequestID:        os.Getenv("PAWN_SMP_REQ_ID"),
			ExpectedRevision: intPtr(2),
		})
	} else {
		_, err = svc.Intervene(ctx, harness.InterveneRequest{
			RunID:            os.Getenv("PAWN_SMP_RUN_ID"),
			RequestID:        os.Getenv("PAWN_SMP_REQ_ID"),
			ExpectedRevision: intPtr(1),
			Gold:             intPtr(5),
		})
	}
	if err != nil {
		os.Exit(harness.ExitCode(err))
	}
	os.Exit(0)
}
