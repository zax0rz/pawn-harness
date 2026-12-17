package integration

// Worker acceptance tests for milestone S2: local background execution of one
// delayed synthetic shop observation per opted-in session-bound assignment.
//
// Scope and rules (see HANDOFF.md):
//   - Wire protocol plus process behaviour only. Requests go through the real
//     `pawn` binary or the real `pawn-mcp` stdio server (official MCP Go SDK),
//     reusing the S1 helpers in session_acceptance_test.go and its TestMain.
//     Background work is done by the real `pawn-worker` binary, built at test
//     time into the same private temp directory TestMain removes.
//   - No reference to harness symbols: everything is JSON, process start/stop,
//     signals and exit statuses, so this file compiles against the archived S1
//     baseline and fails there because `background` and cmd/pawn-worker are absent.
//   - Hermetic: one private SQLite file per test inside t.TempDir(), no model
//     configuration, no provider, no network, no credentials.
//   - Bounded: every worker process is waited with a deadline or killed and
//     reaped by t.Cleanup. Expected end states are polled with a deadline
//     instead of fixed sleeps because the observation delay is not part of the
//     contract. The only fixed sleeps are "nothing may change" windows, which
//     are derived from a measured control job.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	evWorkerObservation = "worker.observation"
	evDecisionMade      = "decision.made"
	evCommandSent       = "command.sent"
	evOutcomeRecorded   = "outcome.recorded"
	evRunCompleted      = "run.completed"
	evRunExhausted      = "run.exhausted"

	actorSupervisor         = "supervisor"
	reasonUnknownGold       = "unknown_gold"
	reasonInsufficientGold  = "insufficient_gold"
	reasonBudgetExhausted   = "budget_exhausted"
	reasonObjectiveComplete = "objective_completed"
	runExhausted            = "exhausted"

	capSessions    = "sessions.v1"
	capBackground  = "background.v1"
	maxFixtureGold = 1000000
)

// Bounds. The first observation gets a generous deadline because the synthetic
// delay is unspecified; process lifecycles the tests control are tight.
const (
	workerOnceBound       = 60 * time.Second
	firstObservationBound = 90 * time.Second
	shutdownBound         = 15 * time.Second
	startFailureBound     = 10 * time.Second
	idleWindow            = 2 * time.Second
	pollEvery             = 100 * time.Millisecond
)

// ---------------------------------------------------------------------------
// Worker binary and processes
// ---------------------------------------------------------------------------

var buildWorkerBinary = sync.OnceValues(func() (string, error) {
	// Reuse the S1 binaries directory so the existing TestMain removes the worker too.
	dir, err := buildSessionBinaries()
	if err != nil {
		return "", err
	}
	bin := filepath.Join(dir, "pawn-worker")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "go", "build", "-o", bin, "../cmd/pawn-worker").CombinedOutput(); err != nil {
		return "", fmt.Errorf("build pawn-worker: %v\n%s", err, out)
	}
	return bin, nil
})

func workerBinary(t *testing.T) string {
	t.Helper()
	bin, err := buildWorkerBinary()
	if err != nil {
		t.Fatalf("cmd/pawn-worker is not buildable (S2 worker missing?): %v", err)
	}
	return bin
}

// tailBuffer keeps the last few kilobytes of a worker's output for diagnostics.
type tailBuffer struct{ buf []byte }

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.buf = append(b.buf, p...)
	if len(b.buf) > 8192 {
		b.buf = append([]byte(nil), b.buf[len(b.buf)-8192:]...)
	}
	return len(p), nil
}

func (b *tailBuffer) String() string { return string(b.buf) }

func tail(s string) string {
	if len(s) > 2048 {
		return s[len(s)-2048:]
	}
	return s
}

// workerOutput collects stdout and stderr separately (os/exec copies each pipe
// in its own goroutine) and keeps only their tails for diagnostics.
type workerOutput struct{ stdout, stderr tailBuffer }

func (o *workerOutput) String() string { return o.stdout.String() + o.stderr.String() }

// workerProc is one running continuous worker, always reaped exactly once.
type workerProc struct {
	t      *testing.T
	cmd    *exec.Cmd
	out    *workerOutput
	done   chan error
	reaped bool
}

// startWorker starts a continuous foreground worker (no arguments) that
// inherits PAWN_DB from the test environment and has no attached clients.
func (e *sessionEnv) startWorker() *workerProc {
	t := e.t
	t.Helper()
	cmd := exec.Command(workerBinary(t))
	out := &workerOutput{}
	cmd.Stdout, cmd.Stderr = &out.stdout, &out.stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start pawn-worker: %v", err)
	}
	p := &workerProc{t: t, cmd: cmd, out: out, done: make(chan error, 1)}
	go func() { p.done <- cmd.Wait() }()
	t.Cleanup(p.reap)
	return p
}

// running reports whether the worker has not exited yet.
func (p *workerProc) running() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func (p *workerProc) reap() {
	if p.reaped {
		return
	}
	_ = p.cmd.Process.Kill()
	<-p.done
	p.reaped = true
}

