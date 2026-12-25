package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/zax0rz/pawn-harness/internal/darkpawns"
	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/mission"
	"github.com/zax0rz/pawn-harness/internal/missionhost"
	"github.com/zax0rz/pawn-harness/internal/mudletmap"
)

// Mission mode is explicit: the owner launches one worker for one mission id.
//
//	pawn-worker --mission ID --mission-world synthetic [--mission-layout town|loop] [--mission-policy oracle|memento] [--mission-steps N]
//	pawn-worker --mission ID --mission-world darkpawns [--mission-steps N]   (live; owner env + consent)
//
// Optional: --mission-follow DURATION keeps the worker attached through pause,
// takeover and unknown for up to DURATION of idle time; --mission-pace DURATION
// waits between steps. --mission-policy memento (synthetic only) runs the real
// character-scoped mission memory policy with an offline chooser instead of the
// layout oracle; its memory lives in the same explicit PAWN_DB.
type missionArgs struct {
	id, world, layout, policy string
	steps                     int
	follow, pace              time.Duration
}

func isMissionInvocation(args []string) bool {
	for _, a := range args {
		if a == "--mission" || strings.HasPrefix(a, "--mission=") || strings.HasPrefix(a, "--mission-") {
			return true
		}
	}
	return false
}

func parseMissionArgs(args []string) (missionArgs, error) {
	var m missionArgs
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		name, val, hasVal := strings.Cut(args[i], "=")
		switch name {
		case "--mission", "--mission-world", "--mission-layout", "--mission-policy", "--mission-steps", "--mission-follow", "--mission-pace":
		default:
			return m, harness.InvalidError("unsupported argument in mission mode")
		}
		if seen[name] {
			return m, harness.InvalidError("duplicate " + name + " flag")
		}
		seen[name] = true
		if !hasVal {
			if i+1 >= len(args) {
				return m, harness.InvalidError(name + " requires a value")
			}
			i++
			val = args[i]
		}
		switch name {
		case "--mission":
			m.id = val
		case "--mission-world":
			m.world = val
		case "--mission-layout":
			m.layout = val
		case "--mission-policy":
			m.policy = val
		case "--mission-steps":
			n, err := strconv.Atoi(val)
			if err != nil || n <= 0 || n > 1000 {
				return m, harness.InvalidError("--mission-steps must be between 1 and 1000")
			}
			m.steps = n
		case "--mission-follow":
			d, err := time.ParseDuration(val)
			if err != nil || d <= 0 || d > 24*time.Hour {
				return m, harness.InvalidError("--mission-follow must be a duration between 0 and 24h")
			}
			m.follow = d
		case "--mission-pace":
			d, err := time.ParseDuration(val)
			if err != nil || d <= 0 || d > time.Minute {
				return m, harness.InvalidError("--mission-pace must be a duration between 0 and 1m")
			}
			m.pace = d
		}
	}
	if strings.TrimSpace(m.id) == "" {
		return m, harness.InvalidError("--mission is required")
	}
	switch m.world {
	case "synthetic":
		if m.layout == "" {
			m.layout = "town"
		}
		if _, ok := missionhost.SynthLayouts()[m.layout]; !ok {
			return m, harness.InvalidError("--mission-layout must be town or loop")
		}
		switch m.policy {
		case "":
			m.policy = "oracle"
		case "oracle", "memento":
		default:
			return m, harness.InvalidError("--mission-policy must be oracle or memento")
		}
	case "darkpawns":
		if m.layout != "" {
			return m, harness.InvalidError("--mission-layout applies only to the synthetic world")
		}
		if m.policy != "" {
			return m, harness.InvalidError("--mission-policy applies only to the synthetic world")
		}
	default:
		return m, harness.InvalidError("--mission-world must be synthetic or darkpawns")
	}
	return m, nil
}

func missionFail(err error) int {
	he := harness.SanitizeError(err)
	_, _ = fmt.Fprintf(os.Stderr, "pawn-worker: %s: %s\n", he.Code, he.Message)
	return harness.ExitCode(he)
}

