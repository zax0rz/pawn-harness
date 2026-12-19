package harness

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeShopSession struct {
	mu             sync.Mutex
	beforeBuy      func() error
	preBuyEvidence DarkPawnsShopDecisionEvidence
	shopFn         func(ctx context.Context, beforeBuy func() error) (DarkPawnsShopResult, error)
	closed         atomic.Bool
	closeCnt       atomic.Int32
}

func (f *fakeShopSession) SetBeforeBuy(fn func() error) {
	f.mu.Lock()
	f.beforeBuy = fn
	f.mu.Unlock()
}

func (f *fakeShopSession) PreBuyDecisionEvidence() DarkPawnsShopDecisionEvidence {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.preBuyEvidence
}

func (f *fakeShopSession) setPreBuyEvidence(ev DarkPawnsShopDecisionEvidence) {
	f.mu.Lock()
	f.preBuyEvidence = ev
	f.mu.Unlock()
}

func (f *fakeShopSession) Shop(ctx context.Context) (DarkPawnsShopResult, error) {
	f.mu.Lock()
	bb := f.beforeBuy
	f.mu.Unlock()
	return f.shopFn(ctx, bb)
}

func (f *fakeShopSession) Close() error {
	f.closed.Store(true)
	f.closeCnt.Add(1)
	return nil
}

type fakeShopAdapter struct {
	charName   string
	connectCnt atomic.Int32
	buyCnt     atomic.Int32
	connectFn  func(ctx context.Context) (DarkPawnsSession, error)
}

func (a *fakeShopAdapter) CharacterName() string {
	return a.charName
}

func (a *fakeShopAdapter) Connect(ctx context.Context) (DarkPawnsSession, error) {
	a.connectCnt.Add(1)
	return a.connectFn(ctx)
}

func verifiedResult(goldBefore, price int) DarkPawnsShopResult {
	return DarkPawnsShopResult{
		Status:           StatusSucceeded,
		Reason:           ReasonObjectiveCompleted,
		Price:            price,
		PriceKnown:       true,
		GoldBefore:       goldBefore,
		GoldBeforeKnown:  true,
		GoldAfter:        goldBefore - price,
		GoldAfterKnown:   true,
		BreadBefore:      0,
		BreadBeforeKnown: true,
		BreadAfter:       1,
		BreadAfterKnown:  true,
		RoomBefore:       8036,
		RoomBeforeKnown:  true,
		RoomAfter:        8036,
		RoomAfterKnown:   true,
		BuySent:          true,
		ModelInvoked:     true,
		ModelID:          "local-test-model",
		ParsedKey:        ActionBuyBread,
		PromptDigest:     strings.Repeat("a", 64),
		Commands:         []string{"look", "list", "look", "buy bread", "inventory", "score"},
	}
}

func shopEventTypes(evs []SessionEvent) []string {
	out := make([]string, 0, len(evs))
	for _, ev := range evs {
		out = append(out, ev.Type)
	}
	return out
}

func countShopEventType(evs []SessionEvent, typ string) int {
	n := 0
	for _, ev := range evs {
		if ev.Type == typ {
			n++
		}
	}
	return n
}

func TestSessionShopContractValidationIdempotencyAndInterveneIsolation(t *testing.T) {
	ctx := context.Background()
	svc, _ := newWorkerTestService(t)

	adapter := &fakeShopAdapter{
		charName: "scout",
		connectFn: func(ctx context.Context) (DarkPawnsSession, error) {
			return &fakeShopSession{
				shopFn: func(ctx context.Context, beforeBuy func() error) (DarkPawnsShopResult, error) {
					if err := beforeBuy(); err != nil {
						return DarkPawnsShopResult{Status: StatusBlocked, Reason: "before_buy_hook_failed"}, err
					}
					return verifiedResult(28, 3), nil
				},
			}, nil
		},
	}

	// Start idle session.
	started, err := svc.SessionStart(ctx, SessionStartRequest{
		RequestID:   "ss-start",
		CharacterID: "scout",
	})
	if err != nil {
		t.Fatalf("SessionStart: %v", err)
	}

	// Validation errors -> invalid (exit 2).
	if _, err := svc.SessionShop(ctx, SessionShopRequest{RequestID: "e1", ExpectedRevision: bgIntPtr(1)}); ExitCode(err) != 2 {
		t.Fatalf("missing session_id: want exit 2, got %v", err)
	}
	if _, err := svc.SessionShop(ctx, SessionShopRequest{SessionID: started.SessionID, ExpectedRevision: bgIntPtr(1)}); ExitCode(err) != 2 {
		t.Fatalf("missing request_id: want exit 2, got %v", err)
	}
	if _, err := svc.SessionShop(ctx, SessionShopRequest{SessionID: started.SessionID, RequestID: "e3"}); ExitCode(err) != 2 {
		t.Fatalf("missing expected_revision: want exit 2, got %v", err)
	}
	if _, err := svc.SessionShop(ctx, SessionShopRequest{SessionID: started.SessionID, RequestID: "e4", ExpectedRevision: bgIntPtr(0)}); ExitCode(err) != 2 {
		t.Fatalf("zero expected_revision: want exit 2, got %v", err)
	}
	if _, err := svc.SessionShop(ctx, SessionShopRequest{SessionID: "ses_missing", RequestID: "e5", ExpectedRevision: bgIntPtr(1)}); ExitCode(err) != 2 {
		t.Fatalf("unknown session: want exit 2, got %v", err)
	}

	// Stale revision -> conflict (exit 4).
	if _, err := svc.SessionShop(ctx, SessionShopRequest{SessionID: started.SessionID, RequestID: "e6", ExpectedRevision: bgIntPtr(9)}); ExitCode(err) != 4 {
		t.Fatalf("stale revision: want exit 4, got %v", err)
	}

	// Queue shop via session.shop: no inline game I/O!
	svc.SetDarkPawnsAdapter(adapter)
	queued, err := svc.SessionShop(ctx, SessionShopRequest{
		SessionID:        started.SessionID,
		RequestID:        "ss-shop-1",
		ExpectedRevision: bgIntPtr(1),
	})
	if err != nil {
		t.Fatalf("SessionShop: %v", err)
	}
	if adapter.connectCnt.Load() != 0 {
		t.Fatalf("session.shop must never perform inline game I/O, connectCnt=%d", adapter.connectCnt.Load())
	}
	if queued.Status != SessionStatusActive || queued.Revision != 2 || queued.RunID == "" || queued.Run == nil {
		t.Fatalf("unexpected queued snapshot: %+v", queued)
	}
	if queued.Run.Status != StatusQueued || queued.Run.Fixture != FixtureDarkPawns || queued.Run.Objective != ObjectiveBuyBread || queued.Run.Commands != 0 {
		t.Fatalf("unexpected queued run: %+v", queued.Run)
	}

	// Second session.shop while active -> conflict.
	if _, err := svc.SessionShop(ctx, SessionShopRequest{
		SessionID:        started.SessionID,
		RequestID:        "ss-shop-2",
		ExpectedRevision: bgIntPtr(2),
	}); ExitCode(err) != 4 {
		t.Fatalf("session.shop while active: want exit 4, got %v", err)
	}

	// Session-bound shop CANNOT be advanced via fixture intervene!
	if _, err := svc.Intervene(ctx, InterveneRequest{
		RunID:            queued.RunID,
		RequestID:        "ss-intervene-reject",
		ExpectedRevision: bgIntPtr(1),
		Gold:             bgIntPtr(10),
	}); ExitCode(err) != 4 {
		t.Fatalf("fixture intervene on shop run must fail with conflict (exit 4), got %v", err)
	}

	// Drain via worker -> succeeds and returns to idle.
	stats, err := svc.DrainBackground(ctx)
	if err != nil || stats.ShopSucceeded != 1 {
		t.Fatalf("DrainBackground: stats=%+v err=%v", stats, err)
	}

	// Exact retry of session.shop returns the ORIGINAL queued snapshot (idempotency!).
	retry, err := svc.SessionShop(ctx, SessionShopRequest{
		SessionID:        started.SessionID,
		RequestID:        "ss-shop-1",
		ExpectedRevision: bgIntPtr(1),
	})
	if err != nil {
		t.Fatalf("idempotent retry failed: %v", err)
	}
	if !reflect.DeepEqual(retry, queued) {
		t.Fatalf("idempotent retry mismatch:\ngot:  %+v\nwant: %+v", retry, queued)
	}

	// Conflicting reuse of request_id -> conflict.
	if _, err := svc.SessionShop(ctx, SessionShopRequest{
		SessionID:        started.SessionID,
		RequestID:        "ss-shop-1",
		ExpectedRevision: bgIntPtr(5),
	}); ExitCode(err) != 4 {
		t.Fatalf("conflicting request_id reuse: want exit 4, got %v", err)
	}
}