// stop sends a termination signal and requires a clean exit (status 0) within the bound.
func (p *workerProc) stop(sig os.Signal) {
	t := p.t
	t.Helper()
	if !p.running() {
		t.Fatalf("pawn-worker exited before %v was sent; output tail:\n%s", sig, p.out.String())
	}
	if err := p.cmd.Process.Signal(sig); err != nil {
		t.Fatalf("signal pawn-worker with %v: %v", sig, err)
	}
	var err error
	select {
	case err = <-p.done:
	case <-time.After(shutdownBound):
		t.Fatalf("pawn-worker did not exit within %v after %v; output tail:\n%s", shutdownBound, sig, p.out.String())
	}
	p.reaped = true
	if err != nil {
		t.Fatalf("pawn-worker exit after %v: %v (want status 0); output tail:\n%s", sig, err, p.out.String())
	}
}

// workerWindow runs a continuous worker for a fixed duration with nothing
// eligible, then stops it cleanly. Used only for "nothing may change" checks.
func (e *sessionEnv) workerWindow(d time.Duration) {
	e.t.Helper()
	p := e.startWorker()
	time.Sleep(d)
	p.stop(syscall.SIGTERM)
}

// workerOnce runs `pawn-worker --once` to completion and requires exit status 0.
func (e *sessionEnv) workerOnce(what string) {
	t := e.t
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), workerOnceBound)
	defer cancel()
	out := &workerOutput{}
	cmd := exec.CommandContext(ctx, workerBinary(t), "--once")
	cmd.Stdout, cmd.Stderr = &out.stdout, &out.stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("pawn-worker --once (%s) did not exit within %v; output tail:\n%s", what, workerOnceBound, tail(out.String()))
	}
	if err != nil || cmd.ProcessState.ExitCode() != 0 {
		t.Fatalf("pawn-worker --once (%s) exited with %v (want status 0); output tail:\n%s", what, err, tail(out.String()))
	}
}

// oncePair starts two `--once` workers together over the same database and
// requires both to exit 0. Either may do the work; neither may duplicate it.
func (e *sessionEnv) oncePair() {
	t := e.t
	t.Helper()
	bin := workerBinary(t)
	ctx, cancel := context.WithTimeout(t.Context(), workerOnceBound)
	defer cancel()
	cmds := make([]*exec.Cmd, 2)
	outs := make([]*workerOutput, 2)
	for i := range cmds {
		outs[i] = &workerOutput{}
		cmds[i] = exec.CommandContext(ctx, bin, "--once")
		cmds[i].Stdout, cmds[i].Stderr = &outs[i].stdout, &outs[i].stderr
		if err := cmds[i].Start(); err != nil {
			t.Fatalf("start pawn-worker --once #%d: %v", i, err)
		}
	}
	t.Cleanup(func() {
		for _, c := range cmds {
			if c.ProcessState == nil {
				_ = c.Process.Kill()
				_ = c.Wait()
			}
		}
	})
	for i, c := range cmds {
		if err := c.Wait(); err != nil || c.ProcessState.ExitCode() != 0 {
			t.Fatalf("pawn-worker --once #%d exited with %v (want status 0); output tail:\n%s", i, err, tail(outs[i].String()))
		}
	}
}

// drainOnce runs complete client-free `--once` workers until cond holds. A
// single run suffices when the observation is merely deferred; the loop also
// covers an implementation whose synthetic delay is a real timer.
func (e *sessionEnv) drainOnce(cond func() bool, what string) int {
	t := e.t
	t.Helper()
	deadline := time.Now().Add(firstObservationBound)
	for runs := 1; ; runs++ {
		e.workerOnce(what)
		if cond() {
			return runs
		}
		if time.Now().After(deadline) {
			t.Fatalf("pawn-worker --once did not %s within %v", what, firstObservationBound)
		}
		time.Sleep(pollEvery)
	}
}

// pollUntil evaluates cond (read-only wire requests) until it holds or the bound elapses.
func (e *sessionEnv) pollUntil(cond func() bool, bound time.Duration, what string) {
	t := e.t
	t.Helper()
	deadline := time.Now().Add(bound)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("worker did not %s within %v", what, bound)
		}
		time.Sleep(pollEvery)
	}
}

// ---------------------------------------------------------------------------
// Wire helpers for the opt-in
// ---------------------------------------------------------------------------

// bgAssign is the existing session-bound assign request plus the opt-in.
func bgAssign(s sessionSnapshot, requestID string, gold, maxDecisions int) object {
	req := object{
		"request_id":                requestID,
		"character_id":              s.char,
		"objective":                 objectiveBuyBread,
		"session_id":                s.id,
		"expected_session_revision": s.rev,
		"background":                object{"fixture_gold": gold},
	}
	if maxDecisions > 0 {
		req["max_decisions"] = maxDecisions
	}
	return req
}

// startAlone starts a session through one transport without replaying it
// through the other, for phases where no other client is attached.
func (e *sessionEnv) startAlone(w *sessionWire, requestID, character string) sessionSnapshot {
	t := e.t
	t.Helper()
	s := parseSnapshot(t, e.ok(w, opSessionStart, object{"request_id": requestID, "character_id": character}))
	if s.status != statusIdle || s.runID != "" || s.char != character {
		t.Fatalf("a new session must be idle without a run for %q: %s", character, reqString(s.raw))
	}
	return s
}

