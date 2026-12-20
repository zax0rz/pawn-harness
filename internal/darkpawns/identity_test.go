package darkpawns

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// idFake is the navFake plus the GMCP Char.Status slot dp-play-mcp reports as
// state.status.value.name. statusFor decides the raw slot per response.
type idFake struct {
	*navFake
	mu2       sync.Mutex
	statusFor func(call int) map[string]any // nil => omit the status slot
	calls     int
	closed    bool
}

func statusSlotNamed(name string) map[string]any {
	return map[string]any{"known": true, "fresh": true, "seq": json.Number("1"),
		"value": map[string]any{"name": name, "gold": json.Number("5")}}
}

func constantStatus(slot map[string]any) func(int) map[string]any {
	return func(int) map[string]any { return slot }
}

func newIDFake(statusFor func(int) map[string]any) *idFake {
	return &idFake{navFake: newNavFake(), statusFor: statusFor}
}

func (f *idFake) Close() error { f.mu2.Lock(); f.closed = true; f.mu2.Unlock(); return nil }

func (f *idFake) total() int {
	f.navFake.mu.Lock()
	defer f.navFake.mu.Unlock()
	return len(f.navFake.commands)
}

func (f *idFake) CallTool(ctx context.Context, name string, args map[string]any) (*mcp.CallToolResult, error) {
	f.mu2.Lock()
	call := f.calls
	f.calls++
	statusFor := f.statusFor
	f.mu2.Unlock()
	var res *mcp.CallToolResult
	switch name {
	case "connect":
		res = &mcp.CallToolResult{StructuredContent: map[string]any{
			"session_id": SessionID, "seq": json.Number("1"), "text": "", "prompt_received": true,
			"state": map[string]any{"connected": true, "gmcp_enabled": true},
		}}
	case "disconnect":
		return &mcp.CallToolResult{StructuredContent: map[string]any{}}, nil
	default:
		var err error
		res, err = f.navFake.CallTool(ctx, name, args)
		if err != nil {
			return nil, err
		}
	}
	if statusFor != nil {
		if slot := statusFor(call); slot != nil {
			res.StructuredContent.(map[string]any)["state"].(map[string]any)["status"] = slot
		}
	}
	return res, nil
}

func newIDLazy(f *idFake, expected string, connects *int) *LazyNavAdapter {
	return &LazyNavAdapter{charName: expected, connect: func(ctx context.Context) (*Session, error) {
		*connects++
		return connectWithCaller(ctx, f)
	}}
}

func TestIdentityMatchAllowsNavigationCaseInsensitive(t *testing.T) {
	f := newIDFake(constantStatus(statusSlotNamed("Walker")))
	n := 0
	l := newIDLazy(f, "walker", &n)
	defer l.Close()
	obs, err := l.Observe(context.Background())
	if err != nil || obs.RoomID != "11" {
		t.Fatalf("obs=%+v err=%v", obs, err)
	}
	if err := l.Send(context.Background(), "move east"); err != nil {
		t.Fatal(err)
	}
	if got := f.sent(); len(got) != 1 || got[0] != "east" {
		t.Fatalf("sent %v", got)
	}
}

func TestIdentityFailsClosedBeforeAnyCommand(t *testing.T) {
	unknown := statusSlotNamed("Walker")
	unknown["known"] = false
	stale := statusSlotNamed("Walker")
	stale["fresh"] = false
	noName := map[string]any{"known": true, "fresh": true, "seq": json.Number("1"),
		"value": map[string]any{"gold": json.Number("5")}}
	cases := map[string]func(int) map[string]any{
		"status slot absent": nil,
		"unknown":            constantStatus(unknown),
		"stale":              constantStatus(stale),
		"name absent":        constantStatus(noName),
		"mismatch":           constantStatus(statusSlotNamed("Intruder")),
		"prefix only":        constantStatus(statusSlotNamed("Walke")),
		"empty name":         constantStatus(statusSlotNamed("")),
		"control char":       constantStatus(statusSlotNamed("Walker\x1b[0m")),
		"padded":             constantStatus(statusSlotNamed(" Walker")),
		"too long":           constantStatus(statusSlotNamed(strings.Repeat("W", maxCharNameLen+1))),
	}
	for name, statusFor := range cases {
		t.Run(name, func(t *testing.T) {
			f := newIDFake(statusFor)
			n := 0
			l := newIDLazy(f, "Walker", &n)
			if _, err := l.Observe(context.Background()); err == nil {
				t.Fatal("expected failure")
			}
			if err := l.Send(context.Background(), "move east"); err == nil {
				t.Fatal("send must fail")
			}
			if c := f.total(); c != 0 {
				t.Fatalf("%d game commands were sent for an unverified character", c)
			}
			if c := l.Counts(); c != (NavCommandCounts{}) {
				t.Fatalf("counts %+v", c)
			}
		})
	}
}

func TestIdentityMismatchIsTerminalAndSessionClosed(t *testing.T) {
	f := newIDFake(constantStatus(statusSlotNamed("Intruder")))
	n := 0
	l := newIDLazy(f, "Walker", &n)
	_, err := l.Observe(context.Background())
	if err == nil {
		t.Fatal("expected mismatch")
	}
	for _, leak := range []string{"Walker", "Intruder", "walker", "intruder"} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("error leaks name: %v", err)
		}
	}
	if _, err2 := l.Observe(context.Background()); err2 == nil || n != 1 {
		t.Fatalf("mismatch must not be retried: err=%v connects=%d", err2, n)
	}
	if !f.closed || l.Connected() {
		t.Fatalf("wrong-character session must be closed and not exposed (closed=%v)", f.closed)
	}
	if f.total() != 0 {
		t.Fatal("commands sent to wrong character")
	}
}

