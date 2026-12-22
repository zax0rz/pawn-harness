package replay

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/darkpawns/combat"
)

// syntheticPolicy is a minimal deterministic policy for offline replay tests.
// It proposes only from player-visible state and never dispatches anything.
func syntheticPolicy(target string) Policy {
	return func(s combat.State, obs AdaptedObservation) *combat.Proposal {
		if s.Phase == combat.PhaseHalted || s.LastSeq == 0 {
			return nil
		}
		switch s.Phase {
		case combat.PhaseIdle:
			return &combat.Proposal{Seq: s.LastSeq, Action: combat.ActionKill, Target: target}
		case combat.PhasePending, combat.PhaseEngaged:
			return &combat.Proposal{Seq: s.LastSeq, Action: combat.ActionWait}
		case combat.PhaseEscape:
			return &combat.Proposal{Seq: s.LastSeq, Action: combat.ActionFlee}
		case combat.PhaseRecover:
			r := s.Report()
			if r.HP*100 < r.MaxHP*90 {
				if r.Position == "resting" {
					return &combat.Proposal{Seq: s.LastSeq, Action: combat.ActionWait}
				}
				return &combat.Proposal{Seq: s.LastSeq, Action: combat.ActionRest}
			}
			if r.Position != "standing" {
				return &combat.Proposal{Seq: s.LastSeq, Action: combat.ActionStand}
			}
			return &combat.Proposal{Seq: s.LastSeq, Action: combat.ActionWait}
		default:
			return nil
		}
	}
}

