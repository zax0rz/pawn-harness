package darkpawns

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zax0rz/pawn-harness/internal/harness"
)

type navRoom struct {
	name  string
	exits map[string]int // direction -> room num
	names map[string]string
}

// navFake is a minimal in-memory dp-play-mcp that models room transitions.
type navFake struct {
	mu         sync.Mutex
	rooms      map[int]navRoom
	pos        int
	seq        uint64
	roomSeq    uint64 // seq of the room slot; stays put when the slot is stale
	staleRoom  bool
	failSend   bool
	commands   []string
	hideGMCPEx bool
}

func newNavFake() *navFake {
	return &navFake{
		pos: 11,
		seq: 1,
		rooms: map[int]navRoom{
			11: {name: "Alpha Yard", exits: map[string]int{"east": 12}, names: map[string]string{"east": "Beta Hall"}},
			12: {name: "Beta Hall", exits: map[string]int{"west": 11, "east": 13, "up": 14}, names: map[string]string{"west": "Alpha Yard", "east": "Gamma Court"}},
			13: {name: "Gamma Court", exits: map[string]int{"west": 12}, names: map[string]string{"west": "Beta Hall"}},
			14: {name: "Loft", exits: map[string]int{"down": 12}, names: map[string]string{"down": "Beta Hall"}},
		},
	}
}

func (f *navFake) Close() error { return nil }

func (f *navFake) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.commands {
		if c != "look" && c != "exits" {
			out = append(out, c)
		}
	}
	return out
}

func (f *navFake) CallTool(ctx context.Context, name string, args map[string]any) (*mcp.CallToolResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if name != "send_command" {
		return nil, errors.New("unexpected tool")
	}
	cmd, _ := args["command"].(string)
	f.commands = append(f.commands, cmd)
	if f.failSend && cmd != "look" && cmd != "exits" {
		return nil, errors.New("transport down")
	}
	f.seq++
	text := ""
	rm := f.rooms[f.pos]
	switch cmd {
	case "look":
		text = rm.name + "\nA plain room.\n"
		f.roomSeq = f.seq
	case "exits":
		text = "Obvious exits:\n"
		for _, d := range []string{"north", "east", "south", "west", "up", "down"} {
			if _, ok := rm.exits[d]; ok {
				text += d + " - " + rm.names[d] + "\n"
			}
		}
	default:
		if to, ok := rm.exits[cmd]; ok {
			f.pos = to
			f.roomSeq = f.seq
			text = f.rooms[to].name + "\n"
		} else {
			text = "Alas, you cannot go that way.\n"
		}
	}
	cur := f.rooms[f.pos]
	slotSeq := f.roomSeq
	fresh := !f.staleRoom
	if f.staleRoom {
		slotSeq = f.roomSeq // not advanced by look while stale
	}
	exitsVal := map[string]any{}
	for d, n := range cur.exits {
		exitsVal[d] = json.Number(strconv.Itoa(n)) // destination ids exist in GMCP; adapter must not leak them
	}
	val := map[string]any{"num": json.Number(strconv.Itoa(f.pos)), "name": cur.name}
	if !f.hideGMCPEx {
		val["exits"] = exitsVal
	}
	roomSlot := map[string]any{"known": true, "fresh": fresh, "seq": json.Number(strconv.FormatUint(slotSeq, 10)), "value": val}
	return &mcp.CallToolResult{StructuredContent: map[string]any{
		"session_id":      SessionID,
		"seq":             json.Number(strconv.FormatUint(f.seq, 10)),
		"text":            text,
		"prompt_received": true,
		"state": map[string]any{
			"connected":    true,
			"gmcp_enabled": true,
			"room":         roomSlot,
		},
	}}, nil
}

func newNavAdapterOverFake(f *navFake) *NavAdapter {
	return NewNavAdapter(newSession(f))
}

