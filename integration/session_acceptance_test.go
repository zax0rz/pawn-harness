package integration

// Session acceptance tests for milestone S1: a local durable session around the
// existing deterministic synthetic fixture.
//
// Scope and rules (see HANDOFF.md):
//   - Wire protocol only. Every request goes through the real `pawn` binary (a
//     fresh process per request) or the real `pawn-mcp` stdio server driven by
//     the official MCP Go SDK. Both transports must accept the same operation
//     names and request fields and must agree on results and error codes.
//   - No reference to any harness symbol that does not exist on the baseline.
//     Everything is expressed in JSON, so this file compiles against the
//     archived baseline and fails there because session.* does not exist yet.
//   - Hermetic: one private SQLite file per test inside t.TempDir(), no model
//     configuration, no provider, no network, no credentials.
//   - Request IDs, character IDs and expectations come from the S1 brief:
//     snapshot {session_id,character_id,status,revision,cursor,run_id?,run?},
//     status idle|active|paused|stopped, assign/intervene reuse the existing
//     requests, session.events is a per-session strictly ascending stream.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Wire vocabulary: existing v1 operations plus the additive S1 session operations.
const (
	opSessionStart  = "session.start"
	opSessionList   = "session.list"
	opSessionAttach = "session.attach"
	opSessionEvents = "session.events"
	opSessionPause  = "session.pause"
	opSessionResume = "session.resume"
	opSessionStop   = "session.stop"

	statusIdle    = "idle"
	statusActive  = "active"
	statusPaused  = "paused"
	statusStopped = "stopped"

	runBlocked   = "blocked"
	runSucceeded = "succeeded"

	codeInvalid     = "invalid"
	codeDenied      = "denied"
	codeConflict    = "conflict"
	codeUnavailable = "unavailable"
	// codeProtocol marks a transport-level MCP failure such as an unknown tool.
	codeProtocol = "protocol"

	objectiveBuyBread = "buy bread"
	fixtureSynthetic  = "synthetic_shop"
	policyFixture     = "fixture"
)

var (
	standaloneTools = []string{"capabilities", "assign", "observe", "intervene", "review", "events"}
	sessionTools    = []string{opSessionStart, opSessionList, opSessionAttach, opSessionEvents, opSessionPause, opSessionResume, opSessionStop}
	// Rejections whose exact code the brief leaves open accept either of these.
	stateRejection = []string{codeConflict, codeDenied}
)

// ---------------------------------------------------------------------------
// Build and environment
// ---------------------------------------------------------------------------

var sessionBinDir string

// buildSessionBinaries builds both executables once per test binary run into a
// private temporary directory that TestMain removes.
var buildSessionBinaries = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "pawn-session-acceptance-")
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	for _, name := range []string{"pawn", "pawn-mcp"} {
		cmd := exec.CommandContext(ctx, "go", "build", "-o", filepath.Join(dir, name), "../cmd/"+name)
		if out, err := cmd.CombinedOutput(); err != nil {
			_ = os.RemoveAll(dir)
			return "", fmt.Errorf("build %s: %v\n%s", name, err, out)
		}
	}
	sessionBinDir = dir
	return dir, nil
})

func TestMain(m *testing.M) {
	code := m.Run()
	if sessionBinDir != "" {
		_ = os.RemoveAll(sessionBinDir)
	}
	os.Exit(code)
}

// sessionEnv owns one hermetic database, the CLI wire and the current MCP wire.
type sessionEnv struct {
	t         *testing.T
	cli       *sessionWire
	mcp       *sessionWire // nil between disconnect and connect
	serverBin string
	server    *exec.Cmd // current pawn-mcp process
}

func newSessionEnv(t *testing.T) *sessionEnv {
	t.Helper()
	dir, err := buildSessionBinaries()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PAWN_DB", filepath.Join(t.TempDir(), "sessions.db"))
	t.Setenv("PAWN_MODEL_URL", "")
	t.Setenv("PAWN_MODEL_ID", "")
	t.Setenv("PAWN_GEMINI_API_KEY", "")
	t.Setenv("PAWN_DP_PROVIDER", "")
	t.Setenv("PAWN_DP_ROUTE", "")
	t.Setenv("PAWN_DP_MCP", "")
	t.Setenv("PAWN_DP_WORKER", "")
	t.Setenv("PAWN_DP_RUN", "")
	e := &sessionEnv{
		t:         t,
		cli:       &sessionWire{t: t, name: "cli", bin: filepath.Join(dir, "pawn")},
		serverBin: filepath.Join(dir, "pawn-mcp"),
	}
	t.Cleanup(func() { e.closeMCP(false) })
	e.connect()
	return e
}

// connect starts a brand-new pawn-mcp process and connects an MCP client to it.
func (e *sessionEnv) connect() {
	t := e.t
	t.Helper()
	cmd := exec.CommandContext(t.Context(), e.serverBin)
	client := mcp.NewClient(&mcp.Implementation{Name: "session-acceptance", Version: "1"}, nil)
	sess, err := client.Connect(t.Context(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatalf("mcp connect: %v", err)
	}
	e.server = cmd
	e.mcp = &sessionWire{t: t, name: "mcp", sess: sess}
}

// closeMCP closes the MCP client. With strict set (a mid-test restart, while the
// test context is still alive) the server process must exit cleanly on stdin EOF
// before Close returns. Without strict (end-of-test cleanup) a kill caused by the
// cancelled test context is expected and ignored.
func (e *sessionEnv) closeMCP(strict bool) {
	t := e.t
	t.Helper()
	if e.mcp == nil {
		return
	}
	sess, cmd := e.mcp.sess, e.server
	e.mcp, e.server = nil, nil
	err := sess.Close()
	if !strict {
		return
	}
	if err != nil {
		t.Errorf("mcp close: %v", err)
	}
	if cmd.ProcessState == nil || !cmd.ProcessState.Exited() {
		t.Errorf("pawn-mcp process did not exit after the client closed")
	}
}

// restart closes the MCP client, proves the server process exited, and starts a
// fresh server process against the same database.
func (e *sessionEnv) restart() {
	e.t.Helper()
	e.closeMCP(true)
	e.connect()
}

// ---------------------------------------------------------------------------
// Wires
// ---------------------------------------------------------------------------

type sessionWire struct {
	t    *testing.T
	name string
	bin  string             // CLI: the pawn binary
	sess *mcp.ClientSession // MCP: the current client session
}

type wireError struct {
	code   string
	detail string
	exit   int // CLI exit status
}

func (e *wireError) String() string { return e.code + ": " + e.detail }

func (w *sessionWire) send(op string, req object) (object, *wireError) {
	if w.sess == nil {
		return w.waitCLI(op, w.startCLI(op, req))
	}
	return w.sendMCP(op, req)
}

// startCLI spawns a real CLI process with the request on stdin, without waiting.
func (w *sessionWire) startCLI(op string, req object) *exec.Cmd {
	b, err := json.Marshal(req)
	if err != nil {
		w.t.Fatal(err)
	}
	cmd := exec.CommandContext(w.t.Context(), w.bin, op, "--json")
	cmd.Stdin = bytes.NewReader(b)
	cmd.Stdout = new(bytes.Buffer)
	if err := cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	return cmd
}

// waitCLI decodes exactly one stdout JSON line: a top-level result on exit 0,
// otherwise a sanitized {error:{code,message}} envelope with the documented status.
func (w *sessionWire) waitCLI(op string, cmd *exec.Cmd) (object, *wireError) {
	t := w.t
	t.Helper()
	err := cmd.Wait()
	out := cmd.Stdout.(*bytes.Buffer).Bytes()
	lines := bytes.Split(bytes.TrimSpace(out), []byte("\n"))
	if len(lines) != 1 || len(lines[0]) == 0 {
		t.Fatalf("%s via cli: expected exactly one JSON line on stdout, got %q (err %v)", op, out, err)
	}
	var got object
	if uErr := json.Unmarshal(lines[0], &got); uErr != nil {
		t.Fatalf("%s via cli: stdout is not a JSON object: %q (%v)", op, lines[0], uErr)
	}
	if env, ok := got["error"].(object); ok {
		if err == nil {
			t.Fatalf("%s via cli: error envelope with exit status 0: %s", op, lines[0])
		}
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("%s via cli: %v", op, err)
		}
		code, _ := env["code"].(string)
		msg, _ := env["message"].(string)
		if code == "" || msg == "" {
			t.Fatalf("%s via cli: malformed error envelope %s", op, lines[0])
		}
		return nil, &wireError{code: code, detail: msg, exit: exitErr.ExitCode()}
	}
	if err != nil {
		t.Fatalf("%s via cli: failed without a JSON error envelope: %v (stdout %q)", op, err, out)
	}
	return got, nil
}

