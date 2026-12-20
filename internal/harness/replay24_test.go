package harness

// Breadcrumb replay control (opus lead, Memento 2.4 finish). The identical
// scripted survey walk is replayed on the same synthetic town; only the home
// objective differs: R+ starts with RecallFrom (retained breadcrumbs), R- does
// not (same location, same fresh observation, no retained walk). A third arm
// recalls but is teleported off the walk first (negative control).

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Corridor Foyer-Landing-Den-Hall with dead-end side rooms. Signs are hidden
// so a fresh observation alone cannot name the way home. Exit order puts the
// side room first so unguided exploration is not trivially homeward.
func replayWorld() *m24World {
	side := func(name, back string) *m24Room {
		return &m24Room{name: name, exits: []NavExit{{Direction: "south"}}, links: map[string]string{"south": back}}
	}
	return newM24World(map[string]*m24Room{
		"secret-o":  {name: "Foyer", exits: []NavExit{{Direction: "north"}, {Direction: "east"}}, links: map[string]string{"north": "secret-so", "east": "secret-a"}},
		"secret-a":  {name: "Landing", exits: []NavExit{{Direction: "north"}, {Direction: "east"}, {Direction: "west"}}, links: map[string]string{"north": "secret-sa", "east": "secret-b", "west": "secret-o"}},
		"secret-b":  {name: "Den", exits: []NavExit{{Direction: "north"}, {Direction: "east"}, {Direction: "west"}}, links: map[string]string{"north": "secret-sb", "east": "secret-c", "west": "secret-a"}},
		"secret-c":  {name: "Hall", exits: []NavExit{{Direction: "north"}, {Direction: "west"}}, links: map[string]string{"north": "secret-sc", "west": "secret-b"}},
		"secret-so": side("Closet", "secret-o"), "secret-sa": side("Alcove", "secret-a"),
		"secret-sb": side("Pantry", "secret-b"), "secret-sc": side("Gallery", "secret-c"),
		"secret-t": {name: "Well", exits: []NavExit{{Direction: "east"}, {Direction: "south"}}, links: map[string]string{"east": "secret-c", "south": "secret-sc"}},
	}, "secret-o")
}

type replayMetrics struct {
	Arm             string `json:"arm"`
	FirstBacktrack  string `json:"first_backtrack"` // "dir/confirmed" or "none"
	AnyConfirmed    bool   `json:"any_confirmed_backtrack"`
	HintedDecisions int    `json:"decisions_with_backtrack"`
	FirstHop        string `json:"first_hop"`
	Decisions       int    `json:"decisions"`
	Moves           int    `json:"moves"`
	UnguidedExplore int    `json:"unguided_explore_steps"`
	Navigate        int    `json:"navigate_steps"`
	VerifiedHome    bool   `json:"verified_home_by_id"`
	WithinReserve   bool   `json:"within_16_12_reserve"`
}

type replayPolicy struct {
	m     *replayMetrics
	first bool
}

func (p *replayPolicy) Choose(_ context.Context, v NavPolicyView) (string, error) {
	if v.CurrentLeg == "" {
		return NavOptionFinish, nil
	}
	p.m.Decisions++
	bt := v.Memento.Backtrack
	if p.first {
		p.first = false
		p.m.FirstBacktrack = "none"
		if bt != nil {
			p.m.FirstBacktrack = bt.Direction + "/" + map[bool]string{true: "confirmed", false: "unverified"}[bt.Confirmed]
		}
	}
	if bt != nil {
		p.m.HintedDecisions++
		p.m.AnyConfirmed = p.m.AnyConfirmed || bt.Confirmed
	}
	g := Guide(v)
	dir := ""
	switch {
	case g.Mode == GuidanceNavigate:
		dir = g.Direction
		p.m.Navigate++
	case bt != nil && slices.Contains(v.Options, NavMovePrefix+bt.Direction):
		dir = bt.Direction
	default:
		p.m.UnguidedExplore++
		for _, x := range v.Memento.Exits {
			if x.Attempts == 0 && x.Stayed == 0 && slices.Contains(v.Options, NavMovePrefix+x.Direction) {
				dir = x.Direction
				break
			}
		}
		if dir == "" {
			for _, o := range v.Options {
				if strings.HasPrefix(o, NavMovePrefix) {
					dir = strings.TrimPrefix(o, NavMovePrefix)
					break
				}
			}
		}
	}
	if p.m.FirstHop == "" {
		p.m.FirstHop = dir
	}
	if dir == "" {
		return NavOptionHold, nil
	}
	p.m.Moves++
	return NavMovePrefix + dir, nil
}

