// Command mcp-shop runs one supervised purchase via an actual stdio MCP server.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func main() {
	server := flag.String("server", "./bin/pawn-mcp", "stdio server binary")
	gold := flag.Int("gold", 5, "observed gold to report to the agent")
	policy := flag.String("policy", "model", "model for local or gemini for a remote decision")
	flag.Parse()
	if err := run(*server, *gold, *policy); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type object = map[string]any

func run(server string, gold int, policy string) error {
	if policy != "model" && policy != "gemini" {
		return fmt.Errorf("unsupported policy")
	}
	if gold < 0 {
		return fmt.Errorf("gold must be nonnegative")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	// Each demo has its own store, even when PAWN_DB is set in the shell.
	dir, err := os.MkdirTemp("", "pawn-shop-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	cmd := exec.CommandContext(ctx, server)
	cmd.Env = append(os.Environ(), "PAWN_DB="+filepath.Join(dir, "shop.db"))
	cmd.Stderr = os.Stderr
	client := mcp.NewClient(&mcp.Implementation{Name: "shop-supervisor", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		return err
	}
	defer session.Close()
	out := json.NewEncoder(os.Stdout)
	call := func(tool string, args object) (object, error) {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			return nil, fmt.Errorf("%s: %w", tool, err)
		}
		if result.IsError {
			b, _ := json.Marshal(result.Content)
			return nil, fmt.Errorf("%s: %s", tool, b)
		}
		body, ok := result.StructuredContent.(object)
		if !ok {
			return nil, fmt.Errorf("%s: missing structured response", tool)
		}
		return body, out.Encode(object{"tool": tool, "result": body})
	}
	if _, err = call("capabilities", object{}); err != nil {
		return err
	}
	blocked, err := call("assign", object{"request_id": "shop-start", "character_id": "scout", "objective": "buy bread", "policy": policy, "max_decisions": 3})
	if err != nil {
		return err
	}
	if blocked["status"] != "blocked" || blocked["reason"] != "unknown_gold" || fmt.Sprint(blocked["commands"]) != "0" {
		return fmt.Errorf("expected a hold before inference")
	}
	id := blocked["run_id"]
	observed, err := call("observe", object{"run_id": id})
	if err != nil {
		return err
	}
	if _, err = call("intervene", object{"request_id": "shop-balance", "run_id": id, "expected_revision": observed["revision"], "gold": gold}); err != nil {
		return err
	}
	if _, err = call("events", object{"run_id": id, "after": 0}); err != nil {
		return err
	}
	_, err = call("review", object{"run_id": id})
	return err
}
