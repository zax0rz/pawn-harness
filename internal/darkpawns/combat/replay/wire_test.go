package replay

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDecodeWireSnapshotObserveAndCommandAndTrajectory(t *testing.T) {
	// Synthetic dp-play-mcp ObserveResult JSON matching pkg/mudclient.ObserveResult.
	observeJSON := `{
		"session_id": "pilot-1",
		"seq": 10,
		"text": "A Quiet Courtyard\r\n<100hp 50m 100mv> ",
		"prompt_received": true,
		"events": [
			{"seq": 9, "ts": "2026-01-01T00:00:01Z", "kind": "text", "text": "A Quiet Courtyard\r\n"},
			{"seq": 10, "ts": "2026-01-01T00:00:02Z", "kind": "prompt"}
		],
		"state": {
			"connected": true,
			"gmcp_enabled": true,
			"eor_enabled": true,
			"vitals": {"known": true, "fresh": true, "seq": 1, "value": {"hp": 100, "maxhp": 100, "mp": 50, "maxmp": 50, "mv": 100, "maxmv": 100}},
			"status": {"known": true, "fresh": true, "seq": 2, "value": {"name": "Pilot", "level": 1, "race": "Human", "class": "Warrior", "gold": 5}},
			"progression": {"known": true, "fresh": true, "seq": 3, "value": {"exp": 0, "tnl": 1000, "bank_gold": 0, "alignment": 0, "position": "standing", "fighting": false}},
			"affects": {"known": true, "fresh": true, "seq": 4, "value": {"affects": []}},
			"combat": {"known": true, "fresh": true, "seq": 5, "value": {"fighting": false}},
			"inventory": {"known": true, "fresh": true, "seq": 6, "value": []},
			"equipment": {"known": true, "fresh": true, "seq": 7, "value": {"wield": {"name": "a wooden training sword", "vnum": 901}}},
			"room": {"known": true, "fresh": true, "seq": 8, "value": {"num": 101, "name": "A Quiet Courtyard", "area": "Training Yard", "environment": "City", "exits": {"n": 102}}},
			"entities": {"known": true, "fresh": true, "seq": 8, "value": {"num": 101, "players": [], "mobs": [{"name": "a brown rat", "target": "rat", "fighting": false}], "items": [{"name": "a fountain", "target": "fountain"}]}},
			"group": {"known": true, "fresh": true, "seq": 8, "value": {"grouped": false, "members": []}},
			"world_time": {"known": true, "fresh": true, "seq": 8, "value": {"hour": 12, "day": 1, "month": 1, "year": 1, "sunlight": "light"}}
		}
	}`

	snap, err := DecodeWireSnapshot([]byte(observeJSON))
	if err != nil {
		t.Fatalf("DecodeWireSnapshot observe: %v", err)
	}
	if snap.SessionID != "pilot-1" || snap.Seq != 10 || !snap.PromptReceived {
		t.Fatalf("envelope mismatch: %+v", snap)
	}
	if !snap.State.Inventory.Known || snap.State.Inventory.Value == nil || len(*snap.State.Inventory.Value) != 0 {
		t.Fatalf("observed-empty inventory lost: %+v", snap.State.Inventory)
	}
	if !snap.State.Combat.Known || snap.State.Combat.Value == nil || snap.State.Combat.Value.HealthBucket != nil {
		t.Fatalf("idle combat should keep HealthBucket nil: %+v", snap.State.Combat.Value)
	}

	// TrajectoryRecord JSONL row (state_before + state_after, action="command").
	trajJSON := `{
		"session_id": "pilot-1",
		"mode": "benchmark",
		"ts": "2026-01-01T00:00:03Z",
		"seq": 14,
		"action": "command",
		"command": "kill rat",
		"text": "You hit a brown rat.\r\n",
		"prompt_received": true,
		"events": [
			{"seq": 12, "ts": "2026-01-01T00:00:03Z", "kind": "gmcp", "package": "Char.Progression"},
			{"seq": 13, "ts": "2026-01-01T00:00:03Z", "kind": "gmcp", "package": "Char.Combat"},
			{"seq": 14, "ts": "2026-01-01T00:00:03Z", "kind": "prompt"}
		],
		"state_before": {"connected": true, "gmcp_enabled": true},
		"state_after": {
			"connected": true,
			"gmcp_enabled": true,
			"eor_enabled": true,
			"vitals": {"known": true, "fresh": true, "seq": 1, "value": {"hp": 100, "maxhp": 100, "mp": 50, "maxmp": 50, "mv": 100, "maxmv": 100}},
			"status": {"known": true, "fresh": true, "seq": 2, "value": {"name": "Pilot", "level": 1, "race": "Human", "class": "Warrior", "gold": 5}},
			"progression": {"known": true, "fresh": true, "seq": 12, "value": {"exp": 0, "tnl": 1000, "position": "fighting", "fighting": true}},
			"combat": {"known": true, "fresh": true, "seq": 13, "value": {"fighting": true, "target": "a brown rat", "condition": "is in excellent condition"}},
			"equipment": {"known": true, "fresh": true, "seq": 7, "value": {}},
			"room": {"known": true, "fresh": true, "seq": 8, "value": {"num": 101, "name": "A Quiet Courtyard"}},
			"entities": {"known": true, "fresh": true, "seq": 8, "value": {"num": 101, "players": [], "mobs": [{"name": "a brown rat", "target": "rat", "fighting": false}], "items": []}}
		}
	}`

	traj, err := DecodeWireSnapshot([]byte(trajJSON))
	if err != nil {
		t.Fatalf("DecodeWireSnapshot trajectory: %v", err)
	}
	if traj.Action != "command" || traj.Command != "kill rat" || traj.Seq != 14 {
		t.Fatalf("trajectory envelope: %+v", traj)
	}
	// Fighting target at 100% HP omits health_bucket on the wire (omitempty on 0);
	// decoder MUST preserve nil and never fabricate 0.
	if traj.State.Combat.Value == nil || !traj.State.Combat.Value.Fighting || traj.State.Combat.Value.HealthBucket != nil {
		t.Fatalf("omitted health_bucket must remain nil, got %+v", traj.State.Combat.Value)
	}
	// Observed-empty equipment {} stays non-nil empty map.
	if !traj.State.Equipment.Known || traj.State.Equipment.Value == nil || len(*traj.State.Equipment.Value) != 0 {
		t.Fatalf("observed-empty equipment lost: %+v", traj.State.Equipment)
	}

	// JSONL multi-line decoding skips blank lines and preserves order.
	jsonl := strings.ReplaceAll(observeJSON, "\n", " ") + "\n\n" + strings.ReplaceAll(trajJSON, "\n", " ") + "\n"
	list, err := DecodeTrajectoryJSONL([]byte(jsonl))
	if err != nil {
		t.Fatalf("DecodeTrajectoryJSONL: %v", err)
	}
	if len(list) != 2 || list[0].Seq != 10 || list[1].Seq != 14 {
		t.Fatalf("decoded %d snapshots: %+v", len(list), list)
	}
}

