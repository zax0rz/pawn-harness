package decisions

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	DefaultJevEndpoint    = "https://api.typesafe.ai/v1/systemone"
	DefaultJevModel       = "jev-1.16.0"
	DefaultOpenAIEndpoint = "https://api.openai.com/v1/decisions"
	DefaultOpenAIModel    = "gpt-6-luna"
	QuestionName          = "action"
	DefaultTimeout        = 15 * time.Second
	DefaultMaxBody        = int64(1 << 20)
)

var (
	ErrRedirectBlocked          = errors.New("redirects are not allowed")
	_                  Provider = (*Adapter)(nil)
)

// StatusError is a refusal by the provider's server.
type StatusError struct {
	Provider string
	Status   int
}

func (e StatusError) Error() string {
	return fmt.Sprintf("%s: unexpected HTTP status %d", e.Provider, e.Status)
}

type Request struct {
	Input        string            `json:"input"`
	Instructions string            `json:"instructions"`
	Criteria     map[string]string `json:"criteria"`
}

type Usage struct {
	InputTokens      int `json:"input_tokens"`
	OutputTokens     int `json:"output_tokens"`
	CachedTokens     int `json:"cached_tokens,omitempty"`
	CacheWriteTokens int `json:"cache_write_tokens,omitempty"`
}

type Result struct {
	Provider      string             `json:"provider"`
	Model         string             `json:"model"`
	Choice        string             `json:"choice"`
	Confidence    float64            `json:"confidence"`
	Probabilities map[string]float64 `json:"probabilities"`
	Usage         Usage              `json:"usage"`
}

type Config struct {
	APIKey, Endpoint, Model string
	Timeout                 time.Duration
	MaxBodyBytes            int64
	Transport               http.RoundTripper
}

type Provider interface {
	Name() string
	Decide(ctx context.Context, req Request) (Result, error)
}

type Adapter struct {
	provider, apiKey, endpoint, model string
	timeout                           time.Duration
	maxBody                           int64
	http                              *http.Client
}

func NewJev(cfg Config) (*Adapter, error) {
	return newAdapter("jev", DefaultJevEndpoint, DefaultJevModel, cfg)
}

func NewOpenAI(cfg Config) (*Adapter, error) {
	return newAdapter("openai", DefaultOpenAIEndpoint, DefaultOpenAIModel, cfg)
}

func newAdapter(provider, defEP, defModel string, cfg Config) (*Adapter, error) {
	if cfg.APIKey == "" || strings.TrimSpace(cfg.APIKey) != cfg.APIKey || strings.ContainsAny(cfg.APIKey, "\r\n\t") {
		return nil, fmt.Errorf("%s: invalid API key", provider)
	}
	ep, model := cmp.Or(cfg.Endpoint, defEP), cmp.Or(cfg.Model, defModel)
	if ep != defEP || model != defModel {
		return nil, fmt.Errorf("%s: endpoint and model are pinned", provider)
	}
	if u, err := url.Parse(ep); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return nil, fmt.Errorf("%s: endpoint must be an https URL without credentials", provider)
	}
	if strings.TrimSpace(model) == "" || cfg.Timeout < 0 || cfg.MaxBodyBytes < 0 {
		return nil, fmt.Errorf("%s: invalid model, timeout, or max body size", provider)
	}
	timeout, maxBody := cmp.Or(cfg.Timeout, DefaultTimeout), cmp.Or(cfg.MaxBodyBytes, DefaultMaxBody)
	tr := cfg.Transport
	if tr == nil {
		tr = &http.Transport{
			Proxy: nil, ForceAttemptHTTP2: true,
			DialContext:           (&net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   min(timeout, 10*time.Second),
			ResponseHeaderTimeout: timeout,
			TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		}
	}
	return &Adapter{
		provider: provider, apiKey: cfg.APIKey, endpoint: ep, model: model, timeout: timeout, maxBody: maxBody,
		http: &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return ErrRedirectBlocked }},
	}, nil
}

