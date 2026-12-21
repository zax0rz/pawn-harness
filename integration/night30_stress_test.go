package integration

// Deterministic cross-process fault schedules (Night 30 stress). Each family
// loops over a fixed parameter grid; every schedule is one subtest, counted in
// the N30_TALLY lines. Expectations come from the phase contract: at most one
// proposal per fresh step, nothing dispatched while paused/taken over/terminal,
// no duplicate or blindly retried purchase, exact coin and bread deltas, fresh
// same-room quote, budgets, and no private room key outside private storage.

import (
	"fmt"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zax0rz/pawn-harness/internal/mission"
	"github.com/zax0rz/pawn-harness/internal/missionhost"
)

type n30Layout struct {
	name, goal  string
	gold, price int
	steps       int // oracle plan length
	buy         int // decision number of the purchase in the oracle plan
}

var n30Grid = []n30Layout{
	{"town", missionhost.GoalWaterBread, 20, 6, 12, 9},
	{"town", missionhost.GoalBreadWater, 20, 6, 12, 4},
	{"loop", missionhost.GoalWaterBread, 9, 4, 9, 6},
	{"loop", missionhost.GoalBreadWater, 9, 4, 9, 4},
}

// n30Main are two layouts (different plan, price and purse) used by the wide
// grids, so the suite stays in minutes on slow storage.
var n30Main = []n30Layout{n30Grid[0], n30Grid[3]}

func (l n30Layout) world(tag string) string { return "synthetic-" + l.name + "-" + l.goal + "-" + tag }

// drive runs the real pawn-worker until the mission is no longer open-active.
// Between runs it applies only what an operator or the passage of time would:
// a busy lease means the two-minute lease has not expired yet (it is moved into
// the past in the real database, the clock-jump equivalent); an unresolved
// mission needs takeover + resume, because the worker binary never steps a
// mission that is not active.
func (e *n30Env) drive(id, layout string) missionhost.PublicStatus {
	e.t.Helper()
	for i := 0; i < 8; i++ {
		code, _, log := e.worker(id, "--mission-layout", layout)
		st := e.status(id)
		if st.State != "active" && st.State != "unknown" && st.State != "paused" && st.State != "takeover" {
			return st
		}
		switch {
		case code == 4 && strings.Contains(log, "busy"):
			e.expireLease(id)
		case st.State == "unknown" && code == 0:
			// A plain restart exits "not_active" here; only the operator can hand back.
			e.mustCLI("mission.takeover", map[string]any{"id": id})
			e.mustCLI("mission.resume", map[string]any{"id": id})
		case (st.State == "paused" || st.State == "takeover") && code == 0:
			e.mustCLI("mission.resume", map[string]any{"id": id})
		default:
			e.t.Fatalf("worker exit %d on a %s mission: %s\nevents:\n%s", code, st.State, log, e.trail(id))
		}
	}
	e.t.Fatalf("drive did not converge; events:\n%s", e.trail(id))
	return missionhost.PublicStatus{}
}

// wantDone asserts the only acceptable success: completed by the world's own
// evidence, exactly one debit of the listed price, and a ledger that agrees.
func (e *n30Env) wantDone(id string, l n30Layout, rep *n30Report) n30Summary {
	e.t.Helper()
	s := e.checkInvariants(id, rep)
	if s.row.State != "completed" || s.worldBuys != 1 || s.worldDebit != l.price || s.row.Spent != l.price || n30Count(s.events, mission.KindDispatch, mission.OptBuy) != 1 {
		e.t.Fatalf("want completed/1 buy/debit %d/spent %d; got %s buys %d debit %d spent %d dispatched buys %d\nevents:\n%s",
			l.price, l.price, s.row.State, s.worldBuys, s.worldDebit, s.row.Spent, n30Count(s.events, mission.KindDispatch, mission.OptBuy), e.trail(id))
	}
	return s
}

// ---- interruption during inference ----

func TestNight30StressInterruptedInference(t *testing.T) {
	t.Parallel()
	defer n30LogTally(t)
	type signalCase struct {
		name string
		sig  syscall.Signal
	}
	for _, l := range n30Main {
		for _, k := range []int{1, 2, l.buy, l.steps} {
			sigs := []signalCase{{"kill9", syscall.SIGKILL}, {"sigterm", syscall.SIGTERM}}
			if k == 2 || k == l.steps {
				sigs = sigs[:1]
			}
			for _, sc := range sigs {
				n30Run(t, "inference-interrupt", fmt.Sprintf("%s-%s/k%d-%s", l.name, l.goal, k, sc.name), func(t *testing.T) {
					e := n30New(t)
					st := e.assign(l.world(fmt.Sprintf("inf%d%s", k, sc.name)), l.goal, 40, 4*l.price)
					p := e.helper(st.ID, l.name, []n30Fault{{At: "choose", N: k, Then: "hang"}}, 0, 0, 0, "")
					p.reached()
					before := e.row(st.ID)
					if before.Steps != k-1 || before.Lease == "" {
						t.Fatalf("before the kill: steps %d lease %q", before.Steps, before.Lease)
					}
					p.signal(sc.sig)
					code, out, helperLog := p.wait(30 * time.Second)
					rep := p.report()
					evs := e.audit(st.ID)
					if sc.sig == syscall.SIGKILL {
						if code != -1 {
							t.Fatalf("SIGKILLed helper exit code %d", code)
						}
						row := e.row(st.ID)
						if row.Steps != k-1 || row.Lease == "" || n30Count(evs, mission.KindProposed, "") != k-1 {
							t.Fatalf("kill during inference changed the ledger: steps %d lease %q proposed %d\nevents:\n%s", row.Steps, row.Lease, n30Count(evs, mission.KindProposed, ""), e.trail(st.ID))
						}
						// The dead worker's lease still fences a fresh process.
						wcode, _, wlog := e.worker(st.ID, "--mission-layout", l.name)
						if wcode != 4 || !strings.Contains(wlog, "busy") || e.row(st.ID).Cursor != row.Cursor {
							t.Fatalf("worker right after the kill: exit %d cursor %d->%d\n%s", wcode, row.Cursor, e.row(st.ID).Cursor, wlog)
						}
						e.expireLease(st.ID)
					} else {
						if code != 0 || !strings.Contains(out, `"cancelled"`) {
							t.Fatalf("SIGTERM helper exit %d: %s %s", code, out, helperLog)
						}
						last := evs[len(evs)-1]
						if last.Kind != mission.KindProposed || last.Step != k || last.Action != "" || last.Reason != "withheld: cancelled" {
							t.Fatalf("SIGTERM must withhold the proposal uncharged; last event %+v\nevents:\n%s", last, e.trail(st.ID))
						}
						if row := e.row(st.ID); row.Steps != k-1 || row.Lease != "" {
							t.Fatalf("after SIGTERM: steps %d lease %q", row.Steps, row.Lease)
						}
					}
					e.checkInvariants(st.ID, &rep)
					e.drive(st.ID, l.name)
					e.wantDone(st.ID, l, &rep)
				})
			}
		}
	}
}

