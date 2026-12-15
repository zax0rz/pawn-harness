package main

import (
	"context"
	"os"

	"github.com/zax0rz/pawn-harness/internal/cli"
	"github.com/zax0rz/pawn-harness/internal/harness"
)

func main() {
	os.Exit(run())
}

func run() int {
	svc := harness.NewService("")
	defer func() {
		_ = svc.Close()
	}()
	return cli.Run(context.Background(), svc, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
}