func initialLoginStep() DeltaStep {
	return DeltaStep{
		Action: "observe",
		Events: []DeltaEvent{
			{Kind: DeltaGMCP, Package: "Char.Vitals", Payload: `{"hp":100,"maxhp":100,"mp":50,"maxmp":50,"mv":100,"maxmv":100}`},
			{Kind: DeltaGMCP, Package: "Char.Status", Payload: `{"name":"Pilot","level":1,"race":"Human","class":"Warrior","gold":5}`},
			{Kind: DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":0,"tnl":1000,"bank_gold":0,"alignment":0,"position":"standing","fighting":false}`},
			{Kind: DeltaGMCP, Package: "Char.Affects", Payload: `{"affects":[]}`},
			{Kind: DeltaGMCP, Package: "Char.Combat", Payload: `{"fighting":false}`},
			{Kind: DeltaGMCP, Package: "Char.Items.Inv", Payload: `[{"name":"a waterskin","vnum":902}]`},
			{Kind: DeltaGMCP, Package: "Char.Items.Eq", Payload: `{"wield":{"name":"a wooden training sword","vnum":901}}`},
			{Kind: DeltaGMCP, Package: "Room.Info", Payload: `{"num":101,"name":"A Quiet Courtyard","area":"Training Yard","environment":"City","exits":{"n":102}}`},
			{Kind: DeltaGMCP, Package: "Room.Entities", Payload: `{"num":101,"players":[],"mobs":[{"name":"a brown rat","target":"rat","fighting":false}],"items":[{"name":"a fountain","target":"fountain"}]}`},
			{Kind: DeltaText, Text: "A Quiet Courtyard\r\n<100hp 50m 100mv> "},
			{Kind: DeltaPrompt},
		},
	}
}

func TestReplayHappyPathWithGMCPDeltasAndOmittedZeroBucket(t *testing.T) {
	cfg := combat.DefaultConfig()
	cfg.SafeTargets = []string{"rat"}

	// Realistic GMCP delta script:
	// - Char.Status, Char.Items.Eq, Room.Info, Room.Entities are sent ONCE on
	//   login and NEVER repeated during combat rounds.
	// - First combat tick omits health_bucket (target at 100% HP -> omitempty 0).
	// - Kill ends combat without re-emitting Room.Entities, then rest/stand,
	//   second kill reaches level 2 -> level_reached halt.
	script := []DeltaStep{
		initialLoginStep(),
		// Send kill rat -> deferred swing (pending: no combat GMCP yet, only prompt).
		{
			Action:  "command",
			Command: "kill rat",
			Events: []DeltaEvent{
				{Kind: DeltaText, Text: "You lunge at a brown rat.\r\n<100hp 50m 100mv> "},
				{Kind: DeltaPrompt},
			},
		},
		// Fight starts: only Char.Progression and Char.Combat changed; health_bucket omitted (0).
		{
			Action: "wait",
			Events: []DeltaEvent{
				{Kind: DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":0,"tnl":1000,"bank_gold":0,"alignment":0,"position":"fighting","fighting":true}`},
				{Kind: DeltaGMCP, Package: "Char.Combat", Payload: `{"fighting":true,"target":"a brown rat","condition":"is in excellent condition"}`},
				{Kind: DeltaText, Text: "A brown rat misses you.\r\n<100hp 50m 100mv> "},
				{Kind: DeltaPrompt},
			},
		},
		// Combat round 2: HP drops, target wounded (health_bucket=3).
		{
			Action: "wait",
			Events: []DeltaEvent{
				{Kind: DeltaGMCP, Package: "Char.Vitals", Payload: `{"hp":75,"maxhp":100,"mp":50,"maxmp":50,"mv":100,"maxmv":100}`},
				{Kind: DeltaGMCP, Package: "Char.Combat", Payload: `{"fighting":true,"target":"a brown rat","condition":"has quite a few wounds","health_bucket":3}`},
				{Kind: DeltaText, Text: "A brown rat bites you.\r\n<75hp 50m 100mv> "},
				{Kind: DeltaPrompt},
			},
		},
		// Rat dies: Char.Progression (exp/tnl, standing) + Char.Combat (fighting=false).
		// Note: Room.Entities is NOT re-sent by Dark Pawns on mob death.
		{
			Action: "wait",
			Events: []DeltaEvent{
				{Kind: DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":500,"tnl":500,"bank_gold":0,"alignment":0,"position":"standing","fighting":false}`},
				{Kind: DeltaGMCP, Package: "Char.Combat", Payload: `{"fighting":false}`},
				{Kind: DeltaText, Text: "A brown rat is dead!  R.I.P.\r\n<75hp 50m 100mv> "},
				{Kind: DeltaPrompt},
			},
		},
		// Rest command -> resting posture.
		{
			Action:  "command",
			Command: "rest",
			Events: []DeltaEvent{
				{Kind: DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":500,"tnl":500,"bank_gold":0,"alignment":0,"position":"resting","fighting":false}`},
				{Kind: DeltaText, Text: "You sit down and rest your tired bones.\r\n<75hp 50m 100mv> "},
				{Kind: DeltaPrompt},
			},
		},
		// Point update tick restores HP above RecoverToPct (90%).
		{
			Action: "wait",
			Events: []DeltaEvent{
				{Kind: DeltaGMCP, Package: "Char.Vitals", Payload: `{"hp":95,"maxhp":100,"mp":50,"maxmp":50,"mv":100,"maxmv":100}`},
				{Kind: DeltaText, Text: "<95hp 50m 100mv> "},
				{Kind: DeltaPrompt},
			},
		},
		// Stand command -> standing, ready to engage next rat.
		{
			Action:  "command",
			Command: "stand",
			Events: []DeltaEvent{
				{Kind: DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":500,"tnl":500,"bank_gold":0,"alignment":0,"position":"standing","fighting":false}`},
				{Kind: DeltaText, Text: "You stand up.\r\n<95hp 50m 100mv> "},
				{Kind: DeltaPrompt},
			},
		},
		// Second fight -> level 2 reached!
		{
			Action:  "command",
			Command: "kill rat",
			Events: []DeltaEvent{
				{Kind: DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":500,"tnl":500,"bank_gold":0,"alignment":0,"position":"fighting","fighting":true}`},
				{Kind: DeltaGMCP, Package: "Char.Combat", Payload: `{"fighting":true,"target":"a brown rat","condition":"has a few scratches","health_bucket":1}`},
				{Kind: DeltaText, Text: "You slash a brown rat.\r\n<95hp 50m 100mv> "},
				{Kind: DeltaPrompt},
			},
		},
		{
			Action: "wait",
			Events: []DeltaEvent{
				{Kind: DeltaGMCP, Package: "Char.Status", Payload: `{"name":"Pilot","level":2,"race":"Human","class":"Warrior","gold":8}`},
				{Kind: DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":1050,"tnl":1450,"bank_gold":0,"alignment":0,"position":"standing","fighting":false}`},
				{Kind: DeltaGMCP, Package: "Char.Combat", Payload: `{"fighting":false}`},
				{Kind: DeltaText, Text: "You rise a level!\r\n<95hp 50m 100mv> "},
				{Kind: DeltaPrompt},
			},
		},
	}

	res, err := RunDeltaScript(cfg, DefaultAdapterConfig(), "pilot-1", true, true, script, syntheticPolicy("rat"))
	if err != nil {
		t.Fatalf("RunDeltaScript: %v", err)
	}
	if res.Report.Phase != combat.PhaseHalted || res.Report.HaltReason != combat.ReasonLevelReached {
		t.Fatalf("report = %+v", res.Report)
	}
	if res.Report.Kills != 2 || res.Report.Level != 2 || res.RejectedObservations != 0 {
		t.Fatalf("unexpected kills/level/rejects: report=%+v rejected=%d", res.Report, res.RejectedObservations)
	}
	wantCmds := []string{"kill rat", "rest", "stand", "kill rat"}
	if !reflect.DeepEqual(res.ApprovedCommands, wantCmds) {
		t.Fatalf("approved commands = %v, want %v", res.ApprovedCommands, wantCmds)
	}
	if res.DiagnosticCounts[DiagCombatHealthBucketOmitted] != 1 {
		t.Fatalf("expected 1 omitted health_bucket diagnostic, got %+v", res.DiagnosticCounts)
	}
	if res.DiagnosticCounts[DiagEntitiesOlderThanCombat] == 0 {
		t.Fatalf("expected informational entities_older_than_combat marker during fight, got %+v", res.DiagnosticCounts)
	}

	// Determinism check: identical script produces identical ReplayResult.
	res2, err := RunDeltaScript(cfg, DefaultAdapterConfig(), "pilot-1", true, true, script, syntheticPolicy("rat"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res, res2) {
		t.Fatal("replay was not deterministic")
	}
}

func TestReplayAsyncDamageSkewFailsClosedUntilPromptSync(t *testing.T) {
	cfg := combat.DefaultConfig()
	cfg.SafeTargets = []string{"rat"}

	// Ambush by an unlisted wolf:
	// Step 1: idle in courtyard with a rat.
	// Step 2: mid-pulse DamageFunc fires gmcpVitals() ONLY (Char.Vitals + Char.Combat),
	//         NO Char.Progression and NO EOR prompt yet! Must fail closed (no command!).
	// Step 3: FlushAsyncPrompts fires gmcpSync() (Char.Progression fighting=true) + EOR prompt.
	//         Now reducer enters PhaseEscape (unexpected opponent) and approves "flee".
	script := []DeltaStep{
		initialLoginStep(),
		{
			Action: "wait",
			Events: []DeltaEvent{
				{Kind: DeltaGMCP, Package: "Char.Vitals", Payload: `{"hp":82,"maxhp":100,"mp":50,"maxmp":50,"mv":100,"maxmv":100}`},
				{Kind: DeltaGMCP, Package: "Char.Combat", Payload: `{"fighting":true,"target":"a shaggy wolf","condition":"is in excellent condition"}`},
				{Kind: DeltaText, Text: "A shaggy wolf lunges at you!\r\n"},
				// No DeltaPrompt yet!
			},
		},
		{
			Action: "wait",
			Events: []DeltaEvent{
				{Kind: DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":0,"tnl":1000,"bank_gold":0,"alignment":0,"position":"fighting","fighting":true}`},
				{Kind: DeltaText, Text: "<82hp 50m 100mv> "},
				{Kind: DeltaPrompt},
			},
		},
	}

	res, err := RunDeltaScript(cfg, DefaultAdapterConfig(), "pilot-1", true, true, script, syntheticPolicy("rat"))
	if err != nil {
		t.Fatal(err)
	}

	// Step 0: idle -> kill rat proposed & approved (or wait if we want pure ambush; let's test pure ambush with nil on step 0).
	_ = res

	ambushPolicy := func(s combat.State, obs AdaptedObservation) *combat.Proposal {
		if s.Phase == combat.PhaseEscape {
			return &combat.Proposal{Seq: s.LastSeq, Action: combat.ActionFlee}
		}
		if s.Phase == combat.PhaseIdle {
			return &combat.Proposal{Seq: s.LastSeq, Action: combat.ActionWait}
		}
		return nil
	}
	res, err = RunDeltaScript(cfg, DefaultAdapterConfig(), "pilot-1", true, true, script, ambushPolicy)
	if err != nil {
		t.Fatal(err)
	}
	// Step 1 (async mid-pulse) MUST be rejected and carry both DiagNoPrompt and DiagAsyncCombatSkew.
	step1 := res.Steps[1]
	if step1.ObserveEffect.Accepted || step1.ObserveEffect.Reason != combat.ReasonStaleObservation {
		t.Fatalf("mid-pulse async step = %+v, want rejected stale_observation", step1.ObserveEffect)
	}
	if !sliceHasDiag(step1.Diagnostics, DiagNoPrompt) || !sliceHasDiag(step1.Diagnostics, DiagAsyncCombatSkew) {
		t.Fatalf("mid-pulse async diagnostics = %v", step1.Diagnostics)
	}
	// Even with RequirePrompt=false, async combat skew MUST still be rejected as contradictory_observation!
	resNoPromptReq, err := RunDeltaScript(cfg, AdapterConfig{RequirePrompt: false, RequireEquipment: true}, "pilot-1", true, true, script, ambushPolicy)
	if err != nil {
		t.Fatal(err)
	}
	if resNoPromptReq.Steps[1].ObserveEffect.Accepted || resNoPromptReq.Steps[1].ObserveEffect.Reason != combat.ReasonContradictoryObservation {
		t.Fatalf("async skew with RequirePrompt=false = %+v, want contradictory_observation", resNoPromptReq.Steps[1].ObserveEffect)
	}
	// Step 2 (prompt synced): transitions to PhaseEscape and approves "flee".
	if res.Steps[2].PhaseAfter != combat.PhaseEscape {
		t.Fatalf("step 2 phase = %s, want escape", res.Steps[2].PhaseAfter)
	}
	if !reflect.DeepEqual(res.ApprovedCommands, []string{"flee"}) {
		t.Fatalf("approved commands = %v, want [flee]", res.ApprovedCommands)
	}
}

func TestReplayFleeSuccessDarknessAndFailedFleeStaleRoomGap(t *testing.T) {
	cfg := combat.DefaultConfig()
	cfg.SafeTargets = []string{"rat"}
	cfg.MaxFleeAttempts = 2

	engageLowHP := []DeltaStep{
		initialLoginStep(),
		{
			Action:  "command",
			Command: "kill rat",
			Events: []DeltaEvent{
				{Kind: DeltaGMCP, Package: "Char.Vitals", Payload: `{"hp":20,"maxhp":100,"mp":50,"maxmp":50,"mv":100,"maxmv":100}`},
				{Kind: DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":0,"tnl":1000,"bank_gold":0,"alignment":0,"position":"fighting","fighting":true}`},
				{Kind: DeltaGMCP, Package: "Char.Combat", Payload: `{"fighting":true,"target":"a brown rat","condition":"has a few scratches","health_bucket":1}`},
				{Kind: DeltaText, Text: "A brown rat mauls you!\r\n<20hp 50m 100mv> "},
				{Kind: DeltaPrompt},
			},
		},
	}

	t.Run("successful flee to lit room refreshes Room and Entities", func(t *testing.T) {
		script := append(append([]DeltaStep(nil), engageLowHP...), DeltaStep{
			Action:  "command",
			Command: "flee",
			Events: []DeltaEvent{
				{Kind: DeltaGMCP, Package: "Room.Info", Payload: `{"num":102,"name":"A Dusty Lane","area":"Training Yard","environment":"City","exits":{"s":101}}`},
				{Kind: DeltaGMCP, Package: "Room.Entities", Payload: `{"num":102,"players":[],"mobs":[],"items":[]}`},
				{Kind: DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":0,"tnl":1000,"bank_gold":0,"alignment":0,"position":"standing","fighting":false}`},
				{Kind: DeltaGMCP, Package: "Char.Combat", Payload: `{"fighting":false}`},
				{Kind: DeltaText, Text: "You flee head over heels.\r\nA Dusty Lane\r\n<20hp 50m 100mv> "},
				{Kind: DeltaPrompt},
			},
		})
		res, err := RunDeltaScript(cfg, DefaultAdapterConfig(), "pilot-1", true, true, script, syntheticPolicy("rat"))
		if err != nil {
			t.Fatal(err)
		}
		if res.Report.Phase != combat.PhaseRecover || res.Report.Escapes != 1 || !res.Report.RoomChangedAfterFlee {
			t.Fatalf("flee success report = %+v", res.Report)
		}
		if !res.Steps[2].TextHints.FleeSucceeded {
			t.Fatalf("expected FleeSucceeded text signal: %+v", res.Steps[2].TextHints)
		}
		if !reflect.DeepEqual(res.ApprovedCommands, []string{"kill rat", "flee", "rest"}) {
			t.Fatalf("commands = %v", res.ApprovedCommands)
		}
	})

	t.Run("successful flee into dark room fails closed on unknown_room", func(t *testing.T) {
		script := append(append([]DeltaStep(nil), engageLowHP...), DeltaStep{
			Action:  "command",
			Command: "flee",
			Events: []DeltaEvent{
				{Kind: DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":0,"tnl":1000,"bank_gold":0,"alignment":0,"position":"standing","fighting":false}`},
				{Kind: DeltaGMCP, Package: "Char.Combat", Payload: `{"fighting":false}`},
				{Kind: DeltaText, Text: "You flee head over heels.\r\nDarkness\r\nIt is too dark here to see much of anything...\r\n<20hp 50m 100mv> "},
				{Kind: DeltaPrompt},
			},
		})
		res, err := RunDeltaScript(cfg, DefaultAdapterConfig(), "pilot-1", true, true, script, syntheticPolicy("rat"))
		if err != nil {
			t.Fatal(err)
		}
		step2 := res.Steps[2]
		if step2.ObserveEffect.Accepted || step2.ObserveEffect.Reason != combat.ReasonUnknownRoom {
			t.Fatalf("dark flee step = %+v, want unknown_room", step2.ObserveEffect)
		}
		if !step2.TextHints.DarknessOrBlind {
			t.Fatalf("expected DarknessOrBlind hint: %+v", step2.TextHints)
		}
		// Policy attempted flee/rest on stale state, guard MUST hold it!
		if step2.ProposalEffect != nil && step2.ProposalEffect.Accepted {
			t.Fatalf("proposal approved in dark room: %+v", step2.ProposalEffect)
		}
	})

	t.Run("failed flee leaves Room/Entities stale (Gap 3) until room refresh", func(t *testing.T) {
		script := append(append([]DeltaStep(nil), engageLowHP...),
			// Failed flee #1: WireSession marks Room & Entities Fresh=false before
			// sending "flee"; server does NOT move the player, so no Room.Info arrives.
			DeltaStep{
				Action:  "command",
				Command: "flee",
				Events: []DeltaEvent{
					{Kind: DeltaGMCP, Package: "Char.Vitals", Payload: `{"hp":18,"maxhp":100,"mp":50,"maxmp":50,"mv":100,"maxmv":100}`},
					{Kind: DeltaText, Text: "PANIC!  You couldn't escape!\r\n<18hp 50m 100mv> "},
					{Kind: DeltaPrompt},
				},
			},
			// Fresh room render ("look") restores Room & Entities freshness: now combat
			// counts FailedFlees=1 and approves flee #2.
			DeltaStep{
				Action:  "command",
				Command: "look",
				Events: []DeltaEvent{
					{Kind: DeltaGMCP, Package: "Room.Info", Payload: `{"num":101,"name":"A Quiet Courtyard","area":"Training Yard","environment":"City","exits":{"n":102}}`},
					{Kind: DeltaGMCP, Package: "Room.Entities", Payload: `{"num":101,"players":[],"mobs":[{"name":"a brown rat","target":"rat","fighting":true}],"items":[]}`},
					{Kind: DeltaText, Text: "A Quiet Courtyard\r\n<18hp 50m 100mv> "},
					{Kind: DeltaPrompt},
				},
			},
			// Failed flee #2 + refresh -> FailedFlees hits MaxFleeAttempts (2) -> flee_exhausted.
			DeltaStep{
				Action:  "command",
				Command: "flee",
				Events: []DeltaEvent{
					{Kind: DeltaGMCP, Package: "Char.Vitals", Payload: `{"hp":15,"maxhp":100,"mp":50,"maxmp":50,"mv":100,"maxmv":100}`},
					{Kind: DeltaText, Text: "PANIC!  You couldn't escape!\r\n<15hp 50m 100mv> "},
					{Kind: DeltaPrompt},
				},
			},
			DeltaStep{
				Action:  "command",
				Command: "look",
				Events: []DeltaEvent{
					{Kind: DeltaGMCP, Package: "Room.Info", Payload: `{"num":101,"name":"A Quiet Courtyard","area":"Training Yard","environment":"City","exits":{"n":102}}`},
					{Kind: DeltaGMCP, Package: "Room.Entities", Payload: `{"num":101,"players":[],"mobs":[{"name":"a brown rat","target":"rat","fighting":true}],"items":[]}`},
					{Kind: DeltaText, Text: "A Quiet Courtyard\r\n<15hp 50m 100mv> "},
					{Kind: DeltaPrompt},
				},
			},
		)

		res, err := RunDeltaScript(cfg, DefaultAdapterConfig(), "pilot-1", true, true, script, syntheticPolicy("rat"))
		if err != nil {
			t.Fatal(err)
		}
		// Step 2 (failed flee #1) MUST fail closed with stale_observation, room_stale,
		// entities_stale, flee_failed_text_observed, and MUST NOT fabricate freshness.
		step2 := res.Steps[2]
		if step2.ObserveEffect.Accepted || step2.ObserveEffect.Reason != combat.ReasonStaleObservation {
			t.Fatalf("failed flee step 2 = %+v, want stale_observation", step2.ObserveEffect)
		}
		if !sliceHasDiag(step2.Diagnostics, DiagRoomStale) || !sliceHasDiag(step2.Diagnostics, DiagEntitiesStale) || !step2.TextHints.FleeFailed {
			t.Fatalf("failed flee diagnostics/hints = %v %+v", step2.Diagnostics, step2.TextHints)
		}
		// After room refreshes, flee exhaustion still halts deterministically!
		if res.Report.Phase != combat.PhaseHalted || res.Report.HaltReason != combat.ReasonFleeExhausted {
			t.Fatalf("final report = %+v, want halted flee_exhausted", res.Report)
		}
		if res.Report.FleeAttempts != 2 || res.Report.FailedFlees != 2 {
			t.Fatalf("flee counters = %+v", res.Report)
		}
	})
}

func TestReplayDeathPathsZeroHPNegativeHPAndMenu(t *testing.T) {
	cfg := combat.DefaultConfig()
	cfg.SafeTargets = []string{"rat"}

	engage := []DeltaStep{
		initialLoginStep(),
		{
			Action:  "command",
			Command: "kill rat",
			Events: []DeltaEvent{
				{Kind: DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":0,"tnl":1000,"bank_gold":0,"alignment":0,"position":"fighting","fighting":true}`},
				{Kind: DeltaGMCP, Package: "Char.Combat", Payload: `{"fighting":true,"target":"a brown rat","condition":"has a few scratches","health_bucket":1}`},
				{Kind: DeltaText, Text: "You fight a brown rat.\r\n<100hp 50m 100mv> "},
				{Kind: DeltaPrompt},
			},
		},
	}

	t.Run("zero HP dead halts permanently and cannot resume", func(t *testing.T) {
		script := append(append([]DeltaStep(nil), engage...),
			DeltaStep{
				Action: "wait",
				Events: []DeltaEvent{
					{Kind: DeltaGMCP, Package: "Char.Vitals", Payload: `{"hp":0,"maxhp":100,"mp":50,"maxmp":50,"mv":100,"maxmv":100}`},
					{Kind: DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":0,"tnl":1000,"bank_gold":0,"alignment":0,"position":"dead","fighting":false}`},
					{Kind: DeltaGMCP, Package: "Char.Combat", Payload: `{"fighting":false}`},
					{Kind: DeltaText, Text: "You are dead!  Sorry...\r\n<0hp 50m 100mv> "},
					{Kind: DeltaPrompt},
				},
			},
			// Later healthy snapshot MUST NOT resume halted pilot.
			DeltaStep{
				Action: "observe",
				Events: []DeltaEvent{
					{Kind: DeltaGMCP, Package: "Char.Vitals", Payload: `{"hp":100,"maxhp":100,"mp":50,"maxmp":50,"mv":100,"maxmv":100}`},
					{Kind: DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":0,"tnl":1000,"bank_gold":0,"alignment":0,"position":"standing","fighting":false}`},
					{Kind: DeltaText, Text: "<100hp 50m 100mv> "},
					{Kind: DeltaPrompt},
				},
			},
		)
		res, err := RunDeltaScript(cfg, DefaultAdapterConfig(), "pilot-1", true, true, script, syntheticPolicy("rat"))
		if err != nil {
			t.Fatal(err)
		}
		if res.Report.Phase != combat.PhaseHalted || res.Report.HaltReason != combat.ReasonCharacterDead {
			t.Fatalf("report = %+v", res.Report)
		}
		if res.Steps[3].ObserveEffect.Accepted || res.Steps[3].ObserveEffect.Reason != combat.ReasonHalted {
			t.Fatalf("post-death healthy snapshot was not rejected as halted: %+v", res.Steps[3].ObserveEffect)
		}
	})

	t.Run("CircleMUD negative HP death fails closed without clamping HP to 0 (Gap 1a)", func(t *testing.T) {
		script := append(append([]DeltaStep(nil), engage...), DeltaStep{
			Action: "wait",
			Events: []DeltaEvent{
				{Kind: DeltaGMCP, Package: "Char.Vitals", Payload: `{"hp":-14,"maxhp":100,"mp":50,"maxmp":50,"mv":100,"maxmv":100}`},
				{Kind: DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":0,"tnl":1000,"bank_gold":0,"alignment":0,"position":"dead","fighting":false}`},
				{Kind: DeltaGMCP, Package: "Char.Combat", Payload: `{"fighting":false}`},
				{Kind: DeltaText, Text: "You are dead!  Sorry...\r\n"},
				{Kind: DeltaPrompt},
			},
		})
		res, err := RunDeltaScript(cfg, DefaultAdapterConfig(), "pilot-1", true, true, script, syntheticPolicy("rat"))
		if err != nil {
			t.Fatal(err)
		}
		step2 := res.Steps[2]
		if step2.ObserveEffect.Accepted || step2.ObserveEffect.Reason != combat.ReasonInvalidVitals {
			t.Fatalf("negative HP death = %+v, want invalid_vitals (no HP clamping)", step2.ObserveEffect)
		}
		if !sliceHasDiag(step2.Diagnostics, DiagNegativeHP) || !sliceHasDiag(step2.Diagnostics, DiagSchemaGapNegativeHPDowned) {
			t.Fatalf("missing negative HP schema gap diagnostics: %v", step2.Diagnostics)
		}
		if step2.ProposalEffect != nil && step2.ProposalEffect.Accepted {
			t.Fatalf("proposal approved after negative-HP death: %+v", step2.ProposalEffect)
		}
	})

	t.Run("lethal blow to menu suppresses Char.Progression and EOR prompt (Gap 1b)", func(t *testing.T) {
		script := append(append([]DeltaStep(nil), engage...), DeltaStep{
			Action: "wait",
			Events: []DeltaEvent{
				// DamageFunc sends Char.Vitals (-14) before HandleDeath moves player to menu.
				// IsMenuActive()==true suppresses SendPrompt/gmcpSync, so Char.Progression stays "fighting".
				{Kind: DeltaGMCP, Package: "Char.Vitals", Payload: `{"hp":-14,"maxhp":100,"mp":50,"maxmp":50,"mv":100,"maxmv":100}`},
				{Kind: DeltaText, Text: "You are dead!  Sorry...\r\n1) Enter the game.\r\nMake your choice: "},
			},
		})
		res, err := RunDeltaScript(cfg, DefaultAdapterConfig(), "pilot-1", true, true, script, syntheticPolicy("rat"))
		if err != nil {
			t.Fatal(err)
		}
		step2 := res.Steps[2]
		if step2.ObserveEffect.Accepted {
			t.Fatalf("death-to-menu must fail closed, got %+v", step2.ObserveEffect)
		}
		for _, want := range []Diagnostic{DiagNoPrompt, DiagNegativeHP, DiagDeathTextObserved, DiagMenuTextObserved, DiagDeathWithoutGMCPUpdate} {
			if !sliceHasDiag(step2.Diagnostics, want) {
				t.Fatalf("missing diagnostic %q in %v", want, step2.Diagnostics)
			}
		}
		if len(res.ApprovedCommands) != 1 || res.ApprovedCommands[0] != "kill rat" {
			t.Fatalf("unexpected commands after death-to-menu: %v", res.ApprovedCommands)
		}
	})
}

func TestReplayHealthBucketPolarityIndependence(t *testing.T) {
	cfg := combat.DefaultConfig()
	cfg.SafeTargets = []string{"rat"}

	makeScript := func(bucketPayload func(int) string) []DeltaStep {
		return []DeltaStep{
			initialLoginStep(),
			{
				Action:  "command",
				Command: "kill rat",
				Events: []DeltaEvent{
					{Kind: DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":0,"tnl":1000,"position":"fighting","fighting":true}`},
					{Kind: DeltaGMCP, Package: "Char.Combat", Payload: bucketPayload(0)},
					{Kind: DeltaText, Text: "Fight starts.\r\n<100hp 50m 100mv> "},
					{Kind: DeltaPrompt},
				},
			},
			{
				Action: "wait",
				Events: []DeltaEvent{
					{Kind: DeltaGMCP, Package: "Char.Vitals", Payload: `{"hp":20,"maxhp":100,"mp":50,"maxmp":50,"mv":100,"maxmv":100}`},
					{Kind: DeltaGMCP, Package: "Char.Combat", Payload: bucketPayload(5)},
					{Kind: DeltaText, Text: "Low HP!\r\n<20hp 50m 100mv> "},
					{Kind: DeltaPrompt},
				},
			},
		}
	}

	normal := func(b int) string {
		if b == 0 {
			return `{"fighting":true,"target":"a brown rat","condition":"is in excellent condition"}`
		}
		return fmt.Sprintf(`{"fighting":true,"target":"a brown rat","condition":"is pretty hurt","health_bucket":%d}`, b)
	}
	inverted := func(b int) string {
		inv := 7 - b
		if inv == 0 {
			return `{"fighting":true,"target":"a brown rat","condition":"is in excellent condition"}`
		}
		return fmt.Sprintf(`{"fighting":true,"target":"a brown rat","condition":"is in excellent condition","health_bucket":%d}`, inv)
	}

	r1, err := RunDeltaScript(cfg, DefaultAdapterConfig(), "pilot-1", true, true, makeScript(normal), syntheticPolicy("rat"))
	if err != nil {
		t.Fatal(err)
	}
	r2, err := RunDeltaScript(cfg, DefaultAdapterConfig(), "pilot-1", true, true, makeScript(inverted), syntheticPolicy("rat"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r1.ApprovedCommands, r2.ApprovedCommands) || r1.Report.Phase != r2.Report.Phase || r1.Report.FleeAttempts != r2.Report.FleeAttempts {
		t.Fatalf("decisions depended on health_bucket polarity: %+v vs %+v", r1.Report, r2.Report)
	}
}

func TestRunJSONLReplayAndDisconnectFailClosed(t *testing.T) {
	cfg := combat.DefaultConfig()
	cfg.SafeTargets = []string{"rat"}

	// Two JSONL lines: healthy login snapshot, then disconnect snapshot.
	jsonl := `{"session_id":"pilot-1","seq":1,"action":"observe","text":"A Quiet Courtyard\r\n","prompt_received":true,"events":[{"seq":1,"ts":"2026-01-01T00:00:01Z","kind":"prompt"}],"state_after":{"connected":true,"gmcp_enabled":true,"eor_enabled":true,"vitals":{"known":true,"fresh":true,"seq":1,"value":{"hp":100,"maxhp":100,"mp":50,"maxmp":50,"mv":100,"maxmv":100}},"status":{"known":true,"fresh":true,"seq":1,"value":{"name":"Pilot","level":1,"race":"Human","class":"Warrior","gold":0}},"progression":{"known":true,"fresh":true,"seq":1,"value":{"exp":0,"tnl":1000,"position":"standing","fighting":false}},"combat":{"known":true,"fresh":true,"seq":1,"value":{"fighting":false}},"equipment":{"known":true,"fresh":true,"seq":1,"value":{"wield":{"name":"a wooden training sword","vnum":901}}},"room":{"known":true,"fresh":true,"seq":1,"value":{"num":101,"name":"A Quiet Courtyard","area":"Yard","environment":"City","exits":{"n":102}}},"entities":{"known":true,"fresh":true,"seq":1,"value":{"num":101,"players":[],"mobs":[{"name":"a brown rat","target":"rat","fighting":false}],"items":[]}}}}
{"session_id":"pilot-1","seq":2,"action":"observe","text":"","prompt_received":false,"events":[{"seq":2,"ts":"2026-01-01T00:00:02Z","kind":"disconnect"}],"state_after":{"connected":false,"gmcp_enabled":true,"eor_enabled":true,"vitals":{"known":true,"fresh":true,"seq":1,"value":{"hp":100,"maxhp":100,"mp":50,"maxmp":50,"mv":100,"maxmv":100}},"status":{"known":true,"fresh":true,"seq":1,"value":{"name":"Pilot","level":1,"race":"Human","class":"Warrior","gold":0}},"progression":{"known":true,"fresh":true,"seq":1,"value":{"exp":0,"tnl":1000,"position":"standing","fighting":false}},"combat":{"known":true,"fresh":true,"seq":1,"value":{"fighting":false}},"equipment":{"known":true,"fresh":true,"seq":1,"value":{"wield":{"name":"a wooden training sword","vnum":901}}},"room":{"known":true,"fresh":true,"seq":1,"value":{"num":101,"name":"A Quiet Courtyard","area":"Yard","environment":"City","exits":{"n":102}}},"entities":{"known":true,"fresh":true,"seq":1,"value":{"num":101,"players":[],"mobs":[{"name":"a brown rat","target":"rat","fighting":false}],"items":[]}}}}
`
	res, err := RunJSONL(cfg, DefaultAdapterConfig(), []byte(jsonl), syntheticPolicy("rat"))
	if err != nil {
		t.Fatalf("RunJSONL: %v", err)
	}
	if res.AcceptedObservations != 1 || res.RejectedObservations != 1 {
		t.Fatalf("accepted=%d rejected=%d, want 1/1", res.AcceptedObservations, res.RejectedObservations)
	}
	if res.Steps[1].ObserveEffect.Reason != combat.ReasonDisconnected {
		t.Fatalf("disconnect step reason = %q, want disconnected", res.Steps[1].ObserveEffect.Reason)
	}
	if res.Steps[1].ProposalEffect == nil || res.Steps[1].ProposalEffect.Accepted || res.Steps[1].ProposalEffect.Reason != combat.ReasonObservationRejected {
		t.Fatalf("proposal after disconnect should be held with observation_rejected: %+v", res.Steps[1].ProposalEffect)
	}
}

func TestReplayMidFightAsyncLowHPAndRecoveryAfterBadSnapshot(t *testing.T) {
	cfg := combat.DefaultConfig()
	cfg.SafeTargets = []string{"rat"}

	// Already fighting at 60 HP, then:
	// - Step 2: async hit drops HP to 18 BEFORE prompt arrives (prompt_received=false) ->
	//   default RequirePrompt=true fails closed and holds proposals.
	// - Step 3: FlushAsyncPrompts delivers EOR prompt -> enters PhaseEscape and approves "flee".
	script := []DeltaStep{
		initialLoginStep(),
		{
			Action:  "command",
			Command: "kill rat",
			Events: []DeltaEvent{
				{Kind: DeltaGMCP, Package: "Char.Vitals", Payload: `{"hp":60,"maxhp":100,"mp":50,"maxmp":50,"mv":100,"maxmv":100}`},
				{Kind: DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":0,"tnl":1000,"position":"fighting","fighting":true}`},
				{Kind: DeltaGMCP, Package: "Char.Combat", Payload: `{"fighting":true,"target":"a brown rat","condition":"has some small wounds and scratches","health_bucket":2}`},
				{Kind: DeltaText, Text: "A brown rat hits you.\r\n<60hp 50m 100mv> "},
				{Kind: DeltaPrompt},
			},
		},
		{
			Action: "wait",
			Events: []DeltaEvent{
				{Kind: DeltaGMCP, Package: "Char.Vitals", Payload: `{"hp":18,"maxhp":100,"mp":50,"maxmp":50,"mv":100,"maxmv":100}`},
				{Kind: DeltaText, Text: "A brown rat critically bites you!\r\n"},
			},
		},
		{
			Action: "wait",
			Events: []DeltaEvent{
				{Kind: DeltaText, Text: "<18hp 50m 100mv> "},
				{Kind: DeltaPrompt},
			},
		},
	}

	res, err := RunDeltaScript(cfg, DefaultAdapterConfig(), "pilot-1", true, true, script, syntheticPolicy("rat"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Steps[2].ObserveEffect.Accepted || res.Steps[2].ObserveEffect.Reason != combat.ReasonStaleObservation {
		t.Fatalf("unprompted async damage step 2 = %+v, want stale_observation", res.Steps[2].ObserveEffect)
	}
	if res.Steps[2].ProposalEffect == nil || res.Steps[2].ProposalEffect.Accepted || res.Steps[2].ProposalEffect.Reason != combat.ReasonObservationRejected {
		t.Fatalf("proposal on rejected unprompted step 2 should be held: %+v", res.Steps[2].ProposalEffect)
	}
	if res.Steps[3].PhaseAfter != combat.PhaseEscape || !reflect.DeepEqual(res.ApprovedCommands, []string{"kill rat", "flee"}) {
		t.Fatalf("post-prompt recovery step 3 phase=%s cmds=%v", res.Steps[3].PhaseAfter, res.ApprovedCommands)
	}

	// Invalid combat.Config fails closed immediately.
	if _, err := RunSnapshots(combat.Config{}, DefaultAdapterConfig(), nil, nil); err == nil {
		t.Fatal("expected invalid combat.Config to fail closed")
	}
}

func sliceHasDiag(list []Diagnostic, want Diagnostic) bool {
	for _, d := range list {
		if d == want {
			return true
		}
	}
	return false
}
