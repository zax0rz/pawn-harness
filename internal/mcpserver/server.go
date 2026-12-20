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
		Description: "Discover supported harness operations, deterministic fixture metadata, opt-in model policy availability, and operational limits.",
	}, svc.Capabilities)

	registerTool(server, &mcp.Tool{
		Name:        "assign",
		Description: "Start a synthetic shop run (default deterministic fixture or opt-in model policy), step once automatically, and return run state.",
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

	registerTool(server, &mcp.Tool{
		Name:        "session.start",
		Description: "Start a local durable session for a character in the deterministic synthetic fixture.",
	}, svc.SessionStart)

	registerTool(server, &mcp.Tool{
		Name:        "session.list",
		Description: "List persisted durable sessions (including stopped) with bounded pagination.",
	}, svc.SessionList)

	registerTool(server, &mcp.Tool{
		Name:        "session.attach",
		Description: "Fetch a consistent persisted snapshot for a durable session.",
	}, svc.SessionAttach)

	registerTool(server, &mcp.Tool{
		Name:        "session.events",
		Description: "Read strictly ascending per-session events across runs after a cursor.",
	}, svc.SessionEvents)

	registerTool(server, &mcp.Tool{
		Name:        "session.pause",
		Description: "Pause an active durable session, blocking mutations until resumed.",
	}, svc.SessionPause)

	registerTool(server, &mcp.Tool{
		Name:        "session.resume",
		Description: "Resume a paused durable session without issuing any new fixture commands.",
	}, svc.SessionResume)

	registerTool(server, &mcp.Tool{
		Name:        "session.stop",
		Description: "Stop an idle, active, or paused durable session and cancel any pending work.",
	}, svc.SessionStop)

	registerTool(server, &mcp.Tool{
		Name:        "session.shop",
		Description: "Queue one bounded bread purchase for an idle durable session without inline game I/O.",
	}, svc.SessionShop)

	registerTool(server, &mcp.Tool{
		Name:        "objective.start",
		Description: "Start an ordered objective (legs verified only from observations) on an idle durable session.",
	}, svc.ObjectiveStart)

	registerTool(server, &mcp.Tool{
		Name:        "objective.attach",
		Description: "Fetch a read-only snapshot of an objective, including per-leg evidence.",
	}, svc.ObjectiveAttach)

	registerTool(server, &mcp.Tool{
		Name:        "objective.pause",
		Description: "Pause an active objective so the worker takes no further steps.",
	}, svc.ObjectivePause)

	registerTool(server, &mcp.Tool{
		Name:        "objective.resume",
		Description: "Resume a paused objective without sending any command.",
	}, svc.ObjectiveResume)

	registerTool(server, &mcp.Tool{
		Name:        "objective.stop",
		Description: "Stop an open objective (terminal) and return its session to idle.",
	}, svc.ObjectiveStop)

	registerTool(server, &mcp.Tool{
		Name:        "objective.finish",
		Description: "Explicitly finish an objective; completes only when every leg has observation evidence.",
	}, svc.ObjectiveFinish)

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