func (e *sessionEnv) assignBG(w *sessionWire, s sessionSnapshot, requestID string, gold, maxDecisions int) object {
	e.t.Helper()
	run := e.ok(w, "assign", bgAssign(s, requestID, gold, maxDecisions))
	assertFreshBlockedRun(e.t, run)
	return run
}

// assertFreshBlockedRun requires the unchanged assign answer: the existing
// missing-gold hold with the first decision charged and no command.
func assertFreshBlockedRun(t *testing.T, run object) {
	t.Helper()
	if run["status"] != runBlocked || run["reason"] != reasonUnknownGold || run["policy"] != policyFixture || run["fixture"] != fixtureSynthetic {
		t.Fatalf("assign must return the existing missing-gold hold: %s", reqString(run))
	}
	if run["decisions"] != float64(1) || run["commands"] != float64(0) || run["revision"] != float64(1) {
		t.Fatalf("assign must charge the first decision and send no command: %s", reqString(run))
	}
	if state, ok := run["state"].(object); !ok || state["gold_known"] != false || state["bread"] != float64(0) {
		t.Fatalf("assign must start from the initial shop state: %s", reqString(run))
	}
	if mid, ok := run["model_id"].(string); ok && mid != "" {
		t.Fatalf("a fixture run must not pin a model: %s", reqString(run))
	}
}

func countType(evs []object, typ string) int {
	n := 0
	for _, ev := range evs {
		if ev["type"] == typ {
			n++
		}
	}
	return n
}

// observations returns the worker.observation session events referencing the run.
func observations(evs []object, runID string) []object {
	var out []object
	for _, ev := range evs {
		if ev["type"] == evWorkerObservation && eventRunID(ev) == runID {
			out = append(out, ev)
		}
	}
	return out
}

// runTrace summarises the run events recorded at one run revision.
type runTrace struct {
	decisions, commands, purchases, completed, exhausted, human int
}

func traceAt(t *testing.T, review object, revision int64) runTrace {
	t.Helper()
	var tr runTrace
	for _, ev := range fieldList(t, review, "events") {
		if fieldInt(t, ev, "revision") != revision {
			continue
		}
		switch fieldString(t, ev, "type") {
		case evDecisionMade:
			tr.decisions++
		case evCommandSent:
			tr.commands++
		case evOutcomeRecorded:
			if data, ok := ev["data"].(object); ok && data["succeeded"] == true {
				tr.purchases++
			}
		case evRunCompleted:
			tr.completed++
		case evRunExhausted:
			tr.exhausted++
		}
		if fieldString(t, ev, "actor") == actorSupervisor {
			tr.human++
		}
	}
	return tr
}

func (e *sessionEnv) sessionIdle(w *sessionWire, id string) bool {
	return e.attach(w, id).status == statusIdle
}

func (e *sessionEnv) observed(w *sessionWire, id, runID string) bool {
	return len(observations(e.events(w, id, 0), runID)) > 0
}

// assertSinglePurchase verifies the end state of one consumed observation with
// enough gold: the run succeeded through exactly one command at revision 2,
// the session is idle again, exactly one worker.observation references the run,
// nothing was attributed to a human, and the attached transports agree.
func (e *sessionEnv) assertSinglePurchase(w *sessionWire, id string, run object) {
	t := e.t
	t.Helper()
	runID := fieldString(t, run, "run_id")
	snap := e.attach(w, id)
	if snap.status != statusIdle || snap.runID != runID {
		t.Fatalf("a consumed assignment must leave the session idle with its run: %s", reqString(snap.raw))
	}
	done := e.observe(w, runID)
	if !reflect.DeepEqual(done, snap.run) {
		t.Fatalf("observe differs from the session snapshot: %s vs %s", reqString(done), reqString(snap.raw))
	}
	if done["status"] != runSucceeded || done["commands"] != float64(1) || done["decisions"] != float64(2) || done["revision"] != float64(2) {
		t.Fatalf("expected one purchase at the second decision: %s", reqString(done))
	}
	if state, ok := done["state"].(object); !ok || state["gold_known"] != true || state["gold"] != float64(3) || state["bread"] != float64(1) {
		t.Fatalf("expected one loaf bought from five coins: %s", reqString(done))
	}
	review := e.ok(w, "review", object{"run_id": runID})
	if !reflect.DeepEqual(review["run"], done) {
		t.Fatalf("review.run differs from observe: %s vs %s", reqString(review["run"]), reqString(done))
	}
	first, second := traceAt(t, review, 1), traceAt(t, review, 2)
	if first.decisions != 1 || first.commands != 0 {
		t.Fatalf("the assign revision must hold exactly one withheld decision: %+v", first)
	}
	if second.decisions != 1 || second.commands != 1 || second.purchases != 1 || second.completed != 1 || second.exhausted != 0 {
		t.Fatalf("the worker revision must hold exactly one decision, one command and one completion: %+v", second)
	}
	if second.human != 0 {
		t.Fatalf("the automatic observation must not be attributed to a human: %+v", second)
	}
	evs := e.events(w, id, 0)
	obs := observations(evs, runID)
	if len(obs) != 1 {
		t.Fatalf("expected exactly one worker.observation for %s, got %d in %s", runID, len(obs), reqString(evs))
	}
	if actor := fieldString(t, obs[0], "actor"); actor == actorSupervisor {
		t.Fatalf("worker.observation must not carry the human actor: %s", reqString(obs[0]))
	}
	if n := countType(evs, evCommandSent); n != 1 {
		t.Fatalf("expected one mirrored command.sent in the session stream, got %d", n)
	}
	if e.mcp != nil {
		e.assertConsistent(snap)
	}
}