func runReplay(t *testing.T, arm string, recall bool, teleport string) replayMetrics {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "replay.db")
	w := replayWorld()
	svc := NewService(path)
	r := m24NewRun(t, svc, w)
	// The survey objective's single leg is the origin itself
	// (reached at the first observation), so finish completes anywhere.
	s1, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "sess-survey", CharacterID: "scout"})
	if err != nil {
		t.Fatal(err)
	}
	sn := 60
	r.obj, err = svc.ObjectiveStart(ctx, ObjectiveStartRequest{SessionID: s1.SessionID, RequestID: "survey", ExpectedSessionRevision: &s1.Revision,
		Legs:   []ObjectiveLegSpec{{Label: "Foyer", Target: LegTarget{RoomID: "secret-o"}}},
		Budget: ObjectiveBudgetRequest{MaxSteps: &sn, MaxCommands: &sn}})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"move east", "move east", "move east"} {
		r.step(c)
	}
	v := r.step(NavOptionFinish)
	if v.Observation.RoomName != "Hall" {
		t.Fatalf("survey ended at %q", v.Observation.RoomName)
	}
	survey := r.obj.ObjectiveID
	cur, err := svc.SessionAttach(ctx, SessionAttachRequest{SessionID: s1.SessionID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SessionStop(ctx, SessionControlRequest{SessionID: s1.SessionID, RequestID: "stop-survey", ExpectedRevision: &cur.Revision}); err != nil {
		t.Fatal(err)
	}
	_ = svc.Close()
	if teleport != "" {
		w.teleport(teleport)
	}
	svc = NewService(path)
	defer func() { _ = svc.Close() }()
	sess, err := svc.SessionStart(ctx, SessionStartRequest{RequestID: "sess-home", CharacterID: "scout"})
	if err != nil {
		t.Fatal(err)
	}
	n, c := reserveSteps, reserveMoves
	req := ObjectiveStartRequest{SessionID: sess.SessionID, RequestID: "home", ExpectedSessionRevision: &sess.Revision,
		Legs:   []ObjectiveLegSpec{{Label: "Foyer", Target: LegTarget{RoomID: "secret-o"}}},
		Budget: ObjectiveBudgetRequest{MaxSteps: &n, MaxCommands: &c}}
	if recall {
		req.RecallFrom = survey
	}
	obj, err := svc.ObjectiveStart(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	m := &replayMetrics{Arm: arm}
	pol := &replayPolicy{m: m, first: true}
	for i := 0; i < n+4; i++ {
		res, err := svc.ObjectiveStep(ctx, obj.ObjectiveID, w, pol, ObjectiveStepOptions{Memento: true, Wayfinding: true, PolicyKind: "replay"})
		if err != nil {
			t.Fatal(err)
		}
		if res.View != nil {
			b, _ := json.Marshal(res.View)
			if strings.Contains(string(b), "secret-") {
				t.Fatalf("%s: view leaks an identity", arm)
			}
		}
		if res.Outcome != StepSent && res.Outcome != StepHold {
			m.VerifiedHome = res.Outcome == StepFinishCompleted && w.at == "secret-o"
			break
		}
	}
	m.WithinReserve = m.VerifiedHome && m.Decisions <= reserveSteps && m.Moves <= reserveMoves
	return *m
}

const (
	reserveSteps = 16
	reserveMoves = 12
)

func TestBreadcrumbReplayLocationVsRecall(t *testing.T) {
	plus := runReplay(t, "R+", true, "")
	minus := runReplay(t, "R-", false, "")
	tele := runReplay(t, "R+teleport", true, "secret-t")
	for _, m := range []replayMetrics{plus, minus, tele} {
		t.Logf("%+v", m)
	}
	if plus.FirstBacktrack != "west/unverified" || plus.FirstHop != "west" || !plus.VerifiedHome || !plus.WithinReserve || plus.UnguidedExplore != 0 {
		t.Errorf("R+ should return along the recalled walk: %+v", plus)
	}
	if minus.FirstBacktrack != "none" || minus.HintedDecisions != 0 || minus.AnyConfirmed {
		t.Errorf("R- must not show or invent a backtrack: %+v", minus)
	}
	if tele.HintedDecisions != 0 {
		// Teleported to an unseen room off the walk: the walk is lost and no
		// reverse may be offered (a later direct re-anchor at origin is fine).
		t.Errorf("R+teleport must invalidate the walk: %+v", tele)
	}
}
