package darkpawns

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zax0rz/pawn-harness/internal/harness"
)

const sampleEquipmentOutput = `You are using:
<worn on body>       a leather vest
<wielded>            a training sword
`

const sampleEmptyEquipmentOutput = `You are using:
 Nothing.
`

const sampleEatBreadOutput = "You eat a loaf of bread.\r\nYou are full.\r\n"

type toolHandler = func(context.Context, string, map[string]any) (*mcp.CallToolResult, error)

// buildSuccessfulErrandPreEatHandlers builds stub replies for a 1-step ("north": 8000 -> 8036)
// errand up through a confirmed Shop purchase (gold 28->25, bread 0->1).
func buildSuccessfulErrandPreEatHandlers(seqStart uint64) ([]toolHandler, uint64) {
	seq := seqStart
	next := func() uint64 {
		seq++
		return seq
	}
	handlers := []toolHandler{
		// 1. baseline look
		replyResult(makePayload(next(), "Market Square", true, true, true, intPtr(28), true, intPtr(8000), true, 0, true, true), nil),
		// 2. baseline equipment (room intentionally stale on equipment probe)
		replyResult(makePayload(next(), sampleEquipmentOutput, true, true, true, intPtr(28), false, intPtr(8000), false, 0, true, false), nil),
		// 3. scripted move north -> 8036
		replyResult(makePayload(next(), "The Village Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
		// 4. Shop: initial look
		replyResult(makePayload(next(), "The Village Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
		// 5. Shop: list
		replyResult(makePayload(next(), sampleShopList, true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
		// 6. Shop: post-inference revalidation look
		replyResult(makePayload(next(), "The Village Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
		// 7. Shop: buy bread
		replyResult(makePayload(next(), "The baker hands you a loaf.\nYou now have a loaf of bread.\n", true, true, true, intPtr(28), false, intPtr(8036), true, 0, true, false), nil),
		// 8. Shop: post-buy inventory
		replyResult(makePayload(next(), "You are carrying:\n  a loaf of bread\n", true, true, true, intPtr(28), false, intPtr(8036), true, 1, true, true), nil),
		// 9. Shop: post-buy score
		replyResult(makePayload(next(), "Gold: 25\n", true, true, true, intPtr(25), true, intPtr(8036), true, 1, true, false), nil),
	}
	return handlers, seq
}

func TestErrandSuccessOverInMemoryMCPTransport(t *testing.T) {
	roomCanary := "SECRET_ROOM_PROSE_NEVER_LEAK"
	equipCanary := "SECRET_HEIRLOOM_BLADE_NAME"
	eatCanary := "SECRET_EAT_FLAVOR_PROSE"
	passCanary := "s3cr3t-errand-pass!"

	modelCalls := startFakeModelServer(t, "test-errand-model", func(reqBody string) (int, string, string) {
		for _, secret := range []string{roomCanary, equipCanary, eatCanary, passCanary} {
			if strings.Contains(reqBody, secret) {
				t.Errorf("secret/game text %q leaked into model prompt: %s", secret, reqBody)
			}
		}
		if !strings.Contains(reqBody, "28 gold") || !strings.Contains(reqBody, "Bread costs 3 gold") {
			t.Errorf("expected numeric shop state in model prompt, got: %s", reqBody)
		}
		return http.StatusOK, "buy_bread", "stop"
	})

	server := mcp.NewServer(&mcp.Implementation{Name: "fake-dp-play-mcp", Version: "1"}, nil)
	objSchema := map[string]any{"type": "object"}

	var mu sync.Mutex
	var wireCommands []string
	var seq uint64 = 1
	currentRoom := 8000
	gold := 28
	bread := 0
	equipText := "You are using:\n<worn on body>       a leather vest\n<wielded>            " + equipCanary + "\n"

	server.AddTool(&mcp.Tool{Name: "connect", Description: "connect", InputSchema: objSchema}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return makePayload(1, "Welcome "+roomCanary+" "+passCanary, true, true, true, intPtr(gold), true, intPtr(currentRoom), true, bread, true, true), nil
	})

	server.AddTool(&mcp.Tool{Name: "send_command", Description: "send", InputSchema: objSchema}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		mu.Lock()
		defer mu.Unlock()
		var args map[string]any
		_ = json.Unmarshal(req.Params.Arguments, &args)
		cmd, _ := args["command"].(string)
		if fmt.Sprint(args["after_seq"]) != strconv.FormatUint(seq, 10) {
			t.Errorf("cmd %q expected after_seq=%d, got %v", cmd, seq, args["after_seq"])
		}
		wireCommands = append(wireCommands, cmd)
		seq++

		switch cmd {
		case "look":
			return makePayload(seq, "Room desc "+roomCanary, true, true, true, intPtr(gold), true, intPtr(currentRoom), true, bread, true, true), nil
		case "equipment":
			return makePayload(seq, equipText, true, true, true, intPtr(gold), false, intPtr(currentRoom), false, bread, true, false), nil
		case "north":
			currentRoom = 8001
			return makePayload(seq, "Main Street "+roomCanary, true, true, true, intPtr(gold), true, intPtr(currentRoom), true, bread, true, true), nil
		case "east":
			currentRoom = 8036
			return makePayload(seq, "The Village Bakery "+roomCanary, true, true, true, intPtr(gold), true, intPtr(currentRoom), true, bread, true, true), nil
		case "list":
			return makePayload(seq, sampleShopList+roomCanary, true, true, true, intPtr(gold), true, intPtr(currentRoom), true, bread, true, true), nil
		case "buy bread":
			gold -= 3
			bread++
			return makePayload(seq, "The baker hands you a loaf.\nYou now have a loaf of bread.\n"+roomCanary, true, true, true, intPtr(gold+3), false, intPtr(currentRoom), true, bread-1, true, false), nil
		case "inventory":
			return makePayload(seq, "Inventory "+roomCanary, true, true, true, intPtr(gold), false, intPtr(currentRoom), false, bread, true, true), nil
		case "score":
			return makePayload(seq, "Gold: "+strconv.Itoa(gold)+"\n"+roomCanary, true, true, true, intPtr(gold), true, intPtr(currentRoom), true, bread, true, false), nil
		case "eat bread":
			bread--
			return makePayload(seq, "\x1b[32mYou eat a loaf of bread.\x1b[0m\r\n"+eatCanary+"\r\n", true, true, true, intPtr(gold), false, intPtr(currentRoom), false, bread+1, true, false), nil
		default:
			return nil, fmt.Errorf("unexpected command %q", cmd)
		}
	})

	server.AddTool(&mcp.Tool{Name: "disconnect", Description: "disconnect", InputSchema: objSchema}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{StructuredContent: map[string]any{"ok": true}}, nil
	})

	ct, st := mcp.NewInMemoryTransports()
	srvSession, err := server.Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer srvSession.Close()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
	cs, err := client.Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}

	sess, err := connectWithCaller(context.Background(), &mcpToolCaller{session: cs})
	if err != nil {
		t.Fatalf("connectWithCaller failed: %v", err)
	}
	defer sess.Close()

	beforeBuyCalls := 0
	sess.SetBeforeBuy(func() error {
		beforeBuyCalls++
		return nil
	})

	routeInput := []string{"n", "east"}
	res, err := sess.Errand(context.Background(), routeInput)
	if err != nil {
		t.Fatalf("Errand failed: %v (res=%+v)", err, res)
	}
	// Mutating caller's slice after call must not affect returned route.
	routeInput[0] = "MUTATED"

	if res.Status != StatusSucceeded || res.Reason != ReasonObjectiveCompleted {
		t.Fatalf("unexpected status/reason: %+v", res)
	}

	// Verify movement evidence is distinctly marked scripted and verified via fresh GMCP.
	if res.Movement.Origin != OriginScripted || !res.Movement.Completed {
		t.Fatalf("unexpected movement origin/completion: %+v", res.Movement)
	}
	if !reflect.DeepEqual(res.Movement.Route, []string{"north", "east"}) {
		t.Fatalf("unexpected canonical route: %v", res.Movement.Route)
	}
	if !res.Movement.StartRoomKnown || res.Movement.StartRoom != 8000 || !res.Movement.EndRoomKnown || res.Movement.EndRoom != 8036 {
		t.Fatalf("unexpected start/end room: %+v", res.Movement)
	}
	wantSteps := []MoveStep{
		{Index: 1, Origin: OriginScripted, Direction: "north", RoomBefore: 8000, RoomBeforeKnown: true, RoomAfter: 8001, RoomAfterKnown: true, Moved: true},
		{Index: 2, Origin: OriginScripted, Direction: "east", RoomBefore: 8001, RoomBeforeKnown: true, RoomAfter: 8036, RoomAfterKnown: true, Moved: true},
	}
	if !reflect.DeepEqual(res.Movement.Steps, wantSteps) {
		t.Fatalf("steps mismatch:\ngot:  %+v\nwant: %+v", res.Movement.Steps, wantSteps)
	}

	// Verify embedded Shop result.
	if res.Shop == nil || res.Shop.Status != StatusSucceeded || res.Shop.Reason != ReasonObjectiveCompleted || !res.Shop.BuySent {
		t.Fatalf("unexpected shop result: %+v", res.Shop)
	}
	if res.Shop.ModelID != "test-errand-model" || res.Shop.ParsedKey != harness.ActionBuyBread {
		t.Fatalf("unexpected shop model metadata: %+v", res.Shop)
	}
	if res.Shop.GoldBefore != 28 || res.Shop.GoldAfter != 25 || res.Shop.BreadBefore != 0 || res.Shop.BreadAfter != 1 || res.Shop.Price != 3 {
		t.Fatalf("unexpected shop receipt numbers: %+v", res.Shop)
	}

	// Verify Eat evidence.
	if res.Eat.Origin != OriginScripted || !res.Eat.Attempted || !res.Eat.ReceiptConfirmed || !res.Eat.Verified {
		t.Fatalf("unexpected eat evidence: %+v", res.Eat)
	}
	if !res.Eat.BreadBeforeKnown || res.Eat.BreadBefore != 1 || !res.Eat.BreadAfterKnown || res.Eat.BreadAfter != 0 {
		t.Fatalf("unexpected eat bread counts: %+v", res.Eat)
	}

	// Verify Equipment preservation evidence.
	if res.Equipment.Origin != OriginScripted || !res.Equipment.BeforeKnown || !res.Equipment.AfterKnown || !res.Equipment.Preserved {
		t.Fatalf("unexpected equipment evidence: %+v", res.Equipment)
	}
	if res.Equipment.BeforeCount != 2 || res.Equipment.AfterCount != 2 || res.Equipment.BeforeDigest == "" || res.Equipment.BeforeDigest != res.Equipment.AfterDigest {
		t.Fatalf("unexpected equipment digest/count: %+v", res.Equipment)
	}

	if modelCalls.Load() != 1 || beforeBuyCalls != 1 {
		t.Fatalf("expected 1 model call and 1 beforeBuy call, got model=%d beforeBuy=%d", modelCalls.Load(), beforeBuyCalls)
	}

	wantWire := []string{
		"look", "equipment", "north", "east",
		"look", "list", "look", "buy bread", "inventory", "score",
		"eat bread", "inventory", "equipment",
	}
	if !reflect.DeepEqual(wireCommands, wantWire) {
		t.Fatalf("wire commands mismatch:\ngot:  %v\nwant: %v", wireCommands, wantWire)
	}
	for _, cmd := range wireCommands {
		if strings.HasPrefix(cmd, "sell") || strings.HasPrefix(cmd, "remove") || strings.HasPrefix(cmd, "drop") || strings.HasPrefix(cmd, "wear") || strings.HasPrefix(cmd, "wield") {
			t.Fatalf("disallowed mutating command sent: %q", cmd)
		}
	}

	// Verify compact snake_case JSON and absence of raw game text or credentials.
	rawJSON, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	jsonStr := string(rawJSON)
	for _, secret := range []string{roomCanary, equipCanary, eatCanary, passCanary, "leather vest", "You eat a loaf"} {
		if strings.Contains(jsonStr, secret) {
			t.Fatalf("ErrandResult JSON leaked raw text or secret %q: %s", secret, jsonStr)
		}
	}

	var decoded map[string]any
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatal(err)
	}
	assertAllSnakeCaseKeys(t, decoded, "")
	for _, k := range []string{"status", "reason", "movement", "shop", "eat", "equipment"} {
		if _, ok := decoded[k]; !ok {
			t.Fatalf("missing expected top-level key %q in %s", k, jsonStr)
		}
	}
}

func assertAllSnakeCaseKeys(t *testing.T, v any, path string) {
	t.Helper()
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			for i := 0; i < len(k); i++ {
				c := k[i]
				if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
					t.Errorf("non-snake_case JSON key %q at %s", k, path)
					break
				}
			}
			assertAllSnakeCaseKeys(t, child, path+"."+k)
		}
	case []any:
		for i, child := range x {
			assertAllSnakeCaseKeys(t, child, fmt.Sprintf("%s[%d]", path, i))
		}
	}
}