func TestWireTrackedJSONSemantics(t *testing.T) {
	// Unknown bucket omits value and leaves Value == nil.
	var unknown WireTracked[map[string]WireItemEntry]
	if err := json.Unmarshal([]byte(`{"known":false,"fresh":false}`), &unknown); err != nil {
		t.Fatal(err)
	}
	if unknown.Known || unknown.Fresh || unknown.Value != nil {
		t.Fatalf("unknown slot: %+v", unknown)
	}
	raw, err := json.Marshal(unknown)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"known":false,"fresh":false}` {
		t.Fatalf("marshaled unknown slot = %s", raw)
	}

	// Known observed-empty equipment preserves {} across round-trip.
	var emptyEq WireTracked[map[string]WireItemEntry]
	if err := json.Unmarshal([]byte(`{"known":true,"fresh":true,"seq":6,"value":{}}`), &emptyEq); err != nil {
		t.Fatal(err)
	}
	if !emptyEq.Known || !emptyEq.Fresh || emptyEq.Value == nil || len(*emptyEq.Value) != 0 {
		t.Fatalf("observed-empty equipment: %+v", emptyEq)
	}
	raw, err = json.Marshal(emptyEq)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"known":true,"fresh":true,"seq":6,"value":{}}` {
		t.Fatalf("marshaled empty eq = %s", raw)
	}

	// Known slot with omitted value stays Value == nil (never invented).
	var missingVal WireTracked[map[string]WireItemEntry]
	if err := json.Unmarshal([]byte(`{"known":true,"fresh":true,"seq":7}`), &missingVal); err != nil {
		t.Fatal(err)
	}
	if !missingVal.Known || missingVal.Value != nil {
		t.Fatalf("known-without-value should keep Value == nil: %+v", missingVal)
	}
}

