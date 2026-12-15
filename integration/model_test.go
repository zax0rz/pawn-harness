package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// Exercise the same executable and stdio path as the manual example. The
// scripted provider deliberately declines once to catch accidental fallback.
func TestModelShopDemo(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	dir := t.TempDir()
	server := filepath.Join(dir, "pawn-mcp")
	demo := filepath.Join(dir, "mcp-shop")
	for bin, src := range map[string]string{server: "../cmd/pawn-mcp", demo: "../examples/mcp-shop"} {
		cmd := exec.CommandContext(ctx, "go", "build", "-o", bin, src)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s", src, err, out)
		}
	}
	for _, key := range []string{"buy_bread", "wait"} {
		t.Run(key, func(t *testing.T) {
			var calls atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var req struct {
					Model    string
					Messages []struct{ Role, Content string }
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != "fixture-model" || len(req.Messages) != 2 || req.Messages[1].Role != "user" || r.URL.Path != "/v1/chat/completions" || r.Method != "POST" {
					t.Errorf("bad model call: %v %+v", err, req)
					http.Error(w, "bad request", 400)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"model":"fixture-model","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"action: %s"}}]}`, key)
			}))
			defer provider.Close()
			t.Setenv("PAWN_MODEL_URL", provider.URL+"/v1/chat/completions")
			t.Setenv("PAWN_MODEL_ID", "fixture-model")
			cmd := exec.CommandContext(ctx, demo, "-server", server)
			var log bytes.Buffer
			cmd.Stderr = &log
			output, err := cmd.Output()
			if err != nil {
				t.Fatalf("%v %s %s", err, log.String(), output)
			}
			if calls.Load() != 1 {
				t.Fatalf("got %d provider requests, want one after intervention", calls.Load())
			}
			lines := bytes.Split(bytes.TrimSpace(output), []byte("\n"))
			if len(lines) != 6 {
				t.Fatalf("expected six MCP tool calls, got %d", len(lines))
			}
			var review struct {
				Tool   string
				Result struct {
					Run struct {
						Status   string
						Commands int
					}
					Events []struct{ Type string }
				}
			}
			if err := json.Unmarshal(lines[5], &review); err != nil {
				t.Fatal(err)
			}
			run := review.Result.Run
			attempts := 0
			for _, e := range review.Result.Events {
				if e.Type == "model.attempt" {
					attempts++
				}
			}
			if review.Tool != "review" || attempts != 1 {
				t.Fatalf("missing model trace: %s", lines[5])
			}
			if key == "buy_bread" && (run.Status != "succeeded" || run.Commands != 1) {
				t.Fatalf("purchase: %+v", run)
			}
			if key == "wait" && (run.Status != "blocked" || run.Commands != 0) {
				t.Fatalf("policy fallback: %+v", run)
			}
		})
	}
}