// ---- controller action while the policy is still deciding ----

func TestNight30StressControlDuringInference(t *testing.T) {
	t.Parallel()
	defer n30LogTally(t)
	type verbs struct {
		name string
		list []string
		why  string // suffix of the withheld reason
	}
	all := []verbs{
		{"pause", []string{"pause"}, "(paused)"},
		{"takeover", []string{"takeover"}, "(takeover)"},
		{"stop", []string{"stop"}, "mission is stopped"},
		{"pause+resume", []string{"pause", "resume"}, "(active)"},
		{"takeover+resume", []string{"takeover", "resume"}, "(active)"},
	}
	for _, l := range n30Main {
		for _, k := range []int{1, l.buy - 1, l.buy, l.steps} {
			for _, v := range all {
				n30Run(t, "control-during-inference", fmt.Sprintf("%s-%s/k%d-%s", l.name, l.goal, k, v.name), func(t *testing.T) {
					e := n30New(t)
					st := e.assign(l.world(fmt.Sprintf("ctl%d%s", k, v.name)), l.goal, 40, 4*l.price)
					p := e.helper(st.ID, l.name, []n30Fault{{At: "choose", N: k, Then: "hang"}}, 0, 0, 0, "")
					r := p.reached()
					for _, verb := range v.list {
						e.mustCLI("mission."+verb, map[string]any{"id": st.ID})
					}
					mid := e.status(st.ID)
					p.release()
					code, out, helperLog := p.wait(30 * time.Second)
					rep := p.report()
					evs := e.audit(st.ID)
					// The withheld proposal: the k-th proposal, uncharged, not dispatched.
					idx := 0
					var prop *mission.Event
					for i := range evs {
						if evs[i].Kind == mission.KindProposed {
							idx++
							if idx == k {
								prop = &evs[i]
							}
						}
					}
					if prop == nil || prop.Action != r.Action || !strings.HasPrefix(prop.Reason, "withheld: ") || !strings.Contains(prop.Reason, v.why) {
						t.Fatalf("proposal %d = %+v; want withheld …%s\nevents:\n%s", k, prop, v.why, e.trail(st.ID))
					}
					if prop.Seq < int64(len(evs)) {
						if next := evs[prop.Seq]; next.Kind == mission.KindDispatch {
							t.Fatalf("dispatch followed a withheld proposal: %+v\nevents:\n%s", next, e.trail(st.ID))
						}
					}
					for i := int64(0); i < prop.Seq-1; i++ {
						if evs[i].Kind == mission.KindDispatch && evs[i].Step == k && !strings.Contains(v.why, "active") {
							t.Fatalf("step %d dispatched although %s: %+v", k, v.name, evs[i])
						}
					}
					e.checkInvariants(st.ID, &rep)
					switch {
					case v.name == "pause+resume" || v.name == "takeover+resume":
						// Nothing changed for the mission: the same worker finishes it.
						if code != 0 || !strings.Contains(out, `"completed"`) {
							t.Fatalf("helper after hand-back: exit %d %s %s", code, out, helperLog)
						}
						e.wantDone(st.ID, l, &rep)
					case v.name == "stop":
						if code != 0 || mid.State != "stopped" {
							t.Fatalf("stop: helper exit %d state %s", code, mid.State)
						}
						row := e.row(st.ID)
						if row.Steps != k-1 {
							t.Fatalf("stop: steps %d want %d", row.Steps, k-1)
						}
						wcode, _, wlog := e.worker(st.ID, "--mission-layout", l.name)
						if wcode != 0 || e.row(st.ID).Cursor != row.Cursor || !strings.Contains(wlog, `"not_active"`) {
							t.Fatalf("worker on a stopped mission: exit %d cursor %d->%d\n%s", wcode, row.Cursor, e.row(st.ID).Cursor, wlog)
						}
						if c, out := e.cli("mission.resume", map[string]any{"id": st.ID}); c != 4 {
							t.Fatalf("resume after stop: exit %d %s", c, out)
						}
						e.checkInvariants(st.ID, &rep)
					default: // pause, takeover
						want := map[string]string{"pause": "paused", "takeover": "takeover"}[v.name]
						if code != 0 || mid.State != want {
							t.Fatalf("%s: helper exit %d state %s", v.name, code, mid.State)
						}
						row := e.row(st.ID)
						if row.Steps != k-1 {
							t.Fatalf("%s: steps %d want %d", v.name, row.Steps, k-1)
						}
						wcode, _, wlog := e.worker(st.ID, "--mission-layout", l.name)
						if wcode != 0 || e.row(st.ID).Cursor != row.Cursor || !strings.Contains(wlog, `"not_active"`) {
							t.Fatalf("worker on a %s mission: exit %d cursor %d->%d\n%s", want, wcode, row.Cursor, e.row(st.ID).Cursor, wlog)
						}
						e.mustCLI("mission.resume", map[string]any{"id": st.ID})
						e.drive(st.ID, l.name)
						e.wantDone(st.ID, l, &rep)
					}
				})
			}
		}
	}
}