func TestShopWorkerOptInAndCharacterMatchBeforeLogin(t *testing.T) {
	ctx := context.Background()
	svc, _ := newWorkerTestService(t)

	// Start session for "alice" and queue shop.
	sess, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "opt-s1", CharacterID: "alice"})
	if err != nil {
		t.Fatalf("SessionStart: %v", err)
	}
	queued, err := svc.SessionShop(ctx, SessionShopRequest{
		SessionID:        sess.SessionID,
		RequestID:        "opt-shop-1",
		ExpectedRevision: bgIntPtr(1),
	})
	if err != nil {
		t.Fatalf("SessionShop: %v", err)
	}

	// Also create a fixture background session for "fixture_bot" to confirm isolation.
	fixSess, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "opt-fs1", CharacterID: "fixture_bot"})
	if err != nil {
		t.Fatalf("SessionStart fixture: %v", err)
	}
	if _, err := svc.Assign(ctx, AssignRequest{
		RequestID:               "opt-fa1",
		CharacterID:             "fixture_bot",
		Objective:               ObjectiveBuyBread,
		SessionID:               fixSess.SessionID,
		ExpectedSessionRevision: bgIntPtr(1),
		Background:              &BackgroundConfig{FixtureGold: bgIntPtr(5)},
	}); err != nil {
		t.Fatalf("Assign fixture bg: %v", err)
	}

	// Without opt-in (adapter == nil): fixture background drains, shop job is NEVER touched.
	stats, err := svc.DrainBackground(ctx)
	if err != nil {
		t.Fatalf("DrainBackground without opt-in: %v", err)
	}
	if stats.Consumed != 1 || stats.ShopSucceeded != 0 || stats.ShopBlocked != 0 || stats.ShopUnknown != 0 {
		t.Fatalf("unexpected stats without opt-in: %+v", stats)
	}
	att, err := svc.SessionAttach(ctx, SessionAttachRequest{SessionID: sess.SessionID})
	if err != nil {
		t.Fatalf("SessionAttach: %v", err)
	}
	if att.Status != SessionStatusActive || att.Run == nil || att.Run.Status != StatusQueued || att.RunID != queued.RunID {
		t.Fatalf("shop job must remain untouched without opt-in: %+v", att)
	}

	// With opt-in configured for wrong character ("bob" != "alice"): MUST NOT login!
	adapter := &fakeShopAdapter{
		charName: "bob",
		connectFn: func(ctx context.Context) (DarkPawnsSession, error) {
			t.Fatalf("Connect must never be called when character_id != DP_CHAR_NAME")
			return nil, nil
		},
	}
	svc.SetDarkPawnsAdapter(adapter)

	stats, err = svc.DrainBackground(ctx)
	if err != nil {
		t.Fatalf("DrainBackground char mismatch: %v", err)
	}
	if stats.ShopBlocked != 1 || adapter.connectCnt.Load() != 0 {
		t.Fatalf("expected 1 blocked with 0 connects, got stats=%+v connects=%d", stats, adapter.connectCnt.Load())
	}

	att, err = svc.SessionAttach(ctx, SessionAttachRequest{SessionID: sess.SessionID})
	if err != nil {
		t.Fatalf("SessionAttach after mismatch: %v", err)
	}
	if att.Status != SessionStatusIdle || att.Run == nil || att.Run.Status != StatusBlocked || att.Run.Reason != ReasonCharacterMismatch || att.Run.Commands != 0 {
		t.Fatalf("unexpected mismatch snapshot: %+v", att)
	}
	evs, err := svc.SessionEvents(ctx, SessionEventsRequest{SessionID: sess.SessionID})
	if err != nil {
		t.Fatalf("SessionEvents: %v", err)
	}
	wantTypes := []string{EventSessionStarted, EventShopQueued, EventShopClaimed, EventShopBlocked, EventSessionIdle}
	if !reflect.DeepEqual(shopEventTypes(evs.Events), wantTypes) {
		t.Fatalf("mismatch event types = %v, want %v", shopEventTypes(evs.Events), wantTypes)
	}
}

func TestShopWorkerVerifiedSuccessAndSanitizedPersistence(t *testing.T) {
	ctx := context.Background()
	svc, dbPath := newWorkerTestService(t)

	var sessHandle *fakeShopSession
	adapter := &fakeShopAdapter{
		charName: "scout",
		connectFn: func(ctx context.Context) (DarkPawnsSession, error) {
			sessHandle = &fakeShopSession{
				shopFn: func(ctx context.Context, beforeBuy func() error) (DarkPawnsShopResult, error) {
					if err := beforeBuy(); err != nil {
						return DarkPawnsShopResult{Status: StatusBlocked, Reason: "before_buy_hook_failed"}, err
					}
					res := verifiedResult(28, 3)
					// Inject adversarial unsanitized values to verify allowlist filtering.
					res.Commands = append(res.Commands, "drop table runs; raw-secret-cmd")
					res.ModelID = "valid-model-1"
					return res, nil
				},
			}
			return sessHandle, nil
		},
	}
	svc.SetDarkPawnsAdapter(adapter)

	started, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "ok-s1", CharacterID: "scout"})
	if err != nil {
		t.Fatalf("SessionStart: %v", err)
	}
	queued, err := svc.SessionShop(ctx, SessionShopRequest{
		SessionID:        started.SessionID,
		RequestID:        "ok-shop-1",
		ExpectedRevision: bgIntPtr(1),
	})
	if err != nil {
		t.Fatalf("SessionShop: %v", err)
	}

	stats, err := svc.DrainBackground(ctx)
	if err != nil || stats.ShopSucceeded != 1 {
		t.Fatalf("DrainBackground: stats=%+v err=%v", stats, err)
	}
	if sessHandle == nil || !sessHandle.closed.Load() {
		t.Fatalf("expected child session to be closed after Shop")
	}

	att, err := svc.SessionAttach(ctx, SessionAttachRequest{SessionID: started.SessionID})
	if err != nil {
		t.Fatalf("SessionAttach: %v", err)
	}
	if att.Status != SessionStatusIdle || att.RunID != queued.RunID || att.Run == nil {
		t.Fatalf("unexpected attach: %+v", att)
	}
	if att.Run.Status != StatusSucceeded || att.Run.Reason != ReasonObjectiveCompleted || att.Run.Commands != 1 || att.Run.State.Bread != 1 || !att.Run.State.GoldKnown || *att.Run.State.Gold != 25 || att.Run.State.BreadPrice != 3 {
		t.Fatalf("unexpected succeeded run: %+v", att.Run)
	}

	evs, err := svc.SessionEvents(ctx, SessionEventsRequest{SessionID: started.SessionID})
	if err != nil {
		t.Fatalf("SessionEvents: %v", err)
	}
	wantTypes := []string{
		EventSessionStarted,
		EventShopQueued,
		EventShopClaimed,
		EventShopPurchasePending,
		EventShopSucceeded,
		EventSessionIdle,
	}
	if !reflect.DeepEqual(shopEventTypes(evs.Events), wantTypes) {
		t.Fatalf("event types = %v, want %v", shopEventTypes(evs.Events), wantTypes)
	}

	// Verify no adversarial command/text leaked into SQLite.
	rev, err := svc.Review(ctx, ReviewRequest{RunID: queued.RunID})
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	for _, ev := range rev.Events {
		if strings.Contains(ev.Summary, "raw-secret-cmd") {
			t.Fatalf("leaked raw command into summary: %+v", ev)
		}
		if cmds, ok := ev.Data["commands"].([]any); ok {
			for _, c := range cmds {
				if strings.Contains(c.(string), "raw-secret-cmd") {
					t.Fatalf("leaked unsanitized command into event data: %+v", ev.Data)
				}
			}
		}
	}

	// Second drain pass does nothing (at most once).
	stats2, err := svc.DrainBackground(ctx)
	if err != nil || stats2.anyWork() || adapter.connectCnt.Load() != 1 {
		t.Fatalf("second drain must not retry: stats=%+v err=%v connects=%d", stats2, err, adapter.connectCnt.Load())
	}

	// Reopen DB from disk to confirm durability.
	svc2 := NewService(dbPath)
	defer func() { _ = svc2.Close() }()
	att2, err := svc2.SessionAttach(ctx, SessionAttachRequest{SessionID: started.SessionID})
	if err != nil || !reflect.DeepEqual(att2, att) {
		t.Fatalf("persisted snapshot mismatch after reopen: err=%v got=%+v want=%+v", err, att2, att)
	}
}

