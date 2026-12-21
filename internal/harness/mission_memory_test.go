package harness

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zax0rz/pawn-harness/internal/mission"
)

func TestMissionMemoryForgetCorrectAndDreamReview(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mem.db")
	ctx := t.Context()
	clk := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	m, err := OpenMissionMemory(path)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	scope := mission.Scope{World: "w1", Character: "Pippin"}

	steps := []MissionReplayStep{
		{ObservedAt: clk, RoomKey: "home", Room: "Temple", Exits: []mission.Exit{{Direction: "south", Name: "Square"}}},
		{ObservedAt: clk.Add(time.Minute), RoomKey: "sq", Room: "Square", Exits: []mission.Exit{{Direction: "north", Name: "Temple"}, {Direction: "east", Name: "Bakery"}}, MovedFromPrev: "south", Fountain: true},
		{ObservedAt: clk.Add(2 * time.Minute), RoomKey: "bak", Room: "Bakery", Exits: []mission.Exit{{Direction: "west", Name: "Square"}}, MovedFromPrev: "east", ListedPrice: 4},
		{ObservedAt: clk.Add(3 * time.Minute), RoomKey: "bak", Room: "Bakery", MovedFromPrev: "list", BreadBought: true, PricePaid: 4},
	}
	if err := m.WarmSeed(ctx, scope, steps); err != nil {
		t.Fatal(err)
	}
	facts, err := m.Facts(ctx, scope, false)
	if err != nil || len(facts) == 0 {
		t.Fatalf("warm seed facts: %v %v", facts, err)
	}

	// Correct the bakery price fact.
	var quoteID string
	for _, f := range facts {
		if f.Kind == MissionFactShopQuote {
			quoteID = f.ID
		}
	}
	if quoteID == "" {
		t.Fatal("expected seeded quote fact")
	}
	corrected, err := m.Correct(ctx, scope, quoteID, "6", "shopkeeper raised prices")
	if err != nil {
		t.Fatal(err)
	}
	if corrected.Value != "6" || corrected.Provenance != "user_correction" {
		t.Fatalf("bad correction: %+v", corrected)
	}
	all, _ := m.Facts(ctx, scope, true)
	var oldSuperseded bool
	for _, f := range all {
		if f.ID == quoteID && f.SupersededBy == corrected.ID {
			oldSuperseded = true
		}
	}
	if !oldSuperseded {
		t.Fatal("old quote not superseded")
	}

	// Offline dream proposal must not auto-write lessons into active facts.
	proposal, err := m.ProposeDream(ctx, scope, "run-completed-1")
	if err != nil {
		t.Fatal(err)
	}
	if proposal.Status != "proposed" || len(proposal.SupportedFacts) == 0 {
		t.Fatalf("bad proposal: %+v", proposal)
	}
	before, _ := m.Facts(ctx, scope, false)
	for _, f := range before {
		if f.Kind == MissionFactDreamLesson {
			t.Fatal("dream wrote lesson without approval")
		}
	}
	if err := m.ReviewDream(ctx, scope, proposal.ID, false); err != nil {
		t.Fatal(err)
	}
	afterReject, _ := m.Facts(ctx, scope, false)
	if len(afterReject) != len(before) {
		t.Fatal("rejected dream mutated facts")
	}

	// Forget fountain: must disappear from active facts, survive restart, and be excluded from dreams.
	var fountainID string
	for _, f := range afterReject {
		if f.Kind == MissionFactFountain {
			fountainID = f.ID
		}
	}
	if err := m.Forget(ctx, scope, MissionForgetFilter{FactID: fountainID}); err != nil {
		t.Fatal(err)
	}
	m.Close()
	m, err = OpenMissionMemory(path)
	if err != nil {
		t.Fatal(err)
	}
	afterForget, _ := m.Facts(ctx, scope, false)
	for _, f := range afterForget {
		if f.Kind == MissionFactFountain {
			t.Fatal("forgotten fountain resurfaced after restart")
		}
	}
	p2, err := m.ProposeDream(ctx, scope, "run-completed-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range p2.SupportedFacts {
		if f.Kind == MissionFactFountain || strings.Contains(f.Value, "fountain") {
			t.Fatalf("forgotten fact leaked into dream: %+v", f)
		}
	}
	if err := m.ReviewDream(ctx, scope, p2.ID, true); err != nil {
		t.Fatal(err)
	}
	approved, _ := m.Facts(ctx, scope, false)
	var hasLesson bool
	for _, f := range approved {
		if f.Kind == MissionFactDreamLesson {
			hasLesson = true
		}
	}
	if !hasLesson {
		t.Fatal("approved dream lesson not stored")
	}
}

func TestMissionPolicyUsesWarmSeededRoutesWithoutLiveQuote(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mem.db")
	ctx := t.Context()
	clk := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	m, err := OpenMissionMemory(path)
	if err != nil {
		t.Fatal(err)
	}
	scope := mission.Scope{World: "w1", Character: "Pippin"}
	err = m.WarmSeed(ctx, scope, []MissionReplayStep{
		{ObservedAt: clk, RoomKey: "home", Room: "Temple", Exits: []mission.Exit{{Direction: "south", Name: "Square"}}},
		{ObservedAt: clk.Add(time.Minute), RoomKey: "sq", Room: "Square", Exits: []mission.Exit{{Direction: "north", Name: "Temple"}}, MovedFromPrev: "south", Fountain: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	m.Close()

	var calls []capturedCall
	p := NewMissionPolicyWithOptions(path, MissionPolicyOptions{}, captureChoose(&calls, "finish"))
	defer p.Close()
	home := roomObs("home", "Temple", 15, mission.Exit{Direction: "south", Name: "Square"})
	if _, err := p.Choose(ctx, mission.Request{ID: "r", Spec: testSpec("w1", "Pippin", "water-bread"), Start: home, Current: home, Options: missionTestOptions}); err != nil {
		t.Fatal(err)
	}
	pr := calls[0].prompt
	if len(pr.Memory.RouteToFountain) != 1 || pr.Memory.RouteToFountain[0].Direction != "south" {
		t.Fatalf("warm-seeded route missing: %+v", pr.Memory)
	}
	if pr.Current.FreshBreadQuote != 0 {
		t.Fatal("warm seed must never create a live quote")
	}
}

func TestMissionMemorySharesExplicitDBPathWithHarnessStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shared.db")
	ctx := t.Context()
	hs, err := OpenStore(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer hs.Close()
	mm, err := OpenMissionMemory(path)
	if err != nil {
		t.Fatal(err)
	}
	defer mm.Close()
	scope := mission.Scope{World: "w", Character: "Pippin"}
	if err := mm.WarmSeed(ctx, scope, []MissionReplayStep{
		{ObservedAt: time.Now().UTC(), RoomKey: "h", Room: "Temple"},
	}); err != nil {
		t.Fatal(err)
	}
	facts, err := mm.Facts(ctx, scope, false)
	if err != nil || len(facts) != 0 {
		t.Fatalf("unexpected facts from plain room seed: %v %v", facts, err)
	}
	// Re-open harness store on the same file to confirm schema/user_version untouched.
	hs2, err := OpenStore(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	_ = hs2.Close()
}