func TestNavAdapterObserveMapsFreshRoom(t *testing.T) {
	f := newNavFake()
	f.pos = 12
	a := newNavAdapterOverFake(f)
	obs, err := a.Observe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// Canonical game order is north, east, south, west, up, down.
	want := []harness.NavExit{{Direction: "east", Name: "Gamma Court"}, {Direction: "west", Name: "Alpha Yard"}, {Direction: "up", Name: ""}}
	if obs.Seq == 0 || obs.RoomID != "12" || obs.RoomName != "Beta Hall" {
		t.Fatalf("bad observation %+v", obs)
	}
	if !reflect.DeepEqual(obs.Exits, want) {
		t.Fatalf("exits %+v want %+v", obs.Exits, want)
	}
	raw, _ := json.Marshal(obs)
	for _, leak := range []string{`"13"`, `"11"`, `"14"`} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("destination id leaked: %s", raw)
		}
	}
}

func TestNavAdapterExitNamesFromTextAndUnnamed(t *testing.T) {
	names := parseExitNames("Obvious exits:\nnorth - The Old Gate\neast - Too dark to tell\nsouth -\n")
	if names["north"] != "The Old Gate" || names["east"] != "" || names["south"] != "" {
		t.Fatalf("names %+v", names)
	}
	if len(parseExitNames("no block here")) != 0 {
		t.Fatal("expected no names")
	}
	// GMCP exits hidden: directions fall back to the exits text.
	f := newNavFake()
	f.hideGMCPEx = true
	obs, err := newNavAdapterOverFake(f).Observe(context.Background())
	if err != nil || len(obs.Exits) != 1 || obs.Exits[0] != (harness.NavExit{Direction: "east", Name: "Beta Hall"}) {
		t.Fatalf("fallback exits %+v %v", obs, err)
	}
}

func TestNavAdapterStaleSlotReturnsPreviousSeq(t *testing.T) {
	f := newNavFake()
	a := newNavAdapterOverFake(f)
	first, err := a.Observe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	f.staleRoom = true
	again, err := a.Observe(context.Background())
	if err != nil || !reflect.DeepEqual(first, again) {
		t.Fatalf("stale must repeat previous: %+v vs %+v err=%v", first, again, err)
	}
	f.staleRoom = false
	next, err := a.Observe(context.Background())
	if err != nil || next.Seq <= first.Seq {
		t.Fatalf("fresh slot must advance Seq: %+v err=%v", next, err)
	}
	// Never observed and stale: zero observation, not a fabricated Seq.
	g := newNavFake()
	g.staleRoom = true
	zero, err := newNavAdapterOverFake(g).Observe(context.Background())
	if err != nil || zero.Seq != 0 || zero.RoomID != "" {
		t.Fatalf("expected zero observation, got %+v err=%v", zero, err)
	}
}

func TestNavAdapterSendValidationAndSingleSend(t *testing.T) {
	f := newNavFake()
	a := newNavAdapterOverFake(f)
	ctx := context.Background()
	for _, bad := range []string{"", "look", "east", "move", "move ", "move sideways", "move north now", "move  north", "Move north", "move north\nkill all", "buy bread", "say hi", "move n; kill"} {
		err := a.Send(ctx, bad)
		if err == nil || harness.ExitCode(err) != 2 {
			t.Fatalf("%q should be invalid, got %v", bad, err)
		}
	}
	if len(f.commands) != 0 {
		t.Fatalf("socket touched by invalid commands: %v", f.commands)
	}
	if err := a.Send(ctx, "move east"); err != nil {
		t.Fatal(err)
	}
	if got := f.sent(); !reflect.DeepEqual(got, []string{"east"}) {
		t.Fatalf("sent %v", got)
	}
	if len(f.commands) != 1 {
		t.Fatalf("exactly one command expected, got %v", f.commands)
	}
}

func TestNavAdapterSendTransportErrorNoRetry(t *testing.T) {
	f := newNavFake()
	f.failSend = true
	a := newNavAdapterOverFake(f)
	if err := a.Send(context.Background(), "move east"); err == nil {
		t.Fatal("expected error")
	}
	if len(f.commands) != 1 {
		t.Fatalf("must not retry: %v", f.commands)
	}
}

type navScript struct {
	mu      sync.Mutex
	choices []string
}