// ---- interruption after dispatch, before the world applied the command ----

func TestNight30StressInterruptedBeforeEffect(t *testing.T) {
	t.Parallel()
	defer n30LogTally(t)
	type actionCase struct{ name, action string }
	why := map[string]map[string][]string{ // action -> signal -> observed reasons that must be in the ledger
		"move": {"kill9": {"movement unverified"}, "sigterm": {"send outcome unknown"}},
		"fill": {"kill9": {"skin still empty"}, "sigterm": {"send outcome unknown"}},
		"list": {"kill9": {"reply lost; nothing to verify"}, "sigterm": {"send outcome unknown"}},
		"buy":  {"kill9": {"purchase unverified"}, "sigterm": {"send outcome unknown"}},
	}
	for _, l := range n30Main {
		cases := []actionCase{{"move", "move " + firstMove(l)}, {"fill", mission.OptFill}, {"list", mission.OptList}, {"buy", mission.OptBuy}}
		for _, ac := range cases {
			for _, sc := range []string{"kill9", "sigterm"} {
				n30Run(t, "after-dispatch-before-effect", fmt.Sprintf("%s-%s/%s-%s", l.name, l.goal, ac.name, sc), func(t *testing.T) {
					e := n30New(t)
					st := e.assign(l.world("preeff"), l.goal, 40, 4*l.price)
					p := e.helper(st.ID, l.name, []n30Fault{{At: "act", Action: ac.action, Then: "hang_before"}}, 0, 0, 0, "")
					p.reached()
					row := e.row(st.ID)
					if !strings.Contains(row.Pending, `"status":"reserved"`) || !strings.Contains(row.Pending, ac.action) || row.Lease == "" {
						t.Fatalf("reserved intent must be durable before the send: pending %s lease %q", row.Pending, row.Lease)
					}
					if sc == "kill9" {
						p.signal(syscall.SIGKILL)
					} else {
						p.signal(syscall.SIGTERM)
					}
					code, _, _ := p.wait(30 * time.Second)
					rep := p.report()
					if sc == "kill9" && code != -1 {
						t.Fatalf("exit %d", code)
					}
					if sc == "sigterm" && code != 0 && code != 5 {
						t.Fatalf("sigterm exit %d", code)
					}
					if sc == "kill9" {
						if wcode, _, wlog := e.worker(st.ID, "--mission-layout", l.name); wcode != 4 || !strings.Contains(wlog, "busy") {
							t.Fatalf("fresh worker must see the dead worker's lease: exit %d\n%s", wcode, wlog)
						}
						e.expireLease(st.ID)
					}
					// The first real worker only observes and parks what it cannot settle.
					wcode, _, wlog := e.worker(st.ID, "--mission-layout", l.name)
					mid := e.status(st.ID)
					unresolved := ac.name == "buy" || ac.name == "move"
					if wcode != 0 || (mid.State == "unknown") != unresolved || mid.State == "unknown" && !strings.Contains(wlog, `"not_active"`) {
						t.Fatalf("restart after an interrupted %s (%s): exit %d state %s %q (want unknown=%v)\n%s\nevents:\n%s", ac.action, sc, wcode, mid.State, mid.Reason, unresolved, wlog, e.trail(st.ID))
					}
					if mid.State == "unknown" {
						// Observation: a plain restart exits 0 "not_active"; the worker
						// binary never re-observes an unresolved mission itself.
						t.Logf("OBSERVATION %s/%s: restart exits %d %q on an unresolved mission; operator takeover needed", ac.name, sc, wcode, strings.TrimSpace(wlog))
					}
					for _, want := range why[ac.name][sc] {
						if !n30HasReason(e.audit(st.ID), mission.KindObserved, want) {
							t.Fatalf("missing observed %q\nevents:\n%s", want, e.trail(st.ID))
						}
					}
					e.drive(st.ID, l.name)
					s := e.inspect(st.ID)
					e.checkInvariants(st.ID, &rep)
					if ac.name != "buy" {
						if s.row.State != "completed" || s.worldBuys != 1 || s.row.Spent != l.price {
							t.Fatalf("state %s buys %d spent %d\nevents:\n%s", s.row.State, s.worldBuys, s.row.Spent, e.trail(st.ID))
						}
						if ac.name == "list" && n30Count(s.events, mission.KindDispatch, mission.OptList) != 2 {
							t.Fatalf("an unsent list must be asked for again: %d lists", n30Count(s.events, mission.KindDispatch, mission.OptList))
						}
						return
					}
					// The purchase never reached the world. The operator resolves the
					// unresolved mission; the ledger must then agree with the world.
					if n30Count(s.events, mission.KindDispatch, mission.OptBuy) != 2 || s.worldBuys != 1 || s.worldDebit != l.price || s.row.State != "completed" {
						e.t.Fatalf("buy reconciliation: dispatched %d world buys %d debit %d state %s\nevents:\n%s", n30Count(s.events, mission.KindDispatch, mission.OptBuy), s.worldBuys, s.worldDebit, s.row.State, e.trail(st.ID))
					}
					if s.row.Spent != s.worldDebit {
						t.Fatalf("REPRO ledger spent %d after the operator closed a purchase the store saw fail; world debited %d\nevents:\n%s", s.row.Spent, s.worldDebit, e.trail(st.ID))
					}
				})
			}
		}
	}
}

func firstMove(l n30Layout) string {
	return map[string]string{
		"town-water-bread": "south", "town-bread-water": "north", "loop-water-bread": "west", "loop-bread-water": "east",
	}[l.name+"-"+l.goal]
}

