package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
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
	for _, run := range [][2]string{{"water-bread", ""}, {"bread-water", ""}, {"water-bread", "detailed"}} {
		goal, view := run[0], run[1]
		t.Run(goal+" "+view, func(t *testing.T) {
			ctx := context.Background()
			dbPath := filepath.Join(t.TempDir(), "pawn.db")
			env := map[string]string{"PAWN_MISSION_LIVE": "1", "PAWN_MISSION_WORLD": "dp-local", "DP_CHAR_NAME": "Pip", "PAWN_GEMINI_API_KEY": "k-test", "PAWN_DB": dbPath, "PAWN_MISSION_VIEW": view}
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
				decide: func(ctx context.Context, key, input, instructions string, crit map[string]string) (gemini.Result, error) {
					decides++
					cur, _ := w.Observe(ctx)
					keys[cur.RoomKey] = true
					for k := range keys {
						if strings.Contains(input, k) {
							t.Errorf("prompt leaked a private room key")
						}
					}
					wantInstructions := harness.PlainMissionInstructions(goal)
					if view == "detailed" {
						wantInstructions = missionhost.LiveInstructions
					}
					if detailed := json.Valid([]byte(input)); key != "k-test" || detailed != (view == "detailed") || instructions != wantInstructions {
						t.Errorf("decide got key %q, detailed %v, instructions %q", key, detailed, instructions)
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
			spec := mission.Spec{Scope: mission.Scope{World: "dp-local", Character: "Pip"}, Goal: goal, MaxSpend: 10}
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

// lineWorld is three numbered rooms in a row, keyed like a real game.
type lineWorld struct{ at int }

func (w *lineWorld) Observe(context.Context) (mission.Observation, error) {
	names := []string{"Temple", "Road", "Market"}
	o := mission.Observation{RoomKey: strconv.Itoa(90001 + w.at), Room: names[w.at], Gold: 20, Skin: "empty"}
	if w.at > 0 {
		o.Exits = append(o.Exits, mission.Exit{Direction: "west", Name: names[w.at-1]})
	}
	if w.at < 2 {
		o.Exits = append(o.Exits, mission.Exit{Direction: "east", Name: names[w.at+1]})
	}
	return o, nil
}

func (w *lineWorld) Act(ctx context.Context, a string) (mission.Observation, error) {
	switch a {
	case "move east":
		w.at++
	case "move west":
		w.at--
	}
	return w.Observe(ctx)
}
func (*lineWorld) Counts() any  { return nil }
func (*lineWorld) Close() error { return nil }

// The store blanks room keys in requests, so only a run through it shows that the
// game's map still finds the character. The player here can see nothing but the map:
// it walks to the market, a second worker process walks it home.
func TestLiveWorkerGameMapRealStore(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mapPath := filepath.Join(dir, "map.xml")
	if err := os.WriteFile(mapPath, []byte(`<map><rooms>
<room id="90001" area="1" title="Temple"><exit direction="east" target="90002"/></room>
<room id="90002" area="1" title="Road"><exit direction="west" target="90001"/><exit direction="east" target="90003"/></room>
<room id="90003" area="1" title="Market"><exit direction="west" target="90002"/></room></rooms></map>`), 0o600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dir, "pawn.db")
	env := map[string]string{"PAWN_MISSION_LIVE": "1", "PAWN_MISSION_WORLD": "dp-local", "DP_CHAR_NAME": "Pip", "PAWN_GEMINI_API_KEY": "k-test", "PAWN_DB": dbPath, "PAWN_MISSION_MAP": mapPath, "PAWN_MISSION_VIEW": "detailed"}
	store, err := mission.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	host := missionhost.New(store, nil)
	st, err := host.Assign(ctx, missionhost.AssignRequest{World: "dp-local", Character: "Pip", Goal: "water-bread", MaxSteps: 20, MaxSpend: 10,
		Deadline: time.Now().UTC().Add(time.Hour).Format("2006-01-02T15:04:05Z")})
	if err != nil {
		t.Fatal(err)
	}
	w := &lineWorld{}
	home := false
	var seen []string
	var errb bytes.Buffer
	d := liveDeps{
		getenv:  func(k string) string { return env[k] },
		connect: func(context.Context, missionhost.LiveConfig, mission.Spec, int) (liveWorld, error) { return w, nil },
		decide: func(_ context.Context, _, input, _ string, _ map[string]string) (gemini.Result, error) {
			if strings.Contains(input, "9000") {
				t.Error("prompt leaked a private room key")
			}
			type route struct {
				Name, First string
				Moves       int
			}
			var p struct {
				GameMap *struct {
					Places    []route
					StartRoom *route `json:"start_room"`
				} `json:"game_map"`
			}
			if err := json.Unmarshal([]byte(input), &p); err != nil || p.GameMap == nil {
				t.Fatalf("no game map in the prompt (%v)", err)
			}
			if home {
				seen = append(seen, fmt.Sprintf("home %d", p.GameMap.StartRoom.Moves))
				return gemini.Result{Choice: "move " + p.GameMap.StartRoom.First}, nil
			}
			for _, r := range p.GameMap.Places {
				if r.Name == "Market" {
					seen = append(seen, fmt.Sprintf("market %d", r.Moves))
					return gemini.Result{Choice: "move " + r.First}, nil
				}
			}
			return gemini.Result{Choice: "look"}, nil
		},
		newPolicy: newMissionPolicy, stdout: &bytes.Buffer{}, stderr: &errb,
	}
	spec := mission.Spec{Scope: mission.Scope{World: "dp-local", Character: "Pip"}, MaxSpend: 10}
	for _, home = range []bool{false, true} {
		if code := runLiveWith(ctx, d, host, spec, 0, missionArgs{id: st.ID, world: "darkpawns", steps: 2}); code != 0 {
			t.Fatalf("code %d\n%s", code, errb.String())
		}
	}
	if got := strings.Join(seen, ", "); got != "market 2, market 1, home 2, home 1" || w.at != 0 {
		t.Fatalf("map showed %q, ended in room %d", got, w.at)
	}
}

// roadWorld is a road of numbered rooms that look exactly alike.
type roadWorld struct{ at int }

func (w *roadWorld) Observe(context.Context) (mission.Observation, error) {
	return mission.Observation{RoomKey: strconv.Itoa(90001 + w.at), Room: "Wall Road", Gold: 20, Skin: "empty",
		Exits: []mission.Exit{{Direction: "north", Name: "Wall Road"}, {Direction: "south", Name: "Wall Road"}}}, nil
}

func (w *roadWorld) Act(ctx context.Context, a string) (mission.Observation, error) {
	switch a {
	case "move north":
		w.at++
	case "move south":
		w.at--
	}
	return w.Observe(ctx)
}
func (*roadWorld) Counts() any  { return nil }
func (*roadWorld) Close() error { return nil }

// Walking along a road of identical rooms is progress. The player must not be told
// that it stayed put, is stuck, or is back at the start, until it really is.
func TestLiveWorkerIdenticalRoomsRealStore(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "pawn.db")
	env := map[string]string{"PAWN_MISSION_LIVE": "1", "PAWN_MISSION_WORLD": "dp-local", "DP_CHAR_NAME": "Pip", "PAWN_GEMINI_API_KEY": "k-test", "PAWN_DB": dbPath, "PAWN_MISSION_VIEW": "detailed"}
	store, err := mission.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	host := missionhost.New(store, nil)
	st, err := host.Assign(ctx, missionhost.AssignRequest{World: "dp-local", Character: "Pip", Goal: "water-bread", MaxSteps: 20, MaxSpend: 10,
		Deadline: time.Now().UTC().Add(time.Hour).Format("2006-01-02T15:04:05Z")})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	script := []string{"move north", "move north", "move north", "move south", "move south", "move south", "look"}
	d := liveDeps{
		getenv: func(k string) string { return env[k] },
		connect: func(context.Context, missionhost.LiveConfig, mission.Spec, int) (liveWorld, error) {
			return &roadWorld{}, nil
		},
		decide: func(_ context.Context, _, input, _ string, _ map[string]string) (gemini.Result, error) {
			if strings.Contains(input, "9000") || strings.Contains(input, "room_") {
				t.Error("prompt leaked a room key")
			}
			var p struct {
				AtStart  bool     `json:"at_start_room"`
				Refusals []string `json:"refusals"`
				Current  struct{ Place string }
				Pacing   struct {
					Unchanged int `json:"consecutive_unchanged"`
				}
			}
			if err := json.Unmarshal([]byte(input), &p); err != nil {
				t.Fatal(err)
			}
			if len(p.Refusals) != 0 || p.Pacing.Unchanged != 0 {
				t.Errorf("step %d: refusals %v, unchanged %d after a real move", len(got), p.Refusals, p.Pacing.Unchanged)
			}
			got = append(got, fmt.Sprintf("%s:%v", p.Current.Place, p.AtStart))
			return gemini.Result{Choice: script[len(got)-1]}, nil
		},
		newPolicy: newMissionPolicy, stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{},
	}
	spec := mission.Spec{Scope: mission.Scope{World: "dp-local", Character: "Pip"}, MaxSpend: 10}
	if code := runLiveWith(ctx, d, host, spec, 0, missionArgs{id: st.ID, world: "darkpawns", steps: len(script)}); code != 0 {
		t.Fatalf("code %d", code)
	}
	want := "place_1:true place_2:false place_3:false place_4:false place_3:false place_2:false place_1:true"
	if strings.Join(got, " ") != want {
		t.Fatalf("places %v, want %s", got, want)
	}
}
