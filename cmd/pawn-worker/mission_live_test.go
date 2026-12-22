package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zax0rz/pawn-harness/internal/gemini"
	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/mission"
	"github.com/zax0rz/pawn-harness/internal/missionhost"
	"github.com/zax0rz/pawn-harness/internal/missionhost/missiontest"
)

type fakeLiveWorld struct {
	*missionhost.SynthWorld
	closed *int
}

func (f fakeLiveWorld) Counts() any  { return map[string]int{"actions": f.Actions} }
func (f fakeLiveWorld) Close() error { *f.closed++; return nil }

// The live wiring with every external effect faked: scope before connect, the
// owner's key and menu reach the decision function, the call budget stops the run
// without a retry, and accounting is reported. No network, game or model is used.
func TestLiveWorkerWiring(t *testing.T) {
	now := time.Date(2026, 12, 21, 3, 0, 0, 0, time.UTC)
	var dbPath string
	env := map[string]string{
		"PAWN_MISSION_LIVE": "1", "PAWN_MISSION_WORLD": "dp-local", "DP_CHAR_NAME": "Pip",
		"PAWN_GEMINI_API_KEY": "k-test",
	}
	layout := missionhost.SynthLayouts()["town"]

	run := func(t *testing.T, character string, calls string) (code, connects, closes, decides int, memory string, stdout, stderr string, eng *missiontest.Engine) {
		t.Helper()
		env["PAWN_MISSION_MODEL_CALLS"] = calls
		dbPath = filepath.Join(t.TempDir(), "pawn.db")
		env["PAWN_DB"] = dbPath
		eng = missiontest.New()
		host := missionhost.New(eng, func() time.Time { return now })
		st, err := host.Assign(context.Background(), missionhost.AssignRequest{World: "dp-local", Character: character, Goal: "bread-water", MaxSteps: 40, MaxSpend: 10, Deadline: "2026-12-21T04:00:00Z"})
		if err != nil {
			t.Fatal(err)
		}
		db, err := missionhost.OpenSynthDB(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		var last mission.Request
		var out, errb bytes.Buffer
		d := liveDeps{
			getenv: func(k string) string { return env[k] },
			connect: func(_ context.Context, cfg missionhost.LiveConfig, spec mission.Spec, spent int) (liveWorld, error) {
				connects++
				if cfg.Character != character || spec.MaxSpend != 10 || spent != 0 {
					t.Errorf("connect args: %+v %+v %d", cfg, spec, spent)
				}
				w, _ := missionhost.NewSynthWorld(db, st.ID, "town")
				return fakeLiveWorld{SynthWorld: w, closed: &closes}, nil
			},
			decide: func(_ context.Context, key, input, _ string, crit map[string]string) (gemini.Result, error) {
				decides++
				if key != "k-test" || !strings.Contains(input, `"goal"`) || len(crit) != len(last.Options) {
					t.Errorf("decide args: key=%q input=%q crit=%d", key, input, len(crit))
				}
				choice, err := missionhost.OraclePolicy{Layout: layout}.Choose(context.Background(), last)
				return gemini.Result{Choice: choice}, err
			},
			newPolicy: func(mem string, _ harness.MissionPolicyOptions, choose func(context.Context, string, []string) (string, error)) mission.Policy {
				memory = mem
				return mission.PolicyFunc(func(ctx context.Context, r mission.Request) (string, error) {
					last = r
					prompt, _ := json.Marshal(map[string]any{"goal": r.Spec.Goal, "room": r.Current.Room})
					return choose(ctx, string(prompt), r.Options)
				})
			},
			stdout: &out, stderr: &errb,
		}
		spec := mission.Spec{Scope: mission.Scope{World: st.World, Character: st.Character}, MaxSpend: st.MaxSpend}
		code = runLiveWith(context.Background(), d, host, spec, st.Spent, missionArgs{id: st.ID, world: "darkpawns"})
		return code, connects, closes, decides, memory, out.String(), errb.String(), eng
	}

	t.Run("scope mismatch never connects", func(t *testing.T) {
		code, connects, _, decides, _, _, _, _ := run(t, "Other", "")
		if code != 3 || connects != 0 || decides != 0 {
			t.Fatalf("code %d connects %d decides %d", code, connects, decides)
		}
	})
	t.Run("completes through chooser", func(t *testing.T) {
		code, connects, closes, decides, memory, stdout, stderr, eng := run(t, "Pip", "")
		var res missionhost.WorkerResult
		_ = json.Unmarshal([]byte(stdout), &res)
		if code != 0 || res.Status.State != "completed" || connects != 1 || closes != 1 || memory != dbPath || decides != res.Status.Steps || eng.StepCalls != res.Calls {
			t.Fatalf("code %d state %q connects %d closes %d memory %q decides %d steps %d\n%s", code, res.Status.State, connects, closes, memory, decides, res.Status.Steps, stderr)
		}
		if !strings.Contains(stderr, "mission_model_calls 12") || !strings.Contains(stderr, `dp_mission_commands {"actions":`) || strings.Contains(stderr, "k-test") {
			t.Fatalf("stderr: %s", stderr)
		}
	})
	t.Run("call budget stops without retry", func(t *testing.T) {
		code, _, closes, decides, _, stdout, stderr, eng := run(t, "Pip", "3")
		var res missionhost.WorkerResult
		_ = json.Unmarshal([]byte(stdout), &res)
		if code != 5 || decides != 3 || eng.StepCalls != 4 || res.Exit != "step_error" || res.Status.State != "active" || closes != 1 {
			t.Fatalf("code %d decides %d steps %d %+v\n%s", code, decides, eng.StepCalls, res, stderr)
		}
	})
}

// The real mission policy (harness.NewMissionPolicy) inside the live wiring, against
// the synthetic world. The fake decision function plays from world ground truth, so
// a failure means the policy dropped, reordered or rewrote the menu, or the prompt
// leaked a room key. Skips only while the harness night stub is present.
func TestLiveWorkerWithMissionPolicy(t *testing.T) {
	if _, err := harness.NewMissionPolicy(filepath.Join(t.TempDir(), "probe.db"), nil).Choose(context.Background(), mission.Request{}); err != nil && strings.Contains(err.Error(), "pending integration") {
		t.Skip("harness.NewMissionPolicy is the night stub; needs the real mission policy")
	}
	for _, goal := range []string{"water-bread", "bread-water"} {
		t.Run(goal, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "pawn.db")
			env := map[string]string{"PAWN_MISSION_LIVE": "1", "PAWN_MISSION_WORLD": "dp-local", "DP_CHAR_NAME": "Pip", "PAWN_GEMINI_API_KEY": "k-test", "PAWN_DB": dbPath}
			eng := missiontest.New()
			host := missionhost.New(eng, func() time.Time { return time.Date(2026, 12, 21, 3, 0, 0, 0, time.UTC) })
			st, err := host.Assign(context.Background(), missionhost.AssignRequest{World: "dp-local", Character: "Pip", Goal: goal, MaxSteps: 40, MaxSpend: 10, Deadline: "2026-12-21T04:00:00Z"})
			if err != nil {
				t.Fatal(err)
			}
			db, err := missionhost.OpenSynthDB(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			w, _ := missionhost.NewSynthWorld(db, st.ID, "loop")
			start, _ := w.Observe(context.Background())
			keys := map[string]bool{start.RoomKey: true}
			oracle := missionhost.OraclePolicy{Layout: missionhost.SynthLayouts()["loop"]}
			closes := 0
			var out, errb bytes.Buffer
			d := liveDeps{
				getenv: func(k string) string { return env[k] },
				connect: func(context.Context, missionhost.LiveConfig, mission.Spec, int) (liveWorld, error) {
					return fakeLiveWorld{SynthWorld: w, closed: &closes}, nil
				},
				decide: func(ctx context.Context, _, input, _ string, crit map[string]string) (gemini.Result, error) {
					cur, _ := w.Observe(ctx)
					keys[cur.RoomKey] = true
					for k := range keys {
						if strings.Contains(input, k) {
							t.Errorf("prompt leaked a room key")
						}
					}
					opts := make([]string, 0, len(crit))
					for k := range crit {
						opts = append(opts, k)
					}
					choice, err := oracle.Choose(ctx, mission.Request{Spec: mission.Spec{Goal: goal}, Start: start, Current: cur, Options: opts})
					return gemini.Result{Choice: choice}, err
				},
				newPolicy: newMissionPolicy,
				stdout:    &out, stderr: &errb,
			}
			spec := mission.Spec{Scope: mission.Scope{World: "dp-local", Character: "Pip"}, MaxSpend: 10}
			code := runLiveWith(context.Background(), d, host, spec, 0, missionArgs{id: st.ID, world: "darkpawns"})
			var res missionhost.WorkerResult
			_ = json.Unmarshal(out.Bytes(), &res)
			final, _ := w.Observe(context.Background())
			if code != 0 || res.Status.State != "completed" || final.Bread != 1 || final.Skin != "full" || final.RoomKey != start.RoomKey {
				t.Fatalf("code %d %+v final %+v\n%s", code, res, final, errb.String())
			}
		})
	}
}