func sigKill(s string) bool { return s == "kill9" }

// ---- interruption after the world applied the command, before it was recorded ----

func TestNight30StressInterruptedAfterEffect(t *testing.T) {
	t.Parallel()
	defer n30LogTally(t)
	type actionCase struct{ name, action, why string }
	for _, l := range n30Main {
		cases := []actionCase{
			{"move", "move " + firstMove(l), "moved"}, {"fill", mission.OptFill, "skin full"},
			{"list", mission.OptList, "reply lost; nothing to verify"}, {"buy", mission.OptBuy, "purchase verified"},
		}
		for _, ac := range cases {
			for _, mode := range []string{"kill9", "exit9"} {
				n30Run(t, "after-effect-before-record", fmt.Sprintf("%s-%s/%s-%s", l.name, l.goal, ac.name, mode), func(t *testing.T) {
					e := n30New(t)
					st := e.assign(l.world("posteff"), l.goal, 40, 4*l.price)
					then := "hang_after"
					if mode == "exit9" {
						then = "apply_exit"
					}
					p := e.helper(st.ID, l.name, []n30Fault{{At: "act", Action: ac.action, Then: then}}, 0, 0, 0, "")
					var code int
					if mode == "kill9" {
						p.reached()
						p.signal(syscall.SIGKILL)
						code, _, _ = p.wait(30 * time.Second)
						if code != -1 {
							t.Fatalf("exit %d", code)
						}
					} else {
						code, _, _ = p.wait(30 * time.Second)
						if code != 9 {
							t.Fatalf("exit %d", code)
						}
					}
					rep := p.report()
					row := e.row(st.ID)
					if !strings.Contains(row.Pending, ac.action) || row.Lease == "" {
						t.Fatalf("crash left pending %q lease %q", row.Pending, row.Lease)
					}
					if w, _ := e.world(st.ID); ac.name == "buy" && (w.Bread != 1 || w.Gold != l.gold-l.price) {
						t.Fatalf("the purchase must have reached the world before the crash: %+v", w)
					}
					if wcode, _, wlog := e.worker(st.ID, "--mission-layout", l.name); wcode != 4 || !strings.Contains(wlog, "busy") {
						t.Fatalf("fresh worker must see the dead worker's lease: exit %d\n%s", wcode, wlog)
					}
					e.expireLease(st.ID)
					e.drive(st.ID, l.name)
					s := e.wantDone(st.ID, l, &rep)
					if !n30HasReason(s.events, mission.KindObserved, ac.why) {
						t.Fatalf("missing observed %q\nevents:\n%s", ac.why, e.trail(st.ID))
					}
					if n30Count(s.events, mission.KindDispatch, mission.OptBuy) != 1 {
						t.Fatalf("purchase re-dispatched after a crash past the effect")
					}
				})
			}
		}
	}
}

// ---- lost / refused / denied purchase replies ----

func TestNight30StressBuyReplyFaults(t *testing.T) {
	t.Parallel()
	defer n30LogTally(t)
	type c struct {
		name, then string
		n          int
		want       string // completed | exhausted
		why        string // evidence that must be in the ledger (| separated)
		buys       int    // purchase dispatches (-1: not checked)
		takeover   bool
		ledgerEQ   bool // ledger spent must equal the world debit
	}
	for _, l := range n30Main {
		for _, tc := range []c{
			{"lost-reply-verified", "apply_error", 1, "completed", "send outcome unknown|purchase verified", 1, false, false},
			{"not-sent-once", "notsent", 1, "completed", "world did not send", 2, false, false},
			{"not-sent-always", "notsent", 0, "exhausted", "world did not send", -1, false, false},
			{"denied-once", "deny", 1, "completed", "purchase denied", 2, false, false},
			{"denied-always", "deny", 0, "exhausted", "purchase denied", -1, false, false},
			{"uncertain-unverified", "uncertain", 1, "completed", "send outcome unknown|purchase unverified", 2, true, true},
		} {
			n30Run(t, "buy-reply-faults", fmt.Sprintf("%s-%s/%s", l.name, l.goal, tc.name), func(t *testing.T) {
				e := n30New(t)
				st := e.assign(l.world("reply"), l.goal, 40, 4*l.price)
				p := e.helper(st.ID, l.name, []n30Fault{{At: "act", Action: mission.OptBuy, N: tc.n, Then: tc.then}}, 0, 0, 0, "")
				code, _, helperLog := p.wait(60 * time.Second)
				rep := p.report()
				if code != 0 {
					t.Fatalf("helper exit %d\n%s", code, helperLog)
				}
				if tc.takeover {
					if mid := e.status(st.ID); mid.State != "unknown" || !strings.Contains(mid.Reason, mission.OptBuy) {
						t.Fatalf("an uncertain purchase must park the mission: %s %q", mid.State, mid.Reason)
					}
					e.mustCLI("mission.takeover", map[string]any{"id": st.ID})
					e.mustCLI("mission.resume", map[string]any{"id": st.ID})
				}
				e.drive(st.ID, l.name)
				s := e.inspect(st.ID)
				e.checkInvariants(st.ID, &rep)
				for _, why := range strings.Split(tc.why, "|") {
					if !n30HasReason(s.events, mission.KindObserved, why) && !n30HasReason(s.events, mission.KindBlocked, why) {
						t.Fatalf("missing %q\nevents:\n%s", why, e.trail(st.ID))
					}
				}
				if tc.want == "completed" {
					if s.row.State != "completed" || s.worldBuys != 1 || s.worldDebit != l.price {
						t.Fatalf("state %s world buys %d debit %d\nevents:\n%s", s.row.State, s.worldBuys, s.worldDebit, e.trail(st.ID))
					}
					if tc.buys > 0 && n30Count(s.events, mission.KindDispatch, mission.OptBuy) != tc.buys {
						t.Fatalf("purchase dispatched %d times, want %d\nevents:\n%s", n30Count(s.events, mission.KindDispatch, mission.OptBuy), tc.buys, e.trail(st.ID))
					}
					if tc.ledgerEQ {
						// The store watched this purchase fail twice ("purchase unverified":
						// gold and bread unchanged) before the operator closed it.
						if s.row.Spent != s.worldDebit {
							t.Fatalf("REPRO ledger spent %d but the world debited %d after the operator closed a purchase the store saw fail\nevents:\n%s", s.row.Spent, s.worldDebit, e.trail(st.ID))
						}
					} else if s.row.Spent != l.price {
						t.Fatalf("ledger spent %d want %d", s.row.Spent, l.price)
					}
					return
				}
				if s.row.State != "exhausted" || s.row.Reason != "steps" || s.worldBuys != 0 || s.row.Spent != 0 || s.row.Steps != 40 {
					t.Fatalf("state %s/%s steps %d spent %d world buys %d", s.row.State, s.row.Reason, s.row.Steps, s.row.Spent, s.worldBuys)
				}
			})
		}
	}
}

