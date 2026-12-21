package replay

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/darkpawns/combat"
)

func healthyWireSnapshot(seq uint64, edits ...func(*WireSnapshot)) WireSnapshot {
	inv := []WireItemEntry{{Name: "a waterskin", VNum: 902}}
	eq := map[string]WireItemEntry{"wield": {Name: "a wooden training sword", VNum: 901}}
	snap := WireSnapshot{
		SessionID:      "pilot-1",
		Seq:            seq,
		Text:           "A Quiet Courtyard\r\n<100hp 50m 100mv> ",
		PromptReceived: true,
		Events: []WireEvent{
			{Seq: seq, Kind: WireEventPrompt},
		},
		State: WireStateSnapshot{
			Connected:   true,
			GMCPEnabled: true,
			EOREnabled:  true,
			Vitals: WireTracked[WireVitals]{
				Known: true, Fresh: true, Seq: 1,
				Value: &WireVitals{HP: 100, MaxHP: 100, MP: 50, MaxMP: 50, MV: 100, MaxMV: 100},
			},
			Status: WireTracked[WireStatus]{
				Known: true, Fresh: true, Seq: 1,
				Value: &WireStatus{Name: "Pilot", Level: 1, Race: "Human", Class: "Warrior", Gold: 10},
			},
			Progression: WireTracked[WireProgression]{
				Known: true, Fresh: true, Seq: 1,
				Value: &WireProgression{Exp: 0, TNL: 1000, Position: "standing", Fighting: false},
			},
			Affects: WireTracked[WireAffects]{
				Known: true, Fresh: true, Seq: 1,
				Value: &WireAffects{Affects: []string{}},
			},
			Combat: WireTracked[WireCombat]{
				Known: true, Fresh: true, Seq: 1,
				Value: &WireCombat{Fighting: false},
			},
			Inventory: WireTracked[[]WireItemEntry]{
				Known: true, Fresh: true, Seq: 1,
				Value: &inv,
			},
			Equipment: WireTracked[map[string]WireItemEntry]{
				Known: true, Fresh: true, Seq: 1,
				Value: &eq,
			},
			Room: WireTracked[WireRoomInfo]{
				Known: true, Fresh: true, Seq: 1,
				Value: &WireRoomInfo{Num: 101, Name: "A Quiet Courtyard", Area: "Training Yard", Environment: "City", Exits: map[string]int{"n": 102}},
			},
			Entities: WireTracked[WireRoomEntities]{
				Known: true, Fresh: true, Seq: 1,
				Value: &WireRoomEntities{
					Num:     101,
					Players: []WireRoomPlayer{},
					Mobs:    []WireRoomMob{{Name: "a brown rat", Target: "rat", Fighting: false}},
					Items:   []WireRoomItem{{Name: "a fountain", Target: "fountain"}},
				},
			},
		},
	}
	for _, edit := range edits {
		if edit != nil {
			edit(&snap)
		}
	}
	return snap
}

