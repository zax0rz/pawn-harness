package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/darkpawns"
)

func clearObjEnv(t *testing.T) {
	for _, k := range []string{"PAWN_OBJECTIVE_MEMENTO", "PAWN_OBJECTIVE_DP", "PAWN_OBJECTIVE_WORLD", "PAWN_OBJECTIVE_SCRIPT", "PAWN_OBJECTIVE_VIEW", "PAWN_DP_WORKER"} {
		t.Setenv(k, "")
		_ = os.Unsetenv(k)
	}
}

func TestObjectiveDPEnvRejections(t *testing.T) {
	clearObjEnv(t)
	dir := t.TempDir()
	script := filepath.Join(dir, "s.json")
	_ = os.WriteFile(script, []byte(`["move east"]`), 0o600)
	cases := map[string]map[string]string{
		"bad memory":   {"PAWN_OBJECTIVE_MEMENTO": "1"},
		"bad value":    {"PAWN_OBJECTIVE_DP": "true"},
		"empty value":  {"PAWN_OBJECTIVE_DP": ""},
		"both":         {"PAWN_OBJECTIVE_DP": "1", "PAWN_OBJECTIVE_WORLD": filepath.Join(dir, "w.json")},
		"script no dp": {"PAWN_OBJECTIVE_SCRIPT": script},
		"shop too":     {"PAWN_OBJECTIVE_DP": "1", "PAWN_DP_WORKER": "1"},
		"relative":     {"PAWN_OBJECTIVE_DP": "1", "PAWN_OBJECTIVE_SCRIPT": "s.json"},
		"not array":    {"PAWN_OBJECTIVE_DP": "1", "PAWN_OBJECTIVE_SCRIPT": writeTmp(t, dir, `{"a":1}`)},
		"dp env unset": {"PAWN_OBJECTIVE_DP": "1"},
	}
	for name, env := range cases {
		t.Run(name, func(t *testing.T) {
			clearObjEnv(t)
			for _, k := range []string{"PAWN_DP_MCP", "DP_HOST", "DP_PORT", "DP_CHAR_NAME", "DP_CHAR_PASS"} {
				t.Setenv(k, "")
			}
			for k, v := range env {
				t.Setenv(k, v)
			}
			if _, _, code := objectiveConfigFromEnv(0); code != 2 {
				t.Fatalf("code %d want 2", code)
			}
		})
	}
}

func writeTmp(t *testing.T, dir, body string) string {
	p := filepath.Join(dir, "x"+t.Name()[len(t.Name())-1:]+".json")
	_ = os.WriteFile(p, []byte(body), 0o600)
	return p
}

func TestObjectiveDPValidEnvScriptedAndSeeker(t *testing.T) {
	clearObjEnv(t)
	dir := t.TempDir()
	mcp := filepath.Join(dir, "mcp")
	_ = os.WriteFile(mcp, []byte("#!/bin/sh\n"), 0o700)
	t.Setenv("PAWN_DP_MCP", mcp)
	t.Setenv("DP_HOST", "127.0.0.1")
	t.Setenv("DP_PORT", "4000")
	t.Setenv("DP_CHAR_NAME", "Walker")
	t.Setenv("DP_CHAR_PASS", "pw-not-logged")
	t.Setenv("PAWN_OBJECTIVE_DP", "1")

	cfg, done, code := objectiveConfigFromEnv(3)
	if code != 0 || cfg == nil || cfg.Memento || cfg.PolicyKind != "mock_seeker" || cfg.CharacterID != "Walker" || cfg.MaxStepsPerDrain != 3 {
		t.Fatalf("seeker cfg %+v code %d", cfg, code)
	}
	done() // never connected: closes cleanly

	script := filepath.Join(dir, "s.json")
	_ = os.WriteFile(script, []byte(`["move east","finish"]`), 0o600)
	t.Setenv("PAWN_OBJECTIVE_SCRIPT", script)
	t.Setenv("PAWN_OBJECTIVE_MEMENTO", "2")
	cfg, done, code = objectiveConfigFromEnv(0)
	if code != 0 || cfg == nil || !cfg.Memento || cfg.Wayfinding || cfg.PolicyKind != "scripted" {
		t.Fatalf("scripted cfg %+v code %d", cfg, code)
	}
	done()
	t.Setenv("PAWN_OBJECTIVE_MEMENTO", "2.1")
	cfg, done, code = objectiveConfigFromEnv(0)
	if code != 0 || cfg == nil || !cfg.Wayfinding || !cfg.Memento {
		t.Fatalf("wayfinding cfg %+v code %d", cfg, code)
	}
	done()
}

func TestPrintDPCommandsFormat(t *testing.T) {
	var b bytes.Buffer
	printDPCommands(&b, darkpawns.NavCommandCounts{Look: 3, Exits: 2, Moves: 1})
	if got, want := b.String(), "pawn-worker: dp_commands {\"look\":3,\"exits\":2,\"moves\":1}\n"; got != want {
		t.Fatalf("%q", got)
	}
}