func TestShopWorkerDefinitiveBlockedAllowsSubsequentShop(t *testing.T) {
	ctx := context.Background()
	svc, _ := newWorkerTestService(t)

	attempt := 0
	adapter := &fakeShopAdapter{
		charName: "scout",
		connectFn: func(ctx context.Context) (DarkPawnsSession, error) {
			attempt++
			cur := attempt
			return &fakeShopSession{
				shopFn: func(ctx context.Context, beforeBuy func() error) (DarkPawnsShopResult, error) {
					if cur == 1 {
						// Definitive no-spend before beforeBuy: insufficient gold.
						return DarkPawnsShopResult{
							Status:           StatusBlocked,
							Reason:           ReasonInsufficientGold,
							Price:            3,
							PriceKnown:       true,
							GoldBefore:       1,
							GoldBeforeKnown:  true,
							BreadBefore:      0,
							BreadBeforeKnown: true,
							BuySent:          false,
							Commands:         []string{"look", "list"},
						}, nil
					}
					if err := beforeBuy(); err != nil {
						return DarkPawnsShopResult{Status: StatusBlocked, Reason: "before_buy_hook_failed"}, err
					}
					return verifiedResult(10, 3), nil
				},
			}, nil
		},
	}
	svc.SetDarkPawnsAdapter(adapter)

	sess, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "blk-s1", CharacterID: "scout"})
	if err != nil {
		t.Fatalf("SessionStart: %v", err)
	}
	if _, err := svc.SessionShop(ctx, SessionShopRequest{SessionID: sess.SessionID, RequestID: "blk-shop-1", ExpectedRevision: bgIntPtr(1)}); err != nil {
		t.Fatalf("SessionShop 1: %v", err)
	}

	stats, err := svc.DrainBackground(ctx)
	if err != nil || stats.ShopBlocked != 1 {
		t.Fatalf("DrainBackground 1: stats=%+v err=%v", stats, err)
	}
	att1, err := svc.SessionAttach(ctx, SessionAttachRequest{SessionID: sess.SessionID})
	if err != nil {
		t.Fatalf("SessionAttach 1: %v", err)
	}
	if att1.Status != SessionStatusIdle || att1.Run == nil || att1.Run.Status != StatusBlocked || att1.Run.Reason != ReasonInsufficientGold || att1.Run.Commands != 0 {
		t.Fatalf("unexpected blocked snapshot: %+v", att1)
	}

	// Operator can queue a new shop after definitive no-spend!
	if _, err := svc.SessionShop(ctx, SessionShopRequest{
		SessionID:        sess.SessionID,
		RequestID:        "blk-shop-2",
		ExpectedRevision: bgIntPtr(att1.Revision),
	}); err != nil {
		t.Fatalf("SessionShop 2 after definitive blocked failed: %v", err)
	}
	stats2, err := svc.DrainBackground(ctx)
	if err != nil || stats2.ShopSucceeded != 1 {
		t.Fatalf("DrainBackground 2: stats=%+v err=%v", stats2, err)
	}
	att2, err := svc.SessionAttach(ctx, SessionAttachRequest{SessionID: sess.SessionID})
	if err != nil || att2.Status != SessionStatusIdle || att2.Run == nil || att2.Run.Status != StatusSucceeded || att2.Run.State.Bread != 1 {
		t.Fatalf("unexpected second run snapshot: err=%v snap=%+v", err, att2)
	}
}

func TestShopWorkerPauseStopBeforeClaimAndFenceBeforeSpend(t *testing.T) {
	t.Run("pause_and_resume_before_claim", func(t *testing.T) {
		ctx := context.Background()
		svc, _ := newWorkerTestService(t)
		adapter := &fakeShopAdapter{
			charName: "scout",
			connectFn: func(ctx context.Context) (DarkPawnsSession, error) {
				return &fakeShopSession{
					shopFn: func(ctx context.Context, beforeBuy func() error) (DarkPawnsShopResult, error) {
						if err := beforeBuy(); err != nil {
							return DarkPawnsShopResult{Status: StatusBlocked, Reason: "before_buy_hook_failed"}, err
						}
						return verifiedResult(20, 3), nil
					},
				}, nil
			},
		}
		svc.SetDarkPawnsAdapter(adapter)

		s, _ := svc.SessionStart(ctx, SessionStartRequest{RequestID: "p-s1", CharacterID: "scout"})
		q, _ := svc.SessionShop(ctx, SessionShopRequest{SessionID: s.SessionID, RequestID: "p-shop", ExpectedRevision: bgIntPtr(1)})
		p, err := svc.SessionPause(ctx, SessionControlRequest{SessionID: s.SessionID, RequestID: "p-pause", ExpectedRevision: bgIntPtr(q.Revision)})
		if err != nil {
			t.Fatalf("SessionPause: %v", err)
		}

		// Worker must skip paused session without claiming or mutating.
		stats, err := svc.DrainBackground(ctx)
		if err != nil || stats.anyWork() || adapter.connectCnt.Load() != 0 {
			t.Fatalf("worker must skip paused shop: stats=%+v err=%v connects=%d", stats, err, adapter.connectCnt.Load())
		}

		// Resume makes it eligible again without inline execution.
		if _, err := svc.SessionResume(ctx, SessionControlRequest{SessionID: s.SessionID, RequestID: "p-resume", ExpectedRevision: bgIntPtr(p.Revision)}); err != nil {
			t.Fatalf("SessionResume: %v", err)
		}
		if adapter.connectCnt.Load() != 0 {
			t.Fatalf("SessionResume must not execute shop inline")
		}

		stats, err = svc.DrainBackground(ctx)
		if err != nil || stats.ShopSucceeded != 1 {
			t.Fatalf("DrainBackground after resume: stats=%+v err=%v", stats, err)
		}
	})

	t.Run("stop_before_claim_cancels_cleanly", func(t *testing.T) {
		ctx := context.Background()
		svc, _ := newWorkerTestService(t)
		adapter := &fakeShopAdapter{
			charName: "scout",
			connectFn: func(ctx context.Context) (DarkPawnsSession, error) {
				t.Fatalf("Connect must never be called after stop before claim")
				return nil, nil
			},
		}
		svc.SetDarkPawnsAdapter(adapter)

		s, _ := svc.SessionStart(ctx, SessionStartRequest{RequestID: "sc-s1", CharacterID: "scout"})
		q, _ := svc.SessionShop(ctx, SessionShopRequest{SessionID: s.SessionID, RequestID: "sc-shop", ExpectedRevision: bgIntPtr(1)})
		stopped, err := svc.SessionStop(ctx, SessionControlRequest{SessionID: s.SessionID, RequestID: "sc-stop", ExpectedRevision: bgIntPtr(q.Revision)})
		if err != nil {
			t.Fatalf("SessionStop: %v", err)
		}
		if stopped.Status != SessionStatusStopped || stopped.Run == nil || stopped.Run.Status != StatusCancelled || stopped.Run.Reason != ReasonSessionStopped {
			t.Fatalf("unexpected stopped snapshot: %+v", stopped)
		}

		stats, err := svc.DrainBackground(ctx)
		if err != nil || stats.anyWork() || adapter.connectCnt.Load() != 0 {
			t.Fatalf("worker must not run cancelled shop: stats=%+v err=%v connects=%d", stats, err, adapter.connectCnt.Load())
		}

		// No uncertainty -> a fresh session for scout can still queue a shop!
		s2, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "sc-s2", CharacterID: "scout"})
		if err != nil {
			t.Fatalf("SessionStart 2: %v", err)
		}
		if _, err := svc.SessionShop(ctx, SessionShopRequest{SessionID: s2.SessionID, RequestID: "sc-shop-2", ExpectedRevision: bgIntPtr(1)}); err != nil {
			t.Fatalf("SessionShop on fresh session after clean pre-claim stop failed: %v", err)
		}
	})

	for _, action := range []string{"pause", "stop"} {
		t.Run(action+"_after_claim_fences_before_spend", func(t *testing.T) {
			ctx := context.Background()
			svc, _ := newWorkerTestService(t)

			var buyCalls atomic.Int32
			inPreSpend := make(chan struct{})
			proceedToBeforeBuy := make(chan struct{})

			adapter := &fakeShopAdapter{
				charName: "scout",
				connectFn: func(ctx context.Context) (DarkPawnsSession, error) {
					return &fakeShopSession{
						shopFn: func(ctx context.Context, beforeBuy func() error) (DarkPawnsShopResult, error) {
							close(inPreSpend)
							<-proceedToBeforeBuy
							if err := beforeBuy(); err != nil {
								return DarkPawnsShopResult{Status: StatusBlocked, Reason: "before_buy_hook_failed", BuySent: false}, err
							}
							buyCalls.Add(1)
							return verifiedResult(20, 3), nil
						},
					}, nil
				},
			}
			svc.SetDarkPawnsAdapter(adapter)

			s, _ := svc.SessionStart(ctx, SessionStartRequest{RequestID: "f-s1-" + action, CharacterID: "scout"})
			_, _ = svc.SessionShop(ctx, SessionShopRequest{SessionID: s.SessionID, RequestID: "f-shop-" + action, ExpectedRevision: bgIntPtr(1)})

			done := make(chan WorkerDrainStats, 1)
			go func() {
				st, _ := svc.DrainBackground(ctx)
				done <- st
			}()

			<-inPreSpend
			att, err := svc.SessionAttach(ctx, SessionAttachRequest{SessionID: s.SessionID})
			if err != nil {
				t.Fatalf("SessionAttach: %v", err)
			}
			if action == "pause" {
				if _, err := svc.SessionPause(ctx, SessionControlRequest{SessionID: s.SessionID, RequestID: "f-ctrl-" + action, ExpectedRevision: bgIntPtr(att.Revision)}); err != nil {
					t.Fatalf("SessionPause: %v", err)
				}
			} else {
				if _, err := svc.SessionStop(ctx, SessionControlRequest{SessionID: s.SessionID, RequestID: "f-ctrl-" + action, ExpectedRevision: bgIntPtr(att.Revision)}); err != nil {
					t.Fatalf("SessionStop: %v", err)
				}
			}
			close(proceedToBeforeBuy)

			stats := <-done
			if stats.ShopBlocked != 1 || buyCalls.Load() != 0 {
				t.Fatalf("expected fenced shop.blocked with 0 buys, got stats=%+v buys=%d", stats, buyCalls.Load())
			}

			finalAtt, err := svc.SessionAttach(ctx, SessionAttachRequest{SessionID: s.SessionID})
			if err != nil {
				t.Fatalf("SessionAttach final: %v", err)
			}
			wantSessStatus := SessionStatusIdle
			wantReason := ReasonSessionPaused
			if action == "stop" {
				wantSessStatus = SessionStatusStopped
				wantReason = ReasonSessionStopped
			}
			if finalAtt.Status != wantSessStatus || finalAtt.Run == nil || finalAtt.Run.Status != StatusBlocked || finalAtt.Run.Reason != wantReason || finalAtt.Run.Commands != 0 {
				t.Fatalf("unexpected final snapshot for %s: %+v", action, finalAtt)
			}

			evs, err := svc.SessionEvents(ctx, SessionEventsRequest{SessionID: s.SessionID})
			if err != nil {
				t.Fatalf("SessionEvents: %v", err)
			}
			for _, ev := range evs.Events {
				if ev.Type == EventShopPurchasePending || ev.Type == EventShopSucceeded {
					t.Fatalf("fenced %s must never emit %s", action, ev.Type)
				}
			}
		})
	}
}

