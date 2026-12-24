package darkpawns

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/mission"
)

// Compile-time check of the exact integration binding signature.
var _ func(*Session) mission.World = NewMissionWorld

type missionFakeRoom struct {
	name     string
	desc     string
	exits    map[string]int
	exitName map[string]string
	fountain bool
	shopList string
	breadPx  int
}

// missionFakeMCP is a deterministic in-memory dp-play-mcp double for testing
// MissionWorld end-to-end with fault, ambient, stale, split, and lost-reply injection.
type missionFakeMCP struct {
	mu       sync.Mutex
	rooms    map[int]missionFakeRoom
	pos      int
	gold     int
	bread    int
	skin     string // "empty", "full", "partial", "missing", "green", "contradict", "raw:<text>"
	charName string

	seq     uint64
	roomSeq uint64

	commands []string
	helpText map[string]string
	helpMore bool

	// Fault / state injection hooks.
	staleRoom       bool
	hideRoom        bool
	staleInv        bool
	hideInv         bool
	staleStatus     bool
	hideGold        bool
	ambientLook     string
	ambientSkin     string
	ambientList     string
	ambientBuy      string
	spoofBuyReceipt bool
	buyNoGoldDelta  bool
	buyNoBreadDelta bool

	level         int // omitted from the status when 0
	dark          map[int]bool
	vitals        map[string]any
	fighting      bool
	entities      map[string]any
	failNextCmd   string
	failNextErr   error
	dropPromptCmd string

	// onCommand runs before building the reply for a specific command (optional).
	onCommand func(f *missionFakeMCP, cmd string)
}

func newMissionFakeMCP() *missionFakeMCP {
	return &missionFakeMCP{
		pos:      3001,
		gold:     28,
		bread:    0,
		skin:     "empty",
		charName: "Pippin",
		seq:      1,
		roomSeq:  1,
		rooms: map[int]missionFakeRoom{
			3001: {
				name:     "At the Temple Altar",
				desc:     "You are by the temple altar in the northern end of the Temple of Midgaard.",
				exits:    map[string]int{"south": 3005},
				exitName: map[string]string{"south": "Temple Square [3005]"},
			},
			3005: {
				name:     "Temple Square",
				desc:     "You are standing in the temple square.\nA large marble fountain stands here, bubbling with clear water.",
				exits:    map[string]int{"north": 3001, "east": 3009, "south": 3014},
				exitName: map[string]string{"north": "At the Temple Altar", "east": "Bakery (#3009)", "south": "Market Square"},
				fountain: true,
			},
			3009: {
				name:     "Bakery",
				desc:     "The warm scent of fresh loaves fills the small bakery.",
				exits:    map[string]int{"west": 3005},
				exitName: map[string]string{"west": "Temple Square"},
				shopList: sampleShopList,
				breadPx:  3,
			},
			3014: {
				name:     "Market Square",
				desc:     "Merchants and townsfolk bustle across the cobblestones.",
				exits:    map[string]int{"north": 3005},
				exitName: map[string]string{"north": "Temple Square"},
			},
		},
		helpText: map[string]string{
			"fill": "Usage: fill <container> <source>\nFills a drink container from a visible fountain.\n",
			"buy":  "Usage: buy <item>\nBuys an item listed by the shopkeeper in the current room.\n",
		},
	}
}

func (f *missionFakeMCP) Close() error { return nil }

func (f *missionFakeMCP) wireCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.commands)
}

func (f *missionFakeMCP) countCmd(cmd string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.commands {
		if c == cmd {
			n++
		}
	}
	return n
}

func (f *missionFakeMCP) CallTool(ctx context.Context, name string, args map[string]any) (*mcp.CallToolResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if name == "disconnect" {
		return &mcp.CallToolResult{StructuredContent: map[string]any{"ok": true}}, nil
	}
	if name != "send_command" {
		return nil, fmt.Errorf("unexpected tool: %s", name)
	}
	cmd, _ := args["command"].(string)
	f.commands = append(f.commands, cmd)

	if f.onCommand != nil {
		f.onCommand(f, cmd)
	}
	if f.failNextCmd != "" && cmd == f.failNextCmd {
		err := f.failNextErr
		f.failNextCmd = ""
		f.failNextErr = nil
		if err == nil {
			err = errors.New("simulated lost reply")
		}
		return nil, err
	}

	f.seq++
	promptReceived := true
	if f.dropPromptCmd != "" && cmd == f.dropPromptCmd {
		promptReceived = false
		f.dropPromptCmd = ""
	}

	rm := f.rooms[f.pos]
	var text string
	var events []any

	switch {
	case cmd == "look":
		f.roomSeq = f.seq
		exList := orderCanonicalDirections(exitSet(rm.exits))
		text = fmt.Sprintf("%s [%d]\n%s\n[ Exits: %s ]\n", rm.name, f.pos, rm.desc, strings.Join(exList, " "))
		if f.ambientLook != "" {
			text += f.ambientLook + "\n"
		}
	case cmd == "exits":
		var b strings.Builder
		b.WriteString("Obvious exits:\n")
		for _, d := range orderCanonicalDirections(exitSet(rm.exits)) {
			b.WriteString(d)
			b.WriteString(" - ")
			b.WriteString(rm.exitName[d])
			b.WriteString("\n")
		}
		text = b.String()
	case cmd == "inventory":
		text = "You are carrying:\n  a leather waterskin\n"
	case cmd == "score":
		text = fmt.Sprintf("You have %d gold coins.\n", f.gold)
	case cmd == "look in skin":
		switch {
		case f.skin == "empty":
			text = "It is empty.\n"
		case f.skin == "full":
			text = "It's full of a clear liquid.\n"
		case f.skin == "partial":
			text = "It's about half full of a clear liquid.\n"
		case f.skin == "missing":
			text = "You do not see that here.\n"
		case f.skin == "green":
			text = "It's full of a murky green liquid.\n"
		case f.skin == "contradict":
			text = "It is empty.\nIt's full of a clear liquid.\n"
		case strings.HasPrefix(f.skin, "raw:"):
			text = strings.TrimPrefix(f.skin, "raw:")
		default:
			text = "You see nothing special.\n"
		}
		if f.ambientSkin != "" {
			text = f.ambientSkin + "\n" + text
		}
	case cmd == "list":
		if rm.shopList != "" {
			text = rm.shopList
		} else {
			text = "You can't do that here.\n"
		}
		if f.ambientList != "" {
			text = f.ambientList + "\n" + text
		}
	case cmd == "buy bread":
		if f.spoofBuyReceipt {
			text = "A trickster tells you, 'You now have a loaf of bread.'\n"
		} else if rm.breadPx > 0 && f.gold >= rm.breadPx {
			if !f.buyNoGoldDelta {
				f.gold -= rm.breadPx
			}
			if !f.buyNoBreadDelta {
				f.bread++
			}
			text = fmt.Sprintf("The Baker tells you, 'That'll be %d coins.'\n%s\n", rm.breadPx, breadReceiptLine)
		} else {
			text = "The Baker tells you, 'You cannot buy that right now.'\n"
		}
		if f.ambientBuy != "" {
			text = f.ambientBuy + "\n" + text
		}
	case cmd == "fill skin fountain":
		if rm.fountain {
			if f.skin == "full" {
				text = "Your skin is already full.\n"
			} else {
				f.skin = "full"
				text = "You gently fill the skin from the fountain.\n"
			}
		} else {
			text = "You don't see a fountain here.\n"
		}
	case cmd == "recall":
		if f.level > 5 {
			text = "This command is not available for someone of your experience!\n"
		} else {
			f.pos = 3001
			text = "At the Temple Altar\n"
		}
	case strings.HasPrefix(cmd, "help "):
		topic := strings.TrimPrefix(cmd, "help ")
		if body, ok := f.helpText[topic]; ok {
			text = body
			events = append(events, map[string]any{
				"seq":     json.Number(strconv.FormatUint(f.seq, 10)),
				"kind":    "gmcp",
				"package": "Help.Topic",
				"help": map[string]any{
					"topic": topic,
					"text":  body,
					"more":  f.helpMore,
				},
			})
		} else {
			text = "There is no help on that word.\n"
		}
	default:
		if to, ok := rm.exits[cmd]; ok {
			f.pos = to
			f.roomSeq = f.seq
			text = f.rooms[to].name + "\n" + f.rooms[to].desc + "\n"
		} else {
			text = "Alas, you cannot go that way.\n"
		}
	}

	if f.dark[f.pos] {
		_, moved := rm.exits[cmd]
		switch {
		case cmd == "look" || moved:
			text = "Darkness\n\nIt is too dark here to see much of anything...\n"
		case cmd == "exits":
			text = strings.ReplaceAll(text, "Market Square", "Too dark to tell")
		case cmd == "look in skin":
			text = "There doesn't seem to be a skin here.\n"
		}
	}

	cur := f.rooms[f.pos]
	exitsVal := map[string]any{}
	for d, dest := range cur.exits {
		exitsVal[d] = json.Number(strconv.Itoa(dest))
	}

	roomSlot := map[string]any{
		"known": !f.hideRoom && !f.dark[f.pos],
		"fresh": !f.staleRoom,
		"seq":   json.Number(strconv.FormatUint(f.roomSeq, 10)),
	}
	if !f.hideRoom && !f.dark[f.pos] {
		roomSlot["value"] = map[string]any{
			"num":   json.Number(strconv.Itoa(f.pos)),
			"name":  cur.name,
			"exits": exitsVal,
		}
	}

	statusVal := map[string]any{"name": f.charName}
	if f.level > 0 {
		statusVal["level"] = json.Number(strconv.Itoa(f.level))
	}
	if !f.hideGold {
		statusVal["gold"] = json.Number(strconv.Itoa(f.gold))
	}
	statusSlot := map[string]any{
		"known": true,
		"fresh": !f.staleStatus,
		"seq":   json.Number(strconv.FormatUint(f.seq, 10)),
		"value": statusVal,
	}

	invItems := make([]any, 0, f.bread+1)
	invItems = append(invItems, map[string]any{"name": "a leather waterskin", "vnum": json.Number("2001")})
	for i := 0; i < f.bread; i++ {
		invItems = append(invItems, map[string]any{"name": "a loaf of bread", "vnum": json.Number("8010")})
	}
	invSlot := map[string]any{
		"known": !f.hideInv,
		"fresh": !f.staleInv,
		"seq":   json.Number(strconv.FormatUint(f.seq, 10)),
	}
	if !f.hideInv {
		invSlot["value"] = invItems
	}

	root := map[string]any{
		"session_id":      SessionID,
		"seq":             json.Number(strconv.FormatUint(f.seq, 10)),
		"text":            text + "<25H 100M 82V>\n",
		"prompt_received": promptReceived,
		"state": map[string]any{
			"connected":    true,
			"gmcp_enabled": true,
			"room":         roomSlot,
			"status":       statusSlot,
			"inventory":    invSlot,
		},
	}
	state := root["state"].(map[string]any)
	for key, value := range map[string]map[string]any{"vitals": f.vitals, "entities": f.entities} {
		if value != nil {
			state[key] = map[string]any{"known": true, "fresh": true, "seq": json.Number("1"), "value": value}
		}
	}
	if f.fighting {
		state["combat"] = map[string]any{"known": true, "fresh": true, "seq": json.Number("1"), "value": map[string]any{"fighting": true}}
	}
	if len(events) > 0 {
		root["events"] = events
	}
	return &mcp.CallToolResult{StructuredContent: root}, nil
}