func TestErrandRouteAllowlistValidationBeforeAnyCommand(t *testing.T) {
	badRoutes := []struct {
		name   string
		route  []string
		secret string
	}{
		{"nil route", nil, ""},
		{"empty route", []string{}, ""},
		{"five directions exceeds bound", []string{"north", "east", "south", "west", "up"}, ""},
		{"empty string direction", []string{""}, ""},
		{"uppercase direction", []string{"NORTH"}, "NORTH"},
		{"leading whitespace", []string{" north"}, ""},
		{"trailing whitespace", []string{"north "}, ""},
		{"diagonal disallowed", []string{"northeast"}, "northeast"},
		{"in disallowed", []string{"in"}, ""},
		{"out disallowed", []string{"out"}, ""},
		{"buy command disallowed", []string{"buy bread"}, "buy bread"},
		{"sell command disallowed", []string{"sell sword"}, "sell sword"},
		{"remove command disallowed", []string{"remove sword"}, "remove sword"},
		{"drop command disallowed", []string{"drop sword"}, "drop sword"},
		{"eat command disallowed", []string{"eat bread"}, "eat bread"},
		{"newline injection", []string{"north\nsell sword"}, "sell sword"},
		{"semicolon injection", []string{"north;quit"}, "quit"},
		{"mixed valid and invalid rejected before first step", []string{"north", "sell secret_item"}, "secret_item"},
	}

	for _, tc := range badRoutes {
		t.Run(tc.name, func(t *testing.T) {
			modelCalls := startFakeModelServer(t, "m-route", func(string) (int, string, string) {
				return http.StatusOK, "buy_bread", "stop"
			})
			caller := &stubCaller{}
			sess := newSession(caller)
			sess.lastSeq = 1
			sess.SetBeforeBuy(func() error { return nil })

			res, err := sess.Errand(context.Background(), tc.route)
			if err == nil {
				t.Fatalf("expected invalid route error for %v", tc.route)
			}
			var he *harness.Error
			if !errors.As(err, &he) || he.Code != harness.CodeInvalid {
				t.Fatalf("expected harness CodeInvalid error, got %T %v", err, err)
			}
			if res.Status != StatusBlocked || res.Reason != ReasonInvalidRoute {
				t.Fatalf("unexpected status/reason: %+v", res)
			}
			if len(caller.calls) != 0 {
				t.Fatalf("no commands may be sent on invalid route, got %d calls: %+v", len(caller.calls), caller.calls)
			}
			if modelCalls.Load() != 0 {
				t.Fatalf("model must not be called on invalid route")
			}
			if len(res.Movement.Route) != 0 || len(res.Movement.Commands) != 0 || res.Shop != nil || res.Eat.Attempted {
				t.Fatalf("unexpected side effects in result: %+v", res)
			}
			if tc.secret != "" {
				raw, _ := json.Marshal(res)
				if strings.Contains(err.Error(), tc.secret) || strings.Contains(string(raw), tc.secret) {
					t.Fatalf("invalid route input %q leaked in err=%q or json=%s", tc.secret, err.Error(), string(raw))
				}
			}
		})
	}

	t.Run("max 4 directions with all canonical aliases succeeds", func(t *testing.T) {
		startFakeModelServer(t, "m-four", func(string) (int, string, string) {
			return http.StatusOK, "buy_bread", "stop"
		})
		var seq uint64 = 1
		next := func() uint64 { seq++; return seq }
		caller := &stubCaller{
			handlers: []toolHandler{
				replyResult(makePayload(next(), "Start", true, true, true, intPtr(28), true, intPtr(8000), true, 0, true, true), nil),
				replyResult(makePayload(next(), sampleEquipmentOutput, true, true, true, intPtr(28), false, intPtr(8000), false, 0, true, false), nil),
				replyResult(makePayload(next(), "Room 1", true, true, true, intPtr(28), true, intPtr(8001), true, 0, true, true), nil),
				replyResult(makePayload(next(), "Room 2", true, true, true, intPtr(28), true, intPtr(8002), true, 0, true, true), nil),
				replyResult(makePayload(next(), "Room 3", true, true, true, intPtr(28), true, intPtr(8003), true, 0, true, true), nil),
				replyResult(makePayload(next(), "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				// Shop
				replyResult(makePayload(next(), "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				replyResult(makePayload(next(), sampleShopList, true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				replyResult(makePayload(next(), "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				replyResult(makePayload(next(), "You now have a loaf of bread.\n", true, true, true, intPtr(28), false, intPtr(8036), true, 0, true, false), nil),
				replyResult(makePayload(next(), "Inv", true, true, true, intPtr(28), false, intPtr(8036), true, 1, true, true), nil),
				replyResult(makePayload(next(), "Score", true, true, true, intPtr(25), true, intPtr(8036), true, 1, true, false), nil),
				// Eat + verify
				replyResult(makePayload(next(), sampleEatBreadOutput, true, true, true, intPtr(25), false, intPtr(8036), false, 1, true, false), nil),
				replyResult(makePayload(next(), "Inv", true, true, true, intPtr(25), false, intPtr(8036), false, 0, true, true), nil),
				replyResult(makePayload(next(), sampleEquipmentOutput, true, true, true, intPtr(25), false, intPtr(8036), false, 0, true, false), nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1
		sess.SetBeforeBuy(func() error { return nil })

		res, err := sess.Errand(context.Background(), []string{"s", "w", "u", "d"})
		if err != nil {
			t.Fatalf("expected 4-step errand to succeed, got err=%v res=%+v", err, res)
		}
		if res.Status != StatusSucceeded || !res.Movement.Completed || len(res.Movement.Steps) != 4 {
			t.Fatalf("unexpected 4-step result: %+v", res)
		}
		if !reflect.DeepEqual(res.Movement.Route, []string{"south", "west", "up", "down"}) {
			t.Fatalf("unexpected canonical route: %v", res.Movement.Route)
		}
	})
}

func TestErrandMovementVerificationRefusalAndStaleGMCP(t *testing.T) {
	t.Run("baseline look unknown room blocks before moving", func(t *testing.T) {
		caller := &stubCaller{
			handlers: []toolHandler{
				replyResult(makePayload(2, "Darkness", true, true, true, intPtr(28), true, nil, false, 0, true, true), nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1
		res, err := sess.Errand(context.Background(), []string{"north"})
		if err != nil || res.Status != StatusBlocked || res.Reason != ReasonIncompleteGMCPState {
			t.Fatalf("unexpected result: res=%+v err=%v", res, err)
		}
		if !reflect.DeepEqual(res.Movement.Commands, []string{"look"}) || len(res.Movement.Steps) != 0 {
			t.Fatalf("unexpected commands/steps: %+v", res.Movement)
		}
	})

	t.Run("baseline look stale room blocks before moving", func(t *testing.T) {
		caller := &stubCaller{
			handlers: []toolHandler{
				replyResult(makePayload(2, "Square", true, true, true, intPtr(28), true, intPtr(8000), false, 0, true, true), nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1
		res, err := sess.Errand(context.Background(), []string{"north"})
		if err != nil || res.Status != StatusBlocked || res.Reason != ReasonStaleGMCPState {
			t.Fatalf("unexpected result: res=%+v err=%v", res, err)
		}
	})

	t.Run("baseline equipment unparseable blocks before moving", func(t *testing.T) {
		caller := &stubCaller{
			handlers: []toolHandler{
				replyResult(makePayload(2, "Square", true, true, true, intPtr(28), true, intPtr(8000), true, 0, true, true), nil),
				replyResult(makePayload(3, "Huh?!\n", true, true, true, intPtr(28), false, intPtr(8000), false, 0, true, false), nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1
		res, err := sess.Errand(context.Background(), []string{"north"})
		if err != nil || res.Status != StatusBlocked || res.Reason != ReasonEquipmentUnverified {
			t.Fatalf("unexpected result: res=%+v err=%v", res, err)
		}
		if len(res.Movement.Steps) != 0 {
			t.Fatalf("must not move when baseline equipment is unverified: %+v", res.Movement)
		}
	})

	t.Run("refusal text with stale GMCP stops on step 2 without continuing", func(t *testing.T) {
		caller := &stubCaller{
			handlers: []toolHandler{
				replyResult(makePayload(2, "Square", true, true, true, intPtr(28), true, intPtr(8000), true, 0, true, true), nil),
				replyResult(makePayload(3, sampleEquipmentOutput, true, true, true, intPtr(28), false, intPtr(8000), false, 0, true, false), nil),
				// step 1 succeeds
				replyResult(makePayload(4, "Lane", true, true, true, intPtr(28), true, intPtr(8001), true, 0, true, true), nil),
				// step 2 refused (CircleMUD does not send Room.Info -> room fresh=false)
				replyResult(makePayload(5, "Alas, you cannot go that way.\r\n", true, true, true, intPtr(28), false, intPtr(8001), false, 0, true, false), nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1
		res, err := sess.Errand(context.Background(), []string{"north", "east", "south"})
		if err != nil {
			t.Fatalf("expected clean block, got err=%v", err)
		}
		if res.Status != StatusBlocked || res.Reason != ReasonMoveRefused || res.Movement.Completed || res.Shop != nil {
			t.Fatalf("unexpected result: %+v", res)
		}
		if len(res.Movement.Steps) != 2 || !res.Movement.Steps[0].Moved || res.Movement.Steps[1].Moved {
			t.Fatalf("unexpected steps: %+v", res.Movement.Steps)
		}
		if res.Movement.EndRoom != 8001 {
			t.Fatalf("expected end_room=8001, got %d", res.Movement.EndRoom)
		}
		if !reflect.DeepEqual(res.Movement.Commands, []string{"look", "north", "east"}) {
			t.Fatalf("must stop immediately after refused step, commands=%v", res.Movement.Commands)
		}
	})

	t.Run("closed door refusal with unchanged fresh room stops immediately", func(t *testing.T) {
		caller := &stubCaller{
			handlers: []toolHandler{
				replyResult(makePayload(2, "Square", true, true, true, intPtr(28), true, intPtr(8000), true, 0, true, true), nil),
				replyResult(makePayload(3, sampleEquipmentOutput, true, true, true, intPtr(28), false, intPtr(8000), false, 0, true, false), nil),
				replyResult(makePayload(4, "The oak door seems to be closed.\n", true, true, true, intPtr(28), true, intPtr(8000), true, 0, true, true), nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1
		res, err := sess.Errand(context.Background(), []string{"north", "east"})
		if err != nil || res.Status != StatusBlocked || res.Reason != ReasonMoveRefused || res.Shop != nil {
			t.Fatalf("unexpected result: res=%+v err=%v", res, err)
		}
		if len(res.Movement.Steps) != 1 || res.Movement.Steps[0].Moved || res.Movement.Steps[0].RoomAfter != 8000 {
			t.Fatalf("unexpected step: %+v", res.Movement.Steps)
		}
	})

	t.Run("stale GMCP room without refusal text stops with stale_gmcp_state", func(t *testing.T) {
		caller := &stubCaller{
			handlers: []toolHandler{
				replyResult(makePayload(2, "Square", true, true, true, intPtr(28), true, intPtr(8000), true, 0, true, true), nil),
				replyResult(makePayload(3, sampleEquipmentOutput, true, true, true, intPtr(28), false, intPtr(8000), false, 0, true, false), nil),
				replyResult(makePayload(4, "The Village Bakery", true, true, true, intPtr(28), true, intPtr(8036), false, 0, true, true), nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1
		res, err := sess.Errand(context.Background(), []string{"north"})
		if err != nil || res.Status != StatusBlocked || res.Reason != ReasonStaleGMCPState || res.Shop != nil {
			t.Fatalf("unexpected result: res=%+v err=%v", res, err)
		}
	})

	t.Run("non-advancing room seq even with fresh=true stops with stale_gmcp_state", func(t *testing.T) {
		staleRoomSeq := makePayload(4, "The Village Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true)
		state := staleRoomSeq.StructuredContent.(map[string]any)["state"].(map[string]any)
		state["room"].(map[string]any)["seq"] = json.Number("2") // same seq as baseline look

		caller := &stubCaller{
			handlers: []toolHandler{
				replyResult(makePayload(2, "Square", true, true, true, intPtr(28), true, intPtr(8000), true, 0, true, true), nil),
				replyResult(makePayload(3, sampleEquipmentOutput, true, true, true, intPtr(28), false, intPtr(8000), false, 0, true, false), nil),
				replyResult(staleRoomSeq, nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1
		res, err := sess.Errand(context.Background(), []string{"north"})
		if err != nil || res.Status != StatusBlocked || res.Reason != ReasonStaleGMCPState || res.Shop != nil {
			t.Fatalf("unexpected result: res=%+v err=%v", res, err)
		}
	})

	t.Run("fresh GMCP unchanged room without refusal text stops with movement_room_unchanged", func(t *testing.T) {
		caller := &stubCaller{
			handlers: []toolHandler{
				replyResult(makePayload(2, "Square", true, true, true, intPtr(28), true, intPtr(8000), true, 0, true, true), nil),
				replyResult(makePayload(3, sampleEquipmentOutput, true, true, true, intPtr(28), false, intPtr(8000), false, 0, true, false), nil),
				replyResult(makePayload(4, "Nothing happens.\n", true, true, true, intPtr(28), true, intPtr(8000), true, 0, true, true), nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1
		res, err := sess.Errand(context.Background(), []string{"north"})
		if err != nil || res.Status != StatusBlocked || res.Reason != ReasonRoomUnchanged || res.Shop != nil {
			t.Fatalf("unexpected result: res=%+v err=%v", res, err)
		}
	})

	t.Run("room drift before Shop initial look blocks before list or model", func(t *testing.T) {
		modelCalls := startFakeModelServer(t, "m-drift", func(string) (int, string, string) {
			return http.StatusOK, "buy_bread", "stop"
		})
		caller := &stubCaller{
			handlers: []toolHandler{
				replyResult(makePayload(2, "Square", true, true, true, intPtr(28), true, intPtr(8000), true, 0, true, true), nil),
				replyResult(makePayload(3, sampleEquipmentOutput, true, true, true, intPtr(28), false, intPtr(8000), false, 0, true, false), nil),
				replyResult(makePayload(4, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				// Shop initial look sees room 9999 instead of 8036
				replyResult(makePayload(5, "Teleporter", true, true, true, intPtr(28), true, intPtr(9999), true, 0, true, true), nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1
		res, err := sess.Errand(context.Background(), []string{"north"})
		if err != nil || res.Status != StatusBlocked || res.Reason != ReasonRoomChanged || res.Shop == nil || res.Shop.Reason != ReasonRoomChanged {
			t.Fatalf("unexpected result: res=%+v err=%v", res, err)
		}
		if modelCalls.Load() != 0 || res.Eat.Attempted {
			t.Fatalf("must not invoke model or eat after room drift: model=%d eat=%+v", modelCalls.Load(), res.Eat)
		}
	})
}

func TestErrandShopReuseGuardBeforeBuyAndNoEatWithoutConfirmedReceipt(t *testing.T) {
	t.Run("nil beforeBuy hook blocks buy and skips eat", func(t *testing.T) {
		startFakeModelServer(t, "m-hook", func(string) (int, string, string) {
			return http.StatusOK, "buy_bread", "stop"
		})
		caller := &stubCaller{
			handlers: []toolHandler{
				replyResult(makePayload(2, "Square", true, true, true, intPtr(28), true, intPtr(8000), true, 0, true, true), nil),
				replyResult(makePayload(3, sampleEquipmentOutput, true, true, true, intPtr(28), false, intPtr(8000), false, 0, true, false), nil),
				replyResult(makePayload(4, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				replyResult(makePayload(5, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				replyResult(makePayload(6, sampleShopList, true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				replyResult(makePayload(7, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1

		res, err := sess.Errand(context.Background(), []string{"north"})
		if err == nil || res.Status != StatusBlocked || res.Reason != ReasonBeforeBuyRequired {
			t.Fatalf("expected before_buy_hook_missing, got res=%+v err=%v", res, err)
		}
		var he *harness.Error
		if !errors.As(err, &he) || he.Code != harness.CodeDenied {
			t.Fatalf("expected denied error, got %v", err)
		}
		if res.Shop == nil || res.Shop.BuySent || res.Eat.Attempted {
			t.Fatalf("must not buy or eat when beforeBuy is missing: %+v", res)
		}
	})

	t.Run("failing beforeBuy hook blocks buy, sanitizes error, and skips eat", func(t *testing.T) {
		startFakeModelServer(t, "m-hook-fail", func(string) (int, string, string) {
			return http.StatusOK, "buy_bread", "stop"
		})
		caller := &stubCaller{
			handlers: []toolHandler{
				replyResult(makePayload(2, "Square", true, true, true, intPtr(28), true, intPtr(8000), true, 0, true, true), nil),
				replyResult(makePayload(3, sampleEquipmentOutput, true, true, true, intPtr(28), false, intPtr(8000), false, 0, true, false), nil),
				replyResult(makePayload(4, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				replyResult(makePayload(5, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				replyResult(makePayload(6, sampleShopList, true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				replyResult(makePayload(7, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1
		sess.SetBeforeBuy(func() error { return errors.New("journal fsync failed at /secret/run.jsonl") })

		res, err := sess.Errand(context.Background(), []string{"north"})
		if err == nil || res.Status != StatusBlocked || res.Reason != ReasonBeforeBuyFailed {
			t.Fatalf("expected before_buy_hook_failed, got res=%+v err=%v", res, err)
		}
		if strings.Contains(err.Error(), "/secret/run.jsonl") {
			t.Fatalf("error leaked internal journal path: %q", err.Error())
		}
		if res.Shop == nil || res.Shop.BuySent || res.Eat.Attempted {
			t.Fatalf("must not buy or eat when beforeBuy fails: %+v", res)
		}
	})

	t.Run("insufficient gold blocked by guard does not buy or eat", func(t *testing.T) {
		startFakeModelServer(t, "m-gold", func(string) (int, string, string) {
			return http.StatusOK, "buy_bread", "stop"
		})
		caller := &stubCaller{
			handlers: []toolHandler{
				replyResult(makePayload(2, "Square", true, true, true, intPtr(1), true, intPtr(8000), true, 0, true, true), nil),
				replyResult(makePayload(3, sampleEquipmentOutput, true, true, true, intPtr(1), false, intPtr(8000), false, 0, true, false), nil),
				replyResult(makePayload(4, "Bakery", true, true, true, intPtr(1), true, intPtr(8036), true, 0, true, true), nil),
				replyResult(makePayload(5, "Bakery", true, true, true, intPtr(1), true, intPtr(8036), true, 0, true, true), nil),
				replyResult(makePayload(6, sampleShopList, true, true, true, intPtr(1), true, intPtr(8036), true, 0, true, true), nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1
		sess.SetBeforeBuy(func() error { t.Error("beforeBuy must not run when guard blocks"); return nil })

		res, err := sess.Errand(context.Background(), []string{"north"})
		if err != nil || res.Status != StatusBlocked || res.Reason != ReasonInsufficientGold {
			t.Fatalf("expected insufficient_gold block, got res=%+v err=%v", res, err)
		}
		if res.Shop == nil || res.Shop.BuySent || res.Eat.Attempted {
			t.Fatalf("must not buy or eat: %+v", res)
		}
	})

	t.Run("existing bread blocks in Shop and never eats unpurchased bread", func(t *testing.T) {
		modelCalls := startFakeModelServer(t, "m-dup-bread", func(string) (int, string, string) {
			return http.StatusOK, "buy_bread", "stop"
		})
		caller := &stubCaller{
			handlers: []toolHandler{
				replyResult(makePayload(2, "Square", true, true, true, intPtr(28), true, intPtr(8000), true, 1, true, true), nil),
				replyResult(makePayload(3, sampleEquipmentOutput, true, true, true, intPtr(28), false, intPtr(8000), false, 1, true, false), nil),
				replyResult(makePayload(4, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 1, true, true), nil),
				replyResult(makePayload(5, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 1, true, true), nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1
		sess.SetBeforeBuy(func() error { return nil })

		res, err := sess.Errand(context.Background(), []string{"north"})
		if err != nil || res.Status != StatusBlocked || res.Reason != ReasonDuplicateBuyPrevented {
			t.Fatalf("expected duplicate_buy_prevented, got res=%+v err=%v", res, err)
		}
		if modelCalls.Load() != 0 || res.Eat.Attempted || len(res.Eat.Commands) != 0 {
			t.Fatalf("must not call model or eat pre-existing bread: model=%d eat=%+v", modelCalls.Load(), res.Eat)
		}
	})

	t.Run("unconfirmed buy receipt returns unknown and never eats or retries", func(t *testing.T) {
		startFakeModelServer(t, "m-unconfirmed", func(string) (int, string, string) {
			return http.StatusOK, "buy_bread", "stop"
		})
		caller := &stubCaller{
			handlers: []toolHandler{
				replyResult(makePayload(2, "Square", true, true, true, intPtr(28), true, intPtr(8000), true, 0, true, true), nil),
				replyResult(makePayload(3, sampleEquipmentOutput, true, true, true, intPtr(28), false, intPtr(8000), false, 0, true, false), nil),
				replyResult(makePayload(4, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				replyResult(makePayload(5, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				replyResult(makePayload(6, sampleShopList, true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				replyResult(makePayload(7, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				// Buy returns receipt text, inventory +1, but gold did not decrease by 3 -> receipt_unconfirmed
				replyResult(makePayload(8, "You now have a loaf of bread.\n", true, true, true, intPtr(28), false, intPtr(8036), true, 0, true, false), nil),
				replyResult(makePayload(9, "Inv", true, true, true, intPtr(28), false, intPtr(8036), true, 1, true, true), nil),
				replyResult(makePayload(10, "Gold: 27\n", true, true, true, intPtr(27), true, intPtr(8036), true, 1, true, true), nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1
		sess.SetBeforeBuy(func() error { return nil })

		res, err := sess.Errand(context.Background(), []string{"north"})
		if err == nil || res.Status != StatusUnknown || res.Reason != ReasonReceiptUnconfirmed {
			t.Fatalf("expected unknown/receipt_unconfirmed, got res=%+v err=%v", res, err)
		}
		if res.Shop == nil || !res.Shop.BuySent || res.Eat.Attempted || len(res.Eat.Commands) != 0 {
			t.Fatalf("must not eat on unconfirmed buy receipt: %+v", res)
		}
	})
}

func TestErrandEatVerificationAndNeverRetries(t *testing.T) {
	cases := []struct {
		name              string
		postShop          func(seqStart uint64) []toolHandler
		wantReason        string
		wantReceiptConf   bool
		wantEatVerified   bool
		wantEatCmds       []string
		wantBreadAfterSet bool
		wantBreadAfter    int
	}{
		{
			name: "eat timeout returns unknown without retry",
			postShop: func(seq uint64) []toolHandler {
				return []toolHandler{
					replyResult(nil, context.DeadlineExceeded),
				}
			},
			wantReason:  ReasonEatOutcomeUnknown,
			wantEatCmds: []string{"eat bread"},
		},
		{
			name: "missing eat receipt text (too full) returns unknown without retry",
			postShop: func(seq uint64) []toolHandler {
				return []toolHandler{
					replyResult(makePayload(seq+1, "You are too full to eat more!\r\n", true, true, true, intPtr(25), false, intPtr(8036), false, 1, true, false), nil),
				}
			},
			wantReason:  ReasonMissingEatReceipt,
			wantEatCmds: []string{"eat bread"},
		},
		{
			name: "spoofed say line rejected as missing eat receipt",
			postShop: func(seq uint64) []toolHandler {
				return []toolHandler{
					replyResult(makePayload(seq+1, "Bob says, 'You eat a loaf of bread.'\r\n", true, true, true, intPtr(25), false, intPtr(8036), false, 1, true, false), nil),
				}
			},
			wantReason:  ReasonMissingEatReceipt,
			wantEatCmds: []string{"eat bread"},
		},
		{
			name: "post-eat inventory timeout returns unknown without retry",
			postShop: func(seq uint64) []toolHandler {
				return []toolHandler{
					replyResult(makePayload(seq+1, sampleEatBreadOutput, true, true, true, intPtr(25), false, intPtr(8036), false, 1, true, false), nil),
					replyResult(nil, context.DeadlineExceeded),
				}
			},
			wantReason:      ReasonEatOutcomeUnknown,
			wantReceiptConf: true,
			wantEatCmds:     []string{"eat bread", "inventory"},
		},
		{
			name: "post-eat stale inventory returns eat_unconfirmed without retry",
			postShop: func(seq uint64) []toolHandler {
				return []toolHandler{
					replyResult(makePayload(seq+1, sampleEatBreadOutput, true, true, true, intPtr(25), false, intPtr(8036), false, 1, true, false), nil),
					replyResult(makePayload(seq+2, "Inv", true, true, true, intPtr(25), false, intPtr(8036), false, 0, true, false), nil),
				}
			},
			wantReason:      ReasonEatUnconfirmed,
			wantReceiptConf: true,
			wantEatCmds:     []string{"eat bread", "inventory"},
		},
		{
			name: "post-eat inventory did not decrement returns eat_unconfirmed without retry",
			postShop: func(seq uint64) []toolHandler {
				return []toolHandler{
					replyResult(makePayload(seq+1, sampleEatBreadOutput, true, true, true, intPtr(25), false, intPtr(8036), false, 1, true, false), nil),
					replyResult(makePayload(seq+2, "Inv", true, true, true, intPtr(25), false, intPtr(8036), false, 1, true, true), nil),
				}
			},
			wantReason:        ReasonEatUnconfirmed,
			wantReceiptConf:   true,
			wantEatCmds:       []string{"eat bread", "inventory"},
			wantBreadAfterSet: true,
			wantBreadAfter:    1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			startFakeModelServer(t, "m-eat", func(string) (int, string, string) {
				return http.StatusOK, "buy_bread", "stop"
			})
			preHandlers, seq := buildSuccessfulErrandPreEatHandlers(1)
			caller := &stubCaller{handlers: append(preHandlers, tc.postShop(seq)...)}
			sess := newSession(caller)
			sess.lastSeq = 1
			sess.SetBeforeBuy(func() error { return nil })

			res, err := sess.Errand(context.Background(), []string{"north"})
			if err == nil || res.Status != StatusUnknown || res.Reason != tc.wantReason {
				t.Fatalf("expected unknown/%s, got res=%+v err=%v", tc.wantReason, res, err)
			}
			if !res.Eat.Attempted || res.Eat.ReceiptConfirmed != tc.wantReceiptConf || res.Eat.Verified != tc.wantEatVerified {
				t.Fatalf("unexpected eat flags: %+v", res.Eat)
			}
			if !reflect.DeepEqual(res.Eat.Commands, tc.wantEatCmds) {
				t.Fatalf("unexpected eat commands: got %v want %v", res.Eat.Commands, tc.wantEatCmds)
			}
			if tc.wantBreadAfterSet && (!res.Eat.BreadAfterKnown || res.Eat.BreadAfter != tc.wantBreadAfter) {
				t.Fatalf("unexpected bread_after: %+v", res.Eat)
			}
			// Verify eat bread was sent exactly once (never retried).
			eatCount := 0
			for _, c := range caller.calls {
				if c.Name == "send_command" && c.Args["command"] == "eat bread" {
					eatCount++
				}
			}
			if eatCount != 1 {
				t.Fatalf("expected eat bread sent exactly once, got %d", eatCount)
			}
		})
	}
}

func TestErrandEquipmentPreservation(t *testing.T) {
	t.Run("unequipped character (Nothing.) succeeds with preserved=true", func(t *testing.T) {
		startFakeModelServer(t, "m-eq-empty", func(string) (int, string, string) {
			return http.StatusOK, "buy_bread", "stop"
		})
		preHandlers, seq := buildSuccessfulErrandPreEatHandlers(1)
		// Replace baseline equipment reply with empty equipment.
		preHandlers[1] = replyResult(makePayload(3, sampleEmptyEquipmentOutput, true, true, true, intPtr(28), false, intPtr(8000), false, 0, true, false), nil)
		post := []toolHandler{
			replyResult(makePayload(seq+1, sampleEatBreadOutput, true, true, true, intPtr(25), false, intPtr(8036), false, 1, true, false), nil),
			replyResult(makePayload(seq+2, "Inv", true, true, true, intPtr(25), false, intPtr(8036), false, 0, true, true), nil),
			replyResult(makePayload(seq+3, sampleEmptyEquipmentOutput, true, true, true, intPtr(25), false, intPtr(8036), false, 0, true, false), nil),
		}
		caller := &stubCaller{handlers: append(preHandlers, post...)}
		sess := newSession(caller)
		sess.lastSeq = 1
		sess.SetBeforeBuy(func() error { return nil })

		res, err := sess.Errand(context.Background(), []string{"north"})
		if err != nil || res.Status != StatusSucceeded {
			t.Fatalf("expected success for unequipped character, got res=%+v err=%v", res, err)
		}
		if !res.Equipment.Preserved || res.Equipment.BeforeCount != 0 || res.Equipment.AfterCount != 0 || res.Equipment.BeforeDigest == "" || res.Equipment.BeforeDigest != res.Equipment.AfterDigest {
			t.Fatalf("unexpected equipment evidence: %+v", res.Equipment)
		}
	})

	t.Run("equipment changed during errand returns unknown/equipment_changed", func(t *testing.T) {
		startFakeModelServer(t, "m-eq-diff", func(string) (int, string, string) {
			return http.StatusOK, "buy_bread", "stop"
		})
		preHandlers, seq := buildSuccessfulErrandPreEatHandlers(1)
		post := []toolHandler{
			replyResult(makePayload(seq+1, sampleEatBreadOutput, true, true, true, intPtr(25), false, intPtr(8036), false, 1, true, false), nil),
			replyResult(makePayload(seq+2, "Inv", true, true, true, intPtr(25), false, intPtr(8036), false, 0, true, true), nil),
			// Sword missing after errand
			replyResult(makePayload(seq+3, "You are using:\n<worn on body>       a leather vest\n", true, true, true, intPtr(25), false, intPtr(8036), false, 0, true, false), nil),
		}
		caller := &stubCaller{handlers: append(preHandlers, post...)}
		sess := newSession(caller)
		sess.lastSeq = 1
		sess.SetBeforeBuy(func() error { return nil })

		res, err := sess.Errand(context.Background(), []string{"north"})
		if err == nil || res.Status != StatusUnknown || res.Reason != ReasonEquipmentChanged {
			t.Fatalf("expected unknown/equipment_changed, got res=%+v err=%v", res, err)
		}
		if !res.Eat.Verified || res.Equipment.Preserved || res.Equipment.BeforeCount != 2 || res.Equipment.AfterCount != 1 || res.Equipment.BeforeDigest == res.Equipment.AfterDigest {
			t.Fatalf("unexpected equipment evidence: %+v", res.Equipment)
		}
	})

	t.Run("post-eat equipment unparseable returns unknown/equipment_unverified", func(t *testing.T) {
		startFakeModelServer(t, "m-eq-bad", func(string) (int, string, string) {
			return http.StatusOK, "buy_bread", "stop"
		})
		preHandlers, seq := buildSuccessfulErrandPreEatHandlers(1)
		post := []toolHandler{
			replyResult(makePayload(seq+1, sampleEatBreadOutput, true, true, true, intPtr(25), false, intPtr(8036), false, 1, true, false), nil),
			replyResult(makePayload(seq+2, "Inv", true, true, true, intPtr(25), false, intPtr(8036), false, 0, true, true), nil),
			replyResult(makePayload(seq+3, "garbled output\n", true, true, true, intPtr(25), false, intPtr(8036), false, 0, true, false), nil),
		}
		caller := &stubCaller{handlers: append(preHandlers, post...)}
		sess := newSession(caller)
		sess.lastSeq = 1
		sess.SetBeforeBuy(func() error { return nil })

		res, err := sess.Errand(context.Background(), []string{"north"})
		if err == nil || res.Status != StatusUnknown || res.Reason != ReasonEquipmentUnverified {
			t.Fatalf("expected unknown/equipment_unverified, got res=%+v err=%v", res, err)
		}
		if res.Equipment.Preserved || res.Equipment.AfterKnown {
			t.Fatalf("unexpected equipment evidence: %+v", res.Equipment)
		}
	})
}

func TestErrandReplayPreventionAndSessionBoundaries(t *testing.T) {
	t.Run("nil and closed sessions rejected", func(t *testing.T) {
		var nilSess *Session
		res, err := nilSess.Errand(context.Background(), []string{"north"})
		if err == nil || res.Status != StatusBlocked || res.Reason != ReasonSessionClosed {
			t.Fatalf("expected session_closed for nil session, got res=%+v err=%v", res, err)
		}

		caller := &stubCaller{
			handlers: []toolHandler{
				replyResult(&mcp.CallToolResult{StructuredContent: map[string]any{"ok": true}}, nil),
			},
		}
		sess := newSession(caller)
		_ = sess.Close()
		res, err = sess.Errand(context.Background(), []string{"north"})
		if err == nil || res.Status != StatusBlocked || res.Reason != ReasonSessionClosed {
			t.Fatalf("expected session_closed for closed session, got res=%+v err=%v", res, err)
		}
	})

	t.Run("concurrent and sequential Errand and Shop replay prevented", func(t *testing.T) {
		gate := make(chan struct{})
		release := make(chan struct{})
		caller := &stubCaller{
			handlers: []toolHandler{
				func(context.Context, string, map[string]any) (*mcp.CallToolResult, error) {
					close(gate)
					<-release
					return makePayload(2, "Square", true, true, true, intPtr(28), true, nil, false, 0, true, true), nil
				},
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1

		var firstRes ErrandResult
		var firstErr error
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			firstRes, firstErr = sess.Errand(context.Background(), []string{"north"})
		}()

		<-gate
		// Concurrent Errand rejected
		dupErrandRes, dupErrandErr := sess.Errand(context.Background(), []string{"north"})
		var he *harness.Error
		if !errors.As(dupErrandErr, &he) || he.Code != harness.CodeConflict || dupErrandRes.Reason != ReasonDuplicateErrand || len(dupErrandRes.Movement.Commands) != 0 {
			t.Fatalf("expected concurrent duplicate errand rejection, got res=%+v err=%v", dupErrandRes, dupErrandErr)
		}
		// Concurrent Shop rejected
		dupShopRes, dupShopErr := sess.Shop(context.Background())
		if !errors.As(dupShopErr, &he) || he.Code != harness.CodeConflict || dupShopRes.Reason != ReasonDuplicateShop || len(dupShopRes.Commands) != 0 {
			t.Fatalf("expected concurrent Shop rejection during Errand, got res=%+v err=%v", dupShopRes, dupShopErr)
		}

		close(release)
		wg.Wait()
		if firstErr != nil || firstRes.Reason != ReasonIncompleteGMCPState {
			t.Fatalf("unexpected first errand result: %+v err=%v", firstRes, firstErr)
		}

		// Sequential Errand after Errand rejected
		seqErrandRes, seqErrandErr := sess.Errand(context.Background(), []string{"north"})
		if !errors.As(seqErrandErr, &he) || he.Code != harness.CodeConflict || seqErrandRes.Reason != ReasonDuplicateErrand {
			t.Fatalf("expected sequential duplicate errand rejection, got res=%+v err=%v", seqErrandRes, seqErrandErr)
		}
		// Sequential Shop after Errand rejected
		seqShopRes, seqShopErr := sess.Shop(context.Background())
		if !errors.As(seqShopErr, &he) || he.Code != harness.CodeConflict || seqShopRes.Reason != ReasonDuplicateShop {
			t.Fatalf("expected sequential Shop rejection after Errand, got res=%+v err=%v", seqShopRes, seqShopErr)
		}
	})

	t.Run("Errand after Shop rejected", func(t *testing.T) {
		caller := &stubCaller{
			handlers: []toolHandler{
				replyResult(makePayload(2, "Bakery", true, true, true, nil, false, intPtr(8036), true, 0, true, true), nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1
		shopRes, shopErr := sess.Shop(context.Background())
		if shopErr != nil || shopRes.Reason != ReasonUnknownGold {
			t.Fatalf("unexpected Shop result: %+v err=%v", shopRes, shopErr)
		}

		errandRes, errandErr := sess.Errand(context.Background(), []string{"north"})
		var he *harness.Error
		if !errors.As(errandErr, &he) || he.Code != harness.CodeConflict || errandRes.Reason != ReasonDuplicateErrand || len(errandRes.Movement.Commands) != 0 {
			t.Fatalf("expected Errand rejection after Shop, got res=%+v err=%v", errandRes, errandErr)
		}
	})

	t.Run("cancelled context before eat stops cleanly without sending eat bread", func(t *testing.T) {
		startFakeModelServer(t, "m-cancel", func(string) (int, string, string) {
			return http.StatusOK, "buy_bread", "stop"
		})
		ctx, cancel := context.WithCancel(context.Background())
		preHandlers, _ := buildSuccessfulErrandPreEatHandlers(1)
		origScore := preHandlers[len(preHandlers)-1]
		preHandlers[len(preHandlers)-1] = func(c context.Context, name string, args map[string]any) (*mcp.CallToolResult, error) {
			res, err := origScore(c, name, args)
			cancel()
			return res, err
		}
		caller := &stubCaller{handlers: preHandlers}
		sess := newSession(caller)
		sess.lastSeq = 1
		sess.SetBeforeBuy(func() error { return nil })

		res, err := sess.Errand(ctx, []string{"north"})
		if err == nil || res.Status != StatusBlocked || res.Reason != ReasonContextCancelled {
			t.Fatalf("expected blocked/context_cancelled, got res=%+v err=%v", res, err)
		}
		if res.Shop == nil || res.Shop.Status != StatusSucceeded || res.Eat.Attempted {
			t.Fatalf("expected confirmed shop and unattempted eat: %+v", res)
		}
	})
}