func runMission(args []string) int {
	ma, err := parseMissionArgs(args)
	if err != nil {
		return missionFail(err)
	}
	if os.Getenv(missionhost.EnvMission) != "1" {
		return missionFail(harness.InvalidError("mission mode requires PAWN_MISSION=1"))
	}
	if ma.world == "darkpawns" {
		for _, k := range []string{envObjectiveDP, "PAWN_OBJECTIVE_WORLD", darkpawns.EnvWorkerOptIn} {
			if os.Getenv(k) != "" {
				return missionFail(harness.InvalidError("live mission mode cannot be combined with other worker modes"))
			}
		}
	}
	host, err := missionhost.OpenFromEnv(os.Getenv)
	if err != nil {
		return missionFail(err)
	}
	defer func() { _ = host.Close() }()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := host.Status(ctx, missionhost.IDRequest{ID: ma.id})
	if err != nil {
		return missionFail(err)
	}
	if missionhost.Terminal(st.State) || (st.State != "active" && ma.follow == 0) {
		writeMissionResult(os.Stdout, missionhost.WorkerResult{Status: st, Exit: "not_active"})
		return 0
	}
	if ma.world == "synthetic" && mission.OwnWords(st.Goal) {
		return missionFail(harness.InvalidError("the synthetic world only plays water-bread and bread-water"))
	}
	spec := mission.Spec{Scope: mission.Scope{World: st.World, Character: st.Character}}

	switch ma.world {
	case "synthetic":
		if !strings.HasPrefix(spec.Scope.World, "synthetic") {
			return missionFail(harness.DeniedError("synthetic worker only serves missions whose world starts with synthetic"))
		}
		dbPath, _ := missionhost.DBPathFromEnv(os.Getenv)
		db, err := missionhost.OpenSynthDB(dbPath)
		if err != nil {
			return missionFail(harness.UnavailableError("synthetic world unavailable"))
		}
		defer func() { _ = db.Close() }()
		return runSynthetic(ctx, host, db, dbPath, ma)
	default:
		spec.Goal, spec.MaxSpend = st.Goal, st.MaxSpend
		return runLive(ctx, host, spec, st.Spent, ma)
	}
}

func runSynthetic(ctx context.Context, host *missionhost.Host, db *sql.DB, dbPath string, ma missionArgs) int {
	w, err := missionhost.NewSynthWorld(db, ma.id, ma.layout)
	if err != nil {
		return missionFail(harness.InvalidError("unknown synthetic layout"))
	}
	var pol mission.Policy = missionhost.OraclePolicy{Layout: missionhost.SynthLayouts()[ma.layout]}
	var memento *missionhost.MementoSynth
	if ma.policy == "memento" {
		memento = missionhost.NewMementoSynth(dbPath, w)
		pol = memento
	}
	res, err := missionhost.RunWorker(ctx, host.Engine(), ma.id, w, pol, missionhost.WorkerOptions{MaxSteps: ma.steps, Progress: os.Stderr, Follow: ma.follow, Pace: ma.pace})
	if memento != nil {
		stats, _ := json.Marshal(memento.Stats())
		_, _ = fmt.Fprintf(os.Stderr, "pawn-worker: mission_memento %s\n", stats)
	}
	writeMissionResult(os.Stdout, res)
	if err != nil {
		return missionFail(err)
	}
	return 0
}

// liveDeps are the live worker's external effects; tests replace them.
type liveDeps struct {
	getenv    func(string) string
	connect   func(ctx context.Context, cfg missionhost.LiveConfig, spec mission.Spec, spent int) (liveWorld, error)
	decide    missionhost.DecideFunc
	newPolicy func(memoryPath string, opts harness.MissionPolicyOptions, choose func(context.Context, string, []string) (string, error)) mission.Policy
	stdout    io.Writer
	stderr    io.Writer
}

// liveWorld is a connected mission world with command accounting.
type liveWorld interface {
	mission.World
	Counts() any
	Close() error
}

type dpLiveWorld struct {
	*darkpawns.MissionWorld
	sess *darkpawns.Session
}

func (w dpLiveWorld) Counts() any  { return w.MissionWorld.Counts() }
func (w dpLiveWorld) Close() error { return w.sess.Close() }