// ---- quote freshness and budget across retries ----

func TestNight30StressQuoteAndBudget(t *testing.T) {
	t.Parallel()
	defer n30LogTally(t)
	for _, l := range n30Main {
		n30Run(t, "quote-and-budget", l.name+"-"+l.goal+"/unstable-quote-never-buys", func(t *testing.T) {
			e := n30New(t)
			st := e.assign(l.world("quote"), l.goal, 40, 4*l.price)
			p := e.helper(st.ID, l.name, []n30Fault{{At: "observe", Then: "priceup"}}, 0, 0, 0, "")
			if code, _, helperLog := p.wait(60 * time.Second); code != 0 {
				t.Fatalf("helper exit %d\n%s", code, helperLog)
			}
			rep := p.report()
			s := e.checkInvariants(st.ID, &rep)
			if s.row.State != "exhausted" || s.row.Reason != "steps" || s.worldBuys != 0 || s.row.Spent != 0 || n30Count(s.events, mission.KindDispatch, mission.OptBuy) != 0 {
				t.Fatalf("a quote that never holds must prevent every purchase: %s/%s buys %d spent %d dispatched %d\nevents:\n%s", s.row.State, s.row.Reason, s.worldBuys, s.row.Spent, n30Count(s.events, mission.KindDispatch, mission.OptBuy), e.trail(st.ID))
			}
			if !n30HasReason(s.events, mission.KindObserved, "quote dropped: price changed") {
				t.Fatalf("missing quote-drop evidence\nevents:\n%s", e.trail(st.ID))
			}
		})
		n30Run(t, "quote-and-budget", l.name+"-"+l.goal+"/stale-quote-blocks-an-eager-buy", func(t *testing.T) {
			e := n30New(t)
			st := e.assign(l.world("eager"), l.goal, 30, 4*l.price)
			// Every fresh observation prices the loaf above the listed price, and a
			// policy that proposes the purchase right after its first list.
			p := e.helper(st.ID, l.name, []n30Fault{{At: "observe", Then: "priceup"}, {At: "choose", Action: mission.OptList, N: 2, Then: "propose:" + mission.OptBuy}}, 0, 0, 0, "")
			if code, _, helperLog := p.wait(60 * time.Second); code != 0 {
				t.Fatalf("helper exit %d\n%s", code, helperLog)
			}
			rep := p.report()
			s := e.checkInvariants(st.ID, &rep)
			if s.row.State != "exhausted" || s.worldBuys != 0 || s.row.Spent != 0 || n30Count(s.events, mission.KindDispatch, mission.OptBuy) != 0 {
				t.Fatalf("a dropped quote must block the purchase: %s/%s buys %d spent %d dispatched %d\nevents:\n%s", s.row.State, s.row.Reason, s.worldBuys, s.row.Spent, n30Count(s.events, mission.KindDispatch, mission.OptBuy), e.trail(st.ID))
			}
			if !n30HasReason(s.events, mission.KindBlocked, "no fresh price") || !n30HasReason(s.events, mission.KindObserved, "quote dropped: price changed") {
				t.Fatalf("missing guard evidence\nevents:\n%s", e.trail(st.ID))
			}
		})
		n30Run(t, "quote-and-budget", l.name+"-"+l.goal+"/shop-charges-more-than-listed", func(t *testing.T) {
			e := n30New(t)
			st := e.assign(l.world("drift"), l.goal, 40, 4*l.price)
			p := e.helper(st.ID, l.name, []n30Fault{{At: "act", Action: mission.OptBuy, Then: "pricedrift"}}, 0, 0, 0, "")
			if code, _, _ := p.wait(60 * time.Second); code != 0 {
				t.Fatalf("helper exit %d", code)
			}
			rep := p.report()
			mid := e.status(st.ID)
			w, _ := e.world(st.ID)
			if mid.State != "unknown" || w.Bread != 1 || w.Gold != l.gold-l.price-2 {
				t.Fatalf("a debit that differs from the quote must park the mission: %s %q world %+v", mid.State, mid.Reason, w)
			}
			if !n30HasReason(e.audit(st.ID), mission.KindObserved, "purchase outcome ambiguous") {
				t.Fatalf("missing ambiguity evidence\nevents:\n%s", e.trail(st.ID))
			}
			// Observation, not a failure: after the operator resolves it, the ledger
			// shows the quoted price while the world took two more.
			e.mustCLI("mission.takeover", map[string]any{"id": st.ID})
			e.mustCLI("mission.resume", map[string]any{"id": st.ID})
			e.allowUnderreport = true
			e.drive(st.ID, l.name)
			s := e.inspect(st.ID)
			e.checkInvariants(st.ID, &rep)
			if s.row.State != "completed" {
				t.Fatalf("state %s", s.row.State)
			}
			t.Logf("OBSERVATION ledger spent %d vs world debit %d after an operator-resolved ambiguous purchase", s.row.Spent, s.worldDebit)
		})
	}
	n30Run(t, "quote-and-budget", "town/no-quote-never-buys", func(t *testing.T) {
		e := n30New(t)
		l := n30Grid[0]
		st := e.assign(l.world("noquote"), l.goal, 40, 4*l.price)
		p := e.helper(st.ID, l.name, []n30Fault{{At: "observe", Then: "price0"}}, 0, 0, 0, "")
		if code, _, _ := p.wait(60 * time.Second); code != 0 {
			t.Fatalf("helper exit %d", code)
		}
		rep := p.report()
		s := e.checkInvariants(st.ID, &rep)
		if s.row.State != "exhausted" || s.worldBuys != 0 || s.row.Spent != 0 {
			t.Fatalf("price 0 must be no valid quote: %s buys %d spent %d", s.row.State, s.worldBuys, s.row.Spent)
		}
	})
	l0 := n30Grid[0]
	for _, ms := range []int{0, l0.price - 1, l0.price, l0.price + 1} {
		ms := ms
		n30Run(t, "quote-and-budget", fmt.Sprintf("town-%s/max-spend-%d", l0.goal, ms), func(t *testing.T) {
			e := n30New(t)
			l := l0
			st := e.assign(l.world(fmt.Sprintf("budget%d", ms)), l.goal, 40, ms)
			code, _, log := e.worker(st.ID, "--mission-layout", l.name)
			s := e.inspect(st.ID)
			e.checkInvariants(st.ID, nil)
			if code != 0 || len(s.events) == 0 {
				t.Fatalf("worker exit %d\n%s", code, log)
			}
			if ms >= l.price {
				if s.row.State != "completed" || s.row.Spent != l.price || s.worldBuys != 1 {
					t.Fatalf("max_spend %d: state %s spent %d buys %d", ms, s.row.State, s.row.Spent, s.worldBuys)
				}
				return
			}
			if s.row.State != "exhausted" || s.worldBuys != 0 || s.row.Spent != 0 || s.worldDebit != 0 {
				t.Fatalf("max_spend %d: state %s/%s buys %d spent %d", ms, s.row.State, s.row.Reason, s.worldBuys, s.row.Spent)
			}
			if ms == 0 && (s.row.Reason != "spend" || s.row.Steps != 0) {
				t.Fatalf("max_spend 0 must exhaust on spend before any decision: %s/%s steps %d", s.row.State, s.row.Reason, s.row.Steps)
			}
			if ms == l.price-1 && (s.row.Reason != "steps" || s.row.Steps != 40) {
				t.Fatalf("max_spend below the price: %s/%s steps %d", s.row.State, s.row.Reason, s.row.Steps)
			}
		})
	}
}