func TestShopWorkerManualStopAfterReservationPreservesUncertainty(t *testing.T) {
	ctx := context.Background()
	svc, _ := newWorkerTestService(t)

	afterPending := make(chan struct{})
	releaseBuy := make(chan struct{})

	adapter := &fakeShopAdapter{
		charName: "scout",
		connectFn: func(ctx context.Context) (DarkPawnsSession, error) {
			return &fakeShopSession{
				shopFn: func(ctx context.Context, beforeBuy func() error) (DarkPawnsShopResult, error) {
					if err := beforeBuy(); err != nil {
						return DarkPawnsShopResult{Status: StatusBlocked, Reason: "before_buy_hook_failed"}, err
					}
					close(afterPending)
					<-releaseBuy
					// Even if the buy call eventually gets a verified receipt after manual stop,
					// manual stop after reservation MUST preserve uncertainty!
					return verifiedResult(20, 3), nil
				},
			}, nil
		},
	}
	svc.SetDarkPawnsAdapter(adapter)

	s, _ := svc.SessionStart(ctx, SessionStartRequest{RequestID: "res-s1", CharacterID: "scout"})
	_, _ = svc.SessionShop(ctx, SessionShopRequest{SessionID: s.SessionID, RequestID: "res-shop", ExpectedRevision: bgIntPtr(1)})

	done := make(chan WorkerDrainStats, 1)
	go func() {
		st, _ := svc.DrainBackground(ctx)
		done <- st
	}()

	<-afterPending
	attPending, err := svc.SessionAttach(ctx, SessionAttachRequest{SessionID: s.SessionID})
	if err != nil || attPending.Run == nil || attPending.Run.Status != StatusPurchasePending {
		t.Fatalf("expected purchase_pending run before stop: err=%v snap=%+v", err, attPending)
	}

	stopped, err := svc.SessionStop(ctx, SessionControlRequest{
		SessionID:        s.SessionID,
		RequestID:        "res-stop",
		ExpectedRevision: bgIntPtr(attPending.Revision),
	})
	if err != nil {
		t.Fatalf("SessionStop after purchase_pending: %v", err)
	}
	if stopped.Status != SessionStatusStopped || stopped.Run == nil || stopped.Run.Status != StatusUnknown {
		t.Fatalf("manual stop after reservation MUST preserve uncertainty (run.status=unknown), got %+v", stopped)
	}

	close(releaseBuy)
	<-done

	// Verify uncertainty is STILL preserved after worker completes.
	attAfter, err := svc.SessionAttach(ctx, SessionAttachRequest{SessionID: s.SessionID})
	if err != nil || attAfter.Status != SessionStatusStopped || attAfter.Run == nil || attAfter.Run.Status != StatusUnknown || attAfter.Run.State.Bread != 0 {
		t.Fatalf("uncertainty was overwritten after worker returned: err=%v snap=%+v", err, attAfter)
	}

	// Uncertainty MUST block new automatic spending even on a brand new session in the same DB!
	s2, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "res-s2", CharacterID: "scout"})
	if err != nil {
		t.Fatalf("SessionStart 2: %v", err)
	}
	if _, err := svc.SessionShop(ctx, SessionShopRequest{
		SessionID:        s2.SessionID,
		RequestID:        "res-shop-2",
		ExpectedRevision: bgIntPtr(1),
	}); ExitCode(err) != 4 {
		t.Fatalf("new session.shop after uncertain outcome MUST be rejected with conflict (exit 4), got %v", err)
	}
}

func TestShopWorkerAmbiguousReceiptNoFabricationAndBlocksRetry(t *testing.T) {
	ctx := context.Background()
	svc, _ := newWorkerTestService(t)

	adapter := &fakeShopAdapter{
		charName: "scout",
		connectFn: func(ctx context.Context) (DarkPawnsSession, error) {
			return &fakeShopSession{
				shopFn: func(ctx context.Context, beforeBuy func() error) (DarkPawnsShopResult, error) {
					if err := beforeBuy(); err != nil {
						return DarkPawnsShopResult{Status: StatusBlocked, Reason: "before_buy_hook_failed"}, err
					}
					return DarkPawnsShopResult{
						Status:           StatusUnknown,
						Reason:           "receipt_unconfirmed",
						Price:            3,
						PriceKnown:       true,
						GoldBefore:       28,
						GoldBeforeKnown:  true,
						BreadBefore:      0,
						BreadBeforeKnown: true,
						BuySent:          true,
						Commands:         []string{"look", "list", "look", "buy bread", "inventory", "score"},
					}, UnavailableError("purchase receipt could not be verified")
				},
			}, nil
		},
	}
	svc.SetDarkPawnsAdapter(adapter)

	s, _ := svc.SessionStart(ctx, SessionStartRequest{RequestID: "amb-s1", CharacterID: "scout"})
	_, _ = svc.SessionShop(ctx, SessionShopRequest{SessionID: s.SessionID, RequestID: "amb-shop", ExpectedRevision: bgIntPtr(1)})

	stats, err := svc.DrainBackground(ctx)
	if err != nil || stats.ShopUnknown != 1 {
		t.Fatalf("DrainBackground: stats=%+v err=%v", stats, err)
	}

	att, err := svc.SessionAttach(ctx, SessionAttachRequest{SessionID: s.SessionID})
	if err != nil {
		t.Fatalf("SessionAttach: %v", err)
	}
	if att.Status != SessionStatusActive || att.Run == nil || att.Run.Status != StatusUnknown || att.Run.Reason != "receipt_unconfirmed" || att.Run.State.Bread != 0 {
		t.Fatalf("unexpected ambiguous snapshot: %+v", att)
	}

	// Second drain pass MUST NOT retry.
	stats2, err := svc.DrainBackground(ctx)
	if err != nil || stats2.anyWork() || adapter.connectCnt.Load() != 1 {
		t.Fatalf("worker retried after unknown outcome: stats=%+v err=%v connects=%d", stats2, err, adapter.connectCnt.Load())
	}

	// Stop session -> run MUST stay unknown, not cancelled; new session CANNOT shop.
	stopped, err := svc.SessionStop(ctx, SessionControlRequest{SessionID: s.SessionID, RequestID: "amb-stop", ExpectedRevision: bgIntPtr(att.Revision)})
	if err != nil || stopped.Run == nil || stopped.Run.Status != StatusUnknown {
		t.Fatalf("stop after unknown must preserve unknown: err=%v snap=%+v", err, stopped)
	}
	s2, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "amb-s2", CharacterID: "scout"})
	if err != nil {
		t.Fatalf("SessionStart 2: %v", err)
	}
	if _, err := svc.SessionShop(ctx, SessionShopRequest{SessionID: s2.SessionID, RequestID: "amb-shop-2", ExpectedRevision: bgIntPtr(1)}); ExitCode(err) != 4 {
		t.Fatalf("uncertainty must block new automatic spending: got %v", err)
	}
}