func (a *Adapter) Name() string { return a.provider }

func (a *Adapter) BuildPayload(req Request) ([]byte, error) {
	if strings.TrimSpace(req.Input) == "" || strings.TrimSpace(req.Instructions) == "" || len(req.Criteria) < 2 || len(req.Criteria) > 255 {
		return nil, fmt.Errorf("%s: invalid input, instructions, or criteria count", a.provider)
	}
	for k := range req.Criteria {
		if strings.TrimSpace(k) == "" {
			return nil, fmt.Errorf("%s: criteria keys must be non-empty", a.provider)
		}
	}
	if a.provider == "jev" {
		return json.Marshal(map[string]any{
			"model": a.model, "state": req.Input,
			"questions": map[string]any{QuestionName: map[string]any{"type": "choice", "instructions": req.Instructions, "criteria": req.Criteria}},
		})
	}
	keys := slices.Sorted(maps.Keys(req.Criteria))
	choices := make([]map[string]string, len(keys))
	for i, k := range keys {
		choices[i] = map[string]string{"value": k, "description": req.Criteria[k]}
	}
	return json.Marshal(map[string]any{
		"model": a.model, "input": req.Input,
		"questions": []map[string]any{{"type": "choice", "name": QuestionName, "instructions": req.Instructions, "choices": choices}},
	})
}

func (a *Adapter) netErr(ctx context.Context, err error, fallback string) error {
	for _, target := range []error{ErrRedirectBlocked, context.DeadlineExceeded, context.Canceled} {
		if errors.Is(err, target) || errors.Is(ctx.Err(), target) {
			return fmt.Errorf("%s: %w", a.provider, target)
		}
	}
	return fmt.Errorf("%s: %s", a.provider, fallback)
}

