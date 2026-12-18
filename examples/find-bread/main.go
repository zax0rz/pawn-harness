// Command find-bread runs one opt-in autonomous bakery exploration and bread
// purchase via an actual stdio pawn-mcp server using the official MCP Go SDK.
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
	pause := flag.Bool("pause", false, "read a newline after login before exploring")
	timeout := flag.Duration("timeout", 10*time.Minute, "overall timeout for exploration and purchase")
	flag.Parse()
	if err := run(*server, *pause, *timeout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type object = map[string]any

func validateEnv() error {
	if os.Getenv("PAWN_DP_ROUTE") != "" {
		return fmt.Errorf("PAWN_DP_ROUTE must be unset for autonomous find-bread mode")
	}
	if v := os.Getenv("PAWN_DP_EXPLORE"); v != "" && v != "1" {
		return fmt.Errorf("PAWN_DP_EXPLORE must be unset or 1")
	}
	if v := os.Getenv("PAWN_DP_OPEN_ACTIONS"); v != "" && v != "1" {
		return fmt.Errorf("PAWN_DP_OPEN_ACTIONS must be unset or 1")
	}
	if v := os.Getenv("PAWN_DP_PROVIDER"); v != "" && v != "model" {
		return fmt.Errorf("find-bread only supports the local model provider")
	}
	return nil
}

func run(server string, pause bool, timeout time.Duration) error {
	if timeout <= 0 {
		return fmt.Errorf("timeout must be positive")
	}
	if err := validateEnv(); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	// Each demo has its own store, even when PAWN_DB is set in the shell.
	dir, err := os.MkdirTemp("", "pawn-find-bread-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	cmd := exec.CommandContext(ctx, server)
	cmd.Env = append(os.Environ(),
		"PAWN_DB="+filepath.Join(dir, "shop.db"),
		"PAWN_DP_EXPLORE=1",
	)
	cmd.Stderr = os.Stderr

	client := mcp.NewClient(&mcp.Implementation{Name: "find-bread-supervisor", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		return err
	}
	defer session.Close()

	out := json.NewEncoder(os.Stdout)
	connected := false
	disconnected := false
	defer func() {
		if connected && !disconnected {
			dCtx, dCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer dCancel()
			_, _ = session.CallTool(dCtx, &mcp.CallToolParams{Name: "dp_disconnect", Arguments: object{}})
		}
	}()

	call := func(name string) error {
		r, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: object{}})
		if err != nil || r.IsError {
			return fmt.Errorf("%s failed", name)
		}
		return out.Encode(object{"tool": name, "result": r.StructuredContent})
	}

	if err := call("dp_connect"); err != nil {
		return err
	}
	connected = true

	if pause {
		var b [1]byte
		if _, err := os.Stdin.Read(b[:]); err != nil || b[0] != '\n' {
			return fmt.Errorf("setup cancelled")
		}
	}

	if err := call("dp_find_bread"); err != nil {
		return err
	}

	if err := call("dp_disconnect"); err != nil {
		return err
	}
	disconnected = true
	return nil
}