func (w *sessionWire) sendMCP(op string, req object) (object, *wireError) {
	t := w.t
	t.Helper()
	res, err := w.sess.CallTool(t.Context(), &mcp.CallToolParams{Name: op, Arguments: req})
	if err != nil {
		return nil, &wireError{code: codeProtocol, detail: err.Error()}
	}
	if res.IsError {
		text := ""
		if len(res.Content) > 0 {
			if tc, ok := res.Content[0].(*mcp.TextContent); ok {
				text = tc.Text
			}
		}
		var env struct {
			Error *struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(text), &env) == nil && env.Error != nil && env.Error.Code != "" {
			return nil, &wireError{code: env.Error.Code, detail: env.Error.Message}
		}
		// SDK-level argument validation is an invalid-input rejection.
		return nil, &wireError{code: codeInvalid, detail: "non-envelope tool error: " + text}
	}
	if res.StructuredContent == nil {
		t.Fatalf("%s via mcp: success without top-level structured content: %+v", op, res.Content)
	}
	b, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var got object
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("%s via mcp: structured content is not an object: %s", op, b)
	}
	if _, ok := got["error"]; ok {
		t.Fatalf("%s via mcp: error object inside a success result: %s", op, b)
	}
	return got, nil
}

func exitCodeFor(code string) int {
	switch code {
	case codeInvalid:
		return 2
	case codeDenied:
		return 3
	case codeConflict:
		return 4
	case codeUnavailable:
		return 5
	}
	return -1
}

// ---------------------------------------------------------------------------
// JSON helpers
// ---------------------------------------------------------------------------

