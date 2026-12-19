package main

import (
	"context"
	"fmt"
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

	var objectives *harness.ObjectiveWorkerConfig
	if worldPath := strings.TrimSpace(os.Getenv("PAWN_OBJECTIVE_WORLD")); worldPath != "" {
		view := strings.TrimSpace(os.Getenv("PAWN_OBJECTIVE_VIEW"))
		if view == "" {
			view = harness.ViewModeCurrentLeg
		}
		if view != harness.ViewModeCurrentLeg && view != harness.ViewModeItinerary {
			return failInvalid("PAWN_OBJECTIVE_VIEW must be current_leg or itinerary")
		}
		if !filepath.IsAbs(worldPath) {
			return failInvalid("PAWN_OBJECTIVE_WORLD must be an absolute path")
		}
		world, werr := navworld.Open(worldPath, navworld.Town())
		if werr != nil {
			return failInvalid("PAWN_OBJECTIVE_WORLD could not be opened")
		}
		objectives = &harness.ObjectiveWorkerConfig{
			Adapter: world, Policy: navworld.Seeker{}, PolicyKind: "mock_seeker", ViewMode: view, MaxStepsPerDrain: objectiveSteps,
		}
	} else if objectiveSteps != 0 {
		return failInvalid("--objective-steps requires PAWN_OBJECTIVE_WORLD")
	}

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