// assertUnchanged requires that a worker pass left a session byte-identical
// (snapshot including cursor, run, and expected worker observation count).
func (e *sessionEnv) assertUnchanged(w *sessionWire, before sessionSnapshot, run object, wantObservations int, what string) {
	t := e.t
	t.Helper()
	runID := fieldString(t, run, "run_id")
	after := e.attach(w, before.id)
	if !reflect.DeepEqual(after.raw, before.raw) {
		t.Fatalf("%s: the worker changed the session %s -> %s", what, reqString(before.raw), reqString(after.raw))
	}
	if !reflect.DeepEqual(e.observe(w, runID), run) {
		t.Fatalf("%s: the worker changed the run: %s", what, reqString(e.observe(w, runID)))
	}
	if obs := observations(e.events(w, before.id, 0), runID); len(obs) != wantObservations {
		t.Fatalf("%s: the worker consumed the observation %d time(s): %s", what, len(obs), reqString(obs))
	}
}

// workerEnvWithoutDB is the test environment minus PAWN_DB, with the user
// configuration directory redirected so any fallback database would be visible.
func workerEnvWithoutDB(home string) []string {
	env := []string{}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "PAWN_DB=") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"))
}

// inetSockets lists internet sockets held by a process on Linux; empty elsewhere.
func inetSockets(pid int) []string {
	if runtime.GOOS != "linux" {
		return nil
	}
	dir := fmt.Sprintf("/proc/%d/fd", pid)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var inodes []string
	for _, en := range entries {
		link, err := os.Readlink(filepath.Join(dir, en.Name()))
		if err == nil && strings.HasPrefix(link, "socket:[") {
			inodes = append(inodes, strings.TrimSuffix(strings.TrimPrefix(link, "socket:["), "]"))
		}
	}
	var found []string
	for _, table := range []string{"/proc/net/tcp", "/proc/net/tcp6", "/proc/net/udp", "/proc/net/udp6"} {
		data, err := os.ReadFile(table)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n")[1:] {
			fields := strings.Fields(line)
			if len(fields) > 9 && slices.Contains(inodes, fields[9]) {
				found = append(found, table+" "+fields[1]+" -> "+fields[2])
			}
		}
	}
	return found
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

// capabilities advertises background.v1 additively next to sessions.v1 and the
// existing operations, and a worker alone leaves every non-opted-in run
// (standalone and session-bound) byte-identical.
func TestWorkerAcceptanceCapabilitiesAdvertiseBackgroundAndLeaveLegacyRunsUntouched(t *testing.T) {
	e := newSessionEnv(t)

	legacyReq := object{"request_id": "legacy-1", "character_id": "solo", "objective": objectiveBuyBread, "max_decisions": 3}
	legacy := e.ok(e.cli, "assign", legacyReq)
	legacyID := fieldString(t, legacy, "run_id")
	assertFreshBlockedRun(t, legacy)
	sameJSON(t, "legacy assign retry via mcp", legacy, e.ok(e.mcp, "assign", legacyReq))

	s := e.start(e.cli, "start-scout", "scout")
	run := e.assign(e.cli, "assign-plain", s)
	runID := fieldString(t, run, "run_id")

	caps := e.ok(e.cli, "capabilities", object{})
	sameJSON(t, "capabilities via mcp", caps, e.ok(e.mcp, "capabilities", object{}))
	if caps["schema_version"] != float64(1) || caps["fixture"] != fixtureSynthetic {
		t.Fatalf("capabilities v1 fields changed: %s", reqString(caps))
	}
	ops := stringFields(t, caps["operations"])
	for _, op := range slices.Concat(standaloneTools, sessionTools) {
		if !slices.Contains(ops, op) {
			t.Fatalf("capabilities dropped existing operation %q: %v", op, ops)
		}
	}
	for _, capability := range []string{capSessions, capBackground} {
		if !strings.Contains(reqString(caps), `"`+capability+`"`) {
			t.Fatalf("capabilities must additively advertise %s: %s", capability, reqString(caps))
		}
	}

	// A worker alone must not touch runs that did not opt in.
	legacyReview := e.ok(e.cli, "review", object{"run_id": legacyID})
	before := e.attach(e.cli, s.id)
	beforeEvents := e.events(e.cli, s.id, 0)
	e.workerOnce("nothing opted in")
	sameJSON(t, "legacy standalone observe", legacy, e.observe(e.mcp, legacyID))
	sameJSON(t, "legacy standalone review", legacyReview, e.ok(e.mcp, "review", object{"run_id": legacyID}))
	sameJSON(t, "plain session run", run, e.observe(e.cli, runID))
	sameJSON(t, "plain session snapshot", before.raw, e.attach(e.mcp, s.id).raw)
	sameJSON(t, "plain session events", beforeEvents, e.events(e.cli, s.id, 0))
	if obs := observations(beforeEvents, runID); len(obs) != 0 {
		t.Fatalf("a plain assign must not schedule background work: %s", reqString(obs))
	}
	e.assertConsistent(before)
}