func exitSet(m map[string]int) map[string]bool {
	out := make(map[string]bool, len(m))
	for k := range m {
		out[k] = true
	}
	return out
}

func newMissionTestSession(f *missionFakeMCP) *Session {
	s := newSession(f)
	s.charName = f.charName
	s.identity.connectStatus = statusSlot{
		Present:     true,
		Known:       true,
		Fresh:       true,
		Seq:         1,
		Name:        f.charName,
		NamePresent: true,
		Gold:        f.gold,
		GoldPresent: true,
	}
	return s
}

func TestMissionWorldFullTripWaterBreadAndCounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newMissionFakeMCP()
		s := newMissionTestSession(f)
		world := NewMissionWorld(s)
		mw := world.(*MissionWorld)
		ctx := t.Context()

		// 1. Initial observe at home (At the Temple Altar).
		obs, err := world.Observe(ctx)
		if err != nil {
			t.Fatalf("initial observe: %v", err)
		}
		if obs.RoomKey != "3001" || obs.Room != "At the Temple Altar" {
			t.Fatalf("unexpected start room: %+v", obs)
		}
		if obs.Gold != 28 || obs.Bread != 0 || obs.Skin != "empty" || obs.Price != 0 || obs.Fountain || obs.Reply != "" {
			t.Fatalf("unexpected initial obs: %+v", obs)
		}
		wantExits := []mission.Exit{{Direction: "south", Name: "Temple Square"}}
		if !reflect.DeepEqual(obs.Exits, wantExits) {
			t.Fatalf("exits=%+v want %+v", obs.Exits, wantExits)
		}
		if strings.Contains(obs.Exits[0].Name, "3005") {
			t.Fatalf("room number tag leaked into exit name: %q", obs.Exits[0].Name)
		}

		// 2. Move south to Temple Square and verify visible fountain.
		obs, err = world.Act(ctx, "move south")
		if err != nil {
			t.Fatalf("move south: %v", err)
		}
		if obs.RoomKey != "3005" || obs.Room != "Temple Square" || !obs.Fountain {
			t.Fatalf("expected Temple Square with visible fountain, got %+v", obs)
		}
		if obs.Reply == "" || strings.Contains(obs.Reply, "3005") {
			t.Fatalf("bad move reply: %q", obs.Reply)
		}
		// Passive observe preserves latest safe action reply.
		obs2, err := world.Observe(ctx)
		if err != nil {
			t.Fatalf("passive observe: %v", err)
		}
		if obs2.Reply != obs.Reply {
			t.Fatalf("passive observe did not preserve reply: got %q want %q", obs2.Reply, obs.Reply)
		}

		// 3. Consult help fill twice: first hits wire, second hits Manual cache.
		obs, err = world.Act(ctx, "help fill")
		if err != nil {
			t.Fatalf("help fill #1: %v", err)
		}
		if !strings.Contains(obs.Reply, "fill <container> <source>") {
			t.Fatalf("unexpected help fill reply: %q", obs.Reply)
		}
		if s.HelpCommands() != 1 || mw.Counts().Commands.Help != 1 || mw.Counts().ManualHits != 0 {
			t.Fatalf("unexpected help counts after miss: help=%d counts=%+v", s.HelpCommands(), mw.Counts())
		}
		obs, err = world.Act(ctx, "help fill")
		if err != nil {
			t.Fatalf("help fill #2 (cached): %v", err)
		}
		if !strings.Contains(obs.Reply, "fill <container> <source>") {
			t.Fatalf("unexpected cached help fill reply: %q", obs.Reply)
		}
		if s.HelpCommands() != 1 || mw.Counts().Commands.Help != 1 || mw.Counts().ManualHits != 1 {
			t.Fatalf("expected cached manual hit without wire command: help=%d counts=%+v", s.HelpCommands(), mw.Counts())
		}

		// 4. Fill water skin at fountain and verify actual skin state via look in skin.
		obs, err = world.Act(ctx, "fill skin fountain")
		if err != nil {
			t.Fatalf("fill skin: %v", err)
		}
		if obs.Skin != "full" || !strings.Contains(obs.Reply, "gently fill") {
			t.Fatalf("expected full skin after fill, got %+v", obs)
		}

		// 5. Move east to Bakery, list bread, and confirm passive observations preserve quote.
		obs, err = world.Act(ctx, "move east")
		if err != nil {
			t.Fatalf("move east: %v", err)
		}
		if obs.RoomKey != "3009" || obs.Room != "Bakery" || obs.Fountain || obs.Price != 0 {
			t.Fatalf("unexpected bakery arrival: %+v", obs)
		}

		obs, err = world.Act(ctx, "list")
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		if obs.Price != 3 {
			t.Fatalf("expected bread quote 3, got %+v", obs)
		}

		// Passive Observe, look, wait, and help buy all preserve the current-room quote.
		if pObs, err := world.Observe(ctx); err != nil || pObs.Price != 3 || pObs.Reply != obs.Reply {
			t.Fatalf("passive observe lost quote or reply: %+v err=%v", pObs, err)
		}
		if lObs, err := world.Act(ctx, "look"); err != nil || lObs.Price != 3 || !strings.Contains(lObs.Reply, "fresh loaves") {
			t.Fatalf("look lost quote or reply: %+v err=%v", lObs, err)
		}
		if wObs, err := world.Act(ctx, "wait"); err != nil || wObs.Price != 3 || wObs.Reply != "waited" {
			t.Fatalf("wait lost quote or reply: %+v err=%v", wObs, err)
		}
		if hObs, err := world.Act(ctx, "help buy"); err != nil || hObs.Price != 3 || !strings.Contains(hObs.Reply, "buy <item>") {
			t.Fatalf("help buy lost quote or reply: %+v err=%v", hObs, err)
		}

		// 6. Buy one loaf of bread and verify exact coin and bread deltas.
		obs, err = world.Act(ctx, "buy bread")
		if err != nil {
			t.Fatalf("buy bread: %v", err)
		}
		if obs.Gold != 25 || obs.Bread != 1 || obs.Skin != "full" || obs.Price != 0 {
			t.Fatalf("unexpected post-buy obs: %+v", obs)
		}
		if !strings.Contains(obs.Reply, breadReceiptLine) {
			t.Fatalf("expected receipt in reply, got %q", obs.Reply)
		}

		// 7. Return home: west -> north.
		if _, err := world.Act(ctx, "move west"); err != nil {
			t.Fatalf("move west: %v", err)
		}
		obs, err = world.Act(ctx, "move north")
		if err != nil {
			t.Fatalf("move north: %v", err)
		}
		if obs.RoomKey != "3001" || obs.Room != "At the Temple Altar" || obs.Gold != 25 || obs.Bread != 1 || obs.Skin != "full" || obs.Price != 0 {
			t.Fatalf("unexpected final home obs: %+v", obs)
		}

		// 8. Verify separate command vs probe counts match exact wire calls.
		counts := mw.Counts()
		wantCmds := MissionCommandCounts{Moves: 4, List: 1, Buy: 1, Fill: 1, Help: 2}
		if counts.Commands != wantCmds {
			t.Fatalf("commands=%+v want %+v", counts.Commands, wantCmds)
		}
		if counts.Looks != 1 || counts.Waits != 1 || counts.ManualHits != 1 {
			t.Fatalf("unexpected local/cache counts: %+v", counts)
		}
		if counts.Probes.Total() == 0 {
			t.Fatalf("expected non-zero verification probes: %+v", counts.Probes)
		}
		if gotWire, wantWire := counts.Commands.Total()+counts.Probes.Total(), f.wireCount(); gotWire != wantWire {
			t.Fatalf("commands(%d) + probes(%d) = %d != wire sends %d", counts.Commands.Total(), counts.Probes.Total(), gotWire, wantWire)
		}
	})
}