func TestShopWorkerCrashWindowsRemainReviewableAndNeverAutoRetry(t *testing.T) {
	t.Run("crash_after_claim", func(t *testing.T) {
		ctx := context.Background()
		svc, dbPath := newWorkerTestService(t)

		adapter := &fakeShopAdapter{
			charName: "scout",
			connectFn: func(ctx context.Context) (DarkPawnsSession, error) {
				t.Fatalf("Connect must not run after simulated crash right after claim")
				return nil, nil
			},
		}
		svc.SetDarkPawnsAdapter(adapter)
		svc.afterShopClaim = func(ctx context.Context, runID, claimID string) error {
			return errors.New("simulated worker crash right after claim")
		}

		s, _ := svc.SessionStart(ctx, SessionStartRequest{RequestID: "cc-s1", CharacterID: "scout"})
		_, _ = svc.SessionShop(ctx, SessionShopRequest{SessionID: s.SessionID, RequestID: "cc-shop", ExpectedRevision: bgIntPtr(1)})

		if _, err := svc.DrainBackground(ctx); err == nil {
			t.Fatalf("expected simulated crash error")
		}

		// Simulate fresh restarted worker process opening the same DB.
		svc2 := NewService(dbPath)
		defer func() { _ = svc2.Close() }()
		adapter2 := &fakeShopAdapter{
			charName: "scout",
			connectFn: func(ctx context.Context) (DarkPawnsSession, error) {
				t.Fatalf("restarted worker MUST NOT retry unresolved claim")
				return nil, nil
			},
		}
		svc2.SetDarkPawnsAdapter(adapter2)

		stats, err := svc2.DrainBackground(ctx)
		if err != nil || stats.anyWork() || adapter2.connectCnt.Load() != 0 {
			t.Fatalf("restarted worker retried unresolved claim: stats=%+v err=%v connects=%d", stats, err, adapter2.connectCnt.Load())
		}

		att, err := svc2.SessionAttach(ctx, SessionAttachRequest{SessionID: s.SessionID})
		if err != nil || att.Status != SessionStatusActive || att.Run == nil || att.Run.Status != StatusClaimed {
			t.Fatalf("unresolved claim must remain visible and reviewable: err=%v snap=%+v", err, att)
		}

		// Manual stop of crashed claim keeps uncertainty and blocks future spending!
		stopped, err := svc2.SessionStop(ctx, SessionControlRequest{SessionID: s.SessionID, RequestID: "cc-stop", ExpectedRevision: bgIntPtr(att.Revision)})
		if err != nil || stopped.Run == nil || stopped.Run.Status != StatusUnknown {
			t.Fatalf("stop on crashed claim must preserve uncertainty: err=%v snap=%+v", err, stopped)
		}
		s2, _ := svc2.SessionStart(ctx, SessionStartRequest{RequestID: "cc-s2", CharacterID: "scout"})
		if _, err := svc2.SessionShop(ctx, SessionShopRequest{SessionID: s2.SessionID, RequestID: "cc-shop-2", ExpectedRevision: bgIntPtr(1)}); ExitCode(err) != 4 {
			t.Fatalf("unresolved claim must block new session.shop: got %v", err)
		}
	})

	t.Run("crash_after_purchase_pending", func(t *testing.T) {
		ctx := context.Background()
		svc, dbPath := newWorkerTestService(t)

		adapter := &fakeShopAdapter{
			charName: "scout",
			connectFn: func(ctx context.Context) (DarkPawnsSession, error) {
				return &fakeShopSession{
					shopFn: func(ctx context.Context, beforeBuy func() error) (DarkPawnsShopResult, error) {
						if err := beforeBuy(); err != nil {
							return DarkPawnsShopResult{Status: StatusBlocked, Reason: "before_buy_hook_failed"}, err
						}
						return verifiedResult(20, 3), nil
					},
				}, nil
			},
		}
		svc.SetDarkPawnsAdapter(adapter)
		svc.afterShopPurchasePending = func(ctx context.Context, runID, claimID string) error {
			return errors.New("simulated worker crash right after purchase_pending")
		}

		s, _ := svc.SessionStart(ctx, SessionStartRequest{RequestID: "cp-s1", CharacterID: "scout"})
		_, _ = svc.SessionShop(ctx, SessionShopRequest{SessionID: s.SessionID, RequestID: "cp-shop", ExpectedRevision: bgIntPtr(1)})

		if _, err := svc.DrainBackground(ctx); err == nil {
			t.Fatalf("expected simulated crash error")
		}

		// Restarted worker MUST NOT retry.
		svc2 := NewService(dbPath)
		defer func() { _ = svc2.Close() }()
		adapter2 := &fakeShopAdapter{
			charName: "scout",
			connectFn: func(ctx context.Context) (DarkPawnsSession, error) {
				t.Fatalf("restarted worker MUST NOT retry purchase_pending")
				return nil, nil
			},
		}
		svc2.SetDarkPawnsAdapter(adapter2)

		stats, err := svc2.DrainBackground(ctx)
		if err != nil || stats.anyWork() || adapter2.connectCnt.Load() != 0 {
			t.Fatalf("restarted worker retried purchase_pending: stats=%+v err=%v", stats, err)
		}

		att, err := svc2.SessionAttach(ctx, SessionAttachRequest{SessionID: s.SessionID})
		if err != nil || att.Status != SessionStatusActive || att.Run == nil || att.Run.Status != StatusPurchasePending {
			t.Fatalf("unresolved purchase_pending must remain visible: err=%v snap=%+v", err, att)
		}
	})
}

func TestShopWorkerRacingWorkersAtMostOneAttempt(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "race-shop.db")

	setupSvc := NewService(dbPath)
	defer func() { _ = setupSvc.Close() }()
	s, err := setupSvc.SessionStart(ctx, SessionStartRequest{RequestID: "rw-s1", CharacterID: "scout"})
	if err != nil {
		t.Fatalf("SessionStart: %v", err)
	}
	if _, err := setupSvc.SessionShop(ctx, SessionShopRequest{SessionID: s.SessionID, RequestID: "rw-shop", ExpectedRevision: bgIntPtr(1)}); err != nil {
		t.Fatalf("SessionShop: %v", err)
	}

	var totalConnects atomic.Int32
	var totalBuys atomic.Int32
	const workers = 6

	startGate := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			wSvc := NewService(dbPath)
			defer func() { _ = wSvc.Close() }()
			wSvc.SetDarkPawnsAdapter(&fakeShopAdapter{
				charName: "scout",
				connectFn: func(ctx context.Context) (DarkPawnsSession, error) {
					totalConnects.Add(1)
					return &fakeShopSession{
						shopFn: func(ctx context.Context, beforeBuy func() error) (DarkPawnsShopResult, error) {
							time.Sleep(15 * time.Millisecond)
							if err := beforeBuy(); err != nil {
								return DarkPawnsShopResult{Status: StatusBlocked, Reason: "before_buy_hook_failed"}, err
							}
							totalBuys.Add(1)
							return verifiedResult(28, 3), nil
						},
					}, nil
				},
			})
			<-startGate
			if _, err := wSvc.DrainBackground(ctx); err != nil {
				errs <- err
			}
		}()
	}
	close(startGate)
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("worker error: %v", err)
	}
	if totalConnects.Load() != 1 || totalBuys.Load() != 1 {
		t.Fatalf("racing workers executed more than once: connects=%d buys=%d", totalConnects.Load(), totalBuys.Load())
	}

	att, err := setupSvc.SessionAttach(ctx, SessionAttachRequest{SessionID: s.SessionID})
	if err != nil || att.Status != SessionStatusIdle || att.Run == nil || att.Run.Status != StatusSucceeded || att.Run.Commands != 1 {
		t.Fatalf("unexpected final state after racing workers: err=%v snap=%+v", err, att)
	}
	evs, err := setupSvc.SessionEvents(ctx, SessionEventsRequest{SessionID: s.SessionID})
	if err != nil {
		t.Fatalf("SessionEvents: %v", err)
	}
	if countShopEventType(evs.Events, EventShopClaimed) != 1 || countShopEventType(evs.Events, EventShopPurchasePending) != 1 || countShopEventType(evs.Events, EventShopSucceeded) != 1 {
		t.Fatalf("expected exactly one claimed/purchase_pending/succeeded, got %v", shopEventTypes(evs.Events))
	}
}

func TestShopWorkerCancellationPreBuyAndPostPending(t *testing.T) {
	t.Run("cancel_before_buy_blocks_cleanly", func(t *testing.T) {
		svc, _ := newWorkerTestService(t)
		ctx, cancel := context.WithCancel(context.Background())

		var sessHandle *fakeShopSession
		adapter := &fakeShopAdapter{
			charName: "scout",
			connectFn: func(ctx context.Context) (DarkPawnsSession, error) {
				sessHandle = &fakeShopSession{
					shopFn: func(shopCtx context.Context, beforeBuy func() error) (DarkPawnsShopResult, error) {
						cancel()
						if err := beforeBuy(); err != nil {
							return DarkPawnsShopResult{Status: StatusBlocked, Reason: "before_buy_hook_failed"}, err
						}
						t.Fatalf("beforeBuy must reject after ctx cancel")
						return verifiedResult(20, 3), nil
					},
				}
				return sessHandle, nil
			},
		}
		svc.SetDarkPawnsAdapter(adapter)

		s, _ := svc.SessionStart(context.Background(), SessionStartRequest{RequestID: "cb-s1", CharacterID: "scout"})
		_, _ = svc.SessionShop(context.Background(), SessionShopRequest{SessionID: s.SessionID, RequestID: "cb-shop", ExpectedRevision: bgIntPtr(1)})

		_, _ = svc.DrainBackground(ctx)
		if sessHandle == nil || !sessHandle.closed.Load() {
			t.Fatalf("child session must be closed on cancel")
		}
		att, err := svc.SessionAttach(context.Background(), SessionAttachRequest{SessionID: s.SessionID})
		if err != nil || att.Status != SessionStatusIdle || att.Run == nil || att.Run.Status != StatusBlocked || att.Run.Reason != ReasonContextCancelled {
			t.Fatalf("unexpected pre-buy cancel state: err=%v snap=%+v", err, att)
		}
	})

	t.Run("cancel_after_purchase_pending_records_unknown", func(t *testing.T) {
		svc, _ := newWorkerTestService(t)
		ctx, cancel := context.WithCancel(context.Background())

		var sessHandle *fakeShopSession
		adapter := &fakeShopAdapter{
			charName: "scout",
			connectFn: func(ctx context.Context) (DarkPawnsSession, error) {
				sessHandle = &fakeShopSession{
					shopFn: func(shopCtx context.Context, beforeBuy func() error) (DarkPawnsShopResult, error) {
						if err := beforeBuy(); err != nil {
							return DarkPawnsShopResult{Status: StatusBlocked, Reason: "before_buy_hook_failed"}, err
						}
						cancel()
						return DarkPawnsShopResult{Status: StatusUnknown, Reason: ReasonBuyOutcomeUnknown, BuySent: true}, UnavailableError("cancelled after buy")
					},
				}
				return sessHandle, nil
			},
		}
		svc.SetDarkPawnsAdapter(adapter)

		s, _ := svc.SessionStart(context.Background(), SessionStartRequest{RequestID: "ca-s1", CharacterID: "scout"})
		_, _ = svc.SessionShop(context.Background(), SessionShopRequest{SessionID: s.SessionID, RequestID: "ca-shop", ExpectedRevision: bgIntPtr(1)})

		_, _ = svc.DrainBackground(ctx)
		if sessHandle == nil || !sessHandle.closed.Load() {
			t.Fatalf("child session must be closed on post-pending cancel")
		}
		att, err := svc.SessionAttach(context.Background(), SessionAttachRequest{SessionID: s.SessionID})
		if err != nil || att.Status != SessionStatusActive || att.Run == nil || att.Run.Status != StatusUnknown {
			t.Fatalf("unexpected post-pending cancel state: err=%v snap=%+v", err, att)
		}
	})
}