func (a *Adapter) Decide(ctx context.Context, req Request) (Result, error) {
	payload, err := a.BuildPayload(req)
	if err != nil {
		return Result{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, a.endpoint, bytes.NewReader(payload))
	if err != nil {
		return Result{}, fmt.Errorf("%s: failed to construct request", a.provider)
	}
	hreq.Header = http.Header{"Authorization": {"Bearer " + a.apiKey}, "Content-Type": {"application/json"}, "Accept": {"application/json"}}
	resp, err := a.http.Do(hreq)
	if err != nil {
		return Result{}, a.netErr(ctx, err, "transport request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Result{}, StatusError{Provider: a.provider, Status: resp.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, a.maxBody+1))
	if err != nil {
		return Result{}, a.netErr(ctx, err, "failed reading response body")
	}
	if int64(len(body)) > a.maxBody {
		return Result{}, fmt.Errorf("%s: response body exceeds %d-byte limit", a.provider, a.maxBody)
	}
	return a.DecodeResponse(body, req)
}

func validUnit(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 1 }

func (a *Adapter) DecodeResponse(body []byte, req Request) (Result, error) {
	var env struct {
		Model   string          `json:"model"`
		Answers json.RawMessage `json:"answers"`
		Usage   *struct {
			InputTokens        *int `json:"input_tokens"`
			OutputTokens       *int `json:"output_tokens"`
			InputTokensDetails *struct {
				CachedTokens     *int `json:"cached_tokens"`
				CacheWriteTokens *int `json:"cache_write_tokens"`
			} `json:"input_tokens_details"`
		} `json:"usage"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&env); err != nil || dec.Decode(new(any)) != io.EOF {
		return Result{}, fmt.Errorf("%s: invalid or trailing JSON response", a.provider)
	}
	if env.Model != a.model || len(env.Answers) == 0 || len(req.Criteria) < 2 {
		return Result{}, fmt.Errorf("%s: missing model, answers, or criteria", a.provider)
	}
	var choice string
	var conf *float64
	probs := map[string]float64{}
	if a.provider == "jev" {
		var answers map[string]struct {
			Type          string              `json:"type"`
			Choice        string              `json:"choice"`
			Confidence    *float64            `json:"confidence"`
			Probabilities map[string]*float64 `json:"probabilities"`
		}
		if err := json.Unmarshal(env.Answers, &answers); err != nil {
			return Result{}, fmt.Errorf("jev: invalid answers payload")
		}
		ans, ok := answers[QuestionName]
		if len(answers) != 1 || !ok || ans.Type != "choice" {
			return Result{}, fmt.Errorf("jev: expected single choice answer named %q", QuestionName)
		}
		choice, conf = ans.Choice, ans.Confidence
		for k, v := range ans.Probabilities {
			if v == nil {
				return Result{}, fmt.Errorf("jev: null probability value")
			}
			probs[k] = *v
		}
	} else {
		var answers []struct {
			Type          string   `json:"type"`
			Name          string   `json:"name"`
			Choice        string   `json:"choice"`
			Confidence    *float64 `json:"confidence"`
			Probabilities []struct {
				Value       string   `json:"value"`
				Probability *float64 `json:"probability"`
			} `json:"probabilities"`
		}
		if err := json.Unmarshal(env.Answers, &answers); err != nil {
			return Result{}, fmt.Errorf("openai: invalid answers payload")
		}
		if len(answers) != 1 || answers[0].Name != QuestionName {
			return Result{}, fmt.Errorf("openai: expected single answer named %q", QuestionName)
		}
		ans := answers[0]
		if ans.Type != "choice" {
			if ans.Type == "refusal" {
				return Result{}, fmt.Errorf("openai: decision refused")
			}
			return Result{}, fmt.Errorf("openai: unexpected answer type")
		}
		choice, conf = ans.Choice, ans.Confidence
		for _, item := range ans.Probabilities {
			if _, dup := probs[item.Value]; item.Probability == nil || dup {
				return Result{}, fmt.Errorf("openai: missing or duplicate probability choice")
			}
			probs[item.Value] = *item.Probability
		}
	}
	if _, ok := req.Criteria[choice]; !ok || conf == nil || !validUnit(*conf) || len(probs) != len(req.Criteria) {
		return Result{}, fmt.Errorf("%s: invalid choice, confidence, or probability coverage", a.provider)
	}
	var sum, maxP float64
	for k := range req.Criteria {
		p, ok := probs[k]
		if !ok || !validUnit(p) {
			return Result{}, fmt.Errorf("%s: invalid probability coverage or value", a.provider)
		}
		sum += p
		maxP = max(maxP, p)
	}
	if math.Abs(sum-1.0) > 1e-2 || probs[choice]+1e-6 < maxP {
		return Result{}, fmt.Errorf("%s: inconsistent probability distribution", a.provider)
	}
	ru := env.Usage
	if ru == nil || ru.InputTokens == nil || *ru.InputTokens < 0 || (a.provider == "jev" && ru.OutputTokens == nil) {
		return Result{}, fmt.Errorf("%s: invalid or missing token usage", a.provider)
	}
	u := Usage{InputTokens: *ru.InputTokens}
	if ru.OutputTokens != nil {
		u.OutputTokens = *ru.OutputTokens
	}
	if d := ru.InputTokensDetails; d != nil {
		if d.CachedTokens != nil {
			u.CachedTokens = *d.CachedTokens
		}
		if d.CacheWriteTokens != nil {
			u.CacheWriteTokens = *d.CacheWriteTokens
		}
	}
	if u.OutputTokens < 0 || u.CachedTokens < 0 || u.CacheWriteTokens < 0 || u.CachedTokens > u.InputTokens-u.CacheWriteTokens {
		return Result{}, fmt.Errorf("%s: invalid token usage counts", a.provider)
	}
	return Result{Provider: a.provider, Model: env.Model, Choice: choice, Confidence: *conf, Probabilities: probs, Usage: u}, nil
}