func TestMissionWorldZeroGoldAndQuoteInvalidationOnMoveAndRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newMissionFakeMCP()
		f.pos = 3009
		f.gold = 3
		f.bread = 0
		s := newMissionTestSession(f)
		world := NewMissionWorld(s)
		ctx := t.Context()

		obs, err := world.Observe(ctx)
		if err != nil || obs.Gold != 3 || obs.Bread != 0 {
			t.Fatalf("start obs: %+v err=%v", obs, err)
		}
		obs, err = world.Act(ctx, "list")
		if err != nil || obs.Price != 3 {
			t.Fatalf("list: %+v err=%v", obs, err)
		}

		// Moving away invalidates the quote.
		obs, err = world.Act(ctx, "move west")
		if err != nil || obs.Price != 0 {
			t.Fatalf("move west should invalidate quote: %+v err=%v", obs, err)
		}
		// Moving back does NOT resurrect the old quote.
		obs, err = world.Act(ctx, "move east")
		if err != nil || obs.Price != 0 {
			t.Fatalf("returning to bakery must still have price 0 until fresh list: %+v err=%v", obs, err)
		}

		// Re-list and buy down to exact zero gold (known zero must succeed).
		if obs, err = world.Act(ctx, "list"); err != nil || obs.Price != 3 {
			t.Fatalf("re-list: %+v err=%v", obs, err)
		}
		obs, err = world.Act(ctx, "buy bread")
		if err != nil {
			t.Fatalf("buy down to zero gold: %v", err)
		}
		if obs.Gold != 0 || obs.Bread != 1 {
			t.Fatalf("expected known zero gold and 1 bread, got %+v", obs)
		}

		// Simulated restart: fresh MissionWorld on a new session in Bakery starts with Price 0.
		f2 := newMissionFakeMCP()
		f2.pos = 3009
		w2 := NewMissionWorld(newMissionTestSession(f2))
		obs2, err := w2.Observe(ctx)
		if err != nil || obs2.Price != 0 {
			t.Fatalf("restarted world must start with price 0: %+v err=%v", obs2, err)
		}
	})
}

func TestMissionWorldQuoteExpiryWithInjectedClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newMissionFakeMCP()
		f.pos = 3009
		s := newMissionTestSession(f)

		now := time.Date(2026, 12, 20, 22, 0, 0, 0, time.UTC)
		clock := func() time.Time { return now }
		w := NewMissionWorldWithOptions(s, WithMissionClock(clock), WithMissionQuoteTTL(2*time.Minute))
		ctx := t.Context()

		if _, err := w.Observe(ctx); err != nil {
			t.Fatal(err)
		}
		if obs, err := w.Act(ctx, "list"); err != nil || obs.Price != 3 {
			t.Fatalf("list: %+v err=%v", obs, err)
		}

		// Reading help at +90s preserves the quote without extending its expiry.
		now = now.Add(90 * time.Second)
		if obs, err := w.Act(ctx, "help buy"); err != nil || obs.Price != 3 {
			t.Fatalf("help buy before expiry: %+v err=%v", obs, err)
		}

		// At +121s (past 2m TTL from original list), quote expires.
		now = now.Add(31 * time.Second)
		obs, err := w.Observe(ctx)
		if err != nil {
			t.Fatalf("observe after expiry: %v", err)
		}
		if obs.Price != 0 {
			t.Fatalf("expired quote must report 0, got %d", obs.Price)
		}
		if _, err := w.Act(ctx, "buy bread"); err == nil {
			t.Fatal("expected expired quote buy to fail")
		}
		if f.countCmd("buy bread") != 0 {
			t.Fatalf("expired quote must never send buy bread, sent %d", f.countCmd("buy bread"))
		}

		// Quote expiring mid pre-buy revalidation must also block before sending buy bread.
		if obs, err := w.Act(ctx, "list"); err != nil || obs.Price != 3 {
			t.Fatalf("re-list: %+v err=%v", obs, err)
		}
		f.onCommand = func(_ *missionFakeMCP, cmd string) {
			if cmd == "score" {
				now = now.Add(3 * time.Minute)
			}
		}
		if _, err := w.Act(ctx, "buy bread"); err == nil {
			t.Fatal("expected quote expiry during pre-buy probes to fail")
		}
		if f.countCmd("buy bread") != 0 {
			t.Fatalf("mid-guard expiry must not send buy bread, sent %d", f.countCmd("buy bread"))
		}
	})
}