func TestShopWorkerDoesNotHoldSQLiteLockDuringNetworkIO(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "nolock.db")

	workerSvc := NewService(dbPath)
	defer func() { _ = workerSvc.Close() }()
	clientSvc := NewService(dbPath)
	defer func() { _ = clientSvc.Close() }()

	inNetworkIO := make(chan struct{})
	releaseNetworkIO := make(chan struct{})

	workerSvc.SetDarkPawnsAdapter(&fakeShopAdapter{
		charName: "scout",
		connectFn: func(ctx context.Context) (DarkPawnsSession, error) {
			return &fakeShopSession{
				shopFn: func(ctx context.Context, beforeBuy func() error) (DarkPawnsShopResult, error) {
					close(inNetworkIO)
					<-releaseNetworkIO
					if err := beforeBuy(); err != nil {
						return DarkPawnsShopResult{Status: StatusBlocked, Reason: "before_buy_hook_failed"}, err
					}
					return verifiedResult(20, 3), nil
				},
			}, nil
		},
	})

	s, _ := clientSvc.SessionStart(ctx, SessionStartRequest{RequestID: "nl-s1", CharacterID: "scout"})
	_, _ = clientSvc.SessionShop(ctx, SessionShopRequest{SessionID: s.SessionID, RequestID: "nl-shop", ExpectedRevision: bgIntPtr(1)})

	done := make(chan error, 1)
	go func() {
		_, err := workerSvc.DrainBackground(ctx)
		done <- err
	}()

	<-inNetworkIO
	// While worker is blocked in network I/O, another connection MUST be able to write to SQLite immediately!
	start := time.Now()
	if _, err := clientSvc.SessionStart(ctx, SessionStartRequest{RequestID: "nl-other", CharacterID: "other_char"}); err != nil {
		close(releaseNetworkIO)
		t.Fatalf("SQLite write blocked during worker network I/O: %v", err)
	}
	if time.Since(start) > 2*time.Second {
		close(releaseNetworkIO)
		t.Fatalf("SQLite write waited too long (%v) during worker network I/O", time.Since(start))
	}

	// Verify DB schema_meta version is current (6 adds objectives).
	st, err := clientSvc.ensureStore(ctx)
	if err != nil {
		close(releaseNetworkIO)
		t.Fatal(err)
	}
	var ver string
	_ = st.withReadTx(ctx, func(conn *sql.Conn) error {
		return conn.QueryRowContext(ctx, `SELECT value FROM schema_meta WHERE key = 'schema_version'`).Scan(&ver)
	})
	if ver != "6" {
		close(releaseNetworkIO)
		t.Fatalf("schema_version = %q, want 6", ver)
	}

	close(releaseNetworkIO)
	if err := <-done; err != nil {
		t.Fatalf("worker error: %v", err)
	}
}

func TestShopPromptDigestSanitizationAndGeminiIsolation(t *testing.T) {
	ctx := context.Background()
	svc, _ := newWorkerTestService(t)
	t.Setenv(EnvGeminiKey, "dummy-test-gemini-key")

	// Verify sanitizePromptDigest preserves sha256:-prefixed digests emitted by BuildModelPrompt
	// and raw 64-hex digests while rejecting arbitrary or malformed strings.
	prefixed := "sha256:" + strings.Repeat("b", 64)
	if got := sanitizePromptDigest(prefixed); got != prefixed {
		t.Fatalf("sanitizePromptDigest(%q) = %q, want %q", prefixed, got, prefixed)
	}
	rawHex := strings.Repeat("a", 64)
	if got := sanitizePromptDigest(rawHex); got != rawHex {
		t.Fatalf("sanitizePromptDigest(%q) = %q, want %q", rawHex, got, rawHex)
	}
	for _, bad := range []string{"", "sha256:short", "md5:" + rawHex, "sha256:" + strings.Repeat("A", 64), "raw prompt text"} {
		if got := sanitizePromptDigest(bad); got != "" {
			t.Fatalf("sanitizePromptDigest(%q) = %q, want empty", bad, got)
		}
	}

	// Verify Gemini policy stays denied on session-bound and background assignments.
	started, err := svc.SessionStart(ctx, SessionStartRequest{
		RequestID:   "gi-s1",
		CharacterID: "scout",
	})
	if err != nil {
		t.Fatalf("SessionStart: %v", err)
	}
	if _, err := svc.Assign(ctx, AssignRequest{
		RequestID:               "gi-sess-assign",
		CharacterID:             "scout",
		Objective:               ObjectiveBuyBread,
		Policy:                  PolicyGemini,
		SessionID:               started.SessionID,
		ExpectedSessionRevision: bgIntPtr(1),
	}); ExitCode(err) != 3 {
		t.Fatalf("expected exit 3 denied for session-bound gemini assign, got %v", err)
	}
	if _, err := svc.Assign(ctx, AssignRequest{
		RequestID:               "gi-bg-assign",
		CharacterID:             "scout",
		Objective:               ObjectiveBuyBread,
		Policy:                  PolicyGemini,
		SessionID:               started.SessionID,
		ExpectedSessionRevision: bgIntPtr(1),
		Background:              &BackgroundConfig{FixtureGold: bgIntPtr(5)},
	}); ExitCode(err) != 3 {
		t.Fatalf("expected exit 3 denied for background gemini assign, got %v", err)
	}

	// Queue a shop run, verify intervene fails with conflict even with Gemini enabled,
	// and verify sha256:-prefixed prompt_digest is preserved in shop.succeeded event data.
	queued, err := svc.SessionShop(ctx, SessionShopRequest{
		SessionID:        started.SessionID,
		RequestID:        "gi-shop",
		ExpectedRevision: bgIntPtr(1),
	})
	if err != nil {
		t.Fatalf("SessionShop: %v", err)
	}
	if _, err := svc.Intervene(ctx, InterveneRequest{
		RunID:            queued.RunID,
		RequestID:        "gi-int",
		ExpectedRevision: bgIntPtr(1),
		Gold:             bgIntPtr(10),
	}); ExitCode(err) != 4 {
		t.Fatalf("expected exit 4 conflict for intervene on shop run, got %v", err)
	}

	svc.SetDarkPawnsAdapter(&fakeShopAdapter{
		charName: "scout",
		connectFn: func(ctx context.Context) (DarkPawnsSession, error) {
			return &fakeShopSession{
				shopFn: func(ctx context.Context, beforeBuy func() error) (DarkPawnsShopResult, error) {
					if err := beforeBuy(); err != nil {
						return DarkPawnsShopResult{Status: StatusBlocked, Reason: "before_buy_hook_failed"}, err
					}
					res := verifiedResult(28, 3)
					res.PromptDigest = prefixed
					return res, nil
				},
			}, nil
		},
	})
	if _, err := svc.DrainBackground(ctx); err != nil {
		t.Fatalf("DrainBackground: %v", err)
	}
	rev, err := svc.Review(ctx, ReviewRequest{RunID: queued.RunID})
	if err != nil {
		t.Fatalf("Review: %v", err)
	}
	foundDigest := false
	for _, ev := range rev.Events {
		if ev.Type == EventShopSucceeded && ev.Data["prompt_digest"] == prefixed {
			foundDigest = true
		}
	}
	if !foundDigest {
		t.Fatalf("expected shop.succeeded to preserve sha256:-prefixed prompt_digest, events=%+v", rev.Events)
	}
}