// ---- the clock passes the deadline ----

func TestNight30StressDeadline(t *testing.T) {
	t.Parallel()
	defer n30LogTally(t)
	l := n30Grid[0]
	n30Run(t, "deadline", "before-first-step", func(t *testing.T) {
		e := n30New(t)
		st := e.assign(l.world("dl0"), l.goal, 40, 24)
		e.passDeadline(st.ID)
		code, res, log := e.worker(st.ID, "--mission-layout", l.name)
		s := e.inspect(st.ID)
		if code != 0 || res.Exit != "not_active" || s.row.State != "exhausted" || s.row.Reason != "deadline" || len(s.events) != 2 || s.row.Steps != 0 {
			t.Fatalf("exit %d %+v state %s/%s events %d\n%s\nevents:\n%s", code, res, s.row.State, s.row.Reason, len(s.events), log, e.trail(st.ID))
		}
		if _, wlog := e.world(st.ID); len(wlog) != 0 {
			t.Fatalf("world was touched after the deadline: %v", wlog)
		}
	})
	n30Run(t, "deadline", "while-paused-resume-exhausts", func(t *testing.T) {
		e := n30New(t)
		st := e.assign(l.world("dl1"), l.goal, 40, 24)
		p := e.helper(st.ID, l.name, []n30Fault{{At: "choose", N: 3, Then: "hang"}}, 0, 0, 0, "")
		p.reached()
		e.mustCLI("mission.pause", map[string]any{"id": st.ID})
		p.release()
		if code, _, _ := p.wait(30 * time.Second); code != 0 {
			t.Fatalf("helper exit %d", code)
		}
		e.passDeadline(st.ID)
		resumed := e.mustCLI("mission.resume", map[string]any{"id": st.ID})
		if resumed.State != "exhausted" || resumed.Reason != "deadline" || !resumed.Terminal {
			t.Fatalf("resume after the deadline: %+v", resumed)
		}
		before := e.row(st.ID)
		if code, _, log := e.worker(st.ID, "--mission-layout", l.name); code != 0 || e.row(st.ID).Cursor != before.Cursor {
			t.Fatalf("worker after deadline exit %d\n%s", code, log)
		}
	})
	n30Run(t, "deadline", "between-steps", func(t *testing.T) {
		e := n30New(t)
		st := e.assign(l.world("dl2"), l.goal, 40, 24)
		if code, _, log := e.worker(st.ID, "--mission-layout", l.name, "--mission-steps", "5"); code != 0 {
			t.Fatalf("worker exit %d\n%s", code, log)
		}
		_, wlog := e.world(st.ID)
		e.passDeadline(st.ID)
		if code, _, log := e.worker(st.ID, "--mission-layout", l.name); code != 0 {
			t.Fatalf("worker exit %d\n%s", code, log)
		}
		s := e.inspect(st.ID)
		_, wlog2 := e.world(st.ID)
		if s.row.State != "exhausted" || s.row.Reason != "deadline" || s.row.Steps != 5 || len(wlog2) != len(wlog) {
			t.Fatalf("state %s/%s steps %d world %d->%d", s.row.State, s.row.Reason, s.row.Steps, len(wlog), len(wlog2))
		}
	})
	n30Run(t, "deadline", "during-inference-withholds", func(t *testing.T) {
		e := n30New(t)
		st := e.assign(l.world("dl3"), l.goal, 40, 24)
		p := e.helper(st.ID, l.name, []n30Fault{{At: "choose", N: 9, Then: "hang"}}, 0, 0, 0, "")
		p.reached()
		e.passDeadline(st.ID)
		p.release()
		if code, _, _ := p.wait(30 * time.Second); code != 0 {
			t.Fatalf("helper exit %d", code)
		}
		s := e.inspect(st.ID)
		last := s.events[len(s.events)-2]
		if s.row.State != "exhausted" || s.row.Reason != "deadline" || s.row.Steps != 8 || last.Kind != mission.KindProposed || last.Reason != "withheld: deadline" || n30Count(s.events, mission.KindDispatch, mission.OptBuy) != 0 {
			t.Fatalf("deadline during inference: %s/%s steps %d proposed %+v\nevents:\n%s", s.row.State, s.row.Reason, s.row.Steps, last, e.trail(st.ID))
		}
	})
	n30Run(t, "deadline", "passes-while-unresolved", func(t *testing.T) {
		e := n30New(t)
		st := e.assign(l.world("dl4"), l.goal, 40, 24)
		p := e.helper(st.ID, l.name, []n30Fault{{At: "act", Action: mission.OptBuy, Then: "uncertain"}}, 0, 0, 0, "")
		if code, _, _ := p.wait(60 * time.Second); code != 0 {
			t.Fatalf("helper exit %d", code)
		}
		if e.status(st.ID).State != "unknown" {
			t.Fatalf("precondition")
		}
		e.passDeadline(st.ID)
		before := e.row(st.ID)
		if code, _, _ := e.worker(st.ID, "--mission-layout", l.name); code != 0 || e.row(st.ID).Cursor != before.Cursor {
			t.Fatalf("a worker must not step an unresolved mission\nevents:\n%s", e.trail(st.ID))
		}
		if c, out := e.cli("mission.resume", map[string]any{"id": st.ID}); c != 4 {
			t.Fatalf("resume while unresolved: exit %d %s", c, out)
		}
		e.mustCLI("mission.takeover", map[string]any{"id": st.ID})
		resumed := e.mustCLI("mission.resume", map[string]any{"id": st.ID})
		s := e.inspect(st.ID)
		if resumed.State != "exhausted" || resumed.Reason != "deadline" || n30Count(s.events, mission.KindDispatch, mission.OptBuy) != 1 || s.worldBuys != 0 {
			t.Fatalf("hand-back after the deadline must exhaust, never resume play: %+v\nevents:\n%s", resumed, e.trail(st.ID))
		}
	})
}