func connectDarkPawns(ctx context.Context, cfg missionhost.LiveConfig, spec mission.Spec, spent int) (liveWorld, error) {
	sess, err := darkpawns.Connect(ctx)
	if err != nil {
		return nil, err
	}
	// Defense in depth beside the store's budget guard: the world itself refuses a
	// purchase above the remaining budget and checks the logged-in character.
	opts := []darkpawns.MissionOption{darkpawns.WithMissionCharacter(cfg.Character)}
	if remaining := spec.MaxSpend - spent; remaining > 0 {
		opts = append(opts, darkpawns.WithMissionMaxSpend(remaining))
	} else {
		opts = append(opts, darkpawns.WithMissionBeforeBuy(func() error { return harness.DeniedError("mission spend budget exhausted") }))
	}
	return dpLiveWorld{MissionWorld: darkpawns.NewMissionWorldWithOptions(sess, opts...), sess: sess}, nil
}

func defaultLiveDeps() liveDeps {
	return liveDeps{getenv: os.Getenv, connect: connectDarkPawns, newPolicy: newMissionPolicy, stdout: os.Stdout, stderr: os.Stderr}
}

func newMissionPolicy(memoryPath string, opts harness.MissionPolicyOptions, choose func(context.Context, string, []string) (string, error)) mission.Policy {
	return harness.NewMissionPolicyWithOptions(memoryPath, opts, choose)
}

func runLive(ctx context.Context, host *missionhost.Host, spec mission.Spec, spent int, ma missionArgs) int {
	return runLiveWith(ctx, defaultLiveDeps(), host, spec, spent, ma)
}

func runLiveWith(ctx context.Context, d liveDeps, host *missionhost.Host, spec mission.Spec, spent int, ma missionArgs) int {
	cfg, err := missionhost.LiveConfigFromEnv(d.getenv)
	if err != nil {
		return missionFail(err)
	}
	if strings.HasPrefix(cfg.World, "synthetic") {
		return missionFail(harness.InvalidError("PAWN_MISSION_WORLD must not name a synthetic world"))
	}
	// Scope is checked before any login.
	if err := cfg.CheckScope(spec); err != nil {
		return missionFail(err)
	}
	if cfg.Detailed && mission.OwnWords(spec.Goal) {
		return missionFail(harness.InvalidError("a goal in your own words needs PAWN_MISSION_VIEW=plain"))
	}
	// An owner who asked for a map gets it or an error, never a silent run without.
	opts := harness.MissionPolicyOptions{Locate: host.Locate(ma.id), Plain: !cfg.Detailed}
	if opts.Plain {
		cfg.Instructions = harness.PlainMissionInstructions(spec.Goal)
	}
	if cfg.Map != "" {
		m, err := mudletmap.Load(ctx, cfg.Map)
		if err != nil {
			return missionFail(harness.UnavailableError("PAWN_MISSION_MAP: " + err.Error()))
		}
		_, _ = fmt.Fprintf(d.stderr, "pawn-worker: mission_map rooms=%d\n", m.Rooms())
		opts.GameMap = host.GameMap(ma.id, m)
	}
	world, err := d.connect(ctx, cfg, spec, spent)
	if err != nil {
		return missionFail(err)
	}
	defer func() { _ = world.Close() }()
	chooser := missionhost.NewChooser(cfg, d.decide)
	pol := d.newPolicy(cfg.MemoryPath, opts, chooser.Choose)
	res, err := missionhost.RunWorker(ctx, host.Engine(), ma.id, world, pol, missionhost.WorkerOptions{MaxSteps: ma.steps, Progress: d.stderr, Follow: ma.follow, Pace: ma.pace})
	counts, _ := json.Marshal(world.Counts())
	_, _ = fmt.Fprintf(d.stderr, "pawn-worker: mission_model_calls %d\n", chooser.Calls())
	_, _ = fmt.Fprintf(d.stderr, "pawn-worker: dp_mission_commands %s\n", counts)
	writeMissionResult(d.stdout, res)
	if err != nil {
		return missionFail(err)
	}
	return 0
}

func writeMissionResult(w io.Writer, res missionhost.WorkerResult) {
	b, _ := json.Marshal(res)
	_, _ = fmt.Fprintln(w, string(b))
}