func (p *navScript) Choose(ctx context.Context, v harness.NavPolicyView) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.choices) == 0 {
		return "hold", nil
	}
	c := p.choices[0]
	p.choices = p.choices[1:]
	return c, nil
}

func TestNavAdapterTwoLegObjectiveEndToEnd(t *testing.T) {
	ctx := context.Background()
	svc := harness.NewService(filepath.Join(t.TempDir(), "nav.db"))
	sess, err := svc.SessionStart(ctx, harness.SessionStartRequest{RequestID: "s1", CharacterID: "walker"})
	if err != nil {
		t.Fatal(err)
	}
	steps, cmds := 20, 20
	obj, err := svc.ObjectiveStart(ctx, harness.ObjectiveStartRequest{
		SessionID: sess.SessionID, RequestID: "o1", ExpectedSessionRevision: intPtr(sess.Revision),
		Legs: []harness.ObjectiveLegSpec{
			{Label: "Beta", Target: harness.LegTarget{RoomID: "12", RoomName: "Beta Hall"}},
			{Label: "Gamma", Target: harness.LegTarget{RoomID: "13"}},
		},
		Budget: harness.ObjectiveBudgetRequest{MaxSteps: &steps, MaxCommands: &cmds},
	})
	if err != nil {
		t.Fatal(err)
	}
	f := newNavFake()
	a := newNavAdapterOverFake(f)
	// "finish" first is premature and must be rejected; the fake has received nothing yet.
	policy := &navScript{choices: []string{"finish", "move east", "move east", "finish"}}
	res, err := svc.RunObjective(ctx, obj.ObjectiveID, a, policy, harness.ObjectiveRunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	snap := res[len(res)-1].Snapshot
	if snap.Status != "completed" || snap.CurrentLeg != 2 {
		t.Fatalf("want completed, got %+v", snap)
	}
	if snap.Finish.Rejected != 1 {
		t.Fatalf("premature finish must be rejected: %+v", snap.Finish)
	}
	if got := f.sent(); !reflect.DeepEqual(got, []string{"east", "east"}) {
		t.Fatalf("each direction exactly once, got %v", got)
	}
	for i, l := range snap.Legs {
		if l.Evidence == nil || l.Evidence.ObservationSeq == 0 {
			t.Fatalf("leg %d lacks observation evidence", i)
		}
	}
	if snap.Legs[1].Evidence.ObservationSeq <= snap.Legs[0].Evidence.ObservationSeq {
		t.Fatal("evidence seqs must increase")
	}
	if snap.Used.Commands != 2 {
		t.Fatalf("usage %+v", snap.Used)
	}
}

// A restarted worker gets a fresh dp-play-mcp whose GMCP room seq starts over.
// Its observations must still be newer than the last persisted one, or the
// harness would treat every post-restart observation as stale.
func TestNavAdapterSeqSurvivesProcessRestart(t *testing.T) {
	f1 := newNavFake()
	first := newNavAdapterOverFake(f1)
	var last uint64
	for i := 0; i < 5; i++ {
		obs, err := first.Observe(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if obs.Seq <= last {
			t.Fatalf("observation %d seq %d not above %d", i, obs.Seq, last)
		}
		last = obs.Seq
	}
	if last >= 1<<53 {
		t.Fatalf("seq %d does not survive float64 JSON decoding", last)
	}
	time.Sleep(1100 * time.Millisecond)
	f2 := newNavFake() // GMCP seq restarts
	obs, err := newNavAdapterOverFake(f2).Observe(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if obs.Seq <= last {
		t.Fatalf("after restart seq %d is not above the previous process's %d", obs.Seq, last)
	}
}

func TestNavAdapterExitNamesDropRoomNumbers(t *testing.T) {
	names := parseExitNames("Obvious exits:\nnorth - Temple [3001]\neast - Market (#3014)\nwest - Gate\n")
	if names["north"] != "Temple" || names["east"] != "Market" || names["west"] != "Gate" {
		t.Fatalf("names %+v", names)
	}
}
