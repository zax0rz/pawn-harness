package darkpawns

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zax0rz/pawn-harness/internal/harness"
)

const sampleShopList = ` ##   Available   Item                                               Cost
-------------------------------------------------------------------------
  1)  Unlimited   A skin of water                                       5
  2)  Unlimited   A loaf of bread                                       3
  3)  4           A sweet roll                                          4
`

type recordedCall struct {
	Name string
	Args map[string]any
}

type stubCaller struct {
	mu       sync.Mutex
	calls    []recordedCall
	handlers []func(ctx context.Context, name string, args map[string]any) (*mcp.CallToolResult, error)
	closed   bool
	closeErr error
}

func (c *stubCaller) CallTool(ctx context.Context, name string, args map[string]any) (*mcp.CallToolResult, error) {
	c.mu.Lock()
	c.calls = append(c.calls, recordedCall{Name: name, Args: cloneMap(args)})
	if len(c.handlers) == 0 {
		c.mu.Unlock()
		return nil, fmt.Errorf("unexpected tool call: %s", name)
	}
	h := c.handlers[0]
	c.handlers = c.handlers[1:]
	c.mu.Unlock()
	return h(ctx, name, args)
}

func (c *stubCaller) Close() error {
	c.mu.Lock()
	c.closed = true
	err := c.closeErr
	c.mu.Unlock()
	return err
}

func cloneMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func makePayload(seq uint64, text string, prompt, connected, gmcp bool, gold *int, goldFresh bool, room *int, roomFresh bool, breadCount int, invKnown, invFresh bool) *mcp.CallToolResult {
	statusSlot := map[string]any{
		"known": false,
		"fresh": goldFresh,
		"seq":   json.Number(strconv.FormatUint(seq, 10)),
	}
	if gold != nil {
		statusSlot["known"] = true
		statusSlot["value"] = map[string]any{
			"gold": json.Number(strconv.Itoa(*gold)),
			"name": "Tester",
		}
	}

	roomSlot := map[string]any{
		"known": false,
		"fresh": roomFresh,
		"seq":   json.Number(strconv.FormatUint(seq, 10)),
	}
	if room != nil {
		roomSlot["known"] = true
		roomSlot["value"] = map[string]any{
			"num":  json.Number(strconv.Itoa(*room)),
			"name": "The Village Bakery",
		}
	}

	invSlot := map[string]any{
		"known": invKnown,
		"fresh": invFresh,
		"seq":   json.Number(strconv.FormatUint(seq, 10)),
	}
	if invKnown {
		items := make([]any, 0, breadCount+1)
		items = append(items, map[string]any{"name": "a leather pouch", "vnum": json.Number("1001")})
		for i := 0; i < breadCount; i++ {
			items = append(items, map[string]any{"name": "a loaf of bread", "vnum": json.Number("8010")})
		}
		invSlot["value"] = items
	}

	return &mcp.CallToolResult{
		StructuredContent: map[string]any{
			"session_id":      SessionID,
			"seq":             json.Number(strconv.FormatUint(seq, 10)),
			"text":            text,
			"prompt_received": prompt,
			"state": map[string]any{
				"connected":    connected,
				"gmcp_enabled": gmcp,
				"status":       statusSlot,
				"room":         roomSlot,
				"inventory":    invSlot,
			},
		},
	}
}

func intPtr(v int) *int { return &v }

func replyResult(res *mcp.CallToolResult, err error) func(context.Context, string, map[string]any) (*mcp.CallToolResult, error) {
	return func(context.Context, string, map[string]any) (*mcp.CallToolResult, error) {
		return res, err
	}
}

func startFakeModelServer(t *testing.T, modelID string, handler func(reqBody string) (int, string, string)) *atomic.Int32 {
	t.Helper()
	var count atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		var buf strings.Builder
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		b, _ := json.Marshal(body)
		buf.Write(b)
		status, content, finish := handler(buf.String())
		if status != http.StatusOK {
			w.WriteHeader(status)
			_, _ = w.Write([]byte("provider error secret details"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": modelID,
			"choices": []map[string]any{
				{
					"finish_reason": finish,
					"message": map[string]any{
						"role":    "assistant",
						"content": content,
					},
				},
			},
		})
	}))
	t.Cleanup(ts.Close)
	t.Setenv(harness.EnvModelURL, ts.URL+"/v1/chat/completions")
	t.Setenv(harness.EnvModelID, modelID)
	return &count
}

func TestEnvValidationAndChildWhitelist(t *testing.T) {
	dir := t.TempDir()
	execPath := filepath.Join(dir, "dp-play-mcp")
	if err := os.WriteFile(execPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	nonExecPath := filepath.Join(dir, "not-exec")
	if err := os.WriteFile(nonExecPath, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	setValid := func() {
		t.Setenv(EnvMCPPath, execPath)
		t.Setenv(EnvCharName, "Scout")
		t.Setenv(EnvCharPass, "s3cr3t-pass!")
		t.Setenv(EnvHost, "127.0.0.1")
		t.Setenv(EnvPort, "4000")
	}

	setValid()
	cfg, err := loadEnvConfig()
	if err != nil {
		t.Fatalf("expected valid config, got %v", err)
	}
	env := buildChildEnv(cfg)
	wantEnv := []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"DP_CHAR_NAME=Scout",
		"DP_CHAR_PASS=s3cr3t-pass!",
		"DP_HOST=127.0.0.1",
		"DP_PORT=4000",
	}
	if !reflect.DeepEqual(env, wantEnv) {
		t.Fatalf("child env mismatch:\ngot:  %v\nwant: %v", env, wantEnv)
	}

	badCases := []struct {
		name   string
		key    string
		val    string
		secret string
	}{
		{"missing mcp", EnvMCPPath, "", ""},
		{"relative mcp", EnvMCPPath, "./bin/dp-play-mcp", "./bin/dp-play-mcp"},
		{"nonexistent mcp", EnvMCPPath, filepath.Join(dir, "missing"), "missing"},
		{"nonexec mcp", EnvMCPPath, nonExecPath, "not-exec"},
		{"dir mcp", EnvMCPPath, dir, dir},
		{"empty name", EnvCharName, "", ""},
		{"space name", EnvCharName, " Scout ", "Scout"},
		{"newline name", EnvCharName, "Scout\nAdmin", "Admin"},
		{"empty pass", EnvCharPass, "", ""},
		{"spaces pass", EnvCharPass, "   ", ""},
		{"newline pass", EnvCharPass, "secret\npass", "secret"},
		{"localhost host", EnvHost, "localhost", "localhost"},
		{"other loopback host", EnvHost, "127.0.0.2", "127.0.0.2"},
		{"public host", EnvHost, "darkpawns.com", "darkpawns.com"},
		{"padded host", EnvHost, " 127.0.0.1", ""},
		{"port zero", EnvPort, "0", ""},
		{"port too high", EnvPort, "65536", "65536"},
		{"port leading zero", EnvPort, "04000", "04000"},
		{"port alpha", EnvPort, "abc", "abc"},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			setValid()
			t.Setenv(tc.key, tc.val)
			_, err := Connect(context.Background())
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			var he *harness.Error
			if !errors.As(err, &he) || he.Code != harness.CodeInvalid {
				t.Fatalf("expected sanitized invalid error, got %T %v", err, err)
			}
			if tc.secret != "" && strings.Contains(err.Error(), tc.secret) {
				t.Fatalf("error leaked secret %q: %q", tc.secret, err.Error())
			}
			if strings.Contains(err.Error(), "s3cr3t-pass!") {
				t.Fatalf("error leaked password: %q", err.Error())
			}
		})
	}
}