func reqString(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

func sameJSON(t *testing.T, what string, want, got any) {
	t.Helper()
	if reflect.DeepEqual(want, got) {
		return
	}
	t.Fatalf("%s:\n got %s\nwant %s", what, reqString(got), reqString(want))
}

func fieldString(t *testing.T, m object, key string) string {
	t.Helper()
	v, ok := m[key].(string)
	if !ok || strings.TrimSpace(v) == "" {
		t.Fatalf("missing or empty string field %q in %s", key, reqString(m))
	}
	return v
}

func fieldInt(t *testing.T, m object, key string) int64 {
	t.Helper()
	f, ok := m[key].(float64)
	if !ok || f != math.Trunc(f) || math.Abs(f) > 1<<53 {
		t.Fatalf("missing or non-integer field %q in %s", key, reqString(m))
	}
	return int64(f)
}

func fieldList(t *testing.T, m object, key string) []object {
	t.Helper()
	raw, ok := m[key].([]any)
	if !ok {
		t.Fatalf("field %q must be an array in %s", key, reqString(m))
	}
	out := make([]object, 0, len(raw))
	for _, item := range raw {
		obj, ok := item.(object)
		if !ok {
			t.Fatalf("field %q must hold objects, got %s", key, reqString(item))
		}
		out = append(out, obj)
	}
	return out
}

func stringFields(t *testing.T, v any) []string {
	t.Helper()
	raw, ok := v.([]any)
	if !ok {
		t.Fatalf("expected an array of strings, got %s", reqString(v))
	}
	var out []string
	for _, item := range raw {
		s, ok := item.(string)
		if !ok {
			t.Fatalf("expected an array of strings, got %s", reqString(v))
		}
		out = append(out, s)
	}
	return out
}

// with returns a copy of base with overrides applied; a nil override deletes the key.
func with(base object, overrides object) object {
	out := object{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range overrides {
		if v == nil {
			delete(out, k)
		} else {
			out[k] = v
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Environment helpers
// ---------------------------------------------------------------------------

func (e *sessionEnv) other(w *sessionWire) *sessionWire {
	if w == e.cli {
		return e.mcp
	}
	return e.cli
}

// ok performs a request that must succeed and returns its top-level result.
func (e *sessionEnv) ok(w *sessionWire, op string, req object) object {
	t := e.t
	t.Helper()
	got, werr := w.send(op, req)
	if werr == nil {
		return got
	}
	if werr.code == codeProtocol {
		t.Fatalf("%s %s via mcp: %s (session tools not registered?)", op, reqString(req), werr.detail)
	}
	t.Fatalf("%s %s via %s: unexpected error: %s", op, reqString(req), w.name, werr.String())
	return nil
}

// reject sends the request through both transports. Each must answer a sanitized
// error envelope with one of the allowed codes, the CLI exit status must match
// the documented mapping, and both transports must agree on the code.
// Rejected requests never mutate, so sending the request twice is safe.
func (e *sessionEnv) reject(op string, req object, allowed ...string) string {
	t := e.t
	t.Helper()
	var first string
	for _, w := range []*sessionWire{e.cli, e.mcp} {
		got, werr := w.send(op, req)
		if werr == nil {
			t.Fatalf("%s %s via %s: expected rejection, got %s", op, reqString(req), w.name, reqString(got))
		}
		if werr.code == codeProtocol {
			t.Fatalf("%s %s via %s: %s (session tools not registered?)", op, reqString(req), w.name, werr.detail)
		}
		if !slices.Contains(allowed, werr.code) {
			t.Fatalf("%s %s via %s: error code %q, want one of %v (%s)", op, reqString(req), w.name, werr.code, allowed, werr.detail)
		}
		if w == e.cli && werr.exit != exitCodeFor(werr.code) {
			t.Fatalf("%s via cli: exit status %d does not match error code %q", op, werr.exit, werr.code)
		}
		if first == "" {
			first = werr.code
		} else if first != werr.code {
			t.Fatalf("%s %s: cli and mcp disagree on the error code: %q vs %q", op, reqString(req), first, werr.code)
		}
	}
	return first
}

// raceCLI starts one CLI process per request at once and waits for all of them.
// It returns the successful results and requires every other process to exit 4 (conflict).
func (e *sessionEnv) raceCLI(op string, reqs []object) []object {
	t := e.t
	t.Helper()
	var cmds []*exec.Cmd
	for _, req := range reqs {
		cmd := e.cli.startCLI(op, req)
		cmds = append(cmds, cmd)
	}
	var winners []object
	for i, cmd := range cmds {
		got, werr := e.cli.waitCLI(op, cmd)
		switch {
		case werr == nil:
			winners = append(winners, got)
		case werr.code == codeConflict && werr.exit == 4:
		default:
			t.Errorf("%s #%d: expected success or conflict, got %s", op, i, werr.String())
		}
	}
	return winners
}

// ---------------------------------------------------------------------------
// Snapshot, listing and events
// ---------------------------------------------------------------------------

type sessionSnapshot struct {
	raw    object
	id     string
	char   string
	status string
	rev    int64
	cursor int64
	runID  string
	run    object
}

func parseSnapshot(t *testing.T, got object) sessionSnapshot {
	t.Helper()
	s := sessionSnapshot{
		raw:    got,
		id:     fieldString(t, got, "session_id"),
		char:   fieldString(t, got, "character_id"),
		status: fieldString(t, got, "status"),
	}
	switch s.status {
	case statusIdle, statusActive, statusPaused, statusStopped:
	default:
		t.Fatalf("unknown session status %q in %s", s.status, reqString(got))
	}
	s.rev = fieldInt(t, got, "revision")
	if s.rev < 1 {
		t.Fatalf("session revision must be positive: %s", reqString(got))
	}
	s.cursor = fieldInt(t, got, "cursor")
	if s.cursor < 0 {
		t.Fatalf("session cursor must be non-negative: %s", reqString(got))
	}
	if v, ok := got["run_id"]; ok && v != nil {
		s.runID, ok = v.(string)
		if !ok {
			t.Fatalf("run_id must be a string: %s", reqString(got))
		}
	}
	if v, ok := got["run"]; ok && v != nil {
		s.run, ok = v.(object)
		if !ok {
			t.Fatalf("run must be an object: %s", reqString(got))
		}
	}
	if (s.runID == "") != (s.run == nil) {
		t.Fatalf("run_id and run must be present together: %s", reqString(got))
	}
	if s.run != nil {
		if rid := fieldString(t, s.run, "run_id"); rid != s.runID {
			t.Fatalf("run_id %q does not match run.run_id %q", s.runID, rid)
		}
	}
	return s
}

func (e *sessionEnv) attach(w *sessionWire, id string) sessionSnapshot {
	e.t.Helper()
	return parseSnapshot(e.t, e.ok(w, opSessionAttach, object{"session_id": id}))
}

// listing reads session.list into a map keyed by session ID.
func (e *sessionEnv) listing(w *sessionWire) map[string]object {
	t := e.t
	t.Helper()
	res := e.ok(w, opSessionList, object{})
	out := map[string]object{}
	for _, item := range fieldList(t, res, "sessions") {
		s := parseSnapshot(t, item)
		if _, dup := out[s.id]; dup {
			t.Fatalf("session %q listed twice", s.id)
		}
		out[s.id] = item
	}
	return out
}

func (e *sessionEnv) listIDs(w *sessionWire) []string {
	ids := []string{}
	for id := range e.listing(w) {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// events reads the durable session stream strictly after the position, following
// bounded pages when the implementation caps the page size.
func (e *sessionEnv) events(w *sessionWire, id string, after int64) []object {
	t := e.t
	t.Helper()
	var all []object
	cur := after
	for page := 0; page < 1000; page++ {
		res := e.ok(w, opSessionEvents, object{"session_id": id, "after": cur})
		if sid, ok := res["session_id"]; ok && sid != id {
			t.Fatalf("session.events answered for %v, asked for %q", sid, id)
		}
		for _, item := range fieldList(t, res, "events") {
			seq := fieldInt(t, item, "seq")
			fieldString(t, item, "type")
			if seq <= cur {
				t.Fatalf("session event seq %d is not after %d: %s", seq, cur, reqString(item))
			}
			if len(all) > 0 && seq <= fieldInt(t, all[len(all)-1], "seq") {
				t.Fatalf("session events are not strictly ascending: %s", reqString(item))
			}
			all = append(all, item)
		}
		if more, _ := res["has_more"].(bool); !more {
			return all
		}
		next := fieldInt(t, res, "next_cursor")
		if next <= cur {
			t.Fatalf("session.events next_cursor %d did not advance past %d", next, cur)
		}
		cur = next
	}
	t.Fatalf("session.events paging did not terminate for %q", id)
	return nil
}

func eventRunID(ev object) string {
	if v, ok := ev["run_id"].(string); ok {
		return v
	}
	if data, ok := ev["data"].(object); ok {
		if v, ok := data["run_id"].(string); ok {
			return v
		}
	}
	return ""
}

func referencesRun(evs []object, runID string) bool {
	for _, ev := range evs {
		if eventRunID(ev) == runID {
			return true
		}
	}
	return false
}

// assertConsistent requires that both transports attach the identical snapshot,
// that it equals its session.list entry, and that the cursor is the latest
// session event sequence.
func (e *sessionEnv) assertConsistent(s sessionSnapshot) {
	e.t.Helper()
	sameJSON(e.t, "session.attach via cli", s.raw, e.attach(e.cli, s.id).raw)
	sameJSON(e.t, "session.attach via mcp", s.raw, e.attach(e.mcp, s.id).raw)
	sameJSON(e.t, "session.list entry via cli", s.raw, e.listing(e.cli)[s.id])
	sameJSON(e.t, "session.list entry via mcp", s.raw, e.listing(e.mcp)[s.id])
	if latest := e.latestSeq(s.id); latest != s.cursor {
		e.t.Fatalf("cursor is %d but the latest session event seq is %d: %s", s.cursor, latest, reqString(s.raw))
	}
}

func (e *sessionEnv) latestSeq(id string) int64 {
	evs := e.events(e.cli, id, 0)
	if len(evs) == 0 {
		return 0
	}
	return fieldInt(e.t, evs[len(evs)-1], "seq")
}

// ---------------------------------------------------------------------------
// Domain helpers
// ---------------------------------------------------------------------------

// start begins a session, replays the request through the other transport and
// verifies the idle snapshot.
func (e *sessionEnv) start(w *sessionWire, requestID, character string) sessionSnapshot {
	t := e.t
	t.Helper()
	req := object{"request_id": requestID, "character_id": character}
	s := parseSnapshot(t, e.ok(w, opSessionStart, req))
	if s.char != character || s.status != statusIdle || s.runID != "" {
		t.Fatalf("a new session must be idle without a run for %q: %s", character, reqString(s.raw))
	}
	sameJSON(t, "session.start exact retry", s.raw, e.ok(e.other(w), opSessionStart, req))
	e.assertConsistent(s)
	return s
}

// assign issues the existing assign request bound to the session at its current revision.
func (e *sessionEnv) assign(w *sessionWire, requestID string, s sessionSnapshot) object {
	t := e.t
	t.Helper()
	req := object{
		"request_id":                requestID,
		"character_id":              s.char,
		"objective":                 objectiveBuyBread,
		"max_decisions":             3,
		"session_id":                s.id,
		"expected_session_revision": s.rev,
	}
	run := e.ok(w, "assign", req)
	rid := fieldString(t, run, "run_id")
	if rid == s.id {
		t.Fatalf("run_id must differ from the session id %q", s.id)
	}
	if run["status"] != runBlocked || run["character_id"] != s.char || run["policy"] != policyFixture || run["fixture"] != fixtureSynthetic {
		t.Fatalf("session assign must use the fixed synthetic fixture: %s", reqString(run))
	}
	if mid, ok := run["model_id"].(string); ok && mid != "" {
		t.Fatalf("session run must not pin a model: %s", reqString(run))
	}
	if run["commands"] != float64(0) || run["revision"] != float64(1) {
		t.Fatalf("a fresh run must start at revision 1 without commands: %s", reqString(run))
	}
	state, ok := run["state"].(object)
	if !ok || state["gold_known"] != false || state["bread"] != float64(0) {
		t.Fatalf("a fresh run must start from the initial shop state: %s", reqString(run))
	}
	return run
}

// command issues session.pause/resume/stop at the snapshot's revision, replays it
// through the other transport and verifies monotonic revision and cursor.
func (e *sessionEnv) command(w *sessionWire, op, requestID string, s sessionSnapshot) sessionSnapshot {
	t := e.t
	t.Helper()
	req := object{"session_id": s.id, "request_id": requestID, "expected_revision": s.rev}
	got := parseSnapshot(t, e.ok(w, op, req))
	if got.id != s.id || got.char != s.char {
		t.Fatalf("%s answered for another session: %s", op, reqString(got.raw))
	}
	if got.rev <= s.rev || got.cursor <= s.cursor {
		t.Fatalf("%s must advance revision and cursor: %s -> %s", op, reqString(s.raw), reqString(got.raw))
	}
	if got.runID != s.runID {
		t.Fatalf("%s must keep the current or last assignment: %s -> %s", op, reqString(s.raw), reqString(got.raw))
	}
	if op != opSessionStop && !reflect.DeepEqual(got.run, s.run) {
		t.Fatalf("%s must not alter the run: %s -> %s", op, reqString(s.raw), reqString(got.raw))
	}
	sameJSON(t, op+" exact retry", got.raw, e.ok(e.other(w), op, req))
	e.assertConsistent(got)
	return got
}

func (e *sessionEnv) intervene(w *sessionWire, requestID string, run object, gold int) object {
	return e.ok(w, "intervene", object{"run_id": run["run_id"], "request_id": requestID, "expected_revision": run["revision"], "gold": gold})
}

func (e *sessionEnv) observe(w *sessionWire, runID string) object {
	return e.ok(w, "observe", object{"run_id": runID})
}

func (e *sessionEnv) toolNames() []string {
	t := e.t
	t.Helper()
	res, err := e.mcp.sess.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for {
		for _, tool := range res.Tools {
			names = append(names, tool.Name)
		}
		if res.NextCursor == "" {
			break
		}
		if res, err = e.mcp.sess.ListTools(t.Context(), &mcp.ListToolsParams{Cursor: res.NextCursor}); err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(names)
	return names
}

// expectStatus checks the status of a listed session.
func (e *sessionEnv) expectStatus(w *sessionWire, id, status string) {
	t := e.t
	t.Helper()
	if got := fieldString(t, e.listing(w)[id], "status"); got != status {
		t.Fatalf("session %q is %q, want %q", id, got, status)
	}
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

// Capabilities advertise sessions.v1 additively, the MCP server lists the seven
// session tools next to the existing six, and the standalone run API plus runs
// persisted before any session existed stay usable and unchanged.
func TestSessionAcceptanceCapabilitiesAdvertiseSessionsAndKeepStandaloneAPI(t *testing.T) {
	e := newSessionEnv(t)

	legacy := object{"request_id": "legacy-1", "character_id": "scout", "objective": objectiveBuyBread, "max_decisions": 3}
	run := e.ok(e.cli, "assign", legacy)
	runID := fieldString(t, run, "run_id")
	if run["status"] != runBlocked {
		t.Fatalf("standalone assign changed: %s", reqString(run))
	}
	sameJSON(t, "standalone assign retry via mcp", run, e.ok(e.mcp, "assign", legacy))
	legacyObserve := e.observe(e.cli, runID)
	legacyReview := e.ok(e.cli, "review", object{"run_id": runID})
	legacyEvents := e.ok(e.cli, "events", object{"run_id": runID, "after": 0})

	caps := e.ok(e.cli, "capabilities", object{})
	sameJSON(t, "capabilities via mcp", caps, e.ok(e.mcp, "capabilities", object{}))
	if caps["schema_version"] != float64(1) || caps["fixture"] != fixtureSynthetic {
		t.Fatalf("capabilities v1 fields changed: %s", reqString(caps))
	}
	ops := stringFields(t, caps["operations"])
	for _, op := range standaloneTools {
		if !slices.Contains(ops, op) {
			t.Fatalf("capabilities dropped existing operation %q: %v", op, ops)
		}
	}
	if !strings.Contains(reqString(caps), `"sessions.v1"`) {
		t.Fatalf("capabilities must additively advertise sessions.v1: %s", reqString(caps))
	}

	tools := e.toolNames()
	for _, name := range slices.Concat(standaloneTools, sessionTools) {
		if !slices.Contains(tools, name) {
			t.Fatalf("MCP server does not list tool %q: %v", name, tools)
		}
	}

	// A session coexists with the standalone API; stop is allowed from idle.
	s := e.start(e.cli, "start-hero", "hero")
	stopped := e.command(e.mcp, opSessionStop, "stop-hero", s)
	if stopped.status != statusStopped {
		t.Fatalf("stop from idle must yield stopped: %s", reqString(stopped.raw))
	}

	// Old persisted runs remain usable and unchanged through both transports.
	sameJSON(t, "legacy observe", legacyObserve, e.observe(e.mcp, runID))
	sameJSON(t, "legacy review", legacyReview, e.ok(e.mcp, "review", object{"run_id": runID}))
	sameJSON(t, "legacy events", legacyEvents, e.ok(e.mcp, "events", object{"run_id": runID, "after": 0}))
	if referencesRun(e.events(e.cli, s.id, 0), runID) {
		t.Fatalf("session events must not reference a standalone run")
	}

	// The standalone API still starts new runs, and they are not sessions.
	fresh := e.ok(e.mcp, "assign", object{"request_id": "legacy-2", "character_id": "scout", "objective": objectiveBuyBread})
	if fieldString(t, fresh, "run_id") == runID {
		t.Fatalf("standalone assign returned the old run")
	}
	if ids := e.listIDs(e.cli); !reflect.DeepEqual(ids, []string{s.id}) {
		t.Fatalf("session.list must contain exactly the one session, got %v", ids)
	}
}

// session.start returns a valid idle snapshot, is idempotent per request ID,
// rejects a changed payload under the same request ID, allows one open session
// per character, and the read operations agree across transports and cursor.
func TestSessionAcceptanceStartAttachListAndOneOpenSessionPerCharacter(t *testing.T) {
	e := newSessionEnv(t)

	s1 := e.start(e.cli, "start-alpha-1", "alpha")

	e.reject(opSessionStart, object{"request_id": "start-alpha-1", "character_id": "omega"}, codeConflict)
	e.assertConsistent(s1)

	// Another open session for the same character is rejected without changes.
	e.reject(opSessionStart, object{"request_id": "start-alpha-2", "character_id": "alpha"}, stateRejection...)
	e.assertConsistent(s1)

	// A different character is independent.
	s2 := e.start(e.mcp, "start-beta-1", "beta")
	if s2.id == s1.id {
		t.Fatalf("session ids collide")
	}

	// session.list includes both sessions, identically through both transports.
	want := []string{s1.id, s2.id}
	slices.Sort(want)
	if ids := e.listIDs(e.cli); !reflect.DeepEqual(ids, want) {
		t.Fatalf("session.list via cli = %v, want %v", ids, want)
	}
	sameJSON(t, "session.list via mcp", e.listing(e.cli), e.listing(e.mcp))

	// Unknown sessions are invalid input.
	e.reject(opSessionAttach, object{"session_id": "nope"}, codeInvalid)
	e.reject(opSessionEvents, object{"session_id": "nope", "after": 0}, codeInvalid)

	// Cursor reads: after=0 from the start, after=cursor is an empty array,
	// and a position past the cursor is impossible.
	all := e.events(e.cli, s1.id, 0)
	sameJSON(t, "session.events via mcp", all, e.events(e.mcp, s1.id, 0))
	if len(all) == 0 {
		t.Fatalf("a started session must have durable events")
	}
	if latest := fieldInt(t, all[len(all)-1], "seq"); latest != s1.cursor {
		t.Fatalf("cursor %d is not the latest session event seq %d", s1.cursor, latest)
	}
	empty := e.ok(e.cli, opSessionEvents, object{"session_id": s1.id, "after": s1.cursor})
	if events := fieldList(t, empty, "events"); len(events) != 0 {
		t.Fatalf("reading after the cursor must be empty: %s", reqString(empty))
	}
	sameJSON(t, "empty page via mcp", empty, e.ok(e.mcp, opSessionEvents, object{"session_id": s1.id, "after": s1.cursor}))
	e.reject(opSessionEvents, object{"session_id": s1.id, "after": s1.cursor + 1}, codeInvalid, codeConflict)
	e.reject(opSessionEvents, object{"session_id": s1.id, "after": -1}, codeInvalid)
	e.assertConsistent(s1)
	e.assertConsistent(s2)
}

// A session-bound assign returns the existing RunState, moves the session to
// active, allows exactly one nonterminal assignment, returns to idle when the
// run ends, and starts further independent runs that leave old runs reviewable.
func TestSessionAcceptanceAssignRunsSequentiallyAndReturnsSessionToIdle(t *testing.T) {
	e := newSessionEnv(t)

	s0 := e.start(e.cli, "start-scout", "scout")
	run1 := e.assign(e.cli, "assign-1", s0)
	runID1 := fieldString(t, run1, "run_id")
	sameJSON(t, "assign exact retry via mcp", run1, e.ok(e.mcp, "assign", object{
		"request_id": "assign-1", "character_id": "scout", "objective": objectiveBuyBread, "max_decisions": 3,
		"session_id": s0.id, "expected_session_revision": s0.rev,
	}))
	s1 := e.attach(e.mcp, s0.id)
	if s1.status != statusActive || s1.runID != runID1 || !reflect.DeepEqual(s1.run, run1) {
		t.Fatalf("assign must make the session active with the new run: %s", reqString(s1.raw))
	}
	if s1.rev <= s0.rev || s1.cursor <= s0.cursor {
		t.Fatalf("assign must advance the session: %s -> %s", reqString(s0.raw), reqString(s1.raw))
	}
	e.assertConsistent(s1)
	if !referencesRun(e.events(e.cli, s0.id, 0), runID1) {
		t.Fatalf("session events must reference the assigned run")
	}
	sameJSON(t, "observe after assign", run1, e.observe(e.cli, runID1))

	// One nonterminal assignment: a second run cannot start while the first is open.
	e.reject("assign", object{"request_id": "assign-2", "character_id": "scout", "objective": objectiveBuyBread,
		"session_id": s0.id, "expected_session_revision": s1.rev}, stateRejection...)
	sameJSON(t, "session after rejected assign", s1.raw, e.attach(e.cli, s0.id).raw)

	// The ended run returns the session to idle, keeping the last run.
	done := e.intervene(e.mcp, "gold-1", run1, 5)
	if done["status"] != runSucceeded || done["commands"] != float64(1) {
		t.Fatalf("expected one purchase: %s", reqString(done))
	}
	sameJSON(t, "observe after intervene", done, e.observe(e.cli, runID1))
	s2 := e.attach(e.cli, s0.id)
	if s2.status != statusIdle || s2.runID != runID1 || !reflect.DeepEqual(s2.run, done) {
		t.Fatalf("an ended run must return the session to idle with the last run: %s", reqString(s2.raw))
	}
	if s2.rev <= s1.rev || s2.cursor <= s1.cursor {
		t.Fatalf("ending the run must advance the session: %s -> %s", reqString(s1.raw), reqString(s2.raw))
	}
	e.assertConsistent(s2)
	review1 := e.ok(e.cli, "review", object{"run_id": runID1})
	events1 := e.ok(e.cli, "events", object{"run_id": runID1, "after": 0})

	// A new run in the same session is a fresh, independent fixture.
	run2 := e.assign(e.mcp, "assign-3", s2)
	runID2 := fieldString(t, run2, "run_id")
	if runID2 == runID1 || runID2 == s0.id {
		t.Fatalf("the second run must have its own id: %q", runID2)
	}
	sameJSON(t, "second run starts without carryover", with(run1, object{"run_id": nil}), with(run2, object{"run_id": nil}))
	s3 := e.attach(e.cli, s0.id)
	if s3.status != statusActive || s3.runID != runID2 || !reflect.DeepEqual(s3.run, run2) {
		t.Fatalf("the second run must make the session active again: %s", reqString(s3.raw))
	}
	e.assertConsistent(s3)

	// Old runs stay reviewable and unchanged while the session moved on.
	sameJSON(t, "old run observe", done, e.observe(e.mcp, runID1))
	sameJSON(t, "old run review", review1, e.ok(e.mcp, "review", object{"run_id": runID1}))
	sameJSON(t, "old run events", events1, e.ok(e.mcp, "events", object{"run_id": runID1, "after": 0}))

	// The session stream spans both runs with run references, strictly ascending.
	all := e.events(e.cli, s0.id, 0)
	sameJSON(t, "session.events via mcp", all, e.events(e.mcp, s0.id, 0))
	if !referencesRun(all, runID1) || !referencesRun(all, runID2) {
		t.Fatalf("session events must preserve references to both runs")
	}
	for _, ev := range all {
		if eventRunID(ev) == runID2 && fieldInt(t, ev, "seq") <= s2.cursor {
			t.Fatalf("run 2 events must come after the idle transition: %s", reqString(ev))
		}
	}
	tail := e.events(e.mcp, s0.id, s2.cursor)
	if !referencesRun(tail, runID2) {
		t.Fatalf("events after the idle cursor must reference the new run")
	}
}

// Session-bound assign rejects a mismatched character, a stale or missing
// revision, an unknown session and external policies, and never mutates on
// rejection. An exact retry replays before any stale check.
func TestSessionAcceptanceAssignRejectsStaleMismatchedAndExternalPolicies(t *testing.T) {
	e := newSessionEnv(t)

	a := e.start(e.cli, "start-alpha", "alpha")
	b := e.start(e.mcp, "start-beta", "beta")
	base := object{"request_id": "x", "character_id": "alpha", "objective": objectiveBuyBread, "session_id": a.id, "expected_session_revision": a.rev}

	e.reject("assign", with(base, object{"request_id": "mis-char", "character_id": "beta"}), stateRejection...)
	e.reject("assign", with(base, object{"request_id": "stale", "expected_session_revision": a.rev + 7}), codeConflict)
	e.reject("assign", with(base, object{"request_id": "zero", "expected_session_revision": 0}), codeInvalid)
	e.reject("assign", with(base, object{"request_id": "missing", "expected_session_revision": nil}), codeInvalid)
	e.reject("assign", with(base, object{"request_id": "model", "policy": "model"}), codeDenied, codeInvalid)
	e.reject("assign", with(base, object{"request_id": "nosess", "session_id": "nope"}), codeInvalid)
	e.assertConsistent(a)
	e.assertConsistent(b)

	// Valid assignment, then idempotency before stale checks once the session advanced.
	req := with(base, object{"request_id": "ok"})
	run := e.ok(e.cli, "assign", req)
	s1 := e.attach(e.cli, a.id)
	paused := e.command(e.cli, opSessionPause, "pause-1", s1)
	sameJSON(t, "assign retry after the session advanced", run, e.ok(e.mcp, "assign", req))
	e.reject("assign", with(req, object{"max_decisions": 4}), codeConflict)
	e.assertConsistent(paused)

	// A paused session is not idle, so it accepts no assignment.
	e.reject("assign", with(base, object{"request_id": "paused", "expected_session_revision": paused.rev}), stateRejection...)
	e.assertConsistent(paused)
	e.assertConsistent(b)
}

// Pause is valid from active, resume from paused, stop from idle/active/paused;
// everything fails closed on a stopped session; a paused session freezes its run
// against standalone intervene; resume alone sends no new command; stopped
// sessions are retained and release the character.
func TestSessionAcceptancePauseResumeStopStateMachine(t *testing.T) {
	e := newSessionEnv(t)

	s := e.start(e.cli, "start-scout", "scout")
	// Idle: pause and resume are invalid transitions.
	e.reject(opSessionPause, object{"session_id": s.id, "request_id": "pause-idle", "expected_revision": s.rev}, stateRejection...)
	e.reject(opSessionResume, object{"session_id": s.id, "request_id": "resume-idle", "expected_revision": s.rev}, stateRejection...)
	sameJSON(t, "idle session after rejections", s.raw, e.attach(e.mcp, s.id).raw)

	run := e.assign(e.cli, "assign-1", s)
	runID := fieldString(t, run, "run_id")
	s1 := e.attach(e.cli, s.id)
	if s1.status != statusActive {
		t.Fatalf("assigned session must be active: %s", reqString(s1.raw))
	}
	e.reject(opSessionResume, object{"session_id": s.id, "request_id": "resume-active", "expected_revision": s1.rev}, stateRejection...)

	// Pause an active session.
	paused := e.command(e.mcp, opSessionPause, "pause-1", s1)
	if paused.status != statusPaused {
		t.Fatalf("pause must yield paused: %s", reqString(paused.raw))
	}
	e.reject(opSessionPause, object{"session_id": s.id, "request_id": "pause-2", "expected_revision": paused.rev}, stateRejection...)

	// No standalone mutation bypass of pause: the run is frozen.
	e.reject("intervene", object{"run_id": runID, "request_id": "gold-paused", "expected_revision": run["revision"], "gold": 5}, stateRejection...)
	sameJSON(t, "run while paused", run, e.observe(e.cli, runID))
	sameJSON(t, "session after rejected intervene", paused.raw, e.attach(e.mcp, s.id).raw)

	// Resume returns to active without sending any new command.
	before := e.ok(e.cli, "review", object{"run_id": runID})
	resumed := e.command(e.cli, opSessionResume, "resume-1", paused)
	if resumed.status != statusActive {
		t.Fatalf("resume must yield active: %s", reqString(resumed.raw))
	}
	sameJSON(t, "run trace after resume", before, e.ok(e.mcp, "review", object{"run_id": runID}))
	sameJSON(t, "run state after resume", run, e.observe(e.mcp, runID))

	// Stop from active cancels the pending work.
	stopped := e.command(e.cli, opSessionStop, "stop-1", resumed)
	if stopped.status != statusStopped {
		t.Fatalf("stop must yield stopped: %s", reqString(stopped.raw))
	}
	for _, tc := range []struct {
		op  string
		req object
	}{
		{opSessionPause, object{"session_id": s.id, "request_id": "pause-stopped", "expected_revision": stopped.rev}},
		{opSessionResume, object{"session_id": s.id, "request_id": "resume-stopped", "expected_revision": stopped.rev}},
		{opSessionStop, object{"session_id": s.id, "request_id": "stop-stopped", "expected_revision": stopped.rev}},
		{"assign", object{"request_id": "assign-stopped", "character_id": "scout", "objective": objectiveBuyBread, "session_id": s.id, "expected_session_revision": stopped.rev}},
	} {
		e.reject(tc.op, tc.req, stateRejection...)
	}
	e.reject("intervene", object{"run_id": runID, "request_id": "gold-stopped", "expected_revision": run["revision"], "gold": 5}, stateRejection...)
	// Stop cancels the pending work: the run may stay blocked or be ended, but it
	// must match the snapshot and must never advance.
	sameJSON(t, "run after stop", stopped.run, e.observe(e.mcp, runID))
	sameJSON(t, "stopped session after rejections", stopped.raw, e.attach(e.cli, s.id).raw)
	e.expectStatus(e.cli, s.id, statusStopped)
	e.expectStatus(e.mcp, s.id, statusStopped)

	// A stopped session no longer holds the character.
	fresh := e.start(e.mcp, "start-scout-2", "scout")
	if fresh.id == s.id {
		t.Fatalf("a new session must have a new id")
	}

	// Stop is allowed from paused.
	p := e.start(e.cli, "start-priest", "priest")
	pr := e.assign(e.cli, "assign-priest", p)
	ps := e.attach(e.mcp, p.id)
	pp := e.command(e.mcp, opSessionPause, "pause-priest", ps)
	pst := e.command(e.cli, opSessionStop, "stop-priest", pp)
	if pst.status != statusStopped || pst.runID != fieldString(t, pr, "run_id") {
		t.Fatalf("stop from paused must keep the last run: %s", reqString(pst.raw))
	}
}

// Exact retries of session commands replay the original snapshot even when the
// revision they carry is now stale or the session is stopped; the same request
// ID with any changed payload, or under another operation, conflicts; stale or
// invalid revisions with fresh IDs are rejected without changing anything.
func TestSessionAcceptanceSessionCommandIdempotencyBeforeStaleChecks(t *testing.T) {
	e := newSessionEnv(t)

	s := e.start(e.cli, "start-scout", "scout")
	other := e.start(e.mcp, "start-other", "other")
	run := e.assign(e.cli, "assign-1", s)
	s1 := e.attach(e.mcp, s.id)

	pauseReq := object{"session_id": s.id, "request_id": "p1", "expected_revision": s1.rev}
	paused := e.ok(e.cli, opSessionPause, pauseReq)
	sameJSON(t, "pause retry via mcp with stale revision", paused, e.ok(e.mcp, opSessionPause, pauseReq))
	sameJSON(t, "pause retry via cli", paused, e.ok(e.cli, opSessionPause, pauseReq))
	e.assertConsistent(parseSnapshot(t, paused))

	e.reject(opSessionPause, with(pauseReq, object{"expected_revision": s1.rev + 1}), codeConflict)
	e.reject(opSessionPause, with(pauseReq, object{"session_id": other.id}), codeConflict)
	e.reject(opSessionResume, with(pauseReq, object{"session_id": s.id}), codeConflict)
	e.reject(opSessionResume, object{"session_id": s.id, "request_id": "r-stale", "expected_revision": s1.rev}, codeConflict)
	e.reject(opSessionResume, object{"session_id": s.id, "request_id": "r-zero", "expected_revision": 0}, codeInvalid)
	e.reject(opSessionResume, object{"session_id": s.id, "request_id": "r-unknown", "expected_revision": s1.rev + 100}, codeConflict)
	e.assertConsistent(parseSnapshot(t, paused))
	e.assertConsistent(other)

	resumeReq := object{"session_id": s.id, "request_id": "r1", "expected_revision": fieldInt(t, paused, "revision")}
	resumed := e.ok(e.mcp, opSessionResume, resumeReq)
	sameJSON(t, "resume retry via cli", resumed, e.ok(e.cli, opSessionResume, resumeReq))
	e.assertConsistent(parseSnapshot(t, resumed))

	stopReq := object{"session_id": s.id, "request_id": "s1", "expected_revision": fieldInt(t, resumed, "revision")}
	stopped := e.ok(e.cli, opSessionStop, stopReq)
	before := len(e.events(e.cli, s.id, 0))
	sameJSON(t, "stop retry via mcp on a stopped session", stopped, e.ok(e.mcp, opSessionStop, stopReq))
	sameJSON(t, "stop retry via cli on a stopped session", stopped, e.ok(e.cli, opSessionStop, stopReq))
	if after := len(e.events(e.cli, s.id, 0)); after != before {
		t.Fatalf("retries must not append session events: %d -> %d", before, after)
	}
	e.assertConsistent(parseSnapshot(t, stopped))
	e.reject(opSessionStop, with(stopReq, object{"expected_revision": fieldInt(t, resumed, "revision") + 1}), codeConflict)
	e.assertConsistent(parseSnapshot(t, stopped))

	// Request IDs are shared across mutations: reusing the assign ID for an
	// intervene, even with a matching run and revision, conflicts.
	e.reject("intervene", object{"run_id": run["run_id"], "request_id": "assign-1", "expected_revision": run["revision"], "gold": 5}, codeConflict)
}

// Two characters' sessions are fully isolated: mutations of one never touch the
// other's snapshot, run or event stream, and one session cannot run the other's
// character.
func TestSessionAcceptanceCrossCharacterIsolation(t *testing.T) {
	e := newSessionEnv(t)

	a := e.start(e.cli, "start-alpha", "alpha")
	b := e.start(e.mcp, "start-beta", "beta")
	runA := e.assign(e.cli, "assign-alpha", a)
	runB := e.assign(e.mcp, "assign-beta", b)
	idA, idB := fieldString(t, runA, "run_id"), fieldString(t, runB, "run_id")
	if idA == idB {
		t.Fatalf("runs must be distinct")
	}
	sA := e.attach(e.cli, a.id)
	sB := e.attach(e.mcp, b.id)
	if sA.status != statusActive || sB.status != statusActive {
		t.Fatalf("both sessions must be active: %s %s", reqString(sA.raw), reqString(sB.raw))
	}

	// Pause alpha only: beta keeps moving, alpha's run is frozen.
	pausedA := e.command(e.cli, opSessionPause, "pause-alpha", sA)
	sameJSON(t, "beta after alpha paused", sB.raw, e.attach(e.cli, b.id).raw)
	doneB := e.intervene(e.cli, "gold-beta", runB, 5)
	if doneB["status"] != runSucceeded {
		t.Fatalf("beta's run must still be mutable: %s", reqString(doneB))
	}
	e.reject("intervene", object{"run_id": idA, "request_id": "gold-alpha-paused", "expected_revision": runA["revision"], "gold": 5}, stateRejection...)
	sameJSON(t, "alpha run while paused", runA, e.observe(e.mcp, idA))
	sameJSON(t, "alpha after rejected intervene", pausedA.raw, e.attach(e.mcp, a.id).raw)

	// Neither session accepts the other's character.
	e.reject("assign", object{"request_id": "assign-cross", "character_id": "beta", "objective": objectiveBuyBread, "session_id": a.id, "expected_session_revision": pausedA.rev}, stateRejection...)
	e.reject("assign", object{"request_id": "assign-cross", "character_id": "alpha", "objective": objectiveBuyBread, "session_id": b.id, "expected_session_revision": e.attach(e.cli, b.id).rev}, stateRejection...)

	// Resume alpha; its run continues from the untouched revision.
	resumedA := e.command(e.mcp, opSessionResume, "resume-alpha", pausedA)
	if resumedA.status != statusActive {
		t.Fatalf("resume must yield active: %s", reqString(resumedA.raw))
	}
	doneA := e.intervene(e.mcp, "gold-alpha", runA, 5)
	if doneA["status"] != runSucceeded {
		t.Fatalf("alpha's run must complete after resume: %s", reqString(doneA))
	}
	sBdone := e.attach(e.cli, b.id)
	if sBdone.status != statusIdle || !reflect.DeepEqual(sBdone.run, doneB) {
		t.Fatalf("beta must be idle with its ended run: %s", reqString(sBdone.raw))
	}

	// Stopping alpha leaves beta untouched and usable.
	idleA := e.attach(e.cli, a.id)
	e.command(e.cli, opSessionStop, "stop-alpha", idleA)
	sameJSON(t, "beta after alpha stopped", sBdone.raw, e.attach(e.mcp, b.id).raw)
	runB2 := e.assign(e.mcp, "assign-beta-2", sBdone)
	if fieldString(t, runB2, "run_id") == idA {
		t.Fatalf("beta's new run must not be alpha's run")
	}

	// Event streams never cross sessions.
	evsA := e.events(e.cli, a.id, 0)
	evsB := e.events(e.mcp, b.id, 0)
	if !referencesRun(evsA, idA) || !referencesRun(evsB, idB) {
		t.Fatalf("each stream must reference its own runs")
	}
	if referencesRun(evsA, idB) || referencesRun(evsB, idA) {
		t.Fatalf("session event streams leaked across characters")
	}
	e.expectStatus(e.cli, a.id, statusStopped)
	e.expectStatus(e.mcp, b.id, statusActive)
}

// The session is durable across processes. Closing the MCP client terminates
// the server process but not the session; cursors saved before the restart
// resume exactly; stopped sessions survive restarts for review; and old
// standalone runs remain usable.
func TestSessionAcceptanceSurvivesProcessRestartAndClientClose(t *testing.T) {
	e := newSessionEnv(t)

	// A run persisted by the standalone API before any session existed.
	legacy := e.ok(e.cli, "assign", object{"request_id": "legacy-1", "character_id": "scout", "objective": objectiveBuyBread})
	legacyID := fieldString(t, legacy, "run_id")
	legacyObserve := e.observe(e.cli, legacyID)
	legacyReview := e.ok(e.cli, "review", object{"run_id": legacyID})
	legacyEvents := e.ok(e.cli, "events", object{"run_id": legacyID, "after": 0})

	s0 := e.start(e.mcp, "start-hero", "hero")
	run := e.assign(e.cli, "assign-1", s0)
	runID := fieldString(t, run, "run_id")
	s1 := e.attach(e.mcp, s0.id)
	if s1.status != statusActive {
		t.Fatalf("session must be active before the restart: %s", reqString(s1.raw))
	}
	before := e.events(e.cli, s0.id, 0)

	// Closing the client does not stop the session; the CLI process still sees it.
	e.closeMCP(true)
	sameJSON(t, "attach via cli after the client closed", s1.raw, e.attach(e.cli, s0.id).raw)
	sameJSON(t, "run after the client closed", run, e.observe(e.cli, runID))

	// A fresh server process attaches to the same durable state.
	e.connect()
	sameJSON(t, "attach via a new server process", s1.raw, e.attach(e.mcp, s0.id).raw)
	sameJSON(t, "session.events after=0 after restart", before, e.events(e.mcp, s0.id, 0))
	if tail := e.events(e.mcp, s0.id, s1.cursor); len(tail) != 0 {
		t.Fatalf("no events may be lost or added across the restart: %s", reqString(tail))
	}

	// The mutation after the restart is visible strictly after the saved cursor.
	done := e.intervene(e.mcp, "gold-1", run, 5)
	s2 := e.attach(e.cli, s0.id)
	if s2.status != statusIdle || !reflect.DeepEqual(s2.run, done) {
		t.Fatalf("the ended run must return the session to idle: %s", reqString(s2.raw))
	}
	tail := e.events(e.mcp, s0.id, s1.cursor)
	if len(tail) == 0 || fieldInt(t, tail[len(tail)-1], "seq") != s2.cursor {
		t.Fatalf("events after the saved cursor must end at the new cursor: %s", reqString(tail))
	}
	e.reject(opSessionEvents, object{"session_id": s0.id, "after": s2.cursor + 1}, codeInvalid, codeConflict)

	// Stop, restart again: the stopped session is retained for review.
	stopped := e.command(e.cli, opSessionStop, "stop-1", s2)
	e.restart()
	sameJSON(t, "stopped session after restart", stopped.raw, e.attach(e.mcp, s0.id).raw)
	e.expectStatus(e.cli, s0.id, statusStopped)
	if ids := e.listIDs(e.mcp); !reflect.DeepEqual(ids, []string{s0.id}) {
		t.Fatalf("session.list after restart = %v", ids)
	}

	// Old standalone runs remain usable and unchanged.
	sameJSON(t, "legacy observe", legacyObserve, e.observe(e.mcp, legacyID))
	sameJSON(t, "legacy review", legacyReview, e.ok(e.mcp, "review", object{"run_id": legacyID}))
	sameJSON(t, "legacy events", legacyEvents, e.ok(e.mcp, "events", object{"run_id": legacyID, "after": 0}))
	if referencesRun(e.events(e.cli, s0.id, 0), legacyID) {
		t.Fatalf("session events must never reference a standalone run")
	}
	fresh := e.ok(e.cli, "assign", object{"request_id": "legacy-2", "character_id": "scout", "objective": objectiveBuyBread})
	if fieldString(t, fresh, "run_id") == legacyID {
		t.Fatalf("standalone assign must still start new runs")
	}
}

// Retrying assign, intervene and session commands through both transports never
// duplicates a command, a run or a session event.
func TestSessionAcceptanceRetriesNeverDuplicateCommandsOrEvents(t *testing.T) {
	e := newSessionEnv(t)

	s0 := e.start(e.cli, "start-scout", "scout")
	assignReq := object{"request_id": "assign-1", "character_id": "scout", "objective": objectiveBuyBread, "max_decisions": 3, "session_id": s0.id, "expected_session_revision": s0.rev}
	run := e.ok(e.cli, "assign", assignReq)
	runID := fieldString(t, run, "run_id")
	s1 := e.attach(e.mcp, s0.id)
	if s1.runID != runID {
		t.Fatalf("the session must point at the single run: %s", reqString(s1.raw))
	}
	count := len(e.events(e.cli, s0.id, 0))
	sameJSON(t, "assign retry via mcp", run, e.ok(e.mcp, "assign", assignReq))
	sameJSON(t, "assign retry via cli", run, e.ok(e.cli, "assign", assignReq))
	if after := len(e.events(e.cli, s0.id, 0)); after != count {
		t.Fatalf("assign retries appended session events: %d -> %d", count, after)
	}
	e.assertConsistent(s1)

	zero := e.intervene(e.cli, "gold-0", run, 0)
	if zero["status"] != runBlocked || zero["reason"] != "insufficient_gold" {
		t.Fatalf("zero gold must be a known shortfall: %s", reqString(zero))
	}
	sameJSON(t, "intervene retry via mcp", zero, e.ok(e.mcp, "intervene", object{"run_id": runID, "request_id": "gold-0", "expected_revision": run["revision"], "gold": 0}))

	five := e.intervene(e.mcp, "gold-5", zero, 5)
	if five["status"] != runSucceeded || five["commands"] != float64(1) {
		t.Fatalf("expected one purchase: %s", reqString(five))
	}
	fiveReq := object{"run_id": runID, "request_id": "gold-5", "expected_revision": zero["revision"], "gold": 5}
	sameJSON(t, "intervene retry via cli", five, e.ok(e.cli, "intervene", fiveReq))
	sameJSON(t, "intervene retry via mcp again", five, e.ok(e.mcp, "intervene", fiveReq))
	review := e.ok(e.cli, "review", object{"run_id": runID})
	sends := 0
	for _, ev := range fieldList(t, review, "events") {
		if ev["type"] == "command.sent" {
			sends++
		}
	}
	if sends != 1 {
		t.Fatalf("retries must not duplicate commands: %d command.sent events", sends)
	}

	s2 := e.attach(e.cli, s0.id)
	count = len(e.events(e.cli, s0.id, 0))
	sameJSON(t, "intervene retry after the run ended", five, e.ok(e.cli, "intervene", fiveReq))
	if after := len(e.events(e.cli, s0.id, 0)); after != count {
		t.Fatalf("intervene retries appended session events: %d -> %d", count, after)
	}

	// Start another assignment so pause and resume exercise an active run.
	e.assign(e.cli, "assign-2", s2)
	cur := e.attach(e.cli, s0.id)
	for _, tc := range []struct{ op, id string }{{opSessionPause, "p"}, {opSessionResume, "r"}, {opSessionStop, "s"}} {
		req := object{"session_id": s0.id, "request_id": tc.id, "expected_revision": cur.rev}
		got := e.ok(e.mcp, tc.op, req)
		count = len(e.events(e.cli, s0.id, 0))
		sameJSON(t, tc.op+" retry via cli", got, e.ok(e.cli, tc.op, req))
		if after := len(e.events(e.cli, s0.id, 0)); after != count {
			t.Fatalf("%s retries appended session events: %d -> %d", tc.op, count, after)
		}
		cur = parseSnapshot(t, got)
	}
	if cur.status != statusStopped {
		t.Fatalf("expected a stopped session: %s", reqString(cur.raw))
	}
	e.assertConsistent(cur)
}

// Racing supervisors on one session-bound run, and racing session commands on
// one session revision, each produce exactly one winner; the losers conflict.
func TestSessionAcceptanceRacingInterventionsAndCommandsHaveOneWinner(t *testing.T) {
	e := newSessionEnv(t)

	s0 := e.start(e.cli, "start-runner", "runner")
	run := e.assign(e.cli, "assign-1", s0)
	runID := fieldString(t, run, "run_id")
	var reqs []object
	for i := 0; i < 6; i++ {
		reqs = append(reqs, object{"run_id": runID, "request_id": fmt.Sprintf("client-%d", i), "expected_revision": run["revision"], "gold": 2})
	}
	if winners := e.raceCLI("intervene", reqs); len(winners) != 1 {
		t.Fatalf("got %d successful interventions, want exactly one", len(winners))
	}
	review := e.ok(e.cli, "review", object{"run_id": runID})
	sends := 0
	for _, ev := range fieldList(t, review, "events") {
		if ev["type"] == "command.sent" {
			sends++
		}
	}
	if sends != 1 {
		t.Fatalf("got %d sends, want one", sends)
	}
	s1 := e.attach(e.cli, s0.id)
	if s1.status != statusIdle || !reflect.DeepEqual(s1.run, e.observe(e.cli, runID)) {
		t.Fatalf("the run must have ended and returned the session to idle: %s", reqString(s1.raw))
	}
	e.assertConsistent(s1)

	// Racing pause commands against one session revision.
	run2 := e.assign(e.cli, "assign-2", s1)
	s2 := e.attach(e.mcp, s0.id)
	if s2.status != statusActive || fieldString(t, run2, "run_id") == runID {
		t.Fatalf("the second run must make the session active: %s", reqString(s2.raw))
	}
	reqs = nil
	for i := 0; i < 6; i++ {
		reqs = append(reqs, object{"session_id": s0.id, "request_id": fmt.Sprintf("pauser-%d", i), "expected_revision": s2.rev})
	}
	if winners := e.raceCLI(opSessionPause, reqs); len(winners) != 1 {
		t.Fatalf("got %d successful pauses, want exactly one", len(winners))
	}
	paused := e.attach(e.cli, s0.id)
	if paused.status != statusPaused || paused.rev != s2.rev+1 {
		t.Fatalf("exactly one pause must win: %s", reqString(paused.raw))
	}
	e.assertConsistent(paused)

	// A stale intervention on the paused session's run loses to the state check.
	e.reject("intervene", object{"run_id": run2["run_id"], "request_id": "stale", "expected_revision": run2["revision"], "gold": 5}, stateRejection...)
	sameJSON(t, "run while paused", run2, e.observe(e.mcp, fieldString(t, run2, "run_id")))
}
