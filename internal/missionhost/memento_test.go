package missionhost

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zax0rz/pawn-harness/internal/mission"
)

// runMemento drives one mission to a non-active state through the REAL mission
// store and the REAL harness mission policy, against the synthetic world sharing the
// same database file. It returns the final status, world actions and chooser stats.
func runMemento(t *testing.T, st *mission.Store, db string, character, goal, layout string) (mission.Status, []string, MementoStats) {
	t.Helper()
	ctx := context.Background()
	s, err := st.Start(ctx, mission.Spec{
		Scope: mission.Scope{World: "synthetic-memento", Character: character}, Goal: goal,
		MaxSteps: 40, MaxSpend: 10, Deadline: time.Now().UTC().Add(time.Hour).Truncate(time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	sdb, err := OpenSynthDB(db)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sdb.Close() }()
	w, err := NewSynthWorld(sdb, s.ID, layout)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	logged := worldFunc{w: w, log: &actions}
	pol := NewMementoSynth(db, w)
	for i := 0; i < 60 && s.State == "active"; i++ {
		if s, err = st.Step(ctx, s.ID, logged, pol); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}
	return s, actions, pol.Stats()
}

type worldFunc struct {
	w   *SynthWorld
	log *[]string
}

func (f worldFunc) Observe(ctx context.Context) (mission.Observation, error) { return f.w.Observe(ctx) }
func (f worldFunc) Act(ctx context.Context, a string) (mission.Observation, error) {
	*f.log = append(*f.log, a)
	return f.w.Act(ctx, a)
}

func orderIn(actions []string, goal string) bool {
	f, b := -1, -1
	for i, a := range actions {
		if a == "fill skin fountain" && f < 0 {
			f = i
		}
		if a == "buy bread" && b < 0 {
			b = i
		}
	}
	if f < 0 || b < 0 {
		return false
	}
	if goal == GoalWaterBread {
		return f < b
	}
	return b < f
}

func count(xs []string, s string) int {
	n := 0
	for _, x := range xs {
		if x == s {
			n++
		}
	}
	return n
}

func TestMementoSynthRealStoreAndPolicy(t *testing.T) {
	for _, layout := range []string{"town", "loop"} {
		t.Run(layout, func(t *testing.T) {
			db := filepath.Join(t.TempDir(), "pawn.db")
			st, err := mission.Open(db)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = st.Close() }()

			// Cold memory, then warm memory for the same character, both goal orders.
			cold, coldActs, coldStats := runMemento(t, st, db, "pip", GoalWaterBread, layout)
			warm, warmActs, warmStats := runMemento(t, st, db, "pip", GoalBreadWater, layout)
			// Negative control: a different character in the same world and database
			// must not see pip's memory.
			other, otherActs, otherStats := runMemento(t, st, db, "quill", GoalBreadWater, layout)

			for _, c := range []struct {
				name  string
				s     mission.Status
				acts  []string
				goal  string
				stats MementoStats
			}{{"cold", cold, coldActs, GoalWaterBread, coldStats}, {"warm", warm, warmActs, GoalBreadWater, warmStats}, {"other", other, otherActs, GoalBreadWater, otherStats}} {
				if c.s.State != "completed" || c.s.Current.Bread != 1 || c.s.Current.Skin != "full" {
					t.Fatalf("%s: state %q reason %q current %+v", c.name, c.s.State, c.s.Reason, c.s.Current)
				}
				if count(c.acts, "buy bread") != 1 || !orderIn(c.acts, c.goal) {
					t.Fatalf("%s: world actions %v", c.name, c.acts)
				}
				if c.stats.LeakRefusals != 0 || c.stats.Prompts != c.s.Steps || c.stats.MemoryGuided+c.stats.OracleFallback != c.stats.Prompts {
					t.Fatalf("%s: stats %+v steps %d", c.name, c.stats, c.s.Steps)
				}
				for _, a := range c.acts {
					if a == "finish" || a == "escalate" || a == "wait" {
						t.Fatalf("%s: controller action reached the world: %v", c.name, c.acts)
					}
				}
			}
			if warmStats.MemoryGuided == 0 {
				t.Fatalf("warm mission never followed a remembered route: cold %+v warm %+v", coldStats, warmStats)
			}
			if otherStats.MemoryGuided >= warmStats.MemoryGuided {
				t.Fatalf("other character got pip's memory: warm %+v other %+v", warmStats, otherStats)
			}
			t.Logf("%s memory-guided/prompts: cold %d/%d warm %d/%d other-character %d/%d",
				layout, coldStats.MemoryGuided, coldStats.Prompts, warmStats.MemoryGuided, warmStats.Prompts, otherStats.MemoryGuided, otherStats.Prompts)
		})
	}
}

// The leak guard must actually fire: a prompt that names a private key is refused
// and never becomes a choice.
func TestMementoSynthRefusesLeakedKey(t *testing.T) {
	sdb, err := OpenSynthDB(filepath.Join(t.TempDir(), "pawn.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sdb.Close() }()
	w, _ := NewSynthWorld(sdb, "m_0123456789abcdef", "town")
	m := NewMementoSynth(filepath.Join(t.TempDir(), "mem.db"), w)
	_, err = m.choose(context.Background(), `{"current":{"room":"`+w.roomKey(2)+`"}}`, []string{"look", "wait"})
	if err == nil || !strings.Contains(err.Error(), "private room key") || m.Stats().LeakRefusals != 1 {
		t.Fatalf("err %v stats %+v", err, m.Stats())
	}
}