func TestShopSuccessOverInMemoryMCPTransportAndJSONNumbers(t *testing.T) {
	canary := "SECRET_ROOM_PROSE_DO_NOT_LEAK_TO_MODEL"
	modelCalls := startFakeModelServer(t, "test-pawn-1", func(reqBody string) (int, string, string) {
		if strings.Contains(reqBody, canary) {
			t.Errorf("game text leaked into model prompt: %s", reqBody)
		}
		if !strings.Contains(reqBody, "28 gold") || !strings.Contains(reqBody, "Bread costs 3 gold") {
			t.Errorf("expected observed gold=28 and price=3 in model prompt, got: %s", reqBody)
		}
		return http.StatusOK, "buy_bread", "stop"
	})

	server := mcp.NewServer(&mcp.Implementation{Name: "fake-dp-play-mcp", Version: "1"}, nil)
	var mu sync.Mutex
	var wireCommands []string
	var disconnectedQuit bool

	objSchema := map[string]any{"type": "object"}

	server.AddTool(&mcp.Tool{Name: "connect", Description: "connect", InputSchema: objSchema}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args map[string]any
		_ = json.Unmarshal(req.Params.Arguments, &args)
		if args["session_id"] != "default" || len(args) != 1 {
			t.Errorf("unexpected connect args: %#v", args)
		}
		return makePayload(1, "Welcome "+canary, true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil
	})

	var seq uint64 = 1
	server.AddTool(&mcp.Tool{Name: "send_command", Description: "send", InputSchema: objSchema}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		mu.Lock()
		defer mu.Unlock()
		var args map[string]any
		_ = json.Unmarshal(req.Params.Arguments, &args)
		cmd, _ := args["command"].(string)
		if fmt.Sprint(args["after_seq"]) != strconv.FormatUint(seq, 10) {
			t.Errorf("cmd %q expected after_seq=%d, got %v", cmd, seq, args["after_seq"])
		}
		if fmt.Sprint(args["wait_ms"]) != "3000" {
			t.Errorf("cmd %q expected wait_ms=3000, got %v", cmd, args["wait_ms"])
		}
		wireCommands = append(wireCommands, cmd)
		seq++
		switch cmd {
		case "look":
			return makePayload(seq, "Bakery "+canary, true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil
		case "list":
			return makePayload(seq, sampleShopList+canary, true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil
		case "buy bread":
			return makePayload(seq, "The baker hands you a loaf.\nYou now have a loaf of bread.\n", true, true, true, intPtr(28), false, intPtr(8036), true, 0, true, false), nil
		case "inventory":
			// status intentionally stale on inventory probe; score refreshes status.
			return makePayload(seq, "You are carrying:\n  a loaf of bread\n", true, true, true, intPtr(28), false, intPtr(8036), true, 1, true, true), nil
		case "score":
			// inventory may be stale on score probe; status is fresh.
			return makePayload(seq, "Gold: 25\n", true, true, true, intPtr(25), true, intPtr(8036), true, 1, true, false), nil
		default:
			return nil, fmt.Errorf("unexpected command %q", cmd)
		}
	})

	server.AddTool(&mcp.Tool{Name: "disconnect", Description: "disconnect", InputSchema: objSchema}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		mu.Lock()
		defer mu.Unlock()
		var args map[string]any
		_ = json.Unmarshal(req.Params.Arguments, &args)
		if args["session_id"] == "default" && args["quit"] == true {
			disconnectedQuit = true
		}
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

	var beforeBuyCalls int
	sess.SetBeforeBuy(func() error {
		beforeBuyCalls++
		return nil
	})

	res, err := sess.Shop(context.Background())
	if err != nil {
		t.Fatalf("Shop failed: %v (res=%+v)", err, res)
	}
	if res.Status != StatusSucceeded || res.Reason != ReasonObjectiveCompleted {
		t.Fatalf("unexpected status/reason: %+v", res)
	}
	if !res.PriceKnown || res.Price != 3 ||
		!res.GoldBeforeKnown || res.GoldBefore != 28 ||
		!res.GoldAfterKnown || res.GoldAfter != 25 ||
		!res.BreadBeforeKnown || res.BreadBefore != 0 ||
		!res.BreadAfterKnown || res.BreadAfter != 1 ||
		!res.BuySent {
		t.Fatalf("unexpected receipt numbers: %+v", res)
	}
	if res.ModelID != "test-pawn-1" || res.ParsedKey != "buy_bread" || res.Raw != "buy_bread" || !strings.HasPrefix(res.PromptDigest, "sha256:") {
		t.Fatalf("unexpected model metadata: %+v", res)
	}
	if modelCalls.Load() != 1 || beforeBuyCalls != 1 {
		t.Fatalf("expected 1 model call and 1 beforeBuy call, got model=%d beforeBuy=%d", modelCalls.Load(), beforeBuyCalls)
	}
	wantCmds := []string{"look", "list", "look", "buy bread", "inventory", "score"}
	if !reflect.DeepEqual(res.Commands, wantCmds) || !reflect.DeepEqual(wireCommands, wantCmds) {
		t.Fatalf("commands mismatch: result=%v wire=%v want=%v", res.Commands, wireCommands, wantCmds)
	}

	// Verify JSON snake_case schema and absence of game text or credentials.
	rawJSON, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(rawJSON, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{
		"status", "reason", "price", "price_known",
		"gold_before", "gold_before_known", "gold_after", "gold_after_known",
		"bread_before", "bread_before_known", "bread_after", "bread_after_known",
		"model_id", "raw", "parsed_key", "prompt_digest", "commands",
	} {
		if _, ok := decoded[k]; !ok {
			t.Fatalf("missing expected json key %q in %s", k, string(rawJSON))
		}
	}
	if strings.Contains(string(rawJSON), canary) || strings.Contains(string(rawJSON), "topsecret") {
		t.Fatalf("result leaked game text or secret: %s", string(rawJSON))
	}

	if err := sess.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
	if !disconnectedQuit {
		t.Fatalf("expected disconnect tool with quit:true")
	}
	// Second Close is idempotent.
	if err := sess.Close(); err != nil {
		t.Fatalf("second Close failed: %v", err)
	}
}

func TestNoCredentialReplay(t *testing.T) {
	caller := &stubCaller{handlers: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
		replyResult(makePayload(1, "Password: ", false, true, false, nil, false, nil, false, 0, false, false), nil),
	}}
	_, err := connectWithCaller(context.Background(), caller)
	if err == nil || !caller.closed {
		t.Fatal("expected closed session")
	}
	for _, c := range caller.calls {
		if c.Name == "send_command" {
			t.Fatal("login must remain inside dp-play-mcp")
		}
	}
}

func TestShopUnknownAndStaleGMCP(t *testing.T) {
	t.Run("unknown gold blocks before model", func(t *testing.T) {
		modelCalls := startFakeModelServer(t, "m1", func(string) (int, string, string) {
			return http.StatusOK, "buy_bread", "stop"
		})
		caller := &stubCaller{
			handlers: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
				replyResult(makePayload(2, "Bakery", true, true, true, nil, false, intPtr(8036), true, 0, true, true), nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1
		res, err := sess.Shop(context.Background())
		if err != nil {
			t.Fatalf("expected clean block err=nil, got %v", err)
		}
		if res.Status != StatusBlocked || res.Reason != ReasonUnknownGold || res.GoldBeforeKnown || res.GoldBefore != 0 {
			t.Fatalf("unexpected result: %+v", res)
		}
		if modelCalls.Load() != 0 {
			t.Fatalf("model must not be called when gold is unknown")
		}
		if !reflect.DeepEqual(res.Commands, []string{"look"}) {
			t.Fatalf("unexpected commands: %v", res.Commands)
		}
	})

	t.Run("missing gold field inside known status does not lie about zero", func(t *testing.T) {
		raw := makePayload(2, "Bakery", true, true, true, intPtr(5), true, intPtr(8036), true, 0, true, true)
		state := raw.StructuredContent.(map[string]any)["state"].(map[string]any)
		delete(state["status"].(map[string]any)["value"].(map[string]any), "gold")

		caller := &stubCaller{handlers: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){replyResult(raw, nil)}}
		sess := newSession(caller)
		sess.lastSeq = 1
		res, err := sess.Shop(context.Background())
		if err != nil {
			t.Fatalf("expected clean block, got %v", err)
		}
		if res.Status != StatusBlocked || res.Reason != ReasonUnknownGold || res.GoldBeforeKnown || res.GoldBefore != 0 {
			t.Fatalf("expected unknown_gold with GoldBeforeKnown=false, got %+v", res)
		}
	})

	t.Run("stale status blocks before model", func(t *testing.T) {
		caller := &stubCaller{
			handlers: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
				replyResult(makePayload(2, "Bakery", true, true, true, intPtr(28), false, intPtr(8036), true, 0, true, true), nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1
		res, err := sess.Shop(context.Background())
		if err != nil {
			t.Fatalf("expected clean block, got %v", err)
		}
		if res.Status != StatusBlocked || res.Reason != ReasonStaleGMCPState || res.GoldBeforeKnown {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("unknown inventory blocks before model", func(t *testing.T) {
		caller := &stubCaller{
			handlers: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
				replyResult(makePayload(2, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, false, false), nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1
		res, err := sess.Shop(context.Background())
		if err != nil {
			t.Fatalf("expected clean block, got %v", err)
		}
		if res.Status != StatusBlocked || res.Reason != ReasonIncompleteGMCPState || res.BreadBeforeKnown {
			t.Fatalf("unexpected result: %+v", res)
		}
	})
}

func TestShopZeroAndInsufficientGoldThroughGuard(t *testing.T) {
	for _, gold := range []int{0, 2} {
		t.Run(fmt.Sprintf("gold_%d", gold), func(t *testing.T) {
			modelCalls := startFakeModelServer(t, "guard-test", func(reqBody string) (int, string, string) {
				wantGoldStr := fmt.Sprintf("%d gold", gold)
				if !strings.Contains(reqBody, wantGoldStr) {
					t.Errorf("expected %q in model prompt, got %s", wantGoldStr, reqBody)
				}
				return http.StatusOK, "buy_bread", "stop"
			})
			caller := &stubCaller{
				handlers: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
					replyResult(makePayload(2, "Bakery", true, true, true, intPtr(gold), true, intPtr(8036), true, 0, true, true), nil),
					replyResult(makePayload(3, sampleShopList, true, true, true, intPtr(gold), true, intPtr(8036), true, 0, true, true), nil),
				},
			}
			sess := newSession(caller)
			sess.lastSeq = 1
			beforeBuyCalled := false
			sess.SetBeforeBuy(func() error {
				beforeBuyCalled = true
				return nil
			})

			res, err := sess.Shop(context.Background())
			if err != nil {
				t.Fatalf("expected clean guard block, got err=%v", err)
			}
			if res.Status != StatusBlocked || res.Reason != ReasonInsufficientGold {
				t.Fatalf("expected blocked/insufficient_gold, got %+v", res)
			}
			if !res.GoldBeforeKnown || res.GoldBefore != gold || !res.PriceKnown || res.Price != 3 || res.BuySent {
				t.Fatalf("unexpected fields: %+v", res)
			}
			if modelCalls.Load() != 1 || beforeBuyCalled {
				t.Fatalf("expected 1 model call and 0 beforeBuy calls, got model=%d beforeBuy=%v", modelCalls.Load(), beforeBuyCalled)
			}
			if !reflect.DeepEqual(res.Commands, []string{"look", "list"}) {
				t.Fatalf("unexpected commands: %v", res.Commands)
			}
		})
	}
}

func TestShopPostInferenceRevalidationGuardAndRoomChange(t *testing.T) {
	t.Run("gold drops during inference blocked by post-inference guard", func(t *testing.T) {
		startFakeModelServer(t, "m-reval", func(string) (int, string, string) {
			return http.StatusOK, "buy_bread", "stop"
		})
		caller := &stubCaller{
			handlers: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
				replyResult(makePayload(2, "Bakery", true, true, true, intPtr(10), true, intPtr(8036), true, 0, true, true), nil),
				replyResult(makePayload(3, sampleShopList, true, true, true, intPtr(10), true, intPtr(8036), true, 0, true, true), nil),
				// Post-inference look shows only 1 gold left
				replyResult(makePayload(4, "Bakery", true, true, true, intPtr(1), true, intPtr(8036), true, 0, true, true), nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1
		beforeBuyCalled := false
		sess.SetBeforeBuy(func() error { beforeBuyCalled = true; return nil })

		res, err := sess.Shop(context.Background())
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.Status != StatusBlocked || res.Reason != ReasonInsufficientGold || res.GoldBefore != 1 || res.BuySent || beforeBuyCalled {
			t.Fatalf("expected post-inference guard block, got %+v beforeBuy=%v", res, beforeBuyCalled)
		}
		if !reflect.DeepEqual(res.Commands, []string{"look", "list", "look"}) {
			t.Fatalf("unexpected commands: %v", res.Commands)
		}
	})

	t.Run("room changes during inference blocks before buy", func(t *testing.T) {
		startFakeModelServer(t, "m-room", func(string) (int, string, string) {
			return http.StatusOK, "buy_bread", "stop"
		})
		caller := &stubCaller{
			handlers: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
				replyResult(makePayload(2, "Bakery", true, true, true, intPtr(10), true, intPtr(8036), true, 0, true, true), nil),
				replyResult(makePayload(3, sampleShopList, true, true, true, intPtr(10), true, intPtr(8036), true, 0, true, true), nil),
				// Post-inference look shows teleported to room 9999
				replyResult(makePayload(4, "Dark Alley", true, true, true, intPtr(10), true, intPtr(9999), true, 0, true, true), nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1
		beforeBuyCalled := false
		sess.SetBeforeBuy(func() error { beforeBuyCalled = true; return nil })

		res, err := sess.Shop(context.Background())
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.Status != StatusBlocked || res.Reason != ReasonRoomChanged || res.BuySent || beforeBuyCalled {
			t.Fatalf("expected room_changed block, got %+v beforeBuy=%v", res, beforeBuyCalled)
		}
	})
}

func TestShopModelDeclineInvalidProviderAndSanitization(t *testing.T) {
	cases := []struct {
		name        string
		httpStatus  int
		content     string
		finish      string
		wantReason  string
		wantParsed  string
		wantRawPart string
	}{
		{"nonbuy wait", http.StatusOK, "wait", "stop", ReasonModelNonBuyAction, "wait", "wait"},
		{"nonbuy look", http.StatusOK, "action: look", "stop", ReasonModelNonBuyAction, "look", "action: look"},
		{"invalid raw command", http.StatusOK, "\x1b[31mbuy sword\x00\x07\x1b[0m", "stop", ReasonModelInvalidOutput, "", "buy sword"},
		{"provider http 500", http.StatusInternalServerError, "", "", ReasonModelProviderError, "", ""},
		{"truncated finish", http.StatusOK, "buy_bread", "length", ReasonModelProviderError, "", "buy_bread"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			startFakeModelServer(t, "m-decline", func(string) (int, string, string) {
				return tc.httpStatus, tc.content, tc.finish
			})
			caller := &stubCaller{
				handlers: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
					replyResult(makePayload(2, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
					replyResult(makePayload(3, sampleShopList, true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				},
			}
			sess := newSession(caller)
			sess.lastSeq = 1
			sess.SetBeforeBuy(func() error {
				t.Errorf("beforeBuy must not be called on %s", tc.name)
				return nil
			})

			res, err := sess.Shop(context.Background())
			if err != nil {
				t.Fatalf("expected clean block, got err=%v", err)
			}
			if res.Status != StatusBlocked || res.Reason != tc.wantReason || res.ParsedKey != tc.wantParsed || res.BuySent {
				t.Fatalf("unexpected result: %+v", res)
			}
			if tc.wantRawPart != "" && res.Raw != tc.wantRawPart {
				t.Fatalf("expected sanitized raw %q, got %q", tc.wantRawPart, res.Raw)
			}
			if strings.ContainsAny(res.Raw, "\x1b\x00\x07") {
				t.Fatalf("raw not sanitized: %q", res.Raw)
			}
			if !reflect.DeepEqual(res.Commands, []string{"look", "list"}) {
				t.Fatalf("no raw model command should execute; commands=%v", res.Commands)
			}
		})
	}
}

func TestShopDuplicateProtectionAndBeforeBuyHook(t *testing.T) {
	t.Run("already has bread blocks before list and model", func(t *testing.T) {
		modelCalls := startFakeModelServer(t, "m-dup", func(string) (int, string, string) {
			return http.StatusOK, "buy_bread", "stop"
		})
		caller := &stubCaller{
			handlers: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
				replyResult(makePayload(2, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 1, true, true), nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1
		res, err := sess.Shop(context.Background())
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if res.Status != StatusBlocked || res.Reason != ReasonDuplicateBuyPrevented || !res.BreadBeforeKnown || res.BreadBefore != 1 || modelCalls.Load() != 0 {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("second Shop call rejected sequentially and concurrently", func(t *testing.T) {
		gate := make(chan struct{})
		release := make(chan struct{})
		caller := &stubCaller{
			handlers: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
				func(context.Context, string, map[string]any) (*mcp.CallToolResult, error) {
					close(gate)
					<-release
					return makePayload(2, "Bakery", true, true, true, nil, false, intPtr(8036), true, 0, true, true), nil
				},
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1

		var firstRes Result
		var firstErr error
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			firstRes, firstErr = sess.Shop(context.Background())
		}()

		<-gate
		// Concurrent second invocation while first is in flight
		secondRes, secondErr := sess.Shop(context.Background())
		if secondErr == nil || secondRes.Status != StatusBlocked || secondRes.Reason != ReasonDuplicateShop || len(secondRes.Commands) != 0 {
			t.Fatalf("expected duplicate rejection while in-flight, got res=%+v err=%v", secondRes, secondErr)
		}
		close(release)
		wg.Wait()
		if firstErr != nil || firstRes.Reason != ReasonUnknownGold {
			t.Fatalf("unexpected first result: %+v err=%v", firstRes, firstErr)
		}

		// Sequential third invocation after first completed
		thirdRes, thirdErr := sess.Shop(context.Background())
		if thirdErr == nil || thirdRes.Status != StatusBlocked || thirdRes.Reason != ReasonDuplicateShop || len(thirdRes.Commands) != 0 {
			t.Fatalf("expected sequential duplicate rejection, got res=%+v err=%v", thirdRes, thirdErr)
		}
	})

	t.Run("nil beforeBuy refuses buy", func(t *testing.T) {
		startFakeModelServer(t, "m-hook", func(string) (int, string, string) {
			return http.StatusOK, "buy_bread", "stop"
		})
		caller := &stubCaller{
			handlers: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
				replyResult(makePayload(2, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				replyResult(makePayload(3, sampleShopList, true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				replyResult(makePayload(4, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1
		res, err := sess.Shop(context.Background())
		if err == nil || res.Status != StatusBlocked || res.Reason != ReasonBeforeBuyRequired || res.BuySent {
			t.Fatalf("expected before_buy_hook_missing block, got res=%+v err=%v", res, err)
		}
		if !reflect.DeepEqual(res.Commands, []string{"look", "list", "look"}) {
			t.Fatalf("unexpected commands: %v", res.Commands)
		}
	})

	t.Run("failing beforeBuy refuses buy and sanitizes error", func(t *testing.T) {
		startFakeModelServer(t, "m-hook-fail", func(string) (int, string, string) {
			return http.StatusOK, "buy_bread", "stop"
		})
		caller := &stubCaller{
			handlers: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
				replyResult(makePayload(2, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				replyResult(makePayload(3, sampleShopList, true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				replyResult(makePayload(4, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1
		sess.SetBeforeBuy(func() error {
			return errors.New("sqlite internal secret path /private/db")
		})
		res, err := sess.Shop(context.Background())
		if err == nil || res.Status != StatusBlocked || res.Reason != ReasonBeforeBuyFailed || res.BuySent {
			t.Fatalf("expected before_buy_hook_failed block, got res=%+v err=%v", res, err)
		}
		if strings.Contains(err.Error(), "/private/db") {
			t.Fatalf("beforeBuy error leaked internal detail: %q", err.Error())
		}
	})
}

func TestParseBreadPriceEdgeCases(t *testing.T) {
	valid := []struct {
		name string
		text string
		want int
	}{
		{"example row", "  2)  Unlimited   A loaf of bread                                       3", 3},
		{"with ansi", "\x1b[32m  2)  Unlimited   A loaf of bread                                       7\x1b[0m\r\n", 7},
		{"finite qty", "  1)  5           A loaf of bread                                       4", 4},
	}
	for _, tc := range valid {
		p, reason := parseBreadPrice(tc.text)
		if reason != "" || p != tc.want {
			t.Fatalf("%s: got price=%d reason=%q, want %d", tc.name, p, reason, tc.want)
		}
	}

	invalid := []struct {
		name       string
		text       string
		wantReason string
	}{
		{"missing", "  1)  Unlimited   A water skin   5\n", ReasonShopItemNotFound},
		{"duplicate exact", "  1)  Unlimited   A loaf of bread   3\n  2)  Unlimited   A loaf of bread   5\n", ReasonShopListAmbiguous},
		{"other bread keyword", "  1)  Unlimited   A slice of bread   2\n  2)  Unlimited   A loaf of bread   3\n", ReasonShopListAmbiguous},
		{"zero price", "  2)  Unlimited   A loaf of bread   0\n", ReasonShopListMalformed},
		{"zero qty", "  2)  0           A loaf of bread   3\n", ReasonShopListMalformed},
		{"non-numeric price", "  2)  Unlimited   A loaf of bread   free\n", ReasonShopListMalformed},
		{"malformed alongside valid", "  1)  Unlimited   A loaf of bread   3\n  2)  Unlimited   A loaf of bread   ???\n", ReasonShopListMalformed},
	}
	for _, tc := range invalid {
		p, reason := parseBreadPrice(tc.text)
		if reason != tc.wantReason || p != 0 {
			t.Fatalf("%s: got price=%d reason=%q, want reason=%q", tc.name, p, reason, tc.wantReason)
		}
	}
}

func TestShopBadReceiptsAndPostBuyUnknownNeverRetries(t *testing.T) {
	basePreBuy := func() []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error) {
		return []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
			replyResult(makePayload(2, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
			replyResult(makePayload(3, sampleShopList, true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
			replyResult(makePayload(4, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
		}
	}

	cases := []struct {
		name       string
		postBuy    []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error)
		wantReason string
		wantCmds   []string
	}{
		{
			name: "missing receipt text",
			postBuy: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
				replyResult(makePayload(5, "The baker shrugs.", true, true, true, intPtr(25), true, intPtr(8036), true, 1, true, true), nil),
			},
			wantReason: ReasonMissingReceiptText,
			wantCmds:   []string{"look", "list", "look", "buy bread"},
		},
		{
			name: "buy call timeout returns unknown without retry",
			postBuy: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
				replyResult(nil, context.DeadlineExceeded),
			},
			wantReason: ReasonBuyOutcomeUnknown,
			wantCmds:   []string{"look", "list", "look", "buy bread"},
		},
		{
			name: "inventory loaf did not increase",
			postBuy: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
				replyResult(makePayload(5, "You now have a loaf of bread.", true, true, true, intPtr(28), false, intPtr(8036), true, 0, true, false), nil),
				replyResult(makePayload(6, "Nothing new.", true, true, true, intPtr(28), false, intPtr(8036), true, 0, true, true), nil),
				replyResult(makePayload(7, "Gold: 25", true, true, true, intPtr(25), true, intPtr(8036), true, 0, true, false), nil),
			},
			wantReason: ReasonReceiptUnconfirmed,
			wantCmds:   []string{"look", "list", "look", "buy bread", "inventory", "score"},
		},
		{
			name: "gold did not decrease by listed cost",
			postBuy: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
				replyResult(makePayload(5, "You now have a loaf of bread.", true, true, true, intPtr(28), false, intPtr(8036), true, 0, true, false), nil),
				replyResult(makePayload(6, "a loaf of bread", true, true, true, intPtr(28), false, intPtr(8036), true, 1, true, true), nil),
				replyResult(makePayload(7, "Gold: 26", true, true, true, intPtr(26), true, intPtr(8036), true, 1, true, true), nil),
			},
			wantReason: ReasonReceiptUnconfirmed,
			wantCmds:   []string{"look", "list", "look", "buy bread", "inventory", "score"},
		},
		{
			name: "stale inventory on inventory probe",
			postBuy: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
				replyResult(makePayload(5, "You now have a loaf of bread.", true, true, true, intPtr(28), false, intPtr(8036), true, 0, true, false), nil),
				replyResult(makePayload(6, "a loaf of bread", true, true, true, intPtr(28), false, intPtr(8036), true, 1, true, false), nil),
			},
			wantReason: ReasonReceiptUnconfirmed,
			wantCmds:   []string{"look", "list", "look", "buy bread", "inventory"},
		},
		{
			name: "timeout on score probe",
			postBuy: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
				replyResult(makePayload(5, "You now have a loaf of bread.", true, true, true, intPtr(28), false, intPtr(8036), true, 0, true, false), nil),
				replyResult(makePayload(6, "a loaf of bread", true, true, true, intPtr(28), false, intPtr(8036), true, 1, true, true), nil),
				replyResult(nil, context.DeadlineExceeded),
			},
			wantReason: ReasonBuyOutcomeUnknown,
			wantCmds:   []string{"look", "list", "look", "buy bread", "inventory", "score"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			startFakeModelServer(t, "m-receipt", func(string) (int, string, string) {
				return http.StatusOK, "buy_bread", "stop"
			})
			caller := &stubCaller{handlers: append(basePreBuy(), tc.postBuy...)}
			sess := newSession(caller)
			sess.lastSeq = 1
			sess.SetBeforeBuy(func() error { return nil })

			res, err := sess.Shop(context.Background())
			if err == nil {
				t.Fatalf("expected error on unknown outcome, got nil (res=%+v)", res)
			}
			if res.Status != StatusUnknown || res.Reason != tc.wantReason || !res.BuySent {
				t.Fatalf("expected status=unknown reason=%q buy_sent=true, got %+v", tc.wantReason, res)
			}
			if !reflect.DeepEqual(res.Commands, tc.wantCmds) {
				t.Fatalf("commands mismatch: got %v want %v", res.Commands, tc.wantCmds)
			}
			buyCount := 0
			for _, c := range caller.calls {
				if c.Name == "send_command" && c.Args["command"] == "buy bread" {
					buyCount++
				}
			}
			if buyCount != 1 {
				t.Fatalf("expected buy bread sent exactly once, got %d", buyCount)
			}
		})
	}
}

func TestShopProtocolErrorsAndSanitization(t *testing.T) {
	cases := []struct {
		name       string
		reply      *mcp.CallToolResult
		callErr    error
		wantReason string
	}{
		{
			name:       "raw transport error sanitized",
			callErr:    errors.New("raw mcp error secret_token_xyz"),
			wantReason: ReasonProtocolError,
		},
		{
			name: "mcp IsError sanitized",
			reply: &mcp.CallToolResult{
				IsError: true,
				Content: []mcp.Content{&mcp.TextContent{Text: "raw mcp secret_token_xyz"}},
			},
			wantReason: ReasonProtocolError,
		},
		{
			name:       "wrong session_id",
			reply:      &mcp.CallToolResult{StructuredContent: map[string]any{"session_id": "other", "seq": json.Number("2"), "prompt_received": true, "state": map[string]any{"connected": true, "gmcp_enabled": true}}},
			wantReason: ReasonProtocolError,
		},
		{
			name:       "non-increasing seq",
			reply:      makePayload(1, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true),
			wantReason: ReasonNonIncreasingSeq,
		},
		{
			name:       "disconnected",
			reply:      makePayload(2, "Connection closed", true, false, true, intPtr(28), true, intPtr(8036), true, 0, true, true),
			wantReason: ReasonDisconnected,
		},
		{
			name:       "missing prompt",
			reply:      makePayload(2, "Bakery", false, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true),
			wantReason: ReasonMissingPrompt,
		},
		{
			name:       "gmcp disabled",
			reply:      makePayload(2, "Bakery", true, true, false, intPtr(28), true, intPtr(8036), true, 0, true, true),
			wantReason: ReasonGMCPDisabled,
		},
		{
			name: "negative gold rejected",
			reply: func() *mcp.CallToolResult {
				r := makePayload(2, "Bakery", true, true, true, intPtr(5), true, intPtr(8036), true, 0, true, true)
				r.StructuredContent.(map[string]any)["state"].(map[string]any)["status"].(map[string]any)["value"].(map[string]any)["gold"] = json.Number("-3")
				return r
			}(),
			wantReason: ReasonProtocolError,
		},
		{
			name: "fractional json.Number rejected",
			reply: func() *mcp.CallToolResult {
				r := makePayload(2, "Bakery", true, true, true, intPtr(5), true, intPtr(8036), true, 0, true, true)
				r.StructuredContent.(map[string]any)["state"].(map[string]any)["status"].(map[string]any)["value"].(map[string]any)["gold"] = json.Number("3.5")
				return r
			}(),
			wantReason: ReasonProtocolError,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			caller := &stubCaller{
				handlers: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
					replyResult(tc.reply, tc.callErr),
				},
			}
			sess := newSession(caller)
			sess.lastSeq = 1
			res, err := sess.Shop(context.Background())
			if err == nil {
				t.Fatalf("expected error for %s, got nil (res=%+v)", tc.name, res)
			}
			if res.Status != StatusBlocked || res.Reason != tc.wantReason {
				t.Fatalf("expected blocked/%s, got %+v", tc.wantReason, res)
			}
			if strings.Contains(err.Error(), "secret_token_xyz") || strings.Contains(res.Reason, "secret_token_xyz") {
				t.Fatalf("leaked raw mcp error: err=%q res=%+v", err.Error(), res)
			}
		})
	}

	t.Run("shop after close rejected", func(t *testing.T) {
		caller := &stubCaller{
			handlers: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
				replyResult(&mcp.CallToolResult{StructuredContent: map[string]any{"ok": true}}, nil),
			},
		}
		sess := newSession(caller)
		if err := sess.Close(); err != nil {
			t.Fatal(err)
		}
		res, err := sess.Shop(context.Background())
		if err == nil || res.Status != StatusBlocked || res.Reason != ReasonSessionClosed {
			t.Fatalf("expected session_closed, got res=%+v err=%v", res, err)
		}
	})

	t.Run("missing model config blocks without fallback", func(t *testing.T) {
		t.Setenv(harness.EnvModelURL, "")
		t.Setenv(harness.EnvModelID, "")
		caller := &stubCaller{
			handlers: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
				replyResult(makePayload(2, "Bakery", true, true, true, intPtr(10), true, intPtr(8036), true, 0, true, true), nil),
				replyResult(makePayload(3, sampleShopList, true, true, true, intPtr(10), true, intPtr(8036), true, 0, true, true), nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1
		res, err := sess.Shop(context.Background())
		if err == nil || res.Status != StatusBlocked || res.Reason != ReasonModelConfigMissing || res.BuySent {
			t.Fatalf("expected model_config_unavailable, got res=%+v err=%v", res, err)
		}
	})

	t.Run("exact price leaves known zero gold after buy", func(t *testing.T) {
		startFakeModelServer(t, "m-exact", func(string) (int, string, string) {
			return http.StatusOK, "buy_bread", "stop"
		})
		// Empty inventory array [] before buy, 3 gold before -> 0 gold after.
		emptyInv := func(seq uint64, text string, gold int, goldFresh bool, bread int, invFresh bool) *mcp.CallToolResult {
			r := makePayload(seq, text, true, true, true, intPtr(gold), goldFresh, intPtr(8036), true, bread, true, invFresh)
			if bread == 0 {
				r.StructuredContent.(map[string]any)["state"].(map[string]any)["inventory"].(map[string]any)["value"] = []any{}
			}
			return r
		}
		caller := &stubCaller{
			handlers: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
				replyResult(emptyInv(2, "Bakery", 3, true, 0, true), nil),
				replyResult(emptyInv(3, sampleShopList, 3, true, 0, true), nil),
				replyResult(emptyInv(4, "Bakery", 3, true, 0, true), nil),
				replyResult(emptyInv(5, "You now have a loaf of bread.", 3, false, 0, false), nil),
				replyResult(emptyInv(6, "a loaf of bread", 3, false, 1, true), nil),
				replyResult(emptyInv(7, "Gold: 0", 0, true, 1, false), nil),
			},
		}
		sess := newSession(caller)
		sess.lastSeq = 1
		sess.SetBeforeBuy(func() error { return nil })

		res, err := sess.Shop(context.Background())
		if err != nil {
			t.Fatalf("expected exact-gold purchase to succeed, got err=%v res=%+v", err, res)
		}
		if res.Status != StatusSucceeded || !res.GoldAfterKnown || res.GoldAfter != 0 || !res.BreadBeforeKnown || res.BreadBefore != 0 || !res.BreadAfterKnown || res.BreadAfter != 1 {
			t.Fatalf("unexpected exact-gold result: %+v", res)
		}
	})

}

// helperRecord captures subprocess environment, PID, and tool calls for real CommandTransport tests.
type helperRecord struct {
	PID              int      `json:"pid"`
	Env              []string `json:"env"`
	ConnectArgs      string   `json:"connect_args"`
	DisconnectedQuit bool     `json:"disconnected_quit"`
}

// TestHelperMCPServer runs as a child stdio MCP server when invoked by CommandTransport tests.
func TestHelperMCPServer(t *testing.T) {
	mode := ""
	recPath := ""
	for i := 0; i < len(os.Args); i++ {
		if os.Args[i] == "--" && i+2 < len(os.Args) {
			mode = os.Args[i+1]
			recPath = os.Args[i+2]
			break
		}
	}
	if mode == "" || recPath == "" {
		return
	}

	if mode == "ignore_term" {
		signal.Ignore(syscall.SIGTERM)
	}

	rec := helperRecord{
		PID: os.Getpid(),
		Env: os.Environ(),
	}
	saveRec := func() {
		b, _ := json.Marshal(rec)
		_ = os.WriteFile(recPath, b, 0o600)
	}
	saveRec()

	srv := mcp.NewServer(&mcp.Implementation{Name: "helper-dp-mcp", Version: "1"}, nil)
	var seq uint64 = 1

	objSchema := map[string]any{"type": "object"}
	srv.AddTool(&mcp.Tool{Name: "connect", Description: "connect", InputSchema: objSchema}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		rec.ConnectArgs = string(req.Params.Arguments)
		saveRec()
		if mode == "connect_fail" {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "raw-child-secret-err"}}}, nil
		}
		return makePayload(seq, "Welcome!", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil
	})

	srv.AddTool(&mcp.Tool{Name: "send_command", Description: "send", InputSchema: objSchema}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args map[string]any
		_ = json.Unmarshal(req.Params.Arguments, &args)
		cmd, _ := args["command"].(string)
		seq++
		switch cmd {
		case "look":
			return makePayload(seq, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil
		case "list":
			return makePayload(seq, sampleShopList, true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil
		case "buy bread":
			return makePayload(seq, "You now have a loaf of bread.", true, true, true, intPtr(28), false, intPtr(8036), true, 0, true, false), nil
		case "inventory":
			return makePayload(seq, "a loaf of bread", true, true, true, intPtr(28), false, intPtr(8036), true, 1, true, true), nil
		case "score":
			return makePayload(seq, "Gold: 25", true, true, true, intPtr(25), true, intPtr(8036), true, 1, true, false), nil
		default:
			return nil, fmt.Errorf("unexpected cmd %q", cmd)
		}
	})

	srv.AddTool(&mcp.Tool{Name: "disconnect", Description: "disconnect", InputSchema: objSchema}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args map[string]any
		_ = json.Unmarshal(req.Params.Arguments, &args)
		if args["session_id"] == "default" && args["quit"] == true {
			rec.DisconnectedQuit = true
			saveRec()
		}
		if mode == "ignore_term" {
			// Hang until killed to verify bounded cleanup.
			time.Sleep(30 * time.Second)
		}
		return &mcp.CallToolResult{StructuredContent: map[string]any{"ok": true}}, nil
	})

	_ = srv.Run(context.Background(), &mcp.StdioTransport{})
	if mode == "ignore_term" {
		time.Sleep(30 * time.Second)
	}
	os.Exit(0)
}

func writeHelperWrapper(t *testing.T, mode string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	recPath := filepath.Join(dir, "record.json")
	wrapper := filepath.Join(dir, "fake-dp-mcp")
	script := fmt.Sprintf("#!/bin/sh\nexec '%s' -test.run='^TestHelperMCPServer$' -- '%s' '%s'\n", os.Args[0], mode, recPath)
	if err := os.WriteFile(wrapper, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return wrapper, recPath
}

func waitProcessGone(t *testing.T, pid int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("process %d still alive after %v (orphan leak)", pid, timeout)
}

func TestConnectRealCommandTransportLifecycleAndCleanup(t *testing.T) {
	startFakeModelServer(t, "real-cmd-model", func(string) (int, string, string) {
		return http.StatusOK, "buy_bread", "stop"
	})

	wrapper, recPath := writeHelperWrapper(t, "normal")
	t.Setenv(EnvMCPPath, wrapper)
	t.Setenv(EnvCharName, "Scout")
	t.Setenv(EnvCharPass, "child-pass-99")
	t.Setenv(EnvHost, "127.0.0.1")
	t.Setenv(EnvPort, "4123")
	t.Setenv("DP_PROFILE", "forbidden-profile")
	t.Setenv("DP_TLS", "true")
	t.Setenv("PARENT_SECRET_SHOULD_NOT_LEAK", "top-secret")

	connectCtx, cancelConnect := context.WithTimeout(context.Background(), 10*time.Second)
	sess, err := Connect(connectCtx)
	if err != nil {
		cancelConnect()
		t.Fatalf("Connect failed: %v", err)
	}
	// Cancel Connect context immediately; child MUST stay alive until Close.
	cancelConnect()

	rawRec, err := os.ReadFile(recPath)
	if err != nil {
		_ = sess.Close()
		t.Fatalf("failed reading helper record: %v", err)
	}
	var rec helperRecord
	if err := json.Unmarshal(rawRec, &rec); err != nil {
		_ = sess.Close()
		t.Fatalf("invalid helper record: %v", err)
	}

	// Verify strict child env whitelist (no inherited parent env or profiles/TLS).
	envMap := map[string]string{}
	for _, kv := range rec.Env {
		k, v, ok := strings.Cut(kv, "=")
		if ok {
			envMap[k] = v
		}
	}
	wantEnv := map[string]string{
		"PATH":         "/usr/local/bin:/usr/bin:/bin",
		"DP_CHAR_NAME": "Scout",
		"DP_CHAR_PASS": "child-pass-99",
		"DP_HOST":      "127.0.0.1",
		"DP_PORT":      "4123",
	}
	for k, want := range wantEnv {
		if envMap[k] != want {
			_ = sess.Close()
			t.Fatalf("child env[%s] = %q, want %q", k, envMap[k], want)
		}
	}
	for _, forbidden := range []string{"DP_PROFILE", "DP_TLS", "PARENT_SECRET_SHOULD_NOT_LEAK", EnvMCPPath, harness.EnvModelURL, "HOME"} {
		if _, exists := envMap[forbidden]; exists {
			_ = sess.Close()
			t.Fatalf("child inherited forbidden env %q", forbidden)
		}
	}

	// Verify connect tool payload.
	var cArgs map[string]any
	if err := json.Unmarshal([]byte(rec.ConnectArgs), &cArgs); err != nil {
		_ = sess.Close()
		t.Fatalf("bad connect args: %v", err)
	}
	if cArgs["session_id"] != "default" || len(cArgs) != 1 {
		_ = sess.Close()
		t.Fatalf("unexpected connect tool args: %#v", cArgs)
	}

	// Child MUST still be alive after Connect ctx cancellation and run Shop cleanly.
	if err := syscall.Kill(rec.PID, 0); err != nil {
		_ = sess.Close()
		t.Fatalf("child died after Connect ctx cancelled: %v", err)
	}

	sess.SetBeforeBuy(func() error { return nil })
	res, err := sess.Shop(context.Background())
	if err != nil || res.Status != StatusSucceeded {
		_ = sess.Close()
		t.Fatalf("Shop after Connect ctx cancel failed: res=%+v err=%v", res, err)
	}

	if err := sess.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	rawRec, err = os.ReadFile(recPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(rawRec, &rec)
	if !rec.DisconnectedQuit {
		t.Fatalf("expected disconnect tool with quit:true on Close")
	}
	waitProcessGone(t, rec.PID, 2*time.Second)
}

func TestConnectFailureCleansUpChildNoOrphan(t *testing.T) {
	wrapper, recPath := writeHelperWrapper(t, "connect_fail")
	t.Setenv(EnvMCPPath, wrapper)
	t.Setenv(EnvCharName, "Scout")
	t.Setenv(EnvCharPass, "child-pass-99")
	t.Setenv(EnvHost, "127.0.0.1")
	t.Setenv(EnvPort, "4123")

	_, err := Connect(context.Background())
	if err == nil {
		t.Fatalf("expected Connect to fail")
	}
	if strings.Contains(err.Error(), "raw-child-secret-err") || strings.Contains(err.Error(), "child-pass-99") {
		t.Fatalf("Connect error leaked raw child error or secret: %q", err.Error())
	}
	rawRec, err := os.ReadFile(recPath)
	if err != nil {
		t.Fatalf("expected helper to have started and written record: %v", err)
	}
	var rec helperRecord
	_ = json.Unmarshal(rawRec, &rec)
	if rec.PID <= 0 {
		t.Fatalf("invalid pid in record")
	}
	waitProcessGone(t, rec.PID, 3*time.Second)
}

func TestCloseBoundedKillOnUnresponsiveChild(t *testing.T) {
	wrapper, recPath := writeHelperWrapper(t, "ignore_term")
	t.Setenv(EnvMCPPath, wrapper)
	t.Setenv(EnvCharName, "Scout")
	t.Setenv(EnvCharPass, "child-pass-99")
	t.Setenv(EnvHost, "127.0.0.1")
	t.Setenv(EnvPort, "4123")

	sess, err := Connect(context.Background())
	if err != nil {
		t.Fatalf("Connect failed: %v", err)
	}
	// Tighten disconnect timeout in test so test finishes quickly while exercising full SIGTERM -> SIGKILL cleanup.
	sess.disconnectTimeout = 200 * time.Millisecond

	rawRec, err := os.ReadFile(recPath)
	if err != nil {
		_ = sess.Close()
		t.Fatal(err)
	}
	var rec helperRecord
	_ = json.Unmarshal(rawRec, &rec)

	start := time.Now()
	_ = sess.Close()
	elapsed := time.Since(start)
	if elapsed > 8*time.Second {
		t.Fatalf("Close took too long (%v) on unresponsive child", elapsed)
	}
	waitProcessGone(t, rec.PID, 2*time.Second)
}

func TestShopModelInvokedEvidenceMatchesFakeModelRequests(t *testing.T) {
	t.Run("pre_model_blocks_have_zero_model_calls_and_model_invoked_false", func(t *testing.T) {
		cases := []struct {
			name       string
			handlers   []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error)
			unsetModel bool
			wantReason string
			wantCmds   []string
		}{
			{
				name: "shop_item_not_found",
				handlers: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
					replyResult(makePayload(1, "Welcome", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
					replyResult(makePayload(2, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
					replyResult(makePayload(3, "  1)  Unlimited   A skin of water   5\n", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				},
				wantReason: ReasonShopItemNotFound,
				wantCmds:   []string{"look", "list"},
			},
			{
				name: "incomplete_gmcp_state_initial_look",
				handlers: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
					replyResult(makePayload(1, "Welcome", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
					replyResult(makePayload(2, "Bakery", true, true, true, intPtr(28), true, nil, false, 0, true, true), nil),
				},
				wantReason: ReasonIncompleteGMCPState,
				wantCmds:   []string{"look"},
			},
			{
				name: "model_config_unavailable",
				handlers: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
					replyResult(makePayload(1, "Welcome", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
					replyResult(makePayload(2, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
					replyResult(makePayload(3, sampleShopList, true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				},
				unsetModel: true,
				wantReason: ReasonModelConfigMissing,
				wantCmds:   []string{"look", "list"},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				modelCalls := startFakeModelServer(t, "dp-inv-test", func(string) (int, string, string) {
					return http.StatusOK, "buy_bread", "stop"
				})
				if tc.unsetModel {
					t.Setenv(harness.EnvModelURL, "")
					t.Setenv(harness.EnvModelID, "")
				}

				caller := &stubCaller{handlers: tc.handlers}
				sess, err := connectWithCaller(context.Background(), caller)
				if err != nil {
					t.Fatalf("connectWithCaller: %v", err)
				}
				res, _ := sess.Shop(context.Background())
				if res.Status != StatusBlocked || res.Reason != tc.wantReason || res.ModelInvoked || res.BuySent {
					t.Fatalf("case %s: got res=%+v, want blocked/%s ModelInvoked=false", tc.name, res, tc.wantReason)
				}
				if modelCalls.Load() != 0 {
					t.Fatalf("case %s: expected 0 model calls, got %d", tc.name, modelCalls.Load())
				}
				if !reflect.DeepEqual(res.Commands, tc.wantCmds) {
					t.Fatalf("case %s: commands=%v, want %v", tc.name, res.Commands, tc.wantCmds)
				}
				if sess.preBuyDecisionEvidence().ModelInvoked {
					t.Fatalf("case %s: expected preBuyDecisionEvidence.ModelInvoked=false", tc.name)
				}
			})
		}
	})

	t.Run("cancel_right_before_model_dispatch_records_zero_model_calls_and_false", func(t *testing.T) {
		modelCalls := startFakeModelServer(t, "dp-pre-cancel", func(string) (int, string, string) {
			return http.StatusOK, "buy_bread", "stop"
		})
		ctx, cancel := context.WithCancel(context.Background())
		caller := &stubCaller{
			handlers: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
				replyResult(makePayload(1, "Welcome", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				replyResult(makePayload(2, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				func(context.Context, string, map[string]any) (*mcp.CallToolResult, error) {
					// Cancel immediately as list finishes, before invokeModel runs.
					cancel()
					return makePayload(3, sampleShopList, true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil
				},
			},
		}
		sess, err := connectWithCaller(context.Background(), caller)
		if err != nil {
			t.Fatalf("connectWithCaller: %v", err)
		}
		res, err := sess.Shop(ctx)
		if err == nil || res.Status != StatusBlocked || res.Reason != ReasonContextCancelled || res.ModelInvoked || res.ModelID != "" {
			t.Fatalf("expected pre-model cancel with ModelInvoked=false and empty ModelID, got res=%+v err=%v", res, err)
		}
		if modelCalls.Load() != 0 {
			t.Fatalf("expected 0 model calls, got %d", modelCalls.Load())
		}
	})

	t.Run("cancel_mid_flight_during_model_records_one_model_call_and_true", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var modelCalls atomic.Int32
		release := make(chan struct{})
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			modelCalls.Add(1)
			cancel()
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		t.Cleanup(ts.Close)
		t.Cleanup(func() { close(release) })
		t.Setenv(harness.EnvModelURL, ts.URL+"/v1/chat/completions")
		t.Setenv(harness.EnvModelID, "dp-mid-cancel")

		caller := &stubCaller{
			handlers: []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
				replyResult(makePayload(1, "Welcome", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				replyResult(makePayload(2, "Bakery", true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
				replyResult(makePayload(3, sampleShopList, true, true, true, intPtr(28), true, intPtr(8036), true, 0, true, true), nil),
			},
		}
		sess, err := connectWithCaller(context.Background(), caller)
		if err != nil {
			t.Fatalf("connectWithCaller: %v", err)
		}
		res, err := sess.Shop(ctx)
		if err == nil || res.Status != StatusBlocked || res.Reason != ReasonContextCancelled || !res.ModelInvoked {
			t.Fatalf("expected mid-flight cancel with ModelInvoked=true, got res=%+v err=%v", res, err)
		}
		if modelCalls.Load() != 1 {
			t.Fatalf("expected 1 model call, got %d", modelCalls.Load())
		}
	})

	t.Run("post_model_outcomes_and_pre_buy_evidence_record_model_invoked_true", func(t *testing.T) {
		cases := []struct {
			name        string
			gold        int
			httpStatus  int
			modelReply  string
			revalRoom   *int
			wantStatus  string
			wantReason  string
			wantBuySent bool
		}{
			{"provider_http_500", 28, http.StatusInternalServerError, "", intPtr(8036), StatusBlocked, ReasonModelProviderError, false},
			{"invalid_output", 28, http.StatusOK, "buy sword", intPtr(8036), StatusBlocked, ReasonModelInvalidOutput, false},
			{"non_buy", 28, http.StatusOK, "wait", intPtr(8036), StatusBlocked, ReasonModelNonBuyAction, false},
			{"insufficient_gold", 1, http.StatusOK, "buy_bread", intPtr(8036), StatusBlocked, ReasonInsufficientGold, false},
			{"reval_incomplete_gmcp", 28, http.StatusOK, "buy_bread", nil, StatusBlocked, ReasonIncompleteGMCPState, false},
			{"verified_success", 28, http.StatusOK, "buy_bread", intPtr(8036), StatusSucceeded, ReasonObjectiveCompleted, true},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				modelCalls := startFakeModelServer(t, "dp-post-"+tc.name, func(string) (int, string, string) {
					return tc.httpStatus, tc.modelReply, "stop"
				})
				handlers := []func(context.Context, string, map[string]any) (*mcp.CallToolResult, error){
					replyResult(makePayload(1, "Welcome", true, true, true, intPtr(tc.gold), true, intPtr(8036), true, 0, true, true), nil),
					replyResult(makePayload(2, "Bakery", true, true, true, intPtr(tc.gold), true, intPtr(8036), true, 0, true, true), nil),
					replyResult(makePayload(3, sampleShopList, true, true, true, intPtr(tc.gold), true, intPtr(8036), true, 0, true, true), nil),
				}
				if tc.name == "reval_incomplete_gmcp" || tc.name == "verified_success" {
					handlers = append(handlers,
						replyResult(makePayload(4, "Bakery", true, true, true, intPtr(tc.gold), true, tc.revalRoom, tc.revalRoom != nil, 0, true, true), nil),
					)
				}
				if tc.name == "verified_success" {
					handlers = append(handlers,
						replyResult(makePayload(5, "You now have a loaf of bread.", true, true, true, intPtr(tc.gold), false, intPtr(8036), true, 0, true, false), nil),
						replyResult(makePayload(6, "a loaf of bread", true, true, true, intPtr(tc.gold), false, intPtr(8036), true, 1, true, true), nil),
						replyResult(makePayload(7, "Gold: 25", true, true, true, intPtr(tc.gold-3), true, intPtr(8036), true, 1, true, false), nil),
					)
				}

				caller := &stubCaller{handlers: handlers}
				sess, err := connectWithCaller(context.Background(), caller)
				if err != nil {
					t.Fatalf("connectWithCaller: %v", err)
				}
				ws := &workerSession{sess: sess}
				var sawPreBuyEv harness.DarkPawnsShopDecisionEvidence
				ws.SetBeforeBuy(func() error {
					sawPreBuyEv = ws.PreBuyDecisionEvidence()
					return nil
				})
				res, err := ws.Shop(context.Background())
				if err != nil {
					t.Fatalf("case %s: Shop error: %v", tc.name, err)
				}
				if modelCalls.Load() != 1 {
					t.Fatalf("case %s: expected 1 model call, got %d", tc.name, modelCalls.Load())
				}
				if res.Status != tc.wantStatus || res.Reason != tc.wantReason || !res.ModelInvoked || res.BuySent != tc.wantBuySent {
					t.Fatalf("case %s: unexpected res=%+v", tc.name, res)
				}
				if tc.wantBuySent && (!sawPreBuyEv.ModelInvoked || sawPreBuyEv.ModelID != "dp-post-"+tc.name || sawPreBuyEv.ParsedKey != harness.ActionBuyBread) {
					t.Fatalf("case %s: unexpected PreBuyDecisionEvidence=%+v", tc.name, sawPreBuyEv)
				}
			})
		}
	})
}
