// Command dp-shop runs one supervised purchase via an actual stdio MCP server.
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
	pause := flag.Bool("pause", false, "read a newline after login before shopping")
	flag.Parse()
	if err := run(*server, *pause); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type object = map[string]any

func run(server string, pause bool) error {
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
	task := "dp_shop"
	if os.Getenv("PAWN_DP_ROUTE") != "" {
		task = "dp_errand"
	}
	for i, name := range []string{"dp_connect", task, task, "dp_disconnect"} {
		if i == 1 && pause {
			var b [1]byte
			if _, err := os.Stdin.Read(b[:]); err != nil || b[0] != '\n' {
				return fmt.Errorf("setup cancelled")
			}
		}
		r, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: object{}})
		if err != nil || r.IsError {
			return fmt.Errorf("%s failed", name)
		}
		if err := out.Encode(object{"tool": name, "result": r.StructuredContent}); err != nil {
			return err
		}
	}
	return nil
}