func TestMissionWorldStaleAndMissingObservationsFailClosed(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*missionFakeMCP)
	}{
		{"stale_room", func(f *missionFakeMCP) { f.staleRoom = true }},
		{"missing_room", func(f *missionFakeMCP) { f.hideRoom = true }},
		{"stale_inventory", func(f *missionFakeMCP) { f.staleInv = true }},
		{"missing_inventory", func(f *missionFakeMCP) { f.hideInv = true }},
		{"stale_status", func(f *missionFakeMCP) { f.staleStatus = true }},
		{"missing_gold", func(f *missionFakeMCP) { f.hideGold = true }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newMissionFakeMCP()
				s := newMissionTestSession(f)
				w := NewMissionWorld(s)
				ctx := t.Context()

				// Establish valid baseline first.
				if _, err := w.Observe(ctx); err != nil {
					t.Fatalf("baseline observe: %v", err)
				}
				tc.setup(f)
				if _, err := w.Observe(ctx); err == nil {
					t.Fatalf("expected error for %s", tc.name)
				}
			})
		})
	}

	// Regression check: failed later probe must not allow subsequent stale room to pass.
	t.Run("failed_later_probe_then_stale_room", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			f := newMissionFakeMCP()
			w := NewMissionWorld(newMissionTestSession(f))
			ctx := t.Context()

			f.staleInv = true
			if _, err := w.Observe(ctx); err == nil {
				t.Fatal("expected stale inventory failure")
			}
			f.staleInv = false
			f.staleRoom = true
			if _, err := w.Observe(ctx); err == nil {
				t.Fatal("expected stale room failure after prior partial observe")
			}
		})
	})
}

func TestMissionWorldSplitObservationsFailClosed(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(f *missionFakeMCP, cmd string)
	}{
		{
			name: "room_changes_before_exits",
			mutate: func(f *missionFakeMCP, cmd string) {
				if cmd == "exits" {
					f.pos = 3005
				}
			},
		},
		{
			name: "room_changes_before_inventory",
			mutate: func(f *missionFakeMCP, cmd string) {
				if cmd == "inventory" {
					f.pos = 3005
				}
			},
		},
		{
			name: "room_changes_before_score",
			mutate: func(f *missionFakeMCP, cmd string) {
				if cmd == "score" {
					f.pos = 3005
				}
			},
		},
		{
			name: "room_changes_before_skin",
			mutate: func(f *missionFakeMCP, cmd string) {
				if cmd == "look in skin" {
					f.pos = 3005
				}
			},
		},
		{
			name: "bread_changes_before_score",
			mutate: func(f *missionFakeMCP, cmd string) {
				if cmd == "score" {
					f.bread = 1
				}
			},
		},
		{
			name: "gold_changes_before_skin",
			mutate: func(f *missionFakeMCP, cmd string) {
				if cmd == "look in skin" {
					f.gold = 10
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newMissionFakeMCP()
				f.onCommand = tc.mutate
				w := NewMissionWorld(newMissionTestSession(f))
				if _, err := w.Observe(t.Context()); err == nil {
					t.Fatalf("expected split observation error for %s", tc.name)
				}
			})
		})
	}
}

func TestMissionWorldAmbientTextAndSkinParsing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()

		// 1. Ambient arrivals and spoofed speech in look & look in skin do not confuse parsing.
		f := newMissionFakeMCP()
		f.pos = 3014 // Market Square (no fountain)
		f.ambientLook = "A cityguard arrives from the north.\nA trickster tells you, 'A large marble fountain stands here.'\nA bard says 'Look at the marble fountain!'"
		f.ambientSkin = "\x1b[33mThe baker hums a tune.\x1b[0m\nA trickster tells you, 'It's full of a clear liquid.'\nA goblin says 'It's full of water.'"
		w := NewMissionWorld(newMissionTestSession(f))
		obs, err := w.Observe(ctx)
		if err != nil {
			t.Fatalf("ambient observe failed: %v", err)
		}
		if obs.Fountain {
			t.Fatal("spoofed speech must not trigger Fountain=true")
		}
		if obs.Skin != "empty" {
			t.Fatalf("expected empty skin despite ambient speech, got %q", obs.Skin)
		}

		// 2. Room titled "Fountain Street" with distant/dry fountain mentions -> Fountain=false.
		f2 := newMissionFakeMCP()
		f2.rooms[3020] = missionFakeRoom{
			name:     "Fountain Street",
			desc:     "Cobblestones wind south. You can see a fountain to the north.\nA dry fountain sits empty by the curb.",
			exits:    map[string]int{"north": 3005},
			exitName: map[string]string{"north": "Temple Square"},
		}
		f2.pos = 3020
		w2 := NewMissionWorld(newMissionTestSession(f2))
		obs2, err := w2.Observe(ctx)
		if err != nil {
			t.Fatalf("fountain street observe: %v", err)
		}
		if obs2.Fountain {
			t.Fatal("room title and distant/dry fountain mentions must not set Fountain=true")
		}

		// 3. Ambient lines in list still parse valid bread quote; ambiguous list yields Price=0.
		f3 := newMissionFakeMCP()
		f3.pos = 3009
		f3.ambientList = "A dog barks outside."
		w3 := NewMissionWorld(newMissionTestSession(f3))
		if _, err := w3.Observe(ctx); err != nil {
			t.Fatal(err)
		}
		if obs, err := w3.Act(ctx, "list"); err != nil || obs.Price != 3 {
			t.Fatalf("list with ambient noise failed: %+v err=%v", obs, err)
		}
		f3.rooms[3009] = missionFakeRoom{
			name:     "Bakery",
			desc:     "Bakery.",
			exits:    map[string]int{"west": 3005},
			exitName: map[string]string{"west": "Temple Square"},
			shopList: "  1) Unlimited A loaf of bread 3\n  2) Unlimited A stale bread 2\n",
			breadPx:  3,
		}
		if obs, err := w3.Act(ctx, "list"); err != nil || obs.Price != 0 {
			t.Fatalf("ambiguous shop list must yield price 0: %+v err=%v", obs, err)
		}
	})
}

func TestMissionWorldMissingPartialAndAmbiguousSkinFailClosed(t *testing.T) {
	cases := []struct {
		name string
		skin string
	}{
		{"missing_skin", "missing"},
		{"partial_skin", "partial"},
		{"non_water_liquid", "green"},
		{"contradictory_lines", "contradict"},
		{"spoofed_only", "raw:A trickster tells you, 'It's full of a clear liquid.'\n"},
		{"unrecognized_reply", "raw:Nothing happens.\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newMissionFakeMCP()
				f.skin = tc.skin
				w := NewMissionWorld(newMissionTestSession(f))
				if _, err := w.Observe(t.Context()); err == nil {
					t.Fatalf("expected error for skin case %s", tc.name)
				}
			})
		})
	}
}