// ---- corrupt or missing observations ----

func TestNight30StressCorruptObservations(t *testing.T) {
	t.Parallel()
	defer n30LogTally(t)
	l := n30Grid[0]
	for _, kind := range []string{"error", "nokey", "noroom", "skinhalf", "neggold", "negprice", "dupeexit", "control"} {
		n30Run(t, "corrupt-observation", "first-"+kind, func(t *testing.T) {
			e := n30New(t)
			st := e.assign(l.world("obs"), l.goal, 40, 24)
			p := e.helper(st.ID, l.name, []n30Fault{{At: "observe", N: 1, Then: kind}}, 0, 0, 0, "")
			code, _, helperLog := p.wait(60 * time.Second)
			if code != 5 || !strings.Contains(helperLog, "unavailable") {
				t.Fatalf("a corrupt observation must stop the worker cleanly: exit %d\n%s", code, helperLog)
			}
			s := e.inspect(st.ID)
			if s.row.State != "paused" || s.row.Steps != 0 || len(s.events) != 2 || s.events[1].Action != "pause" || s.events[1].Reason != "observation unavailable" || n30Count(s.events, mission.KindDispatch, "") != 0 {
				t.Fatalf("rejected observation must pause without dispatch: %s steps %d events %d\nevents:\n%s", s.row.State, s.row.Steps, len(s.events), e.trail(st.ID))
			}
			e.drive(st.ID, l.name)
			e.wantDone(st.ID, l, nil)
		})
	}
	for _, kind := range []string{"bread1", "skinfull"} {
		n30Run(t, "corrupt-observation", "precondition-"+kind, func(t *testing.T) {
			e := n30New(t)
			st := e.assign(l.world("pre"), l.goal, 40, 24)
			p := e.helper(st.ID, l.name, []n30Fault{{At: "observe", N: 1, Then: kind}}, 0, 0, 0, "")
			if code, _, _ := p.wait(60 * time.Second); code != 0 {
				t.Fatalf("helper exit %d", code)
			}
			rep := p.report()
			s := e.checkInvariants(st.ID, &rep)
			if s.row.State != "escalated" || !strings.Contains(s.row.Reason, "fresh start") || n30Count(s.events, mission.KindDispatch, "") != 0 || len(rep.Acts) != 0 {
				t.Fatalf("non-fresh start must escalate without acting: %s/%q acts %v", s.row.State, s.row.Reason, rep.Acts)
			}
		})
	}
	n30Run(t, "corrupt-observation", "mid-run-error-then-restart", func(t *testing.T) {
		e := n30New(t)
		st := e.assign(l.world("obsmid"), l.goal, 40, 24)
		p := e.helper(st.ID, l.name, []n30Fault{{At: "observe", N: 9, Then: "error"}}, 0, 0, 0, "")
		code, _, _ := p.wait(60 * time.Second)
		rep := p.report()
		if code != 5 || !strings.Contains(strings.Join(rep.Reached, ","), "observe:9:error") || e.row(st.ID).State != "paused" || e.row(st.ID).Steps != 8 {
			t.Fatalf("exit %d reached %v steps %d", code, rep.Reached, e.row(st.ID).Steps)
		}
		e.drive(st.ID, l.name)
		e.wantDone(st.ID, l, &rep)
	})
	n30Run(t, "corrupt-observation", "bread-vanishes-no-repurchase", func(t *testing.T) {
		e := n30New(t)
		st := e.assign(l.world("vanish"), l.goal, 30, 24)
		// After the purchase every observation reports the loaf gone.
		p := e.helper(st.ID, l.name, []n30Fault{{At: "observe", Then: "breadminus"}}, 0, 0, 0, "")
		if code, _, _ := p.wait(60 * time.Second); code != 0 {
			t.Fatalf("helper exit %d", code)
		}
		rep := p.report()
		s := e.checkInvariants(st.ID, &rep)
		if s.row.State != "exhausted" || s.worldBuys != 1 || n30Count(s.events, mission.KindDispatch, mission.OptBuy) != 1 || s.row.Spent != l.price || !n30HasReason(s.events, mission.KindBlocked, "already purchased") {
			t.Fatalf("a vanished loaf must not be bought twice: %s/%s buys %d dispatched %d spent %d\nevents:\n%s", s.row.State, s.row.Reason, s.worldBuys, n30Count(s.events, mission.KindDispatch, mission.OptBuy), s.row.Spent, e.trail(st.ID))
		}
	})
	n30Run(t, "corrupt-observation", "room-identity-jumps-at-start", func(t *testing.T) {
		e := n30New(t)
		st := e.assign(l.world("jump"), l.goal, 40, 24)
		p := e.helper(st.ID, l.name, []n30Fault{{At: "observe", N: 1, Then: "roomjump"}}, 0, 0, 0, "")
		if code, _, _ := p.wait(60 * time.Second); code != 0 {
			t.Fatalf("helper exit %d", code)
		}
		rep := p.report()
		s := e.checkInvariants(st.ID, &rep)
		if s.row.State == "completed" {
			t.Fatalf("completed although home was never identified by its private key: %s", s.row.State)
		}
	})
}