// The opt-in is session-bound, validated identically through both transports,
// never runs inline, and keeps the existing idempotent retry rules.
func TestWorkerAcceptanceBackgroundAssignIsValidatedSessionBoundAndIdempotent(t *testing.T) {
	e := newSessionEnv(t)

	s := e.start(e.cli, "start-scout", "scout")
	req := bgAssign(s, "assign-bg", 5, 0)
	run := e.ok(e.cli, "assign", req)
	assertFreshBlockedRun(t, run)
	runID := fieldString(t, run, "run_id")
	sameJSON(t, "background assign retry via mcp", run, e.ok(e.mcp, "assign", req))
	s1 := e.attach(e.cli, s.id)
	if s1.status != statusActive || s1.runID != runID || !reflect.DeepEqual(s1.run, run) {
		t.Fatalf("a background assign must make the session active with the blocked run: %s", reqString(s1.raw))
	}
	if obs := observations(e.events(e.cli, s.id, 0), runID); len(obs) != 0 {
		t.Fatalf("assign must not run the observation inline: %s", reqString(obs))
	}
	// Same request ID, changed opt-in: a conflict like any changed payload.
	e.reject("assign", with(req, object{"background": object{"fixture_gold": 6}}), codeConflict)
	e.assertConsistent(s1)

	// Both boundaries are valid opt-ins: 0 is a real balance, 1000000 the maximum.
	low := e.start(e.cli, "start-low", "boundary-low")
	assertFreshBlockedRun(t, e.ok(e.cli, "assign", bgAssign(low, "assign-low", 0, 0)))
	high := e.start(e.mcp, "start-high", "boundary-high")
	highReq := bgAssign(high, "assign-high", maxFixtureGold, 0)
	highRun := e.ok(e.mcp, "assign", highReq)
	assertFreshBlockedRun(t, highRun)
	sameJSON(t, "boundary assign retry via cli", highRun, e.ok(e.cli, "assign", highReq))

	// Invalid opt-ins are rejected by both transports with the same code and never
	// mutate. They target an idle session so only the opt-in can be at fault.
	other := e.start(e.cli, "start-other", "other")
	base := bgAssign(other, "x", 5, 0)
	for _, tc := range []struct {
		name string
		bg   object
	}{
		{"missing fixture_gold", object{}},
		{"string fixture_gold", object{"fixture_gold": "5"}},
		{"fractional fixture_gold", object{"fixture_gold": 5.5}},
		{"negative fixture_gold", object{"fixture_gold": -1}},
		{"fixture_gold above maximum", object{"fixture_gold": maxFixtureGold + 1}},
		{"boolean fixture_gold", object{"fixture_gold": true}},
	} {
		e.reject("assign", with(base, object{"request_id": "bad-" + tc.name, "background": tc.bg}), codeInvalid)
	}
	e.reject("assign", with(base, object{"request_id": "bad-not-object", "background": 5}), codeInvalid)
	// Standalone use: no session to bind the observation to.
	e.reject("assign", object{"request_id": "bad-standalone", "character_id": "solo", "objective": objectiveBuyBread, "background": object{"fixture_gold": 5}}, codeInvalid, codeDenied)
	// External policy: the opt-in configures the synthetic fixture only.
	e.reject("assign", with(base, object{"request_id": "bad-model", "policy": "model"}), codeDenied, codeInvalid)
	e.assertConsistent(other)
	e.assertConsistent(s1)
}

// The acceptance narrative: the CLI starts and assigns, every client exits, a
// worker runs alone, and a reattached MCP client sees one verified purchase,
// one command and one worker.observation. Later workers never reapply it.
func TestWorkerAcceptanceOnceDrainsWithAllClientsClosedAndMCPSeesOnePurchase(t *testing.T) {
	e := newSessionEnv(t)

	// Every client exits before any work happens.
	e.closeMCP(true)
	if e.mcp != nil {
		t.Fatalf("MCP client still attached")
	}

	s0 := e.startAlone(e.cli, "start-scout", "scout")
	req := bgAssign(s0, "assign-bg", 5, 0)
	run := e.ok(e.cli, "assign", req)
	assertFreshBlockedRun(t, run)
	runID := fieldString(t, run, "run_id")
	s1 := e.attach(e.cli, s0.id)
	if s1.status != statusActive || s1.runID != runID || s1.rev <= s0.rev || s1.cursor <= s0.cursor {
		t.Fatalf("assign must make the session active: %s", reqString(s1.raw))
	}
	if obs := observations(e.events(e.cli, s0.id, 0), runID); len(obs) != 0 {
		t.Fatalf("assign must only persist the pending observation: %s", reqString(obs))
	}

	// The worker is the only process touching the database until the job is done.
	e.drainOnce(func() bool { return e.sessionIdle(e.cli, s0.id) }, "consume the observation")
	before := e.attach(e.cli, s0.id)
	e.workerOnce("after the observation was consumed")

	// A fresh MCP server process attaches to the same database.
	e.connect()
	e.assertSinglePurchase(e.mcp, s0.id, run)
	sameJSON(t, "nothing changed between workers", before.raw, e.attach(e.cli, s0.id).raw)
	// The original request still replays its original answer after the worker consumed the job.
	sameJSON(t, "assign retry after the worker consumed the observation", run, e.ok(e.mcp, "assign", req))
}