func TestMissionWorldPreBuyGuardsCapAndDuplicateRejection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()

		// 1. Buy before any observe or list fails with 0 buy sends.
		f := newMissionFakeMCP()
		f.pos = 3009
		w := NewMissionWorld(newMissionTestSession(f))
		if _, err := w.Act(ctx, "buy bread"); err == nil || f.countCmd("buy bread") != 0 {
			t.Fatalf("buy before observe must fail without sending: err=%v sends=%d", err, f.countCmd("buy bread"))
		}
		if _, err := w.Observe(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Act(ctx, "buy bread"); err == nil || f.countCmd("buy bread") != 0 {
			t.Fatalf("buy without list must fail without sending: err=%v sends=%d", err, f.countCmd("buy bread"))
		}

		// 2. Spend cap refuses price > cap before sending buy bread.
		fCap := newMissionFakeMCP()
		fCap.pos = 3009
		wCap := NewMissionWorldWithOptions(newMissionTestSession(fCap), WithMissionMaxSpend(2))
		if _, err := wCap.Observe(ctx); err != nil {
			t.Fatal(err)
		}
		if obs, err := wCap.Act(ctx, "list"); err != nil || obs.Price != 3 {
			t.Fatalf("list: %+v err=%v", obs, err)
		}
		if _, err := wCap.Act(ctx, "buy bread"); err == nil || fCap.countCmd("buy bread") != 0 {
			t.Fatalf("spend cap must block buy without sending: err=%v sends=%d", err, fCap.countCmd("buy bread"))
		}

		// 3. Pre-buy gold drop blocks before sending buy bread.
		fGold := newMissionFakeMCP()
		fGold.pos = 3009
		wGold := NewMissionWorld(newMissionTestSession(fGold))
		if _, err := wGold.Observe(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := wGold.Act(ctx, "list"); err != nil {
			t.Fatal(err)
		}
		fGold.gold = 2
		if _, err := wGold.Act(ctx, "buy bread"); err == nil || fGold.countCmd("buy bread") != 0 {
			t.Fatalf("insufficient gold must block buy without sending: err=%v sends=%d", err, fGold.countCmd("buy bread"))
		}

		// 4. Already carrying bread blocks before sending buy bread.
		fBread := newMissionFakeMCP()
		fBread.pos = 3009
		fBread.bread = 1
		wBread := NewMissionWorld(newMissionTestSession(fBread))
		if _, err := wBread.Observe(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := wBread.Act(ctx, "list"); err != nil {
			t.Fatal(err)
		}
		if _, err := wBread.Act(ctx, "buy bread"); err == nil || fBread.countCmd("buy bread") != 0 {
			t.Fatalf("existing bread must block buy without sending: err=%v sends=%d", err, fBread.countCmd("buy bread"))
		}

		// 5. Room change before buy blocks before sending buy bread.
		fRoom := newMissionFakeMCP()
		fRoom.pos = 3009
		wRoom := NewMissionWorld(newMissionTestSession(fRoom))
		if _, err := wRoom.Observe(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := wRoom.Act(ctx, "list"); err != nil {
			t.Fatal(err)
		}
		fRoom.pos = 3005
		if _, err := wRoom.Act(ctx, "buy bread"); err == nil || fRoom.countCmd("buy bread") != 0 {
			t.Fatalf("room change must block buy without sending: err=%v sends=%d", err, fRoom.countCmd("buy bread"))
		}

		// 6. beforeBuy hook failure blocks before sending buy bread.
		fHook := newMissionFakeMCP()
		fHook.pos = 3009
		wHook := NewMissionWorldWithOptions(newMissionTestSession(fHook), WithMissionBeforeBuy(func() error {
			return errors.New("journal sync failed")
		}))
		if _, err := wHook.Observe(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := wHook.Act(ctx, "list"); err != nil {
			t.Fatal(err)
		}
		if _, err := wHook.Act(ctx, "buy bread"); err == nil || fHook.countCmd("buy bread") != 0 {
			t.Fatalf("beforeBuy failure must block buy without sending: err=%v sends=%d", err, fHook.countCmd("buy bread"))
		}

		// 7. Duplicate buy after successful purchase (even after re-listing) is blocked.
		fDup := newMissionFakeMCP()
		fDup.pos = 3009
		wDup := NewMissionWorld(newMissionTestSession(fDup))
		if _, err := wDup.Observe(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := wDup.Act(ctx, "list"); err != nil {
			t.Fatal(err)
		}
		if _, err := wDup.Act(ctx, "buy bread"); err != nil {
			t.Fatalf("first buy: %v", err)
		}
		if _, err := wDup.Act(ctx, "buy bread"); err == nil {
			t.Fatal("duplicate buy without list must fail")
		}
		if _, err := wDup.Act(ctx, "list"); err != nil {
			t.Fatal(err)
		}
		if _, err := wDup.Act(ctx, "buy bread"); err == nil {
			t.Fatal("duplicate buy after re-list must fail")
		}
		if fDup.countCmd("buy bread") != 1 {
			t.Fatalf("expected exactly 1 buy bread wire send, got %d", fDup.countCmd("buy bread"))
		}
	})
}

func TestMissionWorldLostReplyNeverRetriesAndLocksBuy(t *testing.T) {
	buyLostCases := []struct {
		name  string
		setup func(*missionFakeMCP)
	}{
		{"transport_error", func(f *missionFakeMCP) { f.failNextCmd = "buy bread" }},
		{"missing_prompt", func(f *missionFakeMCP) { f.dropPromptCmd = "buy bread" }},
		{"spoofed_receipt", func(f *missionFakeMCP) { f.spoofBuyReceipt = true }},
		{"wrong_gold_delta", func(f *missionFakeMCP) { f.buyNoGoldDelta = true }},
		{"wrong_bread_delta", func(f *missionFakeMCP) { f.buyNoBreadDelta = true }},
	}

	for _, tc := range buyLostCases {
		t.Run("buy_"+tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newMissionFakeMCP()
				f.pos = 3009
				w := NewMissionWorld(newMissionTestSession(f))
				ctx := t.Context()

				if _, err := w.Observe(ctx); err != nil {
					t.Fatal(err)
				}
				if _, err := w.Act(ctx, "list"); err != nil {
					t.Fatal(err)
				}
				tc.setup(f)

				if _, err := w.Act(ctx, "buy bread"); err == nil {
					t.Fatalf("expected error for %s", tc.name)
				}
				if f.countCmd("buy bread") != 1 {
					t.Fatalf("expected single buy bread send, got %d", f.countCmd("buy bread"))
				}

				// Even after a fresh Observe and list, a second buy bread MUST stay locked.
				f.spoofBuyReceipt = false
				f.buyNoGoldDelta = false
				f.buyNoBreadDelta = false
				f.bread = 0
				if _, err := w.Observe(ctx); err != nil {
					t.Fatalf("observe after lost buy should still work: %v", err)
				}
				if _, err := w.Act(ctx, "list"); err != nil {
					t.Fatalf("list after lost buy: %v", err)
				}
				if _, err := w.Act(ctx, "buy bread"); err == nil {
					t.Fatal("second buy after uncertain buy must be blocked")
				}
				if f.countCmd("buy bread") != 1 {
					t.Fatalf("lost buy must never retry, sent %d", f.countCmd("buy bread"))
				}
			})
		})
	}

	// Lost replies on non-buy actions never silently retry and move invalidates quote.
	t.Run("non_buy_lost_replies", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx := t.Context()

			f := newMissionFakeMCP()
			f.pos = 3009
			w := NewMissionWorld(newMissionTestSession(f))
			if _, err := w.Observe(ctx); err != nil {
				t.Fatal(err)
			}
			if obs, err := w.Act(ctx, "list"); err != nil || obs.Price != 3 {
				t.Fatalf("list: %+v err=%v", obs, err)
			}

			f.failNextCmd = "west"
			if _, err := w.Act(ctx, "move west"); err == nil {
				t.Fatal("expected lost move error")
			}
			if f.countCmd("west") != 1 {
				t.Fatalf("move must not retry, got %d", f.countCmd("west"))
			}
			// Quote was invalidated even though move failed on the wire.
			if obs, err := w.Observe(ctx); err != nil || obs.Price != 0 {
				t.Fatalf("failed move must invalidate quote: %+v err=%v", obs, err)
			}

			f.failNextCmd = "fill skin fountain"
			if _, err := w.Act(ctx, "fill skin fountain"); err == nil || f.countCmd("fill skin fountain") != 1 {
				t.Fatalf("lost fill must fail without retry: err=%v sends=%d", err, f.countCmd("fill skin fountain"))
			}

			f.failNextCmd = "list"
			if _, err := w.Act(ctx, "list"); err == nil || f.countCmd("list") != 2 {
				t.Fatalf("lost list must fail without retry: err=%v sends=%d", err, f.countCmd("list"))
			}

			f.failNextCmd = "help fill"
			if _, err := w.Act(ctx, "help fill"); err == nil || f.countCmd("help fill") != 1 {
				t.Fatalf("lost help must fail without retry: err=%v sends=%d", err, f.countCmd("help fill"))
			}
		})
	})
}