func TestShopDecisionAccountingExplicitEvidence(t *testing.T) {
	t.Run("blocked_uses_explicit_model_invoked_not_commands_or_model_id", func(t *testing.T) {
		cases := []struct {
			name          string
			res           DarkPawnsShopResult
			wantReason    string
			wantDecisions int
			wantInvoked   bool
		}{
			{
				name: "shop_item_not_found_with_commands_zero_decisions",
				res: DarkPawnsShopResult{
					Status:           StatusBlocked,
					Reason:           "shop_item_not_found",
					GoldBefore:       28,
					GoldBeforeKnown:  true,
					BreadBefore:      0,
					BreadBeforeKnown: true,
					ModelInvoked:     false,
					Commands:         []string{"look", "list"},
				},
				wantReason:    "shop_item_not_found",
				wantDecisions: 0,
				wantInvoked:   false,
			},
			{
				name: "incomplete_gmcp_state_with_commands_zero_decisions",
				res: DarkPawnsShopResult{
					Status:       StatusBlocked,
					Reason:       "incomplete_gmcp_state",
					ModelInvoked: false,
					Commands:     []string{"look"},
				},
				wantReason:    "incomplete_gmcp_state",
				wantDecisions: 0,
				wantInvoked:   false,
			},
			{
				name: "model_id_and_commands_without_invocation_zero_decisions",
				res: DarkPawnsShopResult{
					Status:       StatusBlocked,
					Reason:       "shop_item_not_found",
					ModelInvoked: false,
					ModelID:      "configured-model-id",
					Commands:     []string{"look", "list"},
				},
				wantReason:    "shop_item_not_found",
				wantDecisions: 0,
				wantInvoked:   false,
			},
			{
				name: "explicit_invocation_without_model_id_or_commands_one_decision",
				res: DarkPawnsShopResult{
					Status:       StatusBlocked,
					Reason:       ReasonModelProviderError,
					ModelError:   ModelErrProviderUnreachable,
					ModelInvoked: true,
				},
				wantReason:    ReasonModelProviderError,
				wantDecisions: 1,
				wantInvoked:   true,
			},
			{
				name: "explicit_invocation_model_error_with_commands_one_decision",
				res: DarkPawnsShopResult{
					Status:       StatusBlocked,
					Reason:       ReasonModelInvalidOutput,
					ModelError:   ModelErrInvalidOutput,
					ModelID:      "local-model-1",
					ModelInvoked: true,
					Commands:     []string{"look", "list"},
				},
				wantReason:    ReasonModelInvalidOutput,
				wantDecisions: 1,
				wantInvoked:   true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				ctx := context.Background()
				svc, _ := newWorkerTestService(t)
				svc.SetDarkPawnsAdapter(&fakeShopAdapter{
					charName: "scout",
					connectFn: func(ctx context.Context) (DarkPawnsSession, error) {
						return &fakeShopSession{
							shopFn: func(ctx context.Context, beforeBuy func() error) (DarkPawnsShopResult, error) {
								return tc.res, nil
							},
						}, nil
					},
				})

				s, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "dec-s-" + tc.name, CharacterID: "scout"})
				if err != nil {
					t.Fatalf("SessionStart: %v", err)
				}
				q, err := svc.SessionShop(ctx, SessionShopRequest{SessionID: s.SessionID, RequestID: "dec-q-" + tc.name, ExpectedRevision: bgIntPtr(1)})
				if err != nil {
					t.Fatalf("SessionShop: %v", err)
				}
				stats, err := svc.DrainBackground(ctx)
				if err != nil || stats.ShopBlocked != 1 {
					t.Fatalf("DrainBackground: stats=%+v err=%v", stats, err)
				}

				att, err := svc.SessionAttach(ctx, SessionAttachRequest{SessionID: s.SessionID})
				if err != nil || att.Run == nil {
					t.Fatalf("SessionAttach: err=%v snap=%+v", err, att)
				}
				if att.Status != SessionStatusIdle || att.Run.Status != StatusBlocked || att.Run.Reason != tc.wantReason || att.Run.Commands != 0 || att.Run.Decisions != tc.wantDecisions {
					t.Fatalf("got run=%+v sess=%s; want blocked/%s decisions=%d commands=0", att.Run, att.Status, tc.wantReason, tc.wantDecisions)
				}

				rev, err := svc.Review(ctx, ReviewRequest{RunID: q.RunID})
				if err != nil {
					t.Fatalf("Review: %v", err)
				}
				found := false
				for _, ev := range rev.Events {
					if ev.Type == EventShopBlocked {
						found = true
						if ev.Data["model_invoked"] != tc.wantInvoked {
							t.Fatalf("shop.blocked model_invoked = %v, want %v", ev.Data["model_invoked"], tc.wantInvoked)
						}
					}
				}
				if !found {
					t.Fatalf("missing shop.blocked event")
				}
			})
		}
	})

	t.Run("succeeded_and_unknown_do_not_infer_decisions_from_status_or_buy", func(t *testing.T) {
		for _, tc := range []struct {
			name          string
			modelInvoked  bool
			unknown       bool
			wantStatus    string
			wantDecisions int
			wantBread     int
		}{
			{"succeeded_without_invocation_evidence", false, false, StatusSucceeded, 0, 1},
			{"succeeded_with_invocation_evidence", true, false, StatusSucceeded, 1, 1},
			{"unknown_without_invocation_evidence", false, true, StatusUnknown, 0, 0},
			{"unknown_with_invocation_evidence", true, true, StatusUnknown, 1, 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx := context.Background()
				svc, _ := newWorkerTestService(t)
				svc.SetDarkPawnsAdapter(&fakeShopAdapter{
					charName: "scout",
					connectFn: func(ctx context.Context) (DarkPawnsSession, error) {
						sess := &fakeShopSession{}
						sess.shopFn = func(ctx context.Context, beforeBuy func() error) (DarkPawnsShopResult, error) {
							sess.setPreBuyEvidence(DarkPawnsShopDecisionEvidence{
								ModelInvoked: tc.modelInvoked,
								ModelID:      "local-test-model",
								ParsedKey:    ActionBuyBread,
							})
							if err := beforeBuy(); err != nil {
								return DarkPawnsShopResult{Status: StatusBlocked, Reason: "before_buy_hook_failed", ModelInvoked: tc.modelInvoked}, err
							}
							if tc.unknown {
								return DarkPawnsShopResult{
									Status:          StatusUnknown,
									Reason:          "receipt_unconfirmed",
									Price:           3,
									PriceKnown:      true,
									GoldBefore:      28,
									GoldBeforeKnown: true,
									BuySent:         true,
									ModelInvoked:    tc.modelInvoked,
									ModelID:         "local-test-model",
									Commands:        []string{"look", "list", "look", "buy bread", "inventory", "score"},
								}, UnavailableError("receipt unconfirmed")
							}
							res := verifiedResult(28, 3)
							res.ModelInvoked = tc.modelInvoked
							return res, nil
						}
						return sess, nil
					},
				})

				s, _ := svc.SessionStart(ctx, SessionStartRequest{RequestID: "inf-s-" + tc.name, CharacterID: "scout"})
				q, _ := svc.SessionShop(ctx, SessionShopRequest{SessionID: s.SessionID, RequestID: "inf-q-" + tc.name, ExpectedRevision: bgIntPtr(1)})
				if _, err := svc.DrainBackground(ctx); err != nil {
					t.Fatalf("DrainBackground: %v", err)
				}
				att, err := svc.SessionAttach(ctx, SessionAttachRequest{SessionID: s.SessionID})
				if err != nil || att.Run == nil {
					t.Fatalf("SessionAttach: err=%v snap=%+v", err, att)
				}
				if att.Run.Status != tc.wantStatus || att.Run.Commands != 1 || att.Run.State.Bread != tc.wantBread || att.Run.Decisions != tc.wantDecisions {
					t.Fatalf("case %s: got run=%+v, want status=%s commands=1 bread=%d decisions=%d", tc.name, att.Run, tc.wantStatus, tc.wantBread, tc.wantDecisions)
				}
				rev, err := svc.Review(ctx, ReviewRequest{RunID: q.RunID})
				if err != nil {
					t.Fatalf("Review: %v", err)
				}
				wantEv := EventShopSucceeded
				if tc.unknown {
					wantEv = EventShopUnknown
				}
				found := false
				for _, ev := range rev.Events {
					if ev.Type == wantEv {
						found = true
						if ev.Data["model_invoked"] != tc.modelInvoked {
							t.Fatalf("%s model_invoked = %v, want %v", wantEv, ev.Data["model_invoked"], tc.modelInvoked)
						}
					}
				}
				if !found {
					t.Fatalf("missing %s event", wantEv)
				}
			})
		}
	})

	t.Run("cancellation_pre_model_post_model_and_post_pending", func(t *testing.T) {
		cases := []struct {
			name          string
			modelInvoked  bool
			commitPending bool
			wantStatus    string
			wantDecisions int
			wantCommands  int
		}{
			{"cancel_before_model", false, false, StatusBlocked, 0, 0},
			{"cancel_after_model_before_pending", true, false, StatusBlocked, 1, 0},
			{"cancel_after_pending_before_buy", true, true, StatusUnknown, 1, 0},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				svc, _ := newWorkerTestService(t)
				ctx, cancel := context.WithCancel(context.Background())

				svc.SetDarkPawnsAdapter(&fakeShopAdapter{
					charName: "scout",
					connectFn: func(ctx context.Context) (DarkPawnsSession, error) {
						sess := &fakeShopSession{}
						sess.shopFn = func(shopCtx context.Context, beforeBuy func() error) (DarkPawnsShopResult, error) {
							if tc.commitPending {
								sess.setPreBuyEvidence(DarkPawnsShopDecisionEvidence{
									ModelInvoked: tc.modelInvoked,
									ModelID:      "local-cancel-model",
									ParsedKey:    ActionBuyBread,
								})
								if err := beforeBuy(); err != nil {
									return DarkPawnsShopResult{Status: StatusBlocked, Reason: "before_buy_hook_failed", ModelInvoked: tc.modelInvoked}, err
								}
								cancel()
								return DarkPawnsShopResult{
									Status:       StatusBlocked,
									Reason:       ReasonContextCancelled,
									BuySent:      false,
									ModelInvoked: tc.modelInvoked,
									ModelID:      "local-cancel-model",
									Commands:     []string{"look", "list", "look"},
								}, UnavailableError("request cancelled")
							}
							cancel()
							if tc.modelInvoked {
								if err := beforeBuy(); err != nil {
									return DarkPawnsShopResult{
										Status:       StatusBlocked,
										Reason:       "before_buy_hook_failed",
										BuySent:      false,
										ModelInvoked: true,
										ModelID:      "local-cancel-model",
										Commands:     []string{"look", "list", "look"},
									}, err
								}
							}
							return DarkPawnsShopResult{
								Status:       StatusBlocked,
								Reason:       ReasonContextCancelled,
								BuySent:      false,
								ModelInvoked: false,
								Commands:     []string{"look"},
							}, UnavailableError("request cancelled")
						}
						return sess, nil
					},
				})

				s, _ := svc.SessionStart(context.Background(), SessionStartRequest{RequestID: "cn-s-" + tc.name, CharacterID: "scout"})
				_, _ = svc.SessionShop(context.Background(), SessionShopRequest{SessionID: s.SessionID, RequestID: "cn-q-" + tc.name, ExpectedRevision: bgIntPtr(1)})
				_, _ = svc.DrainBackground(ctx)

				att, err := svc.SessionAttach(context.Background(), SessionAttachRequest{SessionID: s.SessionID})
				if err != nil || att.Run == nil {
					t.Fatalf("SessionAttach: err=%v snap=%+v", err, att)
				}
				if att.Run.Status != tc.wantStatus || att.Run.Reason != ReasonContextCancelled || att.Run.Decisions != tc.wantDecisions || att.Run.Commands != tc.wantCommands {
					t.Fatalf("case %s: got run=%+v, want status=%s reason=%s decisions=%d commands=%d", tc.name, att.Run, tc.wantStatus, ReasonContextCancelled, tc.wantDecisions, tc.wantCommands)
				}
			})
		}
	})
}