// A continuous worker with zero attached clients processes the job and then
// stays alive until interrupted; a restarted worker must not reapply it; and
// the finished session stays reviewable across worker and server restarts.
func TestWorkerAcceptanceContinuousWorkerAloneSurvivesRestartsAndRemainsReviewable(t *testing.T) {
	e := newSessionEnv(t)
	e.closeMCP(true)

	s0 := e.startAlone(e.cli, "start-hero", "hero")
	run := e.assignBG(e.cli, s0, "assign-hero", 5, 0)
	runID := fieldString(t, run, "run_id")

	// Zero attached clients: the worker is the only live process.
	a := e.startWorker()
	e.pollUntil(func() bool { return e.sessionIdle(e.cli, s0.id) }, firstObservationBound, "consume the observation")
	if !a.running() {
		t.Fatalf("a continuous worker must stay alive with zero attached clients")
	}
	a.stop(os.Interrupt)
	e.assertSinglePurchase(e.cli, s0.id, run)
	review := e.ok(e.cli, "review", object{"run_id": runID})
	events := e.events(e.cli, s0.id, 0)

	// A restarted worker must not reapply the committed observation.
	e.workerWindow(idleWindow)
	sameJSON(t, "run after a worker restart", review, e.ok(e.cli, "review", object{"run_id": runID}))
	sameJSON(t, "session events after a worker restart", events, e.events(e.cli, s0.id, 0))

	// Reattach MCP, then restart the server process: the prior session is reviewable.
	e.connect()
	sameJSON(t, "review via mcp", review, e.ok(e.mcp, "review", object{"run_id": runID}))
	sameJSON(t, "session events via mcp", events, e.events(e.mcp, s0.id, 0))
	e.restart()
	sameJSON(t, "review after a server restart", review, e.ok(e.mcp, "review", object{"run_id": runID}))
	sameJSON(t, "session events after a server restart", events, e.events(e.mcp, s0.id, 0))
	e.expectStatus(e.mcp, s0.id, statusIdle)
	if ids := e.listIDs(e.mcp); !reflect.DeepEqual(ids, []string{s0.id}) {
		t.Fatalf("session.list after restarts = %v", ids)
	}
	snap := e.attach(e.mcp, s0.id)
	e.workerOnce("after every restart")
	sameJSON(t, "session after a further worker", snap.raw, e.attach(e.cli, s0.id).raw)
}

// Two continuous workers, and two `--once` workers, started together over one
// pending job produce exactly one decision, one command and one observation.
func TestWorkerAcceptanceConcurrentWorkersNeverDuplicateTheObservation(t *testing.T) {
	e := newSessionEnv(t)

	s := e.start(e.cli, "start-pair", "pair")
	run := e.assignBG(e.cli, s, "assign-pair", 5, 0)
	a, b := e.startWorker(), e.startWorker()
	e.pollUntil(func() bool { return e.sessionIdle(e.mcp, s.id) }, firstObservationBound, "consume the observation under two workers")
	a.stop(syscall.SIGTERM)
	b.stop(syscall.SIGTERM)
	e.assertSinglePurchase(e.mcp, s.id, run)

	s2 := e.start(e.cli, "start-pair-2", "pair-2")
	run2 := e.assignBG(e.mcp, s2, "assign-pair-2", 5, 0)
	e.oncePair()
	e.drainOnce(func() bool { return e.sessionIdle(e.mcp, s2.id) }, "consume the observation under two --once workers")
	e.assertSinglePurchase(e.cli, s2.id, run2)
}

