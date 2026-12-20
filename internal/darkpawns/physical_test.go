package darkpawns

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type tiredFake struct{ *navFake }

func (f tiredFake) CallTool(ctx context.Context, name string, args map[string]any) (*mcp.CallToolResult, error) {
	r, err := f.navFake.CallTool(ctx, name, args)
	if err != nil {
		return nil, err
	}
	body := r.StructuredContent.(map[string]any)
	if args["command"] == "north" {
		body["text"] = "22H 100M 1V > You are too exhausted.\r\n"
	}
	state := body["state"].(map[string]any)
	slot := func(value any) any {
		return map[string]any{"known": true, "fresh": true, "seq": body["seq"], "value": value}
	}
	state["vitals"] = slot(map[string]any{"hp": json.Number("22"), "maxhp": json.Number("22"), "mp": json.Number("100"), "maxmp": json.Number("100"), "mv": json.Number("1"), "maxmv": json.Number("80")})
	state["progression"] = slot(map[string]any{"position": "standing"})
	return r, nil
}
func TestExhaustionThroughNavigation(t *testing.T) {
	ctx := context.Background()
	f := tiredFake{newNavFake()}
	a := NewNavAdapter(newSession(f))
	l := &LazyNavAdapter{nav: a}
	if err := a.Send(ctx, "move north"); err != nil {
		t.Fatal(err)
	}
	o, err := a.Observe(ctx)
	if err != nil || !o.TransientFailure {
		t.Fatalf("missing refusal %+v %v", o, err)
	}
	p := l.Prompt()
	if p.LastFailure != "exhausted" || p.PostureAction() != "rest" || p.Vitals.MV != 1 {
		t.Fatalf("prompt %+v", p)
	}
	p.Vitals.Position = "resting"
	if err = l.ChangePosture(ctx, p, "stand"); err == nil {
		t.Fatal("trusted caller posture")
	}
	if err = l.ChangePosture(ctx, p, "rest"); err != nil {
		t.Fatal(err)
	}
	if err = l.ChangePosture(ctx, p, "rest"); err == nil {
		t.Fatal("duplicate rest")
	}
	if _, err = a.Observe(ctx); err != nil || l.Prompt().LastFailure != "" {
		t.Fatal("old refusal repeated")
	}
	if a.Counts().Postures != 1 {
		t.Fatal("posture count")
	}
}