func TestShopDecisionAccountingPreBuyFenceStopAndCrash(t *testing.T) {
	t.Run("purchase_pending_crash_and_stop_preserve_explicit_pre_buy_evidence", func(t *testing.T) {
		for _, tc := range []struct {
			name          string
			modelInvoked  bool
			doStop        bool
			wantStatus    string
			wantDecisions int
		}{
			{"crash_with_pre_buy_evidence", true, false, StatusPurchasePending, 1},
			{"crash_without_pre_buy_evidence", false, false, StatusPurchasePending, 0},
			{"stop_with_pre_buy_evidence", true, true, StatusUnknown, 1},
			{"stop_without_pre_buy_evidence", false, true, StatusUnknown, 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx := context.Background()
				svc, _ := newWorkerTestService(t)
				svc.SetDarkPawnsAdapter(&fakeShopAdapter{
					charName: "scout",
					connectFn: func(ctx context.Context) (DarkPawnsSession, error) {
						sess := &fakeShopSession{}
						sess.shopFn = func(ctx context.Context, beforeBuy func() error) (DarkPawnsShopResult, error) {
							sess.setPreBuyEvidence(DarkPawnsShopDecisionEvidence{
								ModelInvoked: tc.modelInvoked,
								ModelID:      "local-pending-model",
								ParsedKey:    ActionBuyBread,
							})
							if err := beforeBuy(); err != nil {
								return DarkPawnsShopResult{Status: StatusBlocked, Reason: "before_buy_hook_failed", ModelInvoked: tc.modelInvoked}, err
							}
							return verifiedResult(20, 3), nil
						}
						return sess, nil
					},
				})
				svc.afterShopPurchasePending = func(ctx context.Context, runID, claimID string) error {
					return errors.New("simulated crash right after purchase_pending")
				}

				s, _ := svc.SessionStart(ctx, SessionStartRequest{RequestID: "pp-s-" + tc.name, CharacterID: "scout"})
				_, _ = svc.SessionShop(ctx, SessionShopRequest{SessionID: s.SessionID, RequestID: "pp-q-" + tc.name, ExpectedRevision: bgIntPtr(1)})
				if _, err := svc.DrainBackground(ctx); err == nil {
					t.Fatalf("expected simulated crash error")
				}

				att, err := svc.SessionAttach(ctx, SessionAttachRequest{SessionID: s.SessionID})
				if err != nil || att.Run == nil {
					t.Fatalf("SessionAttach: err=%v snap=%+v", err, att)
				}
				if tc.doStop {
					stopped, err := svc.SessionStop(ctx, SessionControlRequest{
						SessionID:        s.SessionID,
						RequestID:        "pp-stop-" + tc.name,
						ExpectedRevision: bgIntPtr(att.Revision),
					})
					if err != nil || stopped.Run == nil {
						t.Fatalf("SessionStop: err=%v snap=%+v", err, stopped)
					}
					if stopped.Run.Status != tc.wantStatus || stopped.Run.Reason != ReasonSessionStoppedAfterPending || stopped.Run.Decisions != tc.wantDecisions {
						t.Fatalf("case %s: got run=%+v, want status=%s decisions=%d", tc.name, stopped.Run, tc.wantStatus, tc.wantDecisions)
					}
					return
				}
				if att.Run.Status != tc.wantStatus || att.Run.Decisions != tc.wantDecisions {
					t.Fatalf("case %s: got run=%+v, want status=%s decisions=%d", tc.name, att.Run, tc.wantStatus, tc.wantDecisions)
				}
			})
		}
	})

	t.Run("stop_while_claimed_crashed_is_unknown_zero_decisions_but_live_worker_records_evidence", func(t *testing.T) {
		ctx := context.Background()
		svc, _ := newWorkerTestService(t)

		inAfterModel := make(chan struct{})
		releaseFence := make(chan struct{})
		svc.SetDarkPawnsAdapter(&fakeShopAdapter{
			charName: "scout",
			connectFn: func(ctx context.Context) (DarkPawnsSession, error) {
				sess := &fakeShopSession{}
				sess.shopFn = func(ctx context.Context, beforeBuy func() error) (DarkPawnsShopResult, error) {
					close(inAfterModel)
					<-releaseFence
					if err := beforeBuy(); err != nil {
						return DarkPawnsShopResult{
							Status:       StatusBlocked,
							Reason:       "before_buy_hook_failed",
							BuySent:      false,
							ModelInvoked: true,
							ModelID:      "local-stop-fence-model",
							Commands:     []string{"look", "list", "look"},
						}, err
					}
					return verifiedResult(20, 3), nil
				}
				return sess, nil
			},
		})

		s, _ := svc.SessionStart(ctx, SessionStartRequest{RequestID: "cs-s1", CharacterID: "scout"})
		_, _ = svc.SessionShop(ctx, SessionShopRequest{SessionID: s.SessionID, RequestID: "cs-q1", ExpectedRevision: bgIntPtr(1)})

		done := make(chan WorkerDrainStats, 1)
		go func() {
			st, _ := svc.DrainBackground(ctx)
			done <- st
		}()

		<-inAfterModel
		att, err := svc.SessionAttach(ctx, SessionAttachRequest{SessionID: s.SessionID})
		if err != nil {
			t.Fatalf("SessionAttach: %v", err)
		}
		stopped, err := svc.SessionStop(ctx, SessionControlRequest{
			SessionID:        s.SessionID,
			RequestID:        "cs-stop",
			ExpectedRevision: bgIntPtr(att.Revision),
		})
		if err != nil || stopped.Run == nil {
			t.Fatalf("SessionStop while claimed: err=%v snap=%+v", err, stopped)
		}
		// While claim is still unresolved in-flight, decisions remains 0 (unavoidable unknown until resolved).
		if stopped.Run.Status != StatusUnknown || stopped.Run.Reason != ReasonSessionStoppedInFlight || stopped.Run.Decisions != 0 {
			t.Fatalf("expected temporary unknown/session_stopped_in_flight with decisions=0, got %+v", stopped.Run)
		}

		close(releaseFence)
		stats := <-done
		if stats.ShopBlocked != 1 {
			t.Fatalf("expected live worker to finalize blocked, got stats=%+v", stats)
		}
		finalAtt, err := svc.SessionAttach(ctx, SessionAttachRequest{SessionID: s.SessionID})
		if err != nil || finalAtt.Run == nil {
			t.Fatalf("SessionAttach final: err=%v snap=%+v", err, finalAtt)
		}
		if finalAtt.Status != SessionStatusStopped || finalAtt.Run.Status != StatusBlocked || finalAtt.Run.Reason != ReasonSessionStopped || finalAtt.Run.Commands != 0 || finalAtt.Run.Decisions != 1 {
			t.Fatalf("expected live worker to record blocked/session_stopped with decisions=1 commands=0, got %+v", finalAtt)
		}
	})
}
