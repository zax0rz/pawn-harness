package combat

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// TestGMCPFieldShapes anchors the observation types to the documented GMCP
// module shapes (Char.Vitals, Char.Status, Char.Progression, Char.Combat,
// Char.Items.Eq, Room.Entities). Unknown fields such as world identifiers
// are ignored rather than modelled.
func TestGMCPFieldShapes(t *testing.T) {
	var v Vitals
	if err := json.Unmarshal([]byte(`{"hp":80,"maxhp":100,"mp":20,"maxmp":20,"mv":98,"maxmv":100}`), &v); err != nil || v != (Vitals{80, 100, 20, 20, 98, 100}) {
		t.Fatalf("vitals %+v %v", v, err)
	}
	var st Status
	if err := json.Unmarshal([]byte(`{"name":"Walker","level":7,"race":"Elven","class":"Magic User","gold":12}`), &st); err != nil || st.Level != 7 || st.Name != "Walker" {
		t.Fatalf("status %+v %v", st, err)
	}
	var pr Progression
	if err := json.Unmarshal([]byte(`{"exp":12500,"tnl":7500,"bank_gold":400,"alignment":350,"position":"standing","fighting":false}`), &pr); err != nil || pr.TNL != 7500 || pr.Position != "standing" || pr.Fighting {
		t.Fatalf("progression %+v %v", pr, err)
	}
	var cb Combat
	if err := json.Unmarshal([]byte(`{"fighting":true,"target":"a cityguard","condition":"has some small wounds and scratches","health_bucket":2}`), &cb); err != nil || !cb.Fighting || cb.Target != "a cityguard" || cb.HealthBucket == nil || *cb.HealthBucket != 2 {
		t.Fatalf("combat %+v %v", cb, err)
	}
	cb = Combat{}
	if err := json.Unmarshal([]byte(`{"fighting":false}`), &cb); err != nil || cb.Fighting || cb.Target != "" || cb.HealthBucket != nil {
		t.Fatalf("idle combat %+v %v", cb, err)
	}
	var eq map[string]Item
	if err := json.Unmarshal([]byte(`{"wield":{"name":"a short sword","vnum":3020},"light":{"name":"a torch","vnum":3030}}`), &eq); err != nil || eq["wield"].Name != "a short sword" || eq["light"].Name != "a torch" {
		t.Fatalf("equipment %+v %v", eq, err)
	}
	var en Entities
	if err := json.Unmarshal([]byte(`{"num":3001,"players":[{"name":"Walker","position":"standing","fighting":false}],"mobs":[{"name":"a cityguard","target":"cityguard","fighting":false}],"items":[{"name":"a fountain","target":"fountain"}]}`), &en); err != nil || len(en.Mobs) != 1 || en.Mobs[0].Target != "cityguard" || len(en.Players) != 1 {
		t.Fatalf("entities %+v %v", en, err)
	}
	var rm Room
	if err := json.Unmarshal([]byte(`{"num":3001,"name":"The Temple Square","area":"Kir Drax'in","environment":"City","exits":{"n":3002,"s":3005}}`), &rm); err != nil || rm.Name != "The Temple Square" || rm.Environment != "City" {
		t.Fatalf("room %+v %v", rm, err)
	}
}

func TestNewRejectsInvalidConfig(t *testing.T) {
	base := DefaultConfig()
	base.SafeTargets = []string{"rat"}
	bad := []func(Config) Config{
		func(c Config) Config { c.SafeTargets = nil; return c },
		func(c Config) Config { c.SafeTargets = []string{""}; return c },
		func(c Config) Config { c.SafeTargets = []string{"2.rat"}; return c },
		func(c Config) Config { c.SafeTargets = []string{"rat;quit"}; return c },
		func(c Config) Config { c.SafeTargets = []string{"a rat"}; return c },
		func(c Config) Config { c.SafeTargets = []string{"Rat"}; return c },
		func(c Config) Config { c.SafeTargets = []string{"rat\n"}; return c },
		func(c Config) Config { c.GoalLevel = 1; return c },
		func(c Config) Config { c.FleeBelowPct = 0; return c },
		func(c Config) Config { c.FleeBelowPct = 100; return c },
		func(c Config) Config { c.RecoverToPct = c.FleeBelowPct; return c },
		func(c Config) Config { c.RecoverToPct = 101; return c },
		func(c Config) Config { c.MaxFleeAttempts = 0; return c },
		func(c Config) Config { c.MaxFightingObs = 0; return c },
		func(c Config) Config { c.MaxPendingObs = 0; return c },
		func(c Config) Config { c.MaxUnverifiedEnds = 0; return c },
		func(c Config) Config { c.MaxCommands = 0; return c },
		func(c Config) Config { c.MaxObservations = 0; return c },
	}
	for i, f := range bad {
		if _, err := New(f(base)); err == nil {
			t.Fatalf("case %d accepted %+v", i, f(base))
		}
	}
	if _, err := New(base); err != nil {
		t.Fatal(err)
	}
	base.SafeTargets = []string{"rat", "field_mouse", "cityguard"}
	if _, err := New(base); err != nil {
		t.Fatal(err)
	}
}

