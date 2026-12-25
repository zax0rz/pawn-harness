package missionhost

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/zax0rz/pawn-harness/internal/decisions"
	"github.com/zax0rz/pawn-harness/internal/gemini"
	"github.com/zax0rz/pawn-harness/internal/harness"
)

// Model is a decision model that can play a mission.
type Model struct {
	ID      string // the PAWN_MISSION_MODEL value
	Name    string
	Version string // what is recorded beside each choice
	KeyName string // the environment variable holding its key
	connect func() DecideFunc
}

// The first is the default.
var models = []Model{
	{"gemini", "Gemini Decision 2", gemini.Model, harness.EnvGeminiKey, func() DecideFunc { return gemini.Decide }},
	{"jev", "Jev", decisions.DefaultJevModel, "TYPESAFE_API_KEY", func() DecideFunc { return jevDecide(nil) }},
}

func findModel(id string) (Model, bool) {
	if id == "" {
		return models[0], true
	}
	for _, m := range models {
		if m.ID == id {
			return m, true
		}
	}
	return Model{}, false
}

// apiKey returns the model's key, or nothing when it is missing or unusable.
func (m Model) apiKey(getenv func(string) string) string {
	key := strings.TrimSpace(getenv(m.KeyName))
	if hasControl(key) {
		return ""
	}
	return key
}

// jevDecide keeps one connection for the whole mission. transport nil means the
// real service.
func jevDecide(transport http.RoundTripper) DecideFunc {
	var mu sync.Mutex
	var jev *decisions.Adapter
	return func(ctx context.Context, key, input, instructions string, criteria map[string]string) (gemini.Result, error) {
		mu.Lock()
		defer mu.Unlock()
		if jev == nil {
			var err error
			if jev, err = decisions.NewJev(decisions.Config{APIKey: key, Timeout: liveModelTimeout, Transport: transport}); err != nil {
				return gemini.Result{}, err
			}
		}
		r, err := jev.Decide(ctx, decisions.Request{Input: input, Instructions: instructions, Criteria: criteria})
		if err != nil {
			res := gemini.Result{}
			var refused decisions.StatusError
			if errors.As(err, &refused) {
				res.HTTPStatus = refused.Status
			}
			return res, err
		}
		return gemini.Result{Choice: r.Choice, Confidence: r.Confidence, Probabilities: r.Probabilities, InputTokens: int64(r.Usage.InputTokens), HTTPStatus: http.StatusOK}, nil
	}
}

// ModelsRequest asks about the models. Check names one to try with a real call.
type ModelsRequest struct {
	Check string `json:"check,omitempty"`
}

// ModelStatus says whether a model could play here. It never carries a key.
type ModelStatus struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	KeyName   string `json:"key_name"`
	HasKey    bool   `json:"has_key"`
	Works     bool   `json:"works,omitempty"`
	LatencyMS int64  `json:"latency_ms,omitempty"`
	Problem   string `json:"problem,omitempty"`
}

// ModelsResult lists the models, the default first.
type ModelsResult struct {
	Models []ModelStatus `json:"models"`
}

// Models is for the owner, on the machine that holds the keys.
func Models(ctx context.Context, getenv func(string) string, req ModelsRequest) (ModelsResult, error) {
	return checkModels(ctx, getenv, req, models)
}

func checkModels(ctx context.Context, getenv func(string) string, req ModelsRequest, all []Model) (ModelsResult, error) {
	res := ModelsResult{}
	found := req.Check == ""
	for _, m := range all {
		key := m.apiKey(getenv)
		st := ModelStatus{ID: m.ID, Name: m.Name, KeyName: m.KeyName, HasKey: key != ""}
		if m.ID == req.Check {
			found = true
			if key == "" {
				st.Problem = "No key yet"
			} else {
				start := time.Now()
				r, err := m.connect()(ctx, key, "You are hungry. You stand in a bakery that sells bread for 3 coins. You have 20 coins.",
					"Choose one action.", map[string]string{"buy bread": "buy bread", "wait": "wait"})
				st.LatencyMS = time.Since(start).Milliseconds()
				st.Problem = modelProblem(r.HTTPStatus, err)
				st.Works = err == nil
			}
		}
		res.Models = append(res.Models, st)
	}
	if !found {
		return ModelsResult{}, harness.InvalidError("check must name a model")
	}
	return res, nil
}

// modelProblem never repeats what the provider said, which could quote a key.
func modelProblem(status int, err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.DeadlineExceeded):
		return "It took too long to answer"
	case status == http.StatusBadRequest, status == http.StatusUnauthorized, status == http.StatusForbidden:
		return "The key was refused" // Gemini answers a wrong key with 400
	case status == http.StatusPaymentRequired:
		return "The account is out of credit"
	case status == http.StatusTooManyRequests:
		return "Too many calls right now. Wait a minute"
	case status >= 400:
		return "The service has a problem right now"
	case status == 0:
		return "It could not be reached"
	}
	return "It gave an answer that made no sense"
}