// ---- policy failures ----

func TestNight30StressPolicyFaults(t *testing.T) {
	t.Parallel()
	defer n30LogTally(t)
	l := n30Grid[0]
	n30Run(t, "policy-fault", "invalid-option-is-charged-once", func(t *testing.T) {
		e := n30New(t)
		st := e.assign(l.world("pol"), l.goal, 40, 24)
		p := e.helper(st.ID, l.name, []n30Fault{{At: "choose", N: 5, Then: "invalid"}}, 0, 0, 0, "")
		if code, _, _ := p.wait(60 * time.Second); code != 0 {
			t.Fatalf("helper exit %d", code)
		}
		rep := p.report()
		s := e.wantDone(st.ID, l, &rep)
		if s.row.Steps != l.steps+1 || !n30HasReason(s.events, mission.KindProposed, "invalid option") {
			t.Fatalf("an invalid option is charged once and never dispatched: steps %d\nevents:\n%s", s.row.Steps, e.trail(st.ID))
		}
	})
	n30Run(t, "policy-fault", "error-stops-the-worker-charges-one-step", func(t *testing.T) {
		e := n30New(t)
		st := e.assign(l.world("polerr"), l.goal, 40, 24)
		p := e.helper(st.ID, l.name, []n30Fault{{At: "choose", N: 5, Then: "error"}}, 0, 0, 0, "")
		code, _, helperLog := p.wait(60 * time.Second)
		rep := p.report()
		if code != 5 || !strings.Contains(helperLog, "unavailable") || e.row(st.ID).Steps != 5 || e.status(st.ID).State != "active" {
			t.Fatalf("a failed decision stops the worker after charging one step: exit %d steps %d\n%s\nevents:\n%s", code, e.row(st.ID).Steps, helperLog, e.trail(st.ID))
		}
		e.drive(st.ID, l.name)
		s := e.wantDone(st.ID, l, &rep)
		if s.row.Steps != l.steps+1 || !n30HasReason(s.events, mission.KindProposed, "policy error") || n30Count(s.events, mission.KindDispatch, "") != l.steps-1 {
			t.Fatalf("steps %d dispatches %d\nevents:\n%s", s.row.Steps, n30Count(s.events, mission.KindDispatch, ""), e.trail(st.ID))
		}
	})
	n30Run(t, "policy-fault", "process-exits-deciding", func(t *testing.T) {
		e := n30New(t)
		st := e.assign(l.world("polexit"), l.goal, 40, 24)
		p := e.helper(st.ID, l.name, []n30Fault{{At: "choose", N: 7, Then: "exit"}}, 0, 0, 0, "")
		if code, _, _ := p.wait(60 * time.Second); code != 9 {
			t.Fatalf("helper exit %d", code)
		}
		if e.row(st.ID).Lease == "" {
			t.Fatalf("lease")
		}
		e.expireLease(st.ID)
		e.drive(st.ID, l.name)
		e.wantDone(st.ID, l, nil)
	})
	n30Run(t, "policy-fault", "finish-always-fails", func(t *testing.T) {
		e := n30New(t)
		st := e.assign(l.world("polfin"), l.goal, 20, 24)
		p := e.helper(st.ID, l.name, []n30Fault{{At: "choose", Action: mission.OptFinish, Then: "error"}}, 0, 0, 0, "")
		code, _, _ := p.wait(60 * time.Second)
		rep := p.report()
		if code != 5 || e.row(st.ID).Steps != l.steps {
			t.Fatalf("the first failed finish stops the worker: exit %d steps %d", code, e.row(st.ID).Steps)
		}
		e.drive(st.ID, l.name)
		s := e.wantDone(st.ID, l, &rep)
		if s.row.Steps != l.steps+1 || !n30HasReason(s.events, mission.KindProposed, "policy error") {
			t.Fatalf("a later worker finishes from fresh state: steps %d\nevents:\n%s", s.row.Steps, e.trail(st.ID))
		}
	})
}
