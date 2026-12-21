package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zax0rz/pawn-harness/internal/gemini"
	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/mission"
	"github.com/zax0rz/pawn-harness/internal/missionhost"
)

// The live wiring (scope check -> connect -> Chooser -> harness.NewMissionPolicy ->
// RunWorker) on the REAL mission store, which blanks RoomKey and annotates History
// before the policy sees a request. TestLiveWorkerWithMissionPolicy covers the same
// wiring on the in-memory plumbing engine. The fake decision function plays from
// world ground truth and fails on any prompt that names a private room key.
func TestLiveWorkerWithMissionPolicyRealStore(t *testing.T) {
	for _, goal := range []string{"water-bread", "bread-water"} {
		t.Run(goal, func(t *testing.T) {
			ctx := context.Background()
			dbPath := filepath.Join(t.TempDir(), "pawn.db")
			env := map[string]string{"PAWN_MISSION_LIVE": "1", "PAWN_MISSION_WORLD": "dp-local", "DP_CHAR_NAME": "Pip", "PAWN_GEMINI_API_KEY": "k-test", "PAWN_DB": dbPath}
			store, err := mission.Open(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = store.Close() }()
			host := missionhost.New(store, nil)
			st, err := host.Assign(ctx, missionhost.AssignRequest{World: "dp-local", Character: "Pip", Goal: goal, MaxSteps: 40, MaxSpend: 10,
				Deadline: time.Now().UTC().Add(time.Hour).Format("2006-01-02T15:04:05Z")})
			if err != nil {
				t.Fatal(err)
			}
			db, err := missionhost.OpenSynthDB(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			w, _ := missionhost.NewSynthWorld(db, st.ID, "loop")
			start, _ := w.Observe(ctx)
			oracle := missionhost.OraclePolicy{Layout: missionhost.SynthLayouts()["loop"]}
			keys := map[string]bool{start.RoomKey: true}
			var acts []string
			closes, decides := 0, 0
			var out, errb bytes.Buffer
			d := liveDeps{
				getenv: func(k string) string { return env[k] },
				connect: func(context.Context, missionhost.LiveConfig, mission.Spec, int) (liveWorld, error) {
					return recordingLiveWorld{fakeLiveWorld{SynthWorld: w, closed: &closes}, &acts}, nil
				},
				decide: func(ctx context.Context, key, input, _ string, crit map[string]string) (gemini.Result, error) {
					decides++
					cur, _ := w.Observe(ctx)
					keys[cur.RoomKey] = true
					for k := range keys {
						if strings.Contains(input, k) {
							t.Errorf("prompt leaked a private room key")
						}
					}
					if key != "k-test" || !json.Valid([]byte(input)) {
						t.Errorf("decide got key %q valid-json %v", key, json.Valid([]byte(input)))
					}
					opts := make([]string, 0, len(crit))
					for k := range crit {
						opts = append(opts, k)
					}
					choice, err := oracle.Choose(ctx, mission.Request{Spec: mission.Spec{Goal: goal}, Start: start, Current: cur, Options: opts})
					return gemini.Result{Choice: choice}, err
				},
				newPolicy: harness.NewMissionPolicy,
				stdout:    &out, stderr: &errb,
			}
			spec := mission.Spec{Scope: mission.Scope{World: "dp-local", Character: "Pip"}, MaxSpend: 10}
			code := runLiveWith(ctx, d, host, spec, 0, missionArgs{id: st.ID, world: "darkpawns"})
			var res missionhost.WorkerResult
			_ = json.Unmarshal(out.Bytes(), &res)
			final, _ := w.Observe(ctx)
			if code != 0 || res.Status.State != "completed" || final.Bread != 1 || final.Skin != "full" || final.RoomKey != start.RoomKey || closes != 1 {
				t.Fatalf("code %d %+v final %+v closes %d\n%s", code, res, final, closes, errb.String())
			}
			buys, fill, buy := 0, -1, -1
			for i, a := range acts {
				switch a {
				case "buy bread":
					buys++
					buy = i
				case "fill skin fountain":
					fill = i
				case "finish", "escalate", "wait":
					t.Fatalf("controller action dispatched: %v", acts)
				}
			}
			if buys != 1 || (goal == "water-bread") != (fill < buy) || decides != res.Status.Steps {
				t.Fatalf("world actions %v decides %d steps %d", acts, decides, res.Status.Steps)
			}
		})
	}
}

type recordingLiveWorld struct {
	fakeLiveWorld
	acts *[]string
}

func (r recordingLiveWorld) Act(ctx context.Context, a string) (mission.Observation, error) {
	*r.acts = append(*r.acts, a)
	return r.fakeLiveWorld.Act(ctx, a)
}