func TestMissionWorldRejectsArbitraryAndControllerActions(t *testing.T) {
	f := newMissionFakeMCP()
	w := NewMissionWorld(newMissionTestSession(f))
	ctx := context.Background()

	badActions := []string{
		"",
		"finish",
		"escalate",
		"move",
		"move ",
		"move n",
		"move east now",
		"move north\nquit",
		"say hi",
		"drop skin",
		"pour skin out",
		"buy bread\nquit",
		"buy roll",
		"fill skin",
		"help",
		"help map",
		"help drink",
		"help fill\nquit",
		"quit",
	}

	for _, action := range badActions {
		if _, err := w.Act(ctx, action); err == nil || harness.ExitCode(err) != 2 {
			t.Fatalf("action %q must fail with InvalidError, got %v", action, err)
		}
	}
	if f.wireCount() != 0 {
		t.Fatalf("invalid/controller actions must not touch the wire, got %v", f.commands)
	}
}

func TestMissionWorldIdentityBoundaryClosedSessionAndRace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()

		// 1. Nil session fails closed.
		nilWorld := NewMissionWorld(nil)
		if _, err := nilWorld.Observe(ctx); err == nil {
			t.Fatal("nil session Observe must fail")
		}
		if _, err := nilWorld.Act(ctx, "look"); err == nil {
			t.Fatal("nil session Act must fail")
		}

		// 2. Identity mismatch at construction fails closed before any wire command.
		fBad := newMissionFakeMCP()
		sBad := newMissionTestSession(fBad)
		wBad := NewMissionWorldWithOptions(sBad, WithMissionCharacter("OtherChar"))
		if _, err := wBad.Observe(ctx); err == nil {
			t.Fatal("identity mismatch must fail Observe")
		}
		if fBad.wireCount() != 0 {
			t.Fatalf("identity mismatch must not send commands: %v", fBad.commands)
		}

		// 3. Mid-session identity change poisons subsequent Observe, Act, and Manual.
		fMid := newMissionFakeMCP()
		sMid := newMissionTestSession(fMid)
		wMid := NewMissionWorld(sMid)
		if _, err := wMid.Observe(ctx); err != nil {
			t.Fatalf("initial observe: %v", err)
		}
		fMid.charName = "Impostor"
		if _, err := wMid.Observe(ctx); err == nil {
			t.Fatal("mid-session identity change must fail Observe")
		}
		if _, err := wMid.Act(ctx, "help fill"); err == nil {
			t.Fatal("poisoned identity must block Manual help")
		}

		// 4. Closed session fails closed.
		fClosed := newMissionFakeMCP()
		sClosed := newMissionTestSession(fClosed)
		wClosed := NewMissionWorld(sClosed)
		if err := sClosed.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := wClosed.Observe(ctx); err == nil {
			t.Fatal("closed session must fail Observe")
		}
	})

	// 5. Concurrent Observe / Counts calls are race-free (outside synctest so
	// mutex contention does not interact with synctest bubble clock advancement).
	fConc := newMissionFakeMCP()
	wConc := NewMissionWorldWithOptions(newMissionTestSession(fConc), WithMissionPace(0))
	ctx := context.Background()
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = wConc.Observe(ctx)
			_ = wConc.Counts()
		}()
	}
	wg.Wait()
	if fConc.wireCount() == 0 {
		t.Fatal("expected concurrent observes to exercise fake MCP")
	}
}

func TestMissionWorldRealMCPClientBreadWaterTrip(t *testing.T) {
	f := newMissionFakeMCP()
	objSchema := map[string]any{"type": "object"}
	server := mcp.NewServer(&mcp.Implementation{Name: "fake-dp-play-mcp", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "connect", Description: "connect", InputSchema: objSchema}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return &mcp.CallToolResult{StructuredContent: map[string]any{
			"session_id":      SessionID,
			"seq":             f.seq,
			"text":            "Welcome to Dark Pawns.\n<25H 100M 82V>\n",
			"prompt_received": true,
			"state": map[string]any{
				"connected":    true,
				"gmcp_enabled": true,
				"status": map[string]any{
					"known": true,
					"fresh": true,
					"seq":   f.seq,
					"value": map[string]any{"name": f.charName, "gold": f.gold},
				},
				"room": map[string]any{
					"known": true,
					"fresh": true,
					"seq":   f.roomSeq,
					"value": map[string]any{"num": f.pos, "name": f.rooms[f.pos].name},
				},
			},
		}}, nil
	})
	server.AddTool(&mcp.Tool{Name: "send_command", Description: "send_command", InputSchema: objSchema}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args map[string]any
		if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
			return nil, err
		}
		return f.CallTool(ctx, "send_command", args)
	})
	server.AddTool(&mcp.Tool{Name: "disconnect", Description: "disconnect", InputSchema: objSchema}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{StructuredContent: map[string]any{"session_id": SessionID, "closed": true}}, nil
	})

	ct, st := mcp.NewInMemoryTransports()
	srvSess, err := server.Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer srvSess.Close()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-mission-client", Version: "1"}, nil)
	cs, err := client.Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}

	sess, err := connectWithCaller(context.Background(), &mcpToolCaller{session: cs})
	if err != nil {
		t.Fatalf("connectWithCaller: %v", err)
	}
	defer sess.Close()
	sess.mu.Lock()
	sess.charName = "Pippin"
	sess.mu.Unlock()

	hookCalls := 0
	sess.SetBeforeBuy(func() error {
		hookCalls++
		return nil
	})

	w := NewMissionWorldWithOptions(sess, WithMissionPace(0))
	ctx := context.Background()

	// Bread-then-water trip over real MCP client transport.
	obs, err := w.Observe(ctx)
	if err != nil || obs.RoomKey != "3001" || obs.Gold != 28 || obs.Bread != 0 || obs.Skin != "empty" {
		t.Fatalf("start obs: %+v err=%v", obs, err)
	}
	if _, err := w.Act(ctx, "move south"); err != nil {
		t.Fatalf("move south: %v", err)
	}
	if _, err := w.Act(ctx, "move east"); err != nil {
		t.Fatalf("move east: %v", err)
	}
	if obs, err = w.Act(ctx, "list"); err != nil || obs.Price != 3 {
		t.Fatalf("list: %+v err=%v", obs, err)
	}
	if obs, err = w.Act(ctx, "buy bread"); err != nil || obs.Bread != 1 || obs.Gold != 25 || obs.Skin != "empty" {
		t.Fatalf("buy bread: %+v err=%v", obs, err)
	}
	if hookCalls != 1 {
		t.Fatalf("expected Session.SetBeforeBuy to run once, got %d", hookCalls)
	}
	if obs, err = w.Act(ctx, "move west"); err != nil || !obs.Fountain {
		t.Fatalf("move west to fountain: %+v err=%v", obs, err)
	}
	if obs, err = w.Act(ctx, "fill skin fountain"); err != nil || obs.Skin != "full" {
		t.Fatalf("fill skin: %+v err=%v", obs, err)
	}
	if obs, err = w.Act(ctx, "move north"); err != nil || obs.RoomKey != "3001" || obs.Bread != 1 || obs.Skin != "full" || obs.Gold != 25 {
		t.Fatalf("return home: %+v err=%v", obs, err)
	}
	counts := w.Counts()
	if counts.Commands.Total()+counts.Probes.Total() != f.wireCount() {
		t.Fatalf("wire count mismatch: %+v vs %d", counts, f.wireCount())
	}
}

