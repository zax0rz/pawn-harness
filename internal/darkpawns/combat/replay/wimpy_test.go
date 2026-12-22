package replay

import (
	"testing"

	"github.com/zax0rz/pawn-harness/internal/darkpawns/combat"
	"github.com/zax0rz/pawn-harness/internal/darkpawns/combat/capabilities"
	"github.com/zax0rz/pawn-harness/internal/darkpawns/combat/recovery"
)

func TestAutomaticFleeNeedsNewRoomAndFightEnd(t *testing.T) {
	cfg := combat.DefaultConfig()
	cfg.SafeTargets = []string{"rat"}
	for _, tc := range []struct {
		name    string
		refresh bool
		success bool
	}{
		{"confirmed", true, true}, {"old entities", false, true}, {"attempt alone", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fight := DeltaStep{Action: "command", Command: "kill rat", Events: []DeltaEvent{
				{Kind: DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":1,"tnl":999,"position":"fighting","fighting":true}`},
				{Kind: DeltaGMCP, Package: "Char.Combat", Payload: `{"fighting":true,"target":"a brown rat","condition":"excellent","health_bucket":0}`},
				{Kind: DeltaPrompt}}}
			end := DeltaStep{Action: "wait", Events: []DeltaEvent{
				{Kind: DeltaText, Text: "You wimp out, and attempt to flee!\r\n"},
				{Kind: DeltaGMCP, Package: "Char.Vitals", Payload: `{"hp":4,"maxhp":100,"mp":50,"maxmp":50,"mv":90,"maxmv":100}`},
				{Kind: DeltaGMCP, Package: "Char.Combat", Payload: `{"fighting":false}`},
				{Kind: DeltaGMCP, Package: "Char.Progression", Payload: `{"exp":0,"tnl":1000,"position":"standing","fighting":false}`}}}
			if tc.success {
				end.Events = append(end.Events, DeltaEvent{Kind: DeltaText, Text: "You flee head over heels.\r\n"})
			}
			if tc.refresh {
				end.Events = append(end.Events, DeltaEvent{Kind: DeltaGMCP, Package: "Room.Info", Payload: `{"num":102,"name":"Lane","exits":{}}`}, DeltaEvent{Kind: DeltaGMCP, Package: "Room.Entities", Payload: `{"num":102,"players":[],"mobs":[],"items":[]}`})
			}
			end.Events = append(end.Events, DeltaEvent{Kind: DeltaPrompt})
			rec, err := recovery.New(recovery.Config{SafeRooms: []recovery.Location{{Name: "lane"}}})
			if err != nil {
				t.Fatal(err)
			}
			config := capabilities.DefaultConfig()
			config.SafeTargets = cfg.SafeTargets
			v, err := capabilities.New(config)
			if err != nil {
				t.Fatal(err)
			}
			policy := func(s combat.State, a AdaptedObservation) *combat.Proposal {
				o := a.Observation
				var d recovery.Decision
				rec, d = rec.Step(recovery.Observation{Observation: o})
				if !o.Fresh || d.Escalate {
					return nil
				}
				if o.Combat.Fighting {
					sk, err := capabilities.ParsePractice("You know of the following skills:\r\nkick                 (poor) \r\n", 1, "Warrior", 1)
					if err != nil {
						t.Fatal(err)
					}
					_, m, why := v.Menu(capabilities.Evidence{Seq: o.Seq, Fresh: o.Fresh, Connected: o.Connected, Status: o.Status, Vitals: o.Vitals, Combat: o.Combat, Progression: o.Progression, Entities: o.Entities, Equipment: o.Equipment, Skills: sk})
					ready := m.Ready()
					if why != "" || len(ready) != 1 || ready[0].Action != "kick" {
						t.Fatalf("warrior menu: %s %+v", why, ready)
					}
				}
				if s.Phase == combat.PhaseRecover && d.Command != "rest" {
					return nil
				}
				return syntheticPolicy("rat")(s, a)
			}
			res, err := RunDeltaScript(cfg, DefaultAdapterConfig(), "pilot", true, true, []DeltaStep{initialLoginStep(), fight, end}, policy)
			if err != nil {
				t.Fatal(err)
			}
			r := res.Report
			if (r.ServerEscapes == 1) != (tc.success && tc.refresh) || r.Escapes != 0 || r.Kills != 0 {
				t.Fatalf("wrong attribution %+v", r)
			}
			if tc.success && tc.refresh && (rec.Relocation != recovery.RelocationYes || len(res.ApprovedCommands) != 2 || res.ApprovedCommands[1] != "rest") {
				t.Fatalf("post-flee handoff: %v %v", rec.Phase, res.ApprovedCommands)
			}
			if tc.success && tc.refresh && (r.UnverifiedEnds != 0 || r.Phase != combat.PhaseRecover) {
				t.Fatal(r)
			}
			if !tc.refresh && len(res.ApprovedCommands) > 1 {
				t.Fatal(res.ApprovedCommands)
			}
		})
	}
}