func TestIdentityReconnectIsReverified(t *testing.T) {
	good := newIDFake(constantStatus(statusSlotNamed("Walker")))
	bad := newIDFake(constantStatus(statusSlotNamed("Intruder")))
	// Connect attempts, 1-indexed: two transient failures, then a wrong
	// character, then (never reached) the right one.
	fakes := []*idFake{nil, nil, nil, bad, good}
	n := 0
	l := &LazyNavAdapter{charName: "Walker", connect: func(ctx context.Context) (*Session, error) {
		n++
		if fakes[n] == nil {
			return nil, context.DeadlineExceeded
		}
		return connectWithCaller(ctx, fakes[n])
	}}
	if _, err := l.Observe(context.Background()); err == nil { // n=1 transient
		t.Fatal("expected transient failure")
	}
	if _, err := l.Observe(context.Background()); err == nil { // n=2 transient
		t.Fatal("expected transient failure")
	}
	if _, err := l.Observe(context.Background()); err == nil { // n=3 wrong character
		t.Fatal("reconnect as the wrong character must fail")
	}
	if _, err := l.Observe(context.Background()); err == nil || n != 3 {
		t.Fatalf("must stay blocked without reconnecting: err=%v n=%d", err, n)
	}
	if bad.total() != 0 || good.total() != 0 {
		t.Fatal("no command may reach either session")
	}
}

func TestIdentityMidSessionChangeBlocksFurtherCommands(t *testing.T) {
	// call 0 is connect; calls 1.. are look/exits/moves.
	f := newIDFake(func(call int) map[string]any {
		if call >= 3 {
			return statusSlotNamed("Intruder")
		}
		return statusSlotNamed("Walker")
	})
	n := 0
	l := newIDLazy(f, "Walker", &n)
	if _, err := l.Observe(context.Background()); err != nil { // calls 1,2
		t.Fatal(err)
	}
	if err := l.Send(context.Background(), "move east"); err == nil { // call 3 reports another name
		t.Fatal("name change must fail")
	}
	before := f.total()
	if _, err := l.Observe(context.Background()); err == nil {
		t.Fatal("session must stay poisoned")
	}
	if err := l.Send(context.Background(), "move west"); err == nil {
		t.Fatal("session must stay poisoned")
	}
	if f.total() != before {
		t.Fatalf("commands sent after identity failure: %d -> %d", before, f.total())
	}
}

func TestIdentityMissingSlotAfterVerifiedConnectFailsClosed(t *testing.T) {
	f := newIDFake(func(call int) map[string]any {
		if call == 0 {
			return statusSlotNamed("Walker")
		}
		return nil
	})
	n := 0
	l := newIDLazy(f, "Walker", &n)
	if _, err := l.Observe(context.Background()); err == nil {
		t.Fatal("missing status in a command response must fail closed")
	}
	if f.total() != 1 {
		t.Fatalf("only the first probe may be sent, got %d", f.total())
	}
	if err := l.Send(context.Background(), "move east"); err == nil || len(f.sent()) != 0 {
		t.Fatalf("no movement after failure: %v %v", err, f.sent())
	}
}

func TestIdentityNotRequestedKeepsStandaloneBehaviour(t *testing.T) {
	f := newIDFake(nil) // no status slot at all; connect needs a login signal
	f.statusFor = func(call int) map[string]any {
		if call == 0 {
			return map[string]any{"known": true, "fresh": true, "seq": json.Number("1")}
		}
		return nil
	}
	n := 0
	l := newIDLazy(f, "", &n)
	defer l.Close()
	if _, err := l.Observe(context.Background()); err != nil {
		t.Fatalf("no expected character must not require a name: %v", err)
	}
	if err := l.Send(context.Background(), "move east"); err != nil {
		t.Fatal(err)
	}
}

func TestInvalidExpectedCharacterFailsClosed(t *testing.T) {
	for _, bad := range []string{" Walker", "Wal\nker", strings.Repeat("W", maxCharNameLen+1)} {
		f := newIDFake(constantStatus(statusSlotNamed("Walker")))
		n := 0
		l := newIDLazy(f, bad, &n)
		if _, err := l.Observe(context.Background()); err == nil || f.total() != 0 {
			t.Fatalf("invalid expected %q must fail closed (err=%v sent=%d)", bad, err, f.total())
		}
	}
}

func TestParseStatusSlotKeepsNameOnlyForIdentity(t *testing.T) {
	st, err := parseStatusSlot(map[string]any{"status": statusSlotNamed("Walker")})
	if err != nil || !st.NamePresent || st.Name != "Walker" || !st.GoldPresent {
		t.Fatalf("%+v %v", st, err)
	}
	if _, err := parseStatusSlot(map[string]any{"status": map[string]any{"known": true, "fresh": true,
		"seq": json.Number("1"), "value": map[string]any{"name": 7}}}); err == nil {
		t.Fatal("non-string name must be a protocol error")
	}
}