func TestDecodeWireSnapshotFailsClosedOnMalformedOrMissingFields(t *testing.T) {
	badCases := []struct {
		name string
		raw  string
	}{
		{"empty", ``},
		{"not object", `[]`},
		{"missing seq", `{"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true}}`},
		{"negative seq", `{"seq":-1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true}}`},
		{"float seq", `{"seq":1.5,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true}}`},
		{"missing prompt_received", `{"seq":1,"state":{"connected":true,"gmcp_enabled":true}}`},
		{"missing state", `{"seq":1,"prompt_received":true}`},
		{"both state and state_after", `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true},"state_after":{"connected":true,"gmcp_enabled":true}}`},
		{"missing connected", `{"seq":1,"prompt_received":true,"state":{"gmcp_enabled":true}}`},
		{"missing gmcp_enabled", `{"seq":1,"prompt_received":true,"state":{"connected":true}}`},
		{"partial vitals missing maxhp", `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"vitals":{"known":true,"fresh":true,"seq":1,"value":{"hp":50,"mp":10,"maxmp":10,"mv":10,"maxmv":10}}}}`},
		{"float vitals hp", `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"vitals":{"known":true,"fresh":true,"seq":1,"value":{"hp":50.5,"maxhp":100,"mp":10,"maxmp":10,"mv":10,"maxmv":10}}}}`},
		{"status missing level", `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"status":{"known":true,"fresh":true,"seq":1,"value":{"name":"Pilot"}}}}`},
		{"progression missing fighting", `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"progression":{"known":true,"fresh":true,"seq":1,"value":{"exp":0,"tnl":1000,"position":"standing"}}}}`},
		{"combat missing fighting", `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"combat":{"known":true,"fresh":true,"seq":1,"value":{"target":"a brown rat"}}}}`},
		{"room missing name", `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"room":{"known":true,"fresh":true,"seq":1,"value":{"num":101}}}}`},
		{"slot missing fresh", `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"vitals":{"known":false}}}`},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := DecodeWireSnapshot([]byte(tc.raw)); err == nil {
				t.Fatalf("expected error for %s, got %+v", tc.name, got)
			}
		})
	}

	// Malformed JSONL line fails the entire decode.
	if _, err := DecodeTrajectoryJSONL([]byte("{\"seq\":1,\"prompt_received\":true,\"state\":{\"connected\":true,\"gmcp_enabled\":true}}\n{bad json}\n")); err == nil {
		t.Fatal("expected DecodeTrajectoryJSONL to fail closed on malformed line")
	}
}