// Paused jobs are skipped (resume makes them eligible again); stopped sessions
// and manually resolved runs, including a manual zero, suppress the pending
// observation permanently.
func TestWorkerAcceptancePausedStoppedAndManuallyResolvedJobsAreSuppressed(t *testing.T) {
	e := newSessionEnv(t)

	// Control: how long a continuous worker needs for one observation, so the
	// suppression windows below are known to be long enough.
	ctl := e.start(e.cli, "start-control", "control")
	ctlRun := e.assignBG(e.cli, ctl, "assign-control", 5, 0)
	started := time.Now()
	w := e.startWorker()
	e.pollUntil(func() bool { return e.sessionIdle(e.mcp, ctl.id) }, firstObservationBound, "consume the control observation")
	window := max(idleWindow, 3*time.Since(started))
	w.stop(syscall.SIGTERM)
	e.assertSinglePurchase(e.mcp, ctl.id, ctlRun)

	// Paused: `--once` exits 0 with nothing eligible and nothing changes.
	p := e.start(e.cli, "start-paused", "pauser")
	pRun := e.assignBG(e.cli, p, "assign-paused", 5, 0)
	paused := e.command(e.mcp, opSessionPause, "pause-paused", e.attach(e.cli, p.id))
	e.workerOnce("paused only")
	e.assertUnchanged(e.cli, paused, pRun, 0, "paused job")
	// Resume makes it eligible; a worker then consumes it exactly once.
	resumed := e.command(e.cli, opSessionResume, "resume-paused", paused)
	if resumed.status != statusActive {
		t.Fatalf("resume must yield active: %s", reqString(resumed.raw))
	}
	e.drainOnce(func() bool { return e.sessionIdle(e.cli, p.id) }, "consume the resumed observation")
	e.assertSinglePurchase(e.mcp, p.id, pRun)

	// Stopped: permanently suppressed, even for a continuous worker that waits.
	st := e.start(e.cli, "start-stopped", "stopper")
	stRun := e.assignBG(e.cli, st, "assign-stopped", 5, 0)
	stopped := e.command(e.cli, opSessionStop, "stop-stopper", e.attach(e.mcp, st.id))
	if stopped.status != statusStopped || stopped.runID != fieldString(t, stRun, "run_id") || stopped.run["status"] != "cancelled" {
		t.Fatalf("stop must yield stopped: %s", reqString(stopped.raw))
	}
	e.workerWindow(window)
	e.assertUnchanged(e.cli, stopped, stopped.run, 0, "stopped session")

	// Manually resolved before the worker got to it.
	m := e.start(e.cli, "start-manual", "manual")
	mRun := e.assignBG(e.mcp, m, "assign-manual", 5, 0)
	resolved := e.intervene(e.cli, "gold-manual", mRun, 5)
	if resolved["status"] != runSucceeded || resolved["commands"] != float64(1) {
		t.Fatalf("manual resolution must succeed: %s", reqString(resolved))
	}
	afterManual := e.attach(e.cli, m.id)
	e.workerWindow(window)
	e.assertUnchanged(e.cli, afterManual, resolved, 0, "manually resolved run")

	// A manual zero is a human decision too: the pending observation is spent.
	z := e.start(e.cli, "start-zero", "zeroer")
	zRun := e.assignBG(e.cli, z, "assign-zero", 5, 0)
	zero := e.intervene(e.mcp, "gold-zero", zRun, 0)
	if zero["status"] != runBlocked || zero["reason"] != reasonInsufficientGold || zero["decisions"] != float64(2) {
		t.Fatalf("a manual zero must be a known shortfall at the second decision: %s", reqString(zero))
	}
	afterZero := e.attach(e.cli, z.id)
	e.workerOnce("after a manual zero")
	e.workerWindow(window)
	e.assertUnchanged(e.cli, afterZero, zero, 0, "manual zero")
	// The operator can still finish it by hand; the worker stays out.
	five := e.intervene(e.cli, "gold-five", zero, 5)
	if five["status"] != runSucceeded || five["commands"] != float64(1) {
		t.Fatalf("manual completion after a manual zero must succeed: %s", reqString(five))
	}
	if obs := observations(e.events(e.cli, z.id, 0), fieldString(t, zRun, "run_id")); len(obs) != 0 {
		t.Fatalf("the worker must never consume a manually superseded observation: %s", reqString(obs))
	}
}

// A known shortfall from the worker is consumed exactly once, never retried
// automatically, and leaves the run finishable by a human whose request IDs
// cannot collide with the worker's internal bookkeeping.
func TestWorkerAcceptanceLowGoldIsConsumedOnceWithoutRetryAndStaysManuallyFinishable(t *testing.T) {
	e := newSessionEnv(t)

	s := e.start(e.cli, "start-broke", "broke")
	run := e.assignBG(e.cli, s, "assign-broke", 0, 0)
	runID := fieldString(t, run, "run_id")

	e.drainOnce(func() bool { return e.observed(e.cli, s.id, runID) }, "consume the zero observation")
	observed := e.attach(e.cli, s.id)
	done := e.observe(e.cli, runID)
	if observed.status != statusActive || !reflect.DeepEqual(observed.run, done) {
		t.Fatalf("a blocked run keeps its session active: %s", reqString(observed.raw))
	}
	if done["status"] != runBlocked || done["reason"] != reasonInsufficientGold || done["commands"] != float64(0) || done["decisions"] != float64(2) || done["revision"] != float64(2) {
		t.Fatalf("a zero observation must be a known shortfall at the second decision without a command: %s", reqString(done))
	}
	if state, ok := done["state"].(object); !ok || state["gold_known"] != true || state["gold"] != float64(0) {
		t.Fatalf("a zero observation must record a known zero balance: %s", reqString(done))
	}
	obs := observations(e.events(e.cli, s.id, 0), runID)
	if len(obs) != 1 || fieldString(t, obs[0], "actor") == actorSupervisor {
		t.Fatalf("expected one worker.observation not attributed to a human: %s", reqString(obs))
	}
	review := e.ok(e.cli, "review", object{"run_id": runID})
	if tr := traceAt(t, review, 2); tr.decisions != 1 || tr.commands != 0 || tr.purchases != 0 || tr.human != 0 {
		t.Fatalf("the worker revision must hold one withheld decision and nothing human: %+v", tr)
	}

	// No automatic retry on a known shortfall.
	e.workerOnce("known shortfall")
	e.workerWindow(idleWindow)
	e.assertUnchanged(e.cli, observed, done, 1, "known shortfall")

	// The operator finishes it by hand, using the run ID itself as request ID:
	// whatever the worker recorded internally must not collide with it.
	manual := e.ok(e.cli, "intervene", object{"run_id": runID, "request_id": runID, "expected_revision": done["revision"], "gold": 5})
	if manual["status"] != runSucceeded || manual["commands"] != float64(1) || manual["decisions"] != float64(3) {
		t.Fatalf("manual completion must succeed at the third decision: %s", reqString(manual))
	}
	if n := len(observations(e.events(e.cli, s.id, 0), runID)); n != 1 {
		t.Fatalf("expected still exactly one worker.observation, got %d", n)
	}
}

