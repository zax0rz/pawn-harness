package main

import (
	"context"
	"os"

	"github.com/zax0rz/pawn-harness/internal/cli"
	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/missionhost"
)

func main() {
	os.Exit(run())
}

func run() int {
	svc := harness.NewService("")
	defer func() {
		_ = svc.Close()
	}()
	var open cli.MissionOpener
	if os.Getenv(missionhost.EnvMission) != "" {
		// Opt-in: the store is opened only for mission.* operations.
		open = func() (*missionhost.Host, error) { return missionhost.OpenFromEnv(os.Getenv) }
	}
	return cli.RunWithMission(context.Background(), svc, open, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
}