func TestAdapterStripsWorldIdentifiersAndAliasesNothing(t *testing.T) {
	a := NewAdapter(DefaultAdapterConfig())
	snap := healthyWireSnapshot(5)
	got := a.Adapt(snap)

	if !got.Observation.Fresh || !got.Observation.Connected || got.Observation.Seq != 5 {
		t.Fatalf("healthy snapshot failed: %+v diags=%v", got.Observation, got.Diagnostics)
	}
	if len(got.Diagnostics) != 0 {
		t.Fatalf("unexpected diagnostics on healthy snapshot: %v", got.Diagnostics)
	}
	if got.Observation.Equipment["wield"].Name != "a wooden training sword" {
		t.Fatalf("wield = %+v", got.Observation.Equipment)
	}
	if got.Observation.Room.Name != "A Quiet Courtyard" || len(got.Observation.Entities.Mobs) != 1 {
		t.Fatalf("room/entities mismatch: %+v %+v", got.Observation.Room, got.Observation.Entities)
	}

	// Mutating original wire snapshot must not mutate adapted observation.
	snap.State.Vitals.Value.HP = 1
	snap.State.Entities.Value.Mobs[0].Name = "tampered"
	(*snap.State.Equipment.Value)["wield"] = WireItemEntry{Name: "tampered", VNum: 999}
	(*snap.State.Inventory.Value)[0].Name = "tampered"
	if got.Observation.Vitals.HP != 100 || got.Observation.Entities.Mobs[0].Name != "a brown rat" ||
		got.Observation.Equipment["wield"].Name != "a wooden training sword" || got.Observation.Inventory[0].Name != "a waterskin" {
		t.Fatalf("adapter aliased wire input: %+v", got.Observation)
	}

	// Verify ReplayStep and ReplayResult expose no world identifier keys.
	cfg := combat.DefaultConfig()
	cfg.SafeTargets = []string{"rat"}
	res, err := RunSnapshots(cfg, DefaultAdapterConfig(), []WireSnapshot{healthyWireSnapshot(5)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	low := strings.ToLower(string(raw))
	for _, forbidden := range []string{`"vnum"`, `"exits"`, `"num"`, `"target_hp"`, `"health_bucket"`} {
		if strings.Contains(low, forbidden) {
			t.Fatalf("replay output leaked %s: %s", forbidden, raw)
		}
	}
}

func TestAdapterFailClosedCases(t *testing.T) {
	cfg := combat.DefaultConfig()
	cfg.SafeTargets = []string{"rat"}

	cases := []struct {
		name       string
		edit       func(*WireSnapshot)
		wantDiag   Diagnostic
		wantReason string
	}{
		{
			name:       "disconnected",
			edit:       func(s *WireSnapshot) { s.State.Connected = false },
			wantDiag:   DiagDisconnected,
			wantReason: combat.ReasonDisconnected,
		},
		{
			name: "disconnect event conflicts with connected=true",
			edit: func(s *WireSnapshot) {
				s.Events = []WireEvent{{Seq: 6, Kind: WireEventDisconnect}}
			},
			wantDiag:   DiagDisconnectConflict,
			wantReason: combat.ReasonDisconnected,
		},
		{
			name:       "gmcp disabled",
			edit:       func(s *WireSnapshot) { s.State.GMCPEnabled = false },
			wantDiag:   DiagGMCPDisabled,
			wantReason: combat.ReasonStaleObservation,
		},
		{
			name:       "no prompt received",
			edit:       func(s *WireSnapshot) { s.PromptReceived = false; s.Events = nil },
			wantDiag:   DiagNoPrompt,
			wantReason: combat.ReasonStaleObservation,
		},
		{
			name: "prompt event conflicts with prompt_received=false",
			edit: func(s *WireSnapshot) {
				s.PromptReceived = false
				s.Events = []WireEvent{{Seq: 6, Kind: WireEventPrompt}}
			},
			wantDiag:   DiagPromptFlagConflict,
			wantReason: combat.ReasonStaleObservation,
		},
		{
			name:       "zero seq",
			edit:       func(s *WireSnapshot) { s.Seq = 0; s.Events = nil },
			wantDiag:   DiagZeroSeq,
			wantReason: combat.ReasonStaleObservation,
		},
		{
			name: "non-monotonic event seq",
			edit: func(s *WireSnapshot) {
				s.Events = []WireEvent{{Seq: 6, Kind: WireEventText, Text: "a"}, {Seq: 6, Kind: WireEventPrompt}}
			},
			wantDiag:   DiagNonMonotonicEvents,
			wantReason: combat.ReasonStaleObservation,
		},
		{
			name: "event seq exceeds snapshot seq",
			edit: func(s *WireSnapshot) {
				s.Events = []WireEvent{{Seq: 99, Kind: WireEventPrompt}}
			},
			wantDiag:   DiagSeqInconsistent,
			wantReason: combat.ReasonStaleObservation,
		},
		{
			name: "slot seq exceeds snapshot seq",
			edit: func(s *WireSnapshot) {
				s.State.Vitals.Seq = 99
			},
			wantDiag:   DiagSeqInconsistent,
			wantReason: combat.ReasonStaleObservation,
		},
		{
			name:       "unknown vitals",
			edit:       func(s *WireSnapshot) { s.State.Vitals = WireTracked[WireVitals]{} },
			wantDiag:   DiagVitalsUnknown,
			wantReason: combat.ReasonUnknownVitals,
		},
		{
			name:       "stale vitals",
			edit:       func(s *WireSnapshot) { s.State.Vitals.Fresh = false },
			wantDiag:   DiagVitalsStale,
			wantReason: combat.ReasonStaleObservation,
		},
		{
			name:       "known vitals with nil value",
			edit:       func(s *WireSnapshot) { s.State.Vitals.Value = nil },
			wantDiag:   DiagVitalsMissingValue,
			wantReason: combat.ReasonStaleObservation,
		},
		{
			name:       "unknown status",
			edit:       func(s *WireSnapshot) { s.State.Status = WireTracked[WireStatus]{} },
			wantDiag:   DiagStatusUnknown,
			wantReason: combat.ReasonUnknownStatus,
		},
		{
			name:       "unknown progression",
			edit:       func(s *WireSnapshot) { s.State.Progression = WireTracked[WireProgression]{} },
			wantDiag:   DiagProgressionUnknown,
			wantReason: combat.ReasonUnknownProgression,
		},
		{
			name:       "unknown combat",
			edit:       func(s *WireSnapshot) { s.State.Combat = WireTracked[WireCombat]{} },
			wantDiag:   DiagCombatUnknown,
			wantReason: combat.ReasonUnknownCombat,
		},
		{
			name:       "unknown equipment fails closed by default",
			edit:       func(s *WireSnapshot) { s.State.Equipment = WireTracked[map[string]WireItemEntry]{} },
			wantDiag:   DiagEquipmentUnknown,
			wantReason: combat.ReasonStaleObservation,
		},
		{
			name:       "stale room (e.g. failed flee)",
			edit:       func(s *WireSnapshot) { s.State.Room.Fresh = false; s.State.Entities.Fresh = false },
			wantDiag:   DiagRoomStale,
			wantReason: combat.ReasonStaleObservation,
		},
		{
			name: "darkness clears room and entities",
			edit: func(s *WireSnapshot) {
				s.State.Room = WireTracked[WireRoomInfo]{}
				s.State.Entities = WireTracked[WireRoomEntities]{}
			},
			wantDiag:   DiagRoomUnknown,
			wantReason: combat.ReasonUnknownRoom,
		},
		{
			name: "darkness text conflicts with cached known room",
			edit: func(s *WireSnapshot) {
				s.Text = "It is too dark here to see much of anything...\r\n"
				s.Events = []WireEvent{
					{Seq: 5, Kind: WireEventText, Text: s.Text},
					{Seq: 6, Kind: WireEventPrompt},
				}
			},
			wantDiag:   DiagDarknessConflict,
			wantReason: combat.ReasonStaleObservation,
		},
		{
			name: "room num and entities num disagree",
			edit: func(s *WireSnapshot) {
				s.State.Entities.Value.Num = 202
			},
			wantDiag:   DiagRoomEntityMismatch,
			wantReason: combat.ReasonStaleObservation,
		},
		{
			name: "blank room name",
			edit: func(s *WireSnapshot) {
				s.State.Room.Value.Name = "   "
			},
			wantDiag:   DiagInvalidRoom,
			wantReason: combat.ReasonStaleObservation,
		},
		{
			name: "async combat damage skew (combat fighting=true, progression standing)",
			edit: func(s *WireSnapshot) {
				s.State.Combat.Seq = 6
				s.State.Combat.Value = &WireCombat{Fighting: true, Target: "a brown rat"}
			},
			wantDiag:   DiagAsyncCombatSkew,
			wantReason: combat.ReasonContradictoryObservation,
		},
		{
			name: "negative hp preserved verbatim (CircleMUD dead)",
			edit: func(s *WireSnapshot) {
				s.State.Vitals.Value.HP = -14
				s.State.Progression.Value.Position = "dead"
			},
			wantDiag:   DiagSchemaGapNegativeHPDowned,
			wantReason: combat.ReasonInvalidVitals,
		},
		{
			name: "death text without GMCP dead position fails closed",
			edit: func(s *WireSnapshot) {
				s.Text = "You are dead!  Sorry...\r\n"
			},
			wantDiag:   DiagDeathWithoutGMCPUpdate,
			wantReason: combat.ReasonStaleObservation,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, err := combat.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			a := NewAdapter(DefaultAdapterConfig())
			// First accept a clean baseline at seq 4.
			base := a.Adapt(healthyWireSnapshot(4))
			st, eff := combat.Observe(st, base.Observation)
			if !eff.Accepted {
				t.Fatalf("baseline rejected: %+v", eff)
			}

			bad := a.Adapt(healthyWireSnapshot(6, tc.edit))
			if !bad.HasDiagnostic(tc.wantDiag) {
				t.Fatalf("diagnostics = %v, want %q", bad.Diagnostics, tc.wantDiag)
			}
			st, eff = combat.Observe(st, bad.Observation)
			if eff.Accepted || eff.Reason != tc.wantReason {
				t.Fatalf("Observe accepted=%v reason=%q, want rejected %q (diags=%v)", eff.Accepted, eff.Reason, tc.wantReason, bad.Diagnostics)
			}
			// Proposals MUST be blocked after any rejected observation.
			_, propEff := combat.Guard(st, combat.Proposal{Seq: st.LastSeq, Action: combat.ActionKill, Target: "rat"})
			if propEff.Accepted || propEff.Command != "" {
				t.Fatalf("proposal approved after rejected observation: %+v", propEff)
			}
		})
	}
}

func TestAdapterBenignDuplicateVsConflictingDuplicateAndSessionChange(t *testing.T) {
	cfg := combat.DefaultConfig()
	cfg.SafeTargets = []string{"rat"}

	// 1. Benign duplicate poll: observe(after_seq=5) returns seq=5, events=[],
	// prompt_received=false, identical state. Must NOT flag ConflictingDupSeq,
	// and combat.Observe treats it as duplicate_observation keeping ready=true.
	a := NewAdapter(DefaultAdapterConfig())
	st, err := combat.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	first := a.Adapt(healthyWireSnapshot(5))
	st, eff := combat.Observe(st, first.Observation)
	if !eff.Accepted {
		t.Fatalf("first obs rejected: %+v", eff)
	}

	benignDup := healthyWireSnapshot(5, func(s *WireSnapshot) {
		s.PromptReceived = false
		s.Events = nil
		s.Text = ""
	})
	dupAdapted := a.Adapt(benignDup)
	if dupAdapted.ConflictingDupSeq || !dupAdapted.HasDiagnostic(DiagDuplicateSeq) {
		t.Fatalf("benign duplicate misclassified: conflicting=%v diags=%v", dupAdapted.ConflictingDupSeq, dupAdapted.Diagnostics)
	}
	st, eff = combat.Observe(st, dupAdapted.Observation)
	if eff.Accepted || eff.Reason != combat.ReasonDuplicateObservation {
		t.Fatalf("benign duplicate effect = %+v", eff)
	}
	// State remains ready after a benign duplicate.
	_, propEff := combat.Guard(st, combat.Proposal{Seq: 5, Action: combat.ActionWait})
	if !propEff.Accepted {
		t.Fatalf("wait rejected after benign duplicate: %+v", propEff)
	}

	// 2. Conflicting duplicate seq: same seq=5, but HP changed to 10!
	corruptDup := healthyWireSnapshot(5, func(s *WireSnapshot) {
		s.State.Vitals.Value.HP = 10
	})
	corruptAdapted := a.Adapt(corruptDup)
	if !corruptAdapted.ConflictingDupSeq || !corruptAdapted.HasDiagnostic(DiagConflictingDuplicateSeq) {
		t.Fatalf("conflicting duplicate not detected: %+v", corruptAdapted)
	}

	// RunSnapshots must suppress policy proposals on a conflicting duplicate seq.
	proposedOnDup := false
	res, err := RunSnapshots(cfg, DefaultAdapterConfig(), []WireSnapshot{healthyWireSnapshot(5), corruptDup}, func(s combat.State, obs AdaptedObservation) *combat.Proposal {
		if obs.Observation.Seq == 5 && obs.HasDiagnostic(DiagDuplicateSeq) {
			proposedOnDup = true
		}
		if s.Phase == combat.PhaseIdle {
			return &combat.Proposal{Seq: s.LastSeq, Action: combat.ActionKill, Target: "rat"}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if proposedOnDup {
		t.Fatal("policy was called on a conflicting duplicate seq")
	}
	if res.DiagnosticCounts[DiagConflictingDuplicateSeq] != 1 {
		t.Fatalf("DiagnosticCounts = %+v", res.DiagnosticCounts)
	}

	// 3. Session ID mismatch mid-stream fails closed.
	mismatch := healthyWireSnapshot(7, func(s *WireSnapshot) {
		s.SessionID = "other-session"
	})
	misAdapted := a.Adapt(mismatch)
	if !misAdapted.HasDiagnostic(DiagSessionMismatch) || misAdapted.Observation.Fresh {
		t.Fatalf("session mismatch did not fail closed: fresh=%v diags=%v", misAdapted.Observation.Fresh, misAdapted.Diagnostics)
	}
}

func TestAdapterPreservesObservedEmptyEquipment(t *testing.T) {
	cfg := combat.DefaultConfig()
	cfg.SafeTargets = []string{"rat"}

	snap := healthyWireSnapshot(5, func(s *WireSnapshot) {
		empty := map[string]WireItemEntry{}
		s.State.Equipment = WireTracked[map[string]WireItemEntry]{Known: true, Fresh: true, Seq: 5, Value: &empty}
	})
	a := NewAdapter(DefaultAdapterConfig())
	adapted := a.Adapt(snap)
	if !adapted.Observation.Fresh || adapted.Observation.Equipment == nil || len(adapted.Observation.Equipment) != 0 {
		t.Fatalf("observed-empty equipment: fresh=%v eq=%#v diags=%v", adapted.Observation.Fresh, adapted.Observation.Equipment, adapted.Diagnostics)
	}
	st, err := combat.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	st, eff := combat.Observe(st, adapted.Observation)
	if !eff.Accepted || st.Phase != combat.PhaseIdle {
		t.Fatalf("observed-empty equipment should be accepted into idle: %+v", eff)
	}
	// Kill is blocked by missing_weapon, while wait is allowed.
	_, killEff := combat.Guard(st, combat.Proposal{Seq: 5, Action: combat.ActionKill, Target: "rat"})
	if killEff.Accepted || killEff.Reason != combat.ReasonMissingWeapon {
		t.Fatalf("kill without weapon: %+v", killEff)
	}
	if !reflect.DeepEqual(adapted.Observation.Equipment, map[string]combat.Item{}) {
		t.Fatalf("equipment mutated: %#v", adapted.Observation.Equipment)
	}
}

func TestSameNameFleeVisibleDirections(t *testing.T) {
	a := NewAdapter(DefaultAdapterConfig())
	first := healthyWireSnapshot(5)
	first.State.Room.Value.Exits = map[string]int{"n": 100, "e": 200}
	before := a.Adapt(first).Observation
	second := healthyWireSnapshot(10)
	second.State.Room.Value.Exits = map[string]int{"n": 100, "w": 300}
	after := a.Adapt(second).Observation
	if before.Room.Name != after.Room.Name || before.Room.Directions != "n e" || after.Room.Directions != "n w" {
		t.Fatalf("public exits: %v %v", before.Room, after.Room)
	}
	if visibleDirections(map[string]int{"w": 1, "n": 2, "secret": 3}) != after.Room.Directions {
		t.Fatal("destination numbers or hidden keys changed signature")
	}
}
