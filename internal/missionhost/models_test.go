package missionhost

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/zax0rz/pawn-harness/internal/gemini"
	"github.com/zax0rz/pawn-harness/internal/mission"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jevSays(status int, body string) DecideFunc {
	return jevDecide(roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api.typesafe.ai" || r.Header.Get("Authorization") != "Bearer secret-jev" {
			return nil, io.ErrUnexpectedEOF
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
}

const jevAnswer = `{"model":"jev-1.16.0","answers":{"action":{"type":"choice","choice":"wait","confidence":0.9,"probabilities":{"wait":0.9,"buy bread":0.1}}},"usage":{"input_tokens":5,"output_tokens":1}}`

func TestLiveModelChoice(t *testing.T) {
	env := map[string]string{EnvLive: "1", EnvLiveWorld: "live", EnvLiveCharacter: "Wren", EnvLiveMemory: "/m.db", "PAWN_GEMINI_API_KEY": "secret-gemini"}
	get := func(k string) string { return env[k] }
	cfg, err := LiveConfigFromEnv(get)
	if err != nil || cfg.Model.ID != "gemini" || cfg.APIKey != "secret-gemini" {
		t.Fatalf("default: %q %v", cfg.Model.ID, err)
	}
	// Another model's key is never used in place of a missing one.
	env[EnvLiveModel] = "jev"
	if _, err = LiveConfigFromEnv(get); err == nil || !strings.Contains(err.Error(), "TYPESAFE_API_KEY") {
		t.Fatalf("missing key: %v", err)
	}
	env["TYPESAFE_API_KEY"] = "secret-jev"
	if cfg, err = LiveConfigFromEnv(get); err != nil || cfg.Model.ID != "jev" || cfg.APIKey != "secret-jev" {
		t.Fatalf("jev: %q %v", cfg.Model.ID, err)
	}
	env[EnvLiveModel] = "other"
	if _, err = LiveConfigFromEnv(get); err == nil {
		t.Fatal("accepted an unknown model")
	}

	// Jev's answer is dispatched and recorded under Jev's own name.
	h, ps, w := openHelpHost(t)
	var chooser *Chooser
	_, err = h.Engine().Step(t.Context(), ps.ID, w, mission.PolicyFunc(func(ctx context.Context, r mission.Request) (string, error) {
		odds := map[string]float64{}
		for _, o := range r.Options {
			odds[o] = 0
		}
		odds["look"] = 1
		b, err := json.Marshal(map[string]any{
			"model": "jev-1.16.0", "usage": map[string]int{"input_tokens": 5, "output_tokens": 1},
			"answers": map[string]any{"action": map[string]any{"type": "choice", "choice": "look", "confidence": 1, "probabilities": odds}},
		})
		if err != nil {
			return "", err
		}
		chooser = NewChooser(cfg, jevSays(200, string(b)))
		return chooser.Choose(ctx, "page", r.Options)
	}))
	if err != nil || chooser.Calls() != 1 {
		t.Fatal(err)
	}
	res, err := h.Decisions(t.Context(), DecisionsRequest{ID: ps.ID})
	if err != nil || len(res.Decisions) != 1 || res.Decisions[0].Choice != "look" || res.Decisions[0].Model != "jev-1.16.0" {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestModels(t *testing.T) {
	get := func(k string) string { return map[string]string{"TYPESAFE_API_KEY": "secret-jev"}[k] }
	res, err := Models(t.Context(), get, ModelsRequest{})
	if err != nil || len(res.Models) != 2 || res.Models[0].HasKey || !res.Models[1].HasKey || res.Models[1].Works {
		t.Fatalf("%+v %v", res, err)
	}
	if res, err = Models(t.Context(), get, ModelsRequest{Check: "gemini"}); err != nil || res.Models[0].Problem != "No key yet" {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err = Models(t.Context(), get, ModelsRequest{Check: "nobody"}); err == nil {
		t.Fatal("checked a model that does not exist")
	}
	fake := func(d DecideFunc) []Model {
		return []Model{{ID: "jev", KeyName: "TYPESAFE_API_KEY", connect: func() DecideFunc { return d }}}
	}
	for _, c := range []struct {
		decide  DecideFunc
		problem string
	}{
		{jevSays(200, jevAnswer), ""},
		{jevSays(401, "secret-jev is wrong"), "The key was refused"},
		{jevSays(429, ""), "Too many calls right now. Wait a minute"},
		{jevSays(503, ""), "The service has a problem right now"},
		{jevDecide(roundTrip(func(*http.Request) (*http.Response, error) { return nil, io.EOF })), "It could not be reached"},
		{func(context.Context, string, string, string, map[string]string) (gemini.Result, error) {
			return gemini.Result{}, context.DeadlineExceeded
		}, "It took too long to answer"},
	} {
		res, err := checkModels(t.Context(), get, ModelsRequest{Check: "jev"}, fake(c.decide))
		if err != nil || res.Models[0].Problem != c.problem || res.Models[0].Works != (c.problem == "") {
			t.Errorf("want %q: %+v %v", c.problem, res, err)
		}
		if b, _ := json.Marshal(res); strings.Contains(string(b), "secret-jev") {
			t.Errorf("leaked the key: %s", b)
		}
	}
}