// With one decision left and not enough gold, the worker's observation exhausts
// the budget exactly like a manual intervene would: terminal run, idle session,
// no command, no retry, and nothing left for a human to do.
func TestWorkerAcceptanceExhaustionFollowsFixtureGuardSemantics(t *testing.T) {
	e := newSessionEnv(t)

	s := e.start(e.cli, "start-tired", "tired")
	run := e.assignBG(e.cli, s, "assign-tired", 1, 2)
	runID := fieldString(t, run, "run_id")

	e.drainOnce(func() bool { return e.sessionIdle(e.cli, s.id) }, "exhaust the budget")
	done := e.observe(e.cli, runID)
	if done["status"] != runExhausted || done["reason"] != reasonBudgetExhausted || done["commands"] != float64(0) || done["decisions"] != float64(2) || done["max_decisions"] != float64(2) {
		t.Fatalf("an insufficient observation at the last decision must exhaust the budget: %s", reqString(done))
	}
	review := e.ok(e.cli, "review", object{"run_id": runID})
	if tr := traceAt(t, review, 2); tr.decisions != 1 || tr.commands != 0 || tr.exhausted != 1 || tr.completed != 0 || tr.human != 0 {
		t.Fatalf("the worker revision must hold one withheld decision and one exhaustion: %+v", tr)
	}
	obs := observations(e.events(e.cli, s.id, 0), runID)
	if len(obs) != 1 {
		t.Fatalf("expected exactly one worker.observation, got %d", len(obs))
	}
	snap := e.attach(e.cli, s.id)
	if snap.status != statusIdle {
		t.Fatalf("an exhausted assignment must leave the session idle: %s", reqString(snap.raw))
	}

	// Terminal for workers and humans alike.
	e.workerOnce("after exhaustion")
	sameJSON(t, "session after a further worker", snap.raw, e.attach(e.cli, s.id).raw)
	e.reject("intervene", object{"run_id": runID, "request_id": "late-gold", "expected_revision": done["revision"], "gold": 5}, codeConflict)
}

// The worker binary refuses to run without PAWN_DB (without creating a
// fallback database), `--once` exits 0 on an empty database, and the continuous
// worker idles alive without hot polling or internet sockets until SIGTERM.
func TestWorkerAcceptanceWorkerBinaryRequiresDBAndIdlesQuietly(t *testing.T) {
	home := t.TempDir()
	bin := workerBinary(t)

	// No PAWN_DB: both modes must fail promptly and write nothing.
	env := workerEnvWithoutDB(home)
	for _, args := range [][]string{{"--once"}, {}} {
		ctx, cancel := context.WithTimeout(t.Context(), startFailureBound)
		out := &workerOutput{}
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Env, cmd.Stdout, cmd.Stderr = env, &out.stdout, &out.stderr
		err := cmd.Run()
		ctxErr := ctx.Err()
		cancel()
		if ctxErr != nil {
			t.Fatalf("pawn-worker %v without PAWN_DB kept running for %v; output tail:\n%s", args, startFailureBound, tail(out.String()))
		}
		if err == nil || cmd.ProcessState.ExitCode() == 0 {
			t.Fatalf("pawn-worker %v without PAWN_DB exited %v (want failure); output tail:\n%s", args, err, tail(out.String()))
		}
	}
	for _, p := range []string{filepath.Join(home, ".config", "pawn-harness"), filepath.Join(home, "pawn-harness")} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("pawn-worker without PAWN_DB created a fallback database at %s", p)
		}
	}

	t.Setenv("PAWN_DB", filepath.Join(t.TempDir(), "idle.db"))
	e := &sessionEnv{t: t}
	e.workerOnce("empty database")

	// Continuous mode on an empty database: alive after the window, quiet, no network.
	started := time.Now()
	p := e.startWorker()
	time.Sleep(idleWindow)
	if !p.running() {
		t.Fatalf("a continuous worker must stay alive with an empty database and zero clients")
	}
	if socks := inetSockets(p.cmd.Process.Pid); len(socks) != 0 {
		t.Fatalf("pawn-worker holds internet sockets: %v", socks)
	}
	p.stop(syscall.SIGTERM)
	wall := time.Since(started)
	ps := p.cmd.ProcessState
	if cpu := ps.UserTime() + ps.SystemTime(); cpu > wall/4 {
		t.Fatalf("idle worker burned %s CPU over %s wall: hot polling?", cpu, wall)
	}
}
