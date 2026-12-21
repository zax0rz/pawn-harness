package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/zax0rz/pawn-harness/internal/darkpawns"
	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/navworld"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if isMissionInvocation(args) {
		return runMission(args)
	}
	once := false
	objectiveSteps := 0
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--objective-steps" || strings.HasPrefix(arg, "--objective-steps="):
			if objectiveSteps != 0 {
				return failInvalid("duplicate --objective-steps flag")
			}
			val := strings.TrimPrefix(arg, "--objective-steps=")
			if arg == "--objective-steps" {
				if i+1 >= len(args) {
					return failInvalid("--objective-steps requires a value")
				}
				i++
				val = args[i]
			}
			n, convErr := strconv.Atoi(val)
			if convErr != nil || n <= 0 {
				return failInvalid("--objective-steps must be a positive integer")
			}
			objectiveSteps = n
		case arg == "--once":
			if once {
				_, _ = fmt.Fprintln(os.Stderr, "pawn-worker: invalid: duplicate --once flag")
				return harness.ExitCode(harness.InvalidError("duplicate --once flag"))
			}
			once = true
		default:
			return failInvalid("unsupported argument")
		}
	}

	objectives, closeObjectives, code := objectiveConfigFromEnv(objectiveSteps)
	if code != 0 {
		return code
	}
	defer closeObjectives()

	dbPath := strings.TrimSpace(os.Getenv("PAWN_DB"))
	if dbPath == "" {
		_, _ = fmt.Fprintln(os.Stderr, "pawn-worker: invalid: PAWN_DB is required")
		return harness.ExitCode(harness.InvalidError("PAWN_DB is required"))
	}

	shopAdapter, shopEnabled, err := darkpawns.NewWorkerAdapterFromEnv()
	if err != nil {
		he := harness.SanitizeError(err)
		_, _ = fmt.Fprintf(os.Stderr, "pawn-worker: %s: %s\n", he.Code, he.Message)
		return harness.ExitCode(he)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	svc := harness.NewService(dbPath)
	defer func() {
		_ = svc.Close()
	}()
	if shopEnabled {
		svc.SetDarkPawnsAdapter(shopAdapter)
	}

	if err := svc.RunWorker(ctx, harness.WorkerOptions{Once: once, ShopAdapter: shopAdapter, Objectives: objectives}); err != nil {
		he := harness.SanitizeError(err)
		_, _ = fmt.Fprintf(os.Stderr, "pawn-worker: %s: %s\n", he.Code, he.Message)
		return harness.ExitCode(he)
	}
	return 0
}

func failInvalid(msg string) int {
	_, _ = fmt.Fprintf(os.Stderr, "pawn-worker: invalid: %s\n", msg)
	return harness.ExitCode(harness.InvalidError(msg))
}

const (
	envObjectiveDP     = "PAWN_OBJECTIVE_DP"
	envObjectiveScript = "PAWN_OBJECTIVE_SCRIPT"
	maxScriptBytes     = 64 << 10
	maxScriptChoices   = 1000
)