func TestZeroStateAndNilEventFailClosed(t *testing.T) {
	s, eff := Reduce(State{}, Observed(obs(1)))
	if eff.Accepted || eff.Reason != ReasonInvalidConfig || !reflect.DeepEqual(s, State{}) {
		t.Fatalf("zero state accepted an observation: %+v", eff)
	}
	s, eff = Reduce(State{}, Proposed(kill(1, "rat")))
	if eff.Accepted || eff.Reason != ReasonInvalidConfig || eff.Command != "" || !reflect.DeepEqual(s, State{}) {
		t.Fatalf("zero state approved a proposal: %+v", eff)
	}
	r := start(t, DefaultConfig())
	s, eff = Reduce(r.s, nil)
	if eff.Accepted || eff.Reason != ReasonInvalidProposal || s.Phase != PhaseStart {
		t.Fatalf("nil event: %+v", eff)
	}
}

// TestNoExactOpponentHealth is the boundary for hidden mob hit points: the
// observation types have no field for them, the report never emits one, and
// no verdict depends on the qualitative band's value or direction.
func TestNoExactOpponentHealth(t *testing.T) {
	for _, typ := range []reflect.Type{reflect.TypeOf(Combat{}), reflect.TypeOf(Mob{}), reflect.TypeOf(Room{})} {
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			name := strings.ToLower(f.Name + " " + f.Tag.Get("json"))
			if f.Name == "HealthBucket" {
				continue
			}
			if strings.Contains(name, "hp") || strings.Contains(name, "hit") || strings.Contains(name, "health") || strings.Contains(name, "vnum") || f.Tag.Get("json") == "num" {
				t.Errorf("%s.%s looks like exact or hidden state", typ.Name(), f.Name)
			}
		}
	}
	if bt := reflect.TypeOf(Combat{}).Field(3); bt.Name != "HealthBucket" || bt.Type.Kind() != reflect.Ptr {
		t.Fatalf("health_bucket must be an optional qualitative band, got %s", bt.Type)
	}

	// Polarity independence: invert the band and flip the condition text.
	episode := func(band func(int) int) ([]Effect, Report) {
		r := start(t, DefaultConfig())
		r.observe(obs(1), PhaseIdle, "")
		r.propose(kill(1, "rat"), true, "", "kill rat")
		r.observe(obs(2, fighting("a brown rat", band(2), 95)), PhaseEngaged, "")
		r.propose(Proposal{Seq: 2, Action: ActionWait}, true, "", "")
		r.observe(obs(3, fighting("a brown rat", band(5), 20)), PhaseEscape, "")
		r.propose(Proposal{Seq: 3, Action: ActionKill, Target: "rat"}, false, ReasonLowHPFleeRequired, "")
		r.propose(Proposal{Seq: 3, Action: ActionFlee}, true, "", "flee")
		r.observe(obs(4, hp(20), room("A Dusty Lane"), mobs()), PhaseRecover, "")
		r.propose(Proposal{Seq: 4, Action: ActionRest}, true, "", "rest")
		return r.eff, r.s.Report()
	}
	a, ra := episode(func(b int) int { return b })
	b, rb := episode(func(b int) int { return 7 - b })
	if !reflect.DeepEqual(a, b) || ra != rb {
		t.Fatalf("verdicts depend on the health band:\n%+v\n%+v\n%+v vs %+v", a, b, ra, rb)
	}

	// The serialized report exposes only player-visible values.
	r := start(t, DefaultConfig())
	r.observe(obs(1), PhaseIdle, "")
	r.propose(kill(1, "rat"), true, "", "kill rat")
	r.observe(obs(2, fighting("a brown rat", 2, 95)), PhaseEngaged, "")
	raw, err := json.Marshal(r.s.Report())
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]any
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"vnum", "num", "exits", "target_hp", "health_bucket", "exp"} {
		if _, present := keys[k]; present {
			t.Fatalf("report leaks %q: %s", k, raw)
		}
	}
	if keys["target"] != "rat" || keys["target_condition"] != "has some small wounds and scratches" {
		t.Fatalf("report %s", raw)
	}
}

func TestPurityAndDeterminism(t *testing.T) {
	cfg := DefaultConfig()
	cfg.SafeTargets = []string{"rat"}
	episode := func() ([]Effect, State) {
		s, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		var effs []Effect
		step := func(ev Event) {
			var e Effect
			s, e = Reduce(s, ev)
			effs = append(effs, e)
		}
		step(Observed(obs(1)))
		step(Proposed(kill(1, "rat")))
		step(Observed(obs(2, fighting("a brown rat", 2, 95))))
		step(Proposed(Proposal{Seq: 2, Action: ActionWait}))
		step(Observed(obs(3, fighting("a brown rat", 2, 24))))
		step(Proposed(Proposal{Seq: 3, Action: ActionFlee}))
		step(Observed(obs(4, hp(24), room("A Dusty Lane"), mobs())))
		return effs, s
	}
	e1, s1 := episode()
	e2, s2 := episode()
	if !reflect.DeepEqual(e1, e2) || !reflect.DeepEqual(s1, s2) {
		t.Fatal("same inputs produced different outputs")
	}

	// Inputs are copied, never aliased or mutated.
	r := start(t, cfg)
	before := r.s
	o := obs(1)
	s, _ := Observe(r.s, o)
	o.Entities.Mobs[0].Name = "tampered"
	o.Equipment["wield"] = Item{Name: "tampered"}
	o.Progression.Position = "dead"
	if s.view.mobs[0].Name != "a brown rat" || !s.view.wielding || s.view.position != "standing" {
		t.Fatalf("state aliases its input: %+v", s.view)
	}
	if !reflect.DeepEqual(r.s, before) {
		t.Fatal("Observe mutated the input state")
	}
}
