package main

import (
	"bytes"
	"encoding/json"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

func TestPawnMenuCLIValidAndSnakeCase(t *testing.T) {
	row1 := `{"seq":1,"prompt_received":true,"command":"look","text":"Courtyard","state":{"connected":true,"gmcp_enabled":true,"vitals":{"known":true,"fresh":true,"seq":1,"value":{"hp":80,"maxhp":100,"mp":20,"maxmp":20,"mv":50,"maxmv":80}},"progression":{"known":true,"fresh":true,"seq":1,"value":{"exp":0,"tnl":1000,"position":"standing","fighting":false}},"combat":{"known":true,"fresh":true,"seq":1,"value":{"fighting":false}},"room":{"known":true,"fresh":true,"seq":1,"value":{"num":77701,"name":"Courtyard","exits":{"n":77702}}},"entities":{"known":true,"fresh":true,"seq":1,"value":{"num":77701,"players":[],"mobs":[{"name":"a gray beetle","target":"beetle","fighting":false}],"items":[]}},"inventory":{"known":true,"fresh":true,"seq":1,"value":[{"name":"a rye biscuit","vnum":88801}]},"equipment":{"known":true,"fresh":true,"seq":1,"value":{}}}}`
	row2 := `{"seq":2,"prompt_received":true,"command":"wait","text":"","state":{"connected":false,"gmcp_enabled":false}}`

	var stdout, stderr bytes.Buffer
	code := run([]string{"-max-options", "3"}, strings.NewReader(row1+"\n\n"+row2+"\n"), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit=%d stderr=%s", code, stderr.String())
	}

	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 output lines, got %d: %q", len(lines), stdout.String())
	}

	// Verify snake_case JSON fields on row 1 (truncated by -max-options=3).
	var m1 map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &m1); err != nil {
		t.Fatalf("row 1 invalid JSON: %v", err)
	}
	if _, ok := m1["truncated_count"]; !ok {
		t.Fatalf("expected snake_case truncated_count in %s", lines[0])
	}
	if strings.Contains(lines[0], "77701") || strings.Contains(lines[0], "77702") || strings.Contains(lines[0], "88801") {
		t.Fatalf("world identifier leaked into CLI output: %s", lines[0])
	}
	opts1, ok := m1["options"].([]any)
	if !ok || len(opts1) != 3 {
		t.Fatalf("expected 3 options, got %+v", m1["options"])
	}
	firstOpt := opts1[0].(map[string]any)
	if _, ok := firstOpt["target_kind"]; !ok {
		t.Fatalf("expected snake_case target_kind in option: %+v", firstOpt)
	}

	// Row 2 (disconnected) must serialize empty options as [] (not null) with status=empty.
	if !strings.Contains(lines[1], `"options":[]`) || !strings.Contains(lines[1], `"status":"empty"`) {
		t.Fatalf("unexpected disconnected output: %s", lines[1])
	}
}

func TestPawnMenuCLIMalformedRowDoesNotLeakWorldIDs(t *testing.T) {
	bad := `{"seq":1,"prompt_received":true,"state":{"connected":true,"gmcp_enabled":true,"doors":{"known":true,"fresh":true,"value":{"num":"98765","doors":{}}}}}`
	var stdout, stderr bytes.Buffer
	code := run(nil, strings.NewReader(bad+"\n"), &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected exit 1, got %d", code)
	}
	if strings.Contains(stderr.String(), "98765") {
		t.Fatalf("world ID leaked into stderr: %s", stderr.String())
	}
}

func TestPawnMenuOpensNoSockets(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "main.go", nil, parser.ImportsOnly)
	if err != nil {
		t.Fatalf("parse main.go: %v", err)
	}
	for _, imp := range file.Imports {
		path := strings.Trim(imp.Path.Value, `"`)
		if path == "net" || strings.HasPrefix(path, "net/") || path == "os/exec" {
			t.Fatalf("pawn-menu must not import %q", path)
		}
	}
}