// objectiveConfigFromEnv builds the opt-in objective config. The returned func
// must run before exit; it closes any Dark Pawns session and, in DP mode,
// prints the single dp_commands line. A non-zero code means exit with it.
func objectiveConfigFromEnv(objectiveSteps int) (*harness.ObjectiveWorkerConfig, func(), int) {
	noop := func() {}
	flag, enabled := os.LookupEnv("PAWN_OBJECTIVE_MEMENTO")
	if enabled && flag != "2" && flag != "2.1" {
		return nil, noop, failInvalid("PAWN_OBJECTIVE_MEMENTO must be unset, 2 or 2.1")
	}
	dpRaw, dpSet := os.LookupEnv(envObjectiveDP)
	if dpSet && dpRaw != "1" {
		return nil, noop, failInvalid("PAWN_OBJECTIVE_DP must be unset or 1")
	}
	worldPath := strings.TrimSpace(os.Getenv("PAWN_OBJECTIVE_WORLD"))
	scriptPath, scriptSet := os.LookupEnv(envObjectiveScript)
	if dpSet && worldPath != "" {
		return nil, noop, failInvalid("PAWN_OBJECTIVE_DP and PAWN_OBJECTIVE_WORLD are mutually exclusive")
	}
	if scriptSet && !dpSet {
		return nil, noop, failInvalid("PAWN_OBJECTIVE_SCRIPT requires PAWN_OBJECTIVE_DP=1")
	}
	view := strings.TrimSpace(os.Getenv("PAWN_OBJECTIVE_VIEW"))
	if view == "" {
		view = harness.ViewModeCurrentLeg
	}
	if (dpSet || worldPath != "") && view != harness.ViewModeCurrentLeg && view != harness.ViewModeItinerary {
		return nil, noop, failInvalid("PAWN_OBJECTIVE_VIEW must be current_leg or itinerary")
	}

	switch {
	case dpSet:
		if os.Getenv(darkpawns.EnvWorkerOptIn) == "1" {
			return nil, noop, failInvalid("PAWN_OBJECTIVE_DP cannot be combined with PAWN_DP_WORKER=1")
		}
		var policy harness.NavPolicy = navworld.Seeker{}
		kind := "mock_seeker"
		if scriptSet {
			choices, err := loadScript(scriptPath)
			if err != nil {
				return nil, noop, failInvalid("PAWN_OBJECTIVE_SCRIPT must be an absolute path to a JSON array of strings")
			}
			policy = &navworld.Scripted{Choices: choices}
			kind = "scripted"
		}
		lazy, charName, err := darkpawns.NewLazyNavAdapterFromEnv()
		if err != nil {
			he := harness.SanitizeError(err)
			_, _ = fmt.Fprintf(os.Stderr, "pawn-worker: %s: %s\n", he.Code, he.Message)
			return nil, noop, harness.ExitCode(he)
		}
		cfg := &harness.ObjectiveWorkerConfig{
			Memento: enabled, Wayfinding: flag == "2.1", Adapter: lazy, Policy: policy, PolicyKind: kind, ViewMode: view,
			MaxStepsPerDrain: objectiveSteps, CharacterID: charName,
		}
		return cfg, func() {
			_ = lazy.Close()
			printDPCommands(os.Stderr, lazy.Counts())
		}, 0
	case worldPath != "":
		if !filepath.IsAbs(worldPath) {
			return nil, noop, failInvalid("PAWN_OBJECTIVE_WORLD must be an absolute path")
		}
		world, werr := navworld.Open(worldPath, navworld.Town())
		if werr != nil {
			return nil, noop, failInvalid("PAWN_OBJECTIVE_WORLD could not be opened")
		}
		return &harness.ObjectiveWorkerConfig{
			Memento: enabled, Wayfinding: flag == "2.1", Adapter: world, Policy: navworld.Seeker{}, PolicyKind: "mock_seeker", ViewMode: view, MaxStepsPerDrain: objectiveSteps,
		}, noop, 0
	case objectiveSteps != 0:
		return nil, noop, failInvalid("--objective-steps requires PAWN_OBJECTIVE_WORLD or PAWN_OBJECTIVE_DP=1")
	}
	return nil, noop, 0
}

func printDPCommands(w io.Writer, c darkpawns.NavCommandCounts) {
	b, _ := json.Marshal(c)
	_, _ = fmt.Fprintf(w, "pawn-worker: dp_commands %s\n", b)
}

// loadScript reads a bounded JSON array of option strings from an absolute path.
func loadScript(path string) ([]string, error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("not absolute")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxScriptBytes+1))
	if err != nil || len(data) > maxScriptBytes {
		return nil, fmt.Errorf("unreadable or too large")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	var choices []string
	if err := dec.Decode(&choices); err != nil || choices == nil || len(choices) > maxScriptChoices {
		return nil, fmt.Errorf("invalid script")
	}
	if dec.More() {
		return nil, fmt.Errorf("trailing data")
	}
	return choices, nil
}