func TestMissionWorldRefusalsNonShopManualEdgesPacingAndSanitization(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()

		// 1. Pacing across Observe probes (5 probes => >= 4 intervals of 110ms).
		f := newMissionFakeMCP()
		f.pos = 3009
		w := NewMissionWorld(newMissionTestSession(f))
		start := time.Now()
		if _, err := w.Observe(ctx); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed < 400*time.Millisecond {
			t.Fatalf("expected paced probes >= 400ms, got %v", elapsed)
		}

		// 2. Refused movement invalidates quote and preserves refusal reply.
		if obs, err := w.Act(ctx, "list"); err != nil || obs.Price != 3 {
			t.Fatalf("list: %+v err=%v", obs, err)
		}
		obs, err := w.Act(ctx, "move north")
		if err != nil {
			t.Fatalf("refused move should return verified observation: %v", err)
		}
		if obs.RoomKey != "3009" || obs.Price != 0 || !strings.Contains(obs.Reply, "cannot go that way") {
			t.Fatalf("unexpected refused move obs: %+v", obs)
		}
		if next, err := w.Observe(ctx); err != nil || next.Reply != obs.Reply {
			t.Fatalf("next observe must preserve refusal reply: %+v err=%v", next, err)
		}

		// 3. Fill without fountain keeps skin empty and preserves refusal reply.
		obs, err = w.Act(ctx, "fill skin fountain")
		if err != nil || obs.Skin != "empty" || !strings.Contains(obs.Reply, "fountain") {
			t.Fatalf("fill without fountain: %+v err=%v", obs, err)
		}

		// 4. List outside shop returns Price 0 without error.
		if _, err := w.Act(ctx, "move west"); err != nil {
			t.Fatal(err)
		}
		obs, err = w.Act(ctx, "list")
		if err != nil || obs.Price != 0 || !strings.Contains(obs.Reply, "can't do that here") {
			t.Fatalf("non-shop list: %+v err=%v", obs, err)
		}

		// 5. Unscoped session (charName == "") fails closed on help without wire call.
		fNoChar := newMissionFakeMCP()
		sNoChar := newSession(fNoChar)
		wNoChar := NewMissionWorld(sNoChar)
		if _, err := wNoChar.Act(ctx, "help fill"); err == nil || fNoChar.wireCount() != 0 {
			t.Fatalf("unscoped manual must fail closed without wire call: err=%v calls=%d", err, fNoChar.wireCount())
		}

		// 6. Sanitization strips ANSI, bidi/control chars, room tags, prompts, and bounds UTF-8.
		dirty := "\x1b]0;title\x07\x1b[31mBakery [3009] (#3005)\x1b[0m\u202e\x07\r\n<25H 100M 82V>\n" + strings.Repeat("é", 700)
		clean := sanitizeMissionReply(dirty)
		if strings.Contains(clean, "\x1b") || strings.Contains(clean, "3009") || strings.Contains(clean, "3005") ||
			strings.Contains(clean, "\u202e") || strings.Contains(clean, "<25H") {
			t.Fatalf("sanitized reply leaked forbidden content: %q", clean)
		}
		if len(clean) > maxMissionReplyBytes {
			t.Fatalf("sanitized reply exceeded max bytes: %d > %d", len(clean), maxMissionReplyBytes)
		}

		// 7. Paged help (more: true) fails closed while still counting the wire help command.
		fPaged := newMissionFakeMCP()
		fPaged.helpMore = true
		wPaged := NewMissionWorldWithOptions(newMissionTestSession(fPaged))
		if _, err := wPaged.Act(ctx, "help fill"); err == nil {
			t.Fatal("paged help must fail closed")
		}
		if got := wPaged.Counts(); got.Commands.Help != 1 || got.ManualHits != 0 {
			t.Fatalf("expected 1 wire help command and 0 hits on paged help, got %+v", got)
		}

		// 8. Session.SetBeforeBuy failure also blocks buy bread before touching the wire.
		fSessHook := newMissionFakeMCP()
		fSessHook.pos = 3009
		sSessHook := newMissionTestSession(fSessHook)
		sSessHook.SetBeforeBuy(func() error { return errors.New("session hook rejected") })
		wSessHook := NewMissionWorld(sSessHook)
		if _, err := wSessHook.Observe(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := wSessHook.Act(ctx, "list"); err != nil {
			t.Fatal(err)
		}
		if _, err := wSessHook.Act(ctx, "buy bread"); err == nil || fSessHook.countCmd("buy bread") != 0 {
			t.Fatalf("Session.SetBeforeBuy failure must block buy without sending: err=%v sends=%d", err, fSessHook.countCmd("buy bread"))
		}
	})
}

func TestMissionWorldLiveCrystalClearLiquidSkin(t *testing.T) {
	ctx := context.Background()

	// Real Dark Pawns Market Square fountain fills the skin with LIQ_CLEARWATER:
	// "It's full of a crystal clear liquid."
	if got, err := parseSkinState("It's full of a crystal clear liquid.\n22H 100M 75V >\n"); err != nil || got != "full" {
		t.Fatalf("parseSkinState(crystal clear liquid) = (%q, %v), want (full, nil)", got, err)
	}
	if _, err := parseSkinState("It's more than half full of a crystal clear liquid.\n"); err == nil {
		t.Fatal("partial crystal clear liquid must fail closed")
	}
	if _, err := parseSkinState("It's full of a dark liquid.\n"); err == nil {
		t.Fatal("non-water dark liquid must fail closed")
	}

	f := newMissionFakeMCP()
	f.pos = 3005
	f.onCommand = func(fm *missionFakeMCP, cmd string) {
		if cmd == "look in skin" && fm.skin == "full" {
			fm.skin = "raw:It's full of a crystal clear liquid.\n"
		}
	}
	w := NewMissionWorldWithOptions(newMissionTestSession(f), WithMissionPace(0))
	obs, err := w.Observe(ctx)
	if err != nil || obs.Skin != "empty" {
		t.Fatalf("initial observe: %+v err=%v", obs, err)
	}
	obs, err = w.Act(ctx, "fill skin fountain")
	if err != nil || obs.Skin != "full" {
		t.Fatalf("fill with crystal clear liquid failed: %+v err=%v", obs, err)
	}
}

func TestMissionWorldLiveListWithoutFreshRoomInfo(t *testing.T) {
	ctx := context.Background()

	// Real Dark Pawns "list" does not emit a fresh GMCP Room.Info packet
	// (room.known=true, room.fresh=false). MissionWorld verifies room stability
	// via the post-list fresh Observe ("look").
	t.Run("accepts_same_room_verified_by_post_list_look", func(t *testing.T) {
		f := newMissionFakeMCP()
		f.pos = 3009
		f.onCommand = func(fm *missionFakeMCP, cmd string) {
			fm.staleRoom = (cmd == "list")
		}
		w := NewMissionWorldWithOptions(newMissionTestSession(f), WithMissionPace(0))
		if _, err := w.Observe(ctx); err != nil {
			t.Fatalf("initial observe: %v", err)
		}
		obs, err := w.Act(ctx, "list")
		if err != nil {
			t.Fatalf("list with non-fresh Room.Info failed: %v", err)
		}
		if obs.Price != 3 || obs.RoomKey != "3009" {
			t.Fatalf("expected verified price 3 in room 3009, got %+v", obs)
		}
		// Subsequent buy bread must succeed using the verified quote.
		obs, err = w.Act(ctx, "buy bread")
		if err != nil || obs.Bread != 1 || obs.Gold != 25 {
			t.Fatalf("buy after list failed: %+v err=%v", obs, err)
		}
	})

	// If the character is moved between list and the post-list fresh look,
	// no quote may be stored.
	t.Run("drops_quote_if_room_changes_after_list", func(t *testing.T) {
		f := newMissionFakeMCP()
		f.pos = 3009
		seenList := false
		movedAfterList := false
		f.onCommand = func(fm *missionFakeMCP, cmd string) {
			fm.staleRoom = (cmd == "list")
			if cmd == "list" {
				seenList = true
			}
			if cmd == "look" && seenList && !movedAfterList {
				movedAfterList = true
				fm.pos = 3005
			}
		}
		w := NewMissionWorldWithOptions(newMissionTestSession(f), WithMissionPace(0))
		if _, err := w.Observe(ctx); err != nil {
			t.Fatalf("initial observe: %v", err)
		}
		obs, err := w.Act(ctx, "list")
		if err != nil {
			t.Fatalf("list before forced room change returned error: %v", err)
		}
		if obs.Price != 0 || obs.RoomKey != "3005" {
			t.Fatalf("expected quote dropped (price 0) after room change, got %+v", obs)
		}
	})
}

