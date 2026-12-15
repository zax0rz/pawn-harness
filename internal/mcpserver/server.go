package mcpserver

import (
	"context"
	"io"
	"log/slog"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zax0rz/pawn-harness/internal/harness"
)

// New constructs an official MCP Go SDK server exposing all Pawn Harness operations
// as typed tools over the shared harness.Service.
func New(svc *harness.Service, logOut io.Writer) *mcp.Server {
	if logOut == nil {
		logOut = io.Discard
	}
	logger := slog.New(slog.NewTextHandler(logOut, &slog.HandlerOptions{Level: slog.LevelError}))
	server := mcp.NewServer(&mcp.Implementation{
		Name:    "pawn-harness",
		Version: "0.1.0",
	}, &mcp.ServerOptions{
		Logger: logger,
	})

	registerTool(server, &mcp.Tool{
		Name:        "capabilities",
		Description: "Discover supported harness operations, deterministic fixture metadata, opt-in local model policy availability, and operational limits.",
	}, svc.Capabilities)

	registerTool(server, &mcp.Tool{
		Name:        "assign",
		Description: "Start a synthetic shop run (default deterministic fixture or opt-in local model policy), step once automatically, and return run state.",
	}, svc.Assign)

	registerTool(server, &mcp.Tool{
		Name:        "observe",
		Description: "Observe the current persisted state of a run.",
	}, svc.Observe)

	registerTool(server, &mcp.Tool{
		Name:        "intervene",
		Description: "Record a supervisor gold observation, resume the run under its persisted policy, and return updated run state.",
	}, svc.Intervene)

	registerTool(server, &mcp.Tool{
		Name:        "review",
		Description: "Return the current run state and its complete ordered event trace.",
	}, svc.Review)

	registerTool(server, &mcp.Tool{
		Name:        "events",
		Description: "Read persisted trace events after a strictly increasing sequence cursor.",
	}, svc.Events)

	return server
}

func registerTool[In, Out any](
	server *mcp.Server,
	tool *mcp.Tool,
	fn func(context.Context, In) (Out, error),
) {
	mcp.AddTool(server, tool, func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		out, err := fn(ctx, in)
		if err != nil {
			var zero Out
			return &mcp.CallToolResult{
				IsError: true,
				Content: []mcp.Content{
					&mcp.TextContent{Text: string(harness.MarshalErrorJSON(err))},
				},
			}, zero, nil
		}
		return nil, out, nil
	})
}