// A map the owner asked for must load before the worker logs in, and reaches the policy.
func TestLiveWorkerGameMap(t *testing.T) {
	good := filepath.Join(t.TempDir(), "map.xml")
	if err := os.WriteFile(good, []byte(`<map><rooms><room id="1" title="Temple"/></rooms></map>`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, source string
		code, rooms  int
		connects     bool
	}{
		{"unset", "", 5, 0, true},
		{"file", good, 5, 1, true},
		{"missing file", good + ".gone", 5, 0, false},
		{"bad source", "map.xml", 2, 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := map[string]string{"PAWN_MISSION_LIVE": "1", "PAWN_MISSION_WORLD": "dp-local", "DP_CHAR_NAME": "Pip", "PAWN_GEMINI_API_KEY": "k-test", "PAWN_DB": filepath.Join(t.TempDir(), "pawn.db"), "PAWN_MISSION_MAP": c.source}
			connected := false
			var errb bytes.Buffer
			d := liveDeps{
				getenv: func(k string) string { return env[k] },
				connect: func(context.Context, missionhost.LiveConfig, mission.Spec, int) (liveWorld, error) {
					connected = true
					return nil, harness.UnavailableError("no game in this test")
				},
				stdout: &bytes.Buffer{}, stderr: &errb,
			}
			spec := mission.Spec{Scope: mission.Scope{World: "dp-local", Character: "Pip"}}
			code := runLiveWith(context.Background(), d, missionhost.New(missiontest.New(), time.Now), spec, 0, missionArgs{})
			if code != c.code || connected != c.connects || strings.Contains(errb.String(), "mission_map rooms=1") != (c.rooms == 1) {
				t.Fatalf("code %d connected %v stderr %q", code, connected, errb.String())
			}
		})
	}
}