func TestDecodeWireSnapshotSkillsAndDoors(t *testing.T) {
	// Valid skills (including omitted cost and explicit cost) and doors.
	raw := `{
		"seq": 22,
		"prompt_received": true,
		"state": {
			"connected": true,
			"gmcp_enabled": true,
			"skills": {
				"known": true,
				"fresh": true,
				"seq": 20,
				"value": {
					"practices": 3,
					"kind": "skill",
					"skills": [
						{"name": "kick", "proficiency": "average"},
						{"name": "bash", "proficiency": "not learned"},
						{"name": "magic missile", "proficiency": "poor", "cost": 15, "cost_unit": "mana"}
					]
				}
			},
			"doors": {
				"known": true,
				"fresh": true,
				"seq": 21,
				"value": {
					"num": 401,
					"doors": {
						"n": {"name": "gate", "state": "closed"},
						"e": {"state": "locked"},
						"s": {"name": "door", "state": "open"}
					}
				}
			}
		}
	}`
	snap, err := DecodeWireSnapshot([]byte(raw))
	if err != nil {
		t.Fatalf("DecodeWireSnapshot skills+doors: %v", err)
	}
	if !snap.State.Skills.Known || !snap.State.Skills.Fresh || snap.State.Skills.Value == nil {
		t.Fatalf("skills not decoded: %+v", snap.State.Skills)
	}
	sk := snap.State.Skills.Value
	if sk.Practices != 3 || sk.Kind != "skill" || len(sk.Skills) != 3 {
		t.Fatalf("skills value mismatch: %+v", sk)
	}
	if sk.Skills[0].Cost != nil {
		t.Fatalf("omitted skill cost must remain nil, got %+v", sk.Skills[0])
	}
	if sk.Skills[2].Cost == nil || *sk.Skills[2].Cost != 15 || sk.Skills[2].CostUnit != "mana" {
		t.Fatalf("explicit skill cost mismatch: %+v", sk.Skills[2])
	}
	if !snap.State.Doors.Known || !snap.State.Doors.Fresh || snap.State.Doors.Value == nil {
		t.Fatalf("doors not decoded: %+v", snap.State.Doors)
	}
	dr := snap.State.Doors.Value
	if dr.Num != 401 || len(dr.Doors) != 3 {
		t.Fatalf("doors value mismatch: %+v", dr)
	}
	if dr.Doors["n"] != (WireRoomDoor{Name: "gate", State: "closed"}) ||
		dr.Doors["e"] != (WireRoomDoor{Name: "", State: "locked"}) ||
		dr.Doors["s"] != (WireRoomDoor{Name: "door", State: "open"}) {
		t.Fatalf("doors map mismatch: %+v", dr.Doors)
	}

	// Observed-empty skills [] and observed-empty doors {} stay non-nil.
	emptyRaw := `{
		"seq": 23,
		"prompt_received": true,
		"state": {
			"connected": true,
			"gmcp_enabled": true,
			"skills": {"known": true, "fresh": true, "seq": 22, "value": {"practices": 0, "kind": "skill", "skills": []}},
			"doors": {"known": true, "fresh": true, "seq": 23, "value": {"num": 401, "doors": {}}}
		}
	}`
	emptySnap, err := DecodeWireSnapshot([]byte(emptyRaw))
	if err != nil {
		t.Fatalf("DecodeWireSnapshot observed-empty: %v", err)
	}
	if emptySnap.State.Skills.Value == nil || emptySnap.State.Skills.Value.Skills == nil || len(emptySnap.State.Skills.Value.Skills) != 0 {
		t.Fatalf("observed-empty skills lost: %+v", emptySnap.State.Skills)
	}
	if emptySnap.State.Doors.Value == nil || emptySnap.State.Doors.Value.Doors == nil || len(emptySnap.State.Doors.Value.Doors) != 0 {
		t.Fatalf("observed-empty doors lost: %+v", emptySnap.State.Doors)
	}

	// Missing skills/doors slots (old recordings) decode cleanly as unknown.
	oldRaw := `{"seq": 24, "prompt_received": true, "state": {"connected": true, "gmcp_enabled": true}}`
	oldSnap, err := DecodeWireSnapshot([]byte(oldRaw))
	if err != nil {
		t.Fatalf("DecodeWireSnapshot old row: %v", err)
	}
	if oldSnap.State.Skills.Known || oldSnap.State.Skills.Value != nil || oldSnap.State.Doors.Known || oldSnap.State.Doors.Value != nil {
		t.Fatalf("omitted skills/doors should be unknown: skills=%+v doors=%+v", oldSnap.State.Skills, oldSnap.State.Doors)
	}

	// Malformed skills and doors fail closed.
	badCases := []struct {
		name string
		raw  string
	}{
		{"skills missing kind", `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"skills":{"known":true,"fresh":true,"value":{"practices":0,"skills":[]}}}}`},
		{"skills empty kind", `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"skills":{"known":true,"fresh":true,"value":{"practices":0,"kind":"","skills":[]}}}}`},
		{"skills missing practices", `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"skills":{"known":true,"fresh":true,"value":{"kind":"skill","skills":[]}}}}`},
		{"skills negative practices", `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"skills":{"known":true,"fresh":true,"value":{"practices":-1,"kind":"skill","skills":[]}}}}`},
		{"skills missing array", `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"skills":{"known":true,"fresh":true,"value":{"practices":0,"kind":"skill"}}}}`},
		{"skills non-array", `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"skills":{"known":true,"fresh":true,"value":{"practices":0,"kind":"skill","skills":5}}}}`},
		{"skill entry missing name", `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"skills":{"known":true,"fresh":true,"value":{"practices":0,"kind":"skill","skills":[{"proficiency":"good"}]}}}}`},
		{"skill entry missing proficiency", `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"skills":{"known":true,"fresh":true,"value":{"practices":0,"kind":"skill","skills":[{"name":"kick"}]}}}}`},
		{"skill entry string cost", `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"skills":{"known":true,"fresh":true,"value":{"practices":0,"kind":"skill","skills":[{"name":"kick","proficiency":"good","cost":"5"}]}}}}`},
		{"skill entry negative cost", `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"skills":{"known":true,"fresh":true,"value":{"practices":0,"kind":"skill","skills":[{"name":"kick","proficiency":"good","cost":-1}]}}}}`},
		{"doors zero num", `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"doors":{"known":true,"fresh":true,"value":{"num":0,"doors":{}}}}}`},
		{"doors missing num", `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"doors":{"known":true,"fresh":true,"value":{"doors":{}}}}}`},
		{"doors missing map", `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"doors":{"known":true,"fresh":true,"value":{"num":101}}}}`},
		{"doors bad direction", `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"doors":{"known":true,"fresh":true,"value":{"num":101,"doors":{"x":{"state":"closed"}}}}}}`},
		{"doors bad state", `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"doors":{"known":true,"fresh":true,"value":{"num":101,"doors":{"s":{"state":"ajar"}}}}}}`},
		{"doors non-string name", `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"doors":{"known":true,"fresh":true,"value":{"num":101,"doors":{"s":{"name":5,"state":"closed"}}}}}}`},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := DecodeWireSnapshot([]byte(tc.raw)); err == nil {
				t.Fatalf("expected error for %s, got %+v", tc.name, got)
			}
		})
	}
}
