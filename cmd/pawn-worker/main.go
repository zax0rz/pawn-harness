package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/zax0rz/pawn-harness/internal/darkpawns"
	"github.com/zax0rz/pawn-harness/internal/harness"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	once := false
	for _, arg := range args {
		switch arg {
		case "--once":
			if once {
				_, _ = fmt.Fprintln(os.Stderr, "pawn-worker: invalid: duplicate --once flag")
				return harness.ExitCode(harness.InvalidError("duplicate --once flag"))
			}
			once = true
		default:
			_, _ = fmt.Fprintln(os.Stderr, "pawn-worker: invalid: unsupported argument")
			return harness.ExitCode(harness.InvalidError("unsupported argument"))
		}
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

	if err := svc.RunWorker(ctx, harness.WorkerOptions{Once: once, ShopAdapter: shopAdapter}); err != nil {
		he := harness.SanitizeError(err)
		_, _ = fmt.Fprintf(os.Stderr, "pawn-worker: %s: %s\n", he.Code, he.Message)
		return harness.ExitCode(he)
	}
	return 0
}
