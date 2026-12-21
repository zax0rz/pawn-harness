package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/mcpserver"
	"github.com/zax0rz/pawn-harness/internal/missionhost"
)

func main() {
	os.Exit(run())
}

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	svc := harness.NewService("")
	defer func() {
		_ = svc.Close()
	}()

	server := mcpserver.New(svc, os.Stderr)
	host, err := missionhost.OpenFromEnv(os.Getenv)
	if err != nil {
		he := harness.SanitizeError(err)
		_, _ = fmt.Fprintf(os.Stderr, "pawn-mcp: %s: %s\n", he.Code, he.Message)
		return harness.ExitCode(he)
	}
	if host != nil {
		defer func() { _ = host.Close() }()
		mcpserver.EnableMission(server, host)
	}
	if os.Getenv("PAWN_DP_MCP") != "" {
		defer mcpserver.EnablePlay(server, os.Getenv("PAWN_DP_RUN"))()
	}
	if err := server.Run(ctx, &mcp.StdioTransport{}); err != nil && ctx.Err() == nil {
		_, _ = fmt.Fprintln(os.Stderr, "pawn-mcp: server stopped with error")
		return 1
	}
	return 0
}