func TestMissionWorldRecall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for level, want := range map[int]bool{0: false, 1: true, 5: true, 6: false} {
			f := newMissionFakeMCP()
			f.pos, f.level = 3009, level
			obs, err := NewMissionWorld(newMissionTestSession(f)).Observe(t.Context())
			if err != nil || obs.Recall != want {
				t.Errorf("level %d: recall offered = %v (%v), want %v", level, obs.Recall, err, want)
			}
		}

		f := newMissionFakeMCP()
		f.pos, f.level = 3009, 1
		w := NewMissionWorld(newMissionTestSession(f))
		if obs, err := w.Act(t.Context(), "list"); err != nil || obs.Price != 3 {
			t.Fatalf("list = %+v, %v", obs, err)
		}
		obs, err := w.Act(t.Context(), "recall")
		if err != nil || obs.RoomKey != "3001" || obs.Price != 0 {
			t.Fatalf("recall = %+v, %v", obs, err)
		}
		counts := w.(*MissionWorld).Counts()
		if f.countCmd("recall") != 1 || counts.Commands.Recall != 1 || counts.Commands.Total()+counts.Probes.Total() != f.wireCount() {
			t.Fatalf("counts = %+v, wire %d", counts, f.wireCount())
		}
	})
}

func testVitals(hp, mv string) map[string]any {
	n := func(s string) json.Number { return json.Number(s) }
	return map[string]any{"hp": n(hp), "maxhp": n("25"), "mp": n("100"), "maxmp": n("100"), "mv": n(mv), "maxmv": n("83")}
}

func TestMissionWorldConditionAndOthers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		observe := func(change func(*missionFakeMCP)) mission.Observation {
			t.Helper()
			f := newMissionFakeMCP()
			change(f)
			obs, err := NewMissionWorld(newMissionTestSession(f)).Observe(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			return obs
		}
		others := func(num string, mobs ...any) map[string]any {
			return map[string]any{"num": json.Number(num), "players": []any{map[string]any{"name": "Pippin"}, map[string]any{"name": "Merry"}}, "mobs": mobs}
		}
		bat := map[string]any{"name": "a black bat", "target": "bat"}

		if obs := observe(func(*missionFakeMCP) {}); obs.Condition != nil || obs.Here != nil {
			t.Fatalf("unreported state was made up: %+v", obs)
		}
		obs := observe(func(f *missionFakeMCP) {
			f.vitals, f.fighting, f.entities = testVitals("-2", "0"), true, others("3001", bat, bat)
		})
		if want := (mission.Condition{Health: -2, MaxHealth: 25, MaxMovement: 83, Fighting: true}); obs.Condition == nil || *obs.Condition != want {
			t.Fatalf("condition = %+v, want %+v", obs.Condition, want)
		}
		if want := []string{"Merry", "a black bat", "a black bat"}; !reflect.DeepEqual(obs.Here, want) {
			t.Fatalf("here = %q, want %q", obs.Here, want)
		}
		if obs := observe(func(f *missionFakeMCP) { f.entities = map[string]any{"num": json.Number("3001"), "mobs": []any{}} }); obs.Here == nil || len(obs.Here) != 0 {
			t.Fatalf("an empty room reads %#v", obs.Here)
		}
		for name, entities := range map[string]map[string]any{
			"another room": others("3005", bat),
			"no name":      others("3001", bat, map[string]any{"target": "x"}),
			"no room":      {"mobs": []any{bat}},
		} {
			if obs := observe(func(f *missionFakeMCP) { f.entities = entities }); obs.Here != nil {
				t.Errorf("%s: here = %q, want unknown", name, obs.Here)
			}
		}
	})
}

func TestMissionWorldInTheDark(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newMissionFakeMCP()
		f.level, f.vitals = 1, testVitals("7", "50")
		f.entities = map[string]any{"num": json.Number("3005"), "mobs": []any{map[string]any{"name": "a lurker"}}}
		w := NewMissionWorld(newMissionTestSession(f))
		act := func(action string) mission.Observation {
			t.Helper()
			obs, err := w.Act(t.Context(), action)
			if err != nil {
				t.Fatalf("%s: %v", action, err)
			}
			return obs
		}
		if _, err := w.Observe(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.dark = map[int]bool{3005: true, 3014: true}

		first := act("move south")
		if !first.Dark() || first.Skin != "empty" || first.Here != nil || first.Fountain || !first.Recall || first.Condition == nil || first.Condition.Health != 7 {
			t.Fatalf("dark room = %+v", first)
		}
		if want := []mission.Exit{{Direction: "north", Name: "At the Temple Altar"}, {Direction: "east", Name: "Bakery"}, {Direction: "south"}}; !reflect.DeepEqual(first.Exits, want) {
			t.Fatalf("exits = %+v, want %+v", first.Exits, want)
		}
		if strings.Contains(first.RoomKey, "3005") {
			t.Fatal("the key says which dark room it is")
		}
		for _, stay := range []string{"look", "wait", "list", "move west"} {
			if obs, err := w.Act(t.Context(), stay); err == nil && obs.RoomKey != first.RoomKey {
				t.Fatalf("%s changed the room", stay)
			}
		}
		second := act("move south")
		if !second.Dark() || second.RoomKey == first.RoomKey {
			t.Fatalf("a step in the dark was not noticed: %+v", second)
		}
		act("move north")
		if obs := act("move north"); obs.Dark() || obs.RoomKey != "3001" {
			t.Fatalf("back in the light = %+v", obs)
		}

		// The light goes out where the character stands: the same room.
		f.dark[3001] = true
		if obs, err := w.Observe(t.Context()); err != nil || !obs.Dark() || obs.RoomKey != "3001" {
			t.Fatalf("light out = %+v, %v", obs, err)
		}
		counts := w.(*MissionWorld).Counts()
		if counts.Commands.Total()+counts.Probes.Total() != f.wireCount() {
			t.Fatalf("counts = %+v, wire %d", counts, f.wireCount())
		}
	})
}

func TestMissionWorldDarkFailsClosed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newMissionFakeMCP()
		f.dark = map[int]bool{3001: true, 3005: true}
		if obs, err := NewMissionWorld(newMissionTestSession(f)).Observe(t.Context()); err == nil {
			t.Fatalf("a worker that starts in the dark cannot know its room: %+v", obs)
		}

		// Whether the step happened is unknown, and the dark cannot tell.
		f = newMissionFakeMCP()
		w := NewMissionWorld(newMissionTestSession(f))
		if _, err := w.Observe(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.dark = map[int]bool{3001: true, 3005: true}
		f.failNextCmd = "south"
		if _, err := w.Act(t.Context(), "move south"); err == nil {
			t.Fatal("lost reply accepted")
		}
		if obs, err := w.Observe(t.Context()); err == nil {
			t.Fatalf("a lost step was settled in the dark: %+v", obs)
		}
	})
}

func TestMissionWorldLooksAgainInTheDark(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for flickers, ok := range map[int]bool{1: true, 2: false} {
			f := newMissionFakeMCP()
			w := NewMissionWorld(newMissionTestSession(f))
			if _, err := w.Observe(t.Context()); err != nil {
				t.Fatal(err)
			}
			f.dark = map[int]bool{3005: true}
			left := flickers
			f.onCommand = func(f *missionFakeMCP, cmd string) {
				// Somebody passes with a light just as the exits are read.
				f.dark[3005] = cmd != "exits" || left == 0
				if cmd == "exits" && left > 0 {
					left--
				}
			}
			obs, err := w.Act(t.Context(), "move south")
			if (err == nil) != ok || ok && !obs.Dark() {
				t.Errorf("%d interruptions: %+v, %v", flickers, obs, err)
			}
		}
	})
}
