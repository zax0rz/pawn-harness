package decisions

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func httpResp(status int, body string, headers ...string) *http.Response {
	h := make(http.Header)
	h.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		h.Set(headers[i], headers[i+1])
	}
	return &http.Response{
		StatusCode: status,
		Header:     h,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func loadFixtures(t *testing.T) []Request {
	t.Helper()
	f, err := os.Open("testdata/choices.ndjson")
	if err != nil {
		t.Fatalf("open testdata/choices.ndjson: %v", err)
	}
	defer f.Close()
	var out []Request
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req Request
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			t.Fatalf("unmarshal fixture %d: %v", len(out)+1, err)
		}
		out = append(out, req)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan testdata/choices.ndjson: %v", err)
	}
	if len(out) != 12 {
		t.Fatalf("expected 12 fixtures in testdata/choices.ndjson, got %d", len(out))
	}
	return out
}

func mockChoiceBody(provider string, req Request, chosen string) string {
	keys := slices.Sorted(maps.Keys(req.Criteria))
	rem := 0.20 / float64(len(keys)-1)
	if provider == "jev" {
		probs := make(map[string]float64, len(keys))
		for _, k := range keys {
			if k == chosen {
				probs[k] = 0.80
			} else {
				probs[k] = rem
			}
		}
		b, _ := json.Marshal(map[string]any{
			"model": DefaultJevModel,
			"answers": map[string]any{
				QuestionName: map[string]any{
					"type": "choice", "choice": chosen, "confidence": 0.78, "probabilities": probs,
				},
			},
			"usage": map[string]any{"input_tokens": 140, "output_tokens": 12},
		})
		return string(b)
	}
	probs := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		p := rem
		if k == chosen {
			p = 0.80
		}
		probs = append(probs, map[string]any{"value": k, "probability": p})
	}
	b, _ := json.Marshal(map[string]any{
		"model": DefaultOpenAIModel,
		"answers": []map[string]any{{
			"type": "choice", "name": QuestionName, "choice": chosen, "confidence": 0.78, "probabilities": probs,
		}},
		"usage": map[string]any{
			"input_tokens": 160, "output_tokens": 0,
			"input_tokens_details": map[string]any{"cached_tokens": 64, "cache_write_tokens": 32},
		},
	})
	return string(b)
}

func TestOfflineDryRunFixtures(t *testing.T) {
	fixtures := loadFixtures(t)
	const testKey = "test-explicit-key-only"

	for idx, fx := range fixtures {
		sortedKeys := slices.Sorted(maps.Keys(fx.Criteria))
		chosen := sortedKeys[idx%len(sortedKeys)]

		// Jev dry-run + mock round-trip
		jev, err := NewJev(Config{
			APIKey: testKey,
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodPost || r.URL.String() != DefaultJevEndpoint {
					t.Errorf("fixture %d jev: got %s %s", idx, r.Method, r.URL.String())
				}
				if got := r.Header.Get("Authorization"); got != "Bearer "+testKey {
					t.Errorf("fixture %d jev: bad auth header", idx)
				}
				if got := r.Header.Get("Content-Type"); got != "application/json" {
					t.Errorf("fixture %d jev: bad content-type %q", idx, got)
				}
				if _, hasDeadline := r.Context().Deadline(); !hasDeadline {
					t.Errorf("fixture %d jev: missing deadline", idx)
				}
				var wire struct {
					Model     string `json:"model"`
					State     string `json:"state"`
					Questions map[string]struct {
						Type         string            `json:"type"`
						Instructions string            `json:"instructions"`
						Criteria     map[string]string `json:"criteria"`
					} `json:"questions"`
				}
				if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
					t.Fatalf("fixture %d jev payload decode: %v", idx, err)
				}
				q, ok := wire.Questions[QuestionName]
				if wire.Model != DefaultJevModel || wire.State != fx.Input || len(wire.Questions) != 1 || !ok ||
					q.Type != "choice" || q.Instructions != fx.Instructions || !maps.Equal(q.Criteria, fx.Criteria) {
					t.Errorf("fixture %d jev wire mismatch: %+v", idx, wire)
				}
				return httpResp(http.StatusOK, mockChoiceBody("jev", fx, chosen)), nil
			}),
		})
		if err != nil {
			t.Fatalf("NewJev: %v", err)
		}
		res, err := jev.Decide(context.Background(), fx)
		if err != nil {
			t.Fatalf("fixture %d jev Decide: %v", idx, err)
		}
		if res.Provider != "jev" || res.Model != DefaultJevModel || res.Choice != chosen || res.Usage.InputTokens != 140 || res.Usage.OutputTokens != 12 {
			t.Fatalf("fixture %d jev unexpected result: %+v", idx, res)
		}

		// OpenAI dry-run + mock round-trip
		oai, err := NewOpenAI(Config{
			APIKey: testKey,
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodPost || r.URL.String() != DefaultOpenAIEndpoint {
					t.Errorf("fixture %d openai: got %s %s", idx, r.Method, r.URL.String())
				}
				if got := r.Header.Get("Authorization"); got != "Bearer "+testKey {
					t.Errorf("fixture %d openai: bad auth header", idx)
				}
				if _, hasDeadline := r.Context().Deadline(); !hasDeadline {
					t.Errorf("fixture %d openai: missing deadline", idx)
				}
				var wire struct {
					Model     string `json:"model"`
					Input     string `json:"input"`
					Questions []struct {
						Type         string `json:"type"`
						Name         string `json:"name"`
						Instructions string `json:"instructions"`
						Choices      []struct {
							Value       string `json:"value"`
							Description string `json:"description"`
						} `json:"choices"`
					} `json:"questions"`
				}
				if err := json.NewDecoder(r.Body).Decode(&wire); err != nil {
					t.Fatalf("fixture %d openai payload decode: %v", idx, err)
				}
				if wire.Model != DefaultOpenAIModel || wire.Input != fx.Input || len(wire.Questions) != 1 {
					t.Fatalf("fixture %d openai wire mismatch: %+v", idx, wire)
				}
				q := wire.Questions[0]
				if q.Type != "choice" || q.Name != QuestionName || q.Instructions != fx.Instructions || len(q.Choices) != len(sortedKeys) {
					t.Fatalf("fixture %d openai question mismatch: %+v", idx, q)
				}
				for i, k := range sortedKeys {
					if q.Choices[i].Value != k || q.Choices[i].Description != fx.Criteria[k] {
						t.Errorf("fixture %d openai choice[%d] mismatch: got %+v", idx, i, q.Choices[i])
					}
				}
				return httpResp(http.StatusOK, mockChoiceBody("openai", fx, chosen)), nil
			}),
		})
		if err != nil {
			t.Fatalf("NewOpenAI: %v", err)
		}
		res, err = oai.Decide(context.Background(), fx)
		if err != nil {
			t.Fatalf("fixture %d openai Decide: %v", idx, err)
		}
		if res.Provider != "openai" || res.Model != DefaultOpenAIModel || res.Choice != chosen ||
			res.Usage.InputTokens != 160 || res.Usage.CachedTokens != 64 || res.Usage.CacheWriteTokens != 32 {
			t.Fatalf("fixture %d openai unexpected result: %+v", idx, res)
		}
	}
}

func TestDefaultTransportHardening(t *testing.T) {
	jev, err := NewJev(Config{APIKey: "k"})
	if err != nil {
		t.Fatalf("NewJev: %v", err)
	}
	tr, ok := jev.http.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", jev.http.Transport)
	}
	if tr.Proxy != nil {
		t.Fatalf("expected Proxy == nil to disable env/untrusted proxies")
	}
	if tr.TLSClientConfig == nil || tr.TLSClientConfig.MinVersion < tls.VersionTLS12 {
		t.Fatalf("expected TLS >= 1.2")
	}
}

func TestConfigAndRequestValidation(t *testing.T) {
	badCfgs := []Config{
		{APIKey: ""},
		{APIKey: "   "},
		{APIKey: " leading"},
		{APIKey: "bad\r\nX-Injected: 1"},
		{APIKey: "k", Endpoint: "http://api.openai.com/v1/decisions"},
		{APIKey: "k", Endpoint: "https://user:pass@api.openai.com/v1/decisions"},
		{APIKey: "k", Endpoint: "https://"},
		{APIKey: "k", Model: "   "},
		{APIKey: "k", Timeout: -time.Second},
		{APIKey: "k", MaxBodyBytes: -1},
	}
	for i, cfg := range badCfgs {
		if _, err := NewJev(cfg); err == nil {
			t.Errorf("badCfg[%d]: expected NewJev error", i)
		}
		if _, err := NewOpenAI(cfg); err == nil {
			t.Errorf("badCfg[%d]: expected NewOpenAI error", i)
		}
	}

	jev, _ := NewJev(Config{APIKey: "k"})
	tooMany := make(map[string]string, 256)
	for i := range 256 {
		tooMany[string(rune('a'+i/26))+string(rune('a'+i%26))+string(rune('0'+i%10))] = "d"
	}
	badReqs := []Request{
		{Input: "", Instructions: "go", Criteria: map[string]string{"a": "1", "b": "2"}},
		{Input: "state", Instructions: "  ", Criteria: map[string]string{"a": "1", "b": "2"}},
		{Input: "state", Instructions: "go", Criteria: map[string]string{"a": "1"}},
		{Input: "state", Instructions: "go", Criteria: map[string]string{"": "1", "b": "2"}},
		{Input: "state", Instructions: "go", Criteria: tooMany},
	}
	for i, r := range badReqs {
		if _, err := jev.BuildPayload(r); err == nil {
			t.Errorf("badReq[%d]: expected BuildPayload error", i)
		}
	}
}

func TestSecurityControls(t *testing.T) {
	fx := loadFixtures(t)[0]
	const secret = "sk-super-secret-value-12345"

	t.Run("redirect_blocked_no_follow", func(t *testing.T) {
		var calls atomic.Int32
		oai, err := NewOpenAI(Config{
			APIKey: secret,
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				return httpResp(http.StatusTemporaryRedirect, "", "Location", "https://evil.example/steal"), nil
			}),
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = oai.Decide(context.Background(), fx)
		if !errors.Is(err, ErrRedirectBlocked) {
			t.Fatalf("expected ErrRedirectBlocked, got %v", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("expected 1 call without following redirect, got %d", calls.Load())
		}
	})

	t.Run("no_retries_and_sanitized_http_error", func(t *testing.T) {
		var calls atomic.Int32
		jev, _ := NewJev(Config{
			APIKey: secret,
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				return httpResp(http.StatusInternalServerError, `{"error":"leaked `+secret+` internal trace"}`), nil
			}),
		})
		_, err := jev.Decide(context.Background(), fx)
		if err == nil || calls.Load() != 1 {
			t.Fatalf("expected single failed call, calls=%d err=%v", calls.Load(), err)
		}
		if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "internal trace") {
			t.Fatalf("unsanitized error leaked body/key: %v", err)
		}
		if !strings.Contains(err.Error(), "500") {
			t.Fatalf("expected status code in error, got %v", err)
		}
	})

	t.Run("sanitized_transport_error", func(t *testing.T) {
		oai, _ := NewOpenAI(Config{
			APIKey: secret,
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return nil, errors.New("dial failed with header Bearer " + secret)
			}),
		})
		_, err := oai.Decide(context.Background(), fx)
		if err == nil || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "dial failed") {
			t.Fatalf("unsanitized transport error: %v", err)
		}
	})

	t.Run("deadline_enforced", func(t *testing.T) {
		jev, _ := NewJev(Config{
			APIKey:  secret,
			Timeout: 25 * time.Millisecond,
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				<-r.Context().Done()
				return nil, r.Context().Err()
			}),
		})
		_, err := jev.Decide(context.Background(), fx)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected DeadlineExceeded, got %v", err)
		}
	})

	t.Run("body_cap_enforced", func(t *testing.T) {
		oai, _ := NewOpenAI(Config{
			APIKey:       secret,
			MaxBodyBytes: 64,
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return httpResp(http.StatusOK, string(bytes.Repeat([]byte("a"), 128))), nil
			}),
		})
		_, err := oai.Decide(context.Background(), fx)
		if err == nil || !strings.Contains(err.Error(), "exceeds 64-byte limit") {
			t.Fatalf("expected body cap error, got %v", err)
		}
	})
}

func TestStrictResponseValidation(t *testing.T) {
	req := Request{
		Input:        "state",
		Instructions: "choose",
		Criteria:     map[string]string{"north": "go north", "south": "go south"},
	}
	jev, _ := NewJev(Config{APIKey: "k"})
	oai, _ := NewOpenAI(Config{APIKey: "k"})

	// Valid edge cases: exact tie and OpenAI omitted output_tokens.
	if res, err := jev.DecodeResponse([]byte(`{"model":"jev-1.16.0","answers":{"action":{"type":"choice","choice":"north","confidence":0,"probabilities":{"north":0.5,"south":0.5}}},"usage":{"input_tokens":10,"output_tokens":2}}`), req); err != nil || res.Choice != "north" {
		t.Fatalf("expected valid jev tie, got res=%+v err=%v", res, err)
	}
	if res, err := oai.DecodeResponse([]byte(`{"model":"gpt-6-luna","answers":[{"type":"choice","name":"action","choice":"south","confidence":1,"probabilities":[{"value":"north","probability":0},{"value":"south","probability":1}]}],"usage":{"input_tokens":50}}`), req); err != nil || res.Choice != "south" || res.Usage.OutputTokens != 0 {
		t.Fatalf("expected valid openai boundary, got res=%+v err=%v", res, err)
	}

	jevNegative := map[string]string{
		"bad_json":         `{`,
		"trailing_json":    `{"model":"jev-1.16.0","answers":{"action":{"type":"choice","choice":"north","confidence":1,"probabilities":{"north":1,"south":0}}},"usage":{"input_tokens":1,"output_tokens":1}} {}`,
		"missing_model":    `{"answers":{"action":{"type":"choice","choice":"north","confidence":1,"probabilities":{"north":1,"south":0}}},"usage":{"input_tokens":1,"output_tokens":1}}`,
		"wrong_name":       `{"model":"jev-1.16.0","answers":{"other":{"type":"choice","choice":"north","confidence":1,"probabilities":{"north":1,"south":0}}},"usage":{"input_tokens":1,"output_tokens":1}}`,
		"extra_answer":     `{"model":"jev-1.16.0","answers":{"action":{"type":"choice","choice":"north","confidence":1,"probabilities":{"north":1,"south":0}},"extra":{"type":"choice","choice":"north","confidence":1,"probabilities":{"north":1,"south":0}}},"usage":{"input_tokens":1,"output_tokens":1}}`,
		"wrong_type":       `{"model":"jev-1.16.0","answers":{"action":{"type":"score","choice":"north","confidence":1,"probabilities":{"north":1,"south":0}}},"usage":{"input_tokens":1,"output_tokens":1}}`,
		"unlisted_choice":  `{"model":"jev-1.16.0","answers":{"action":{"type":"choice","choice":"east","confidence":1,"probabilities":{"north":1,"south":0}}},"usage":{"input_tokens":1,"output_tokens":1}}`,
		"missing_conf":     `{"model":"jev-1.16.0","answers":{"action":{"type":"choice","choice":"north","probabilities":{"north":1,"south":0}}},"usage":{"input_tokens":1,"output_tokens":1}}`,
		"oob_conf":         `{"model":"jev-1.16.0","answers":{"action":{"type":"choice","choice":"north","confidence":1.1,"probabilities":{"north":1,"south":0}}},"usage":{"input_tokens":1,"output_tokens":1}}`,
		"missing_prob_key": `{"model":"jev-1.16.0","answers":{"action":{"type":"choice","choice":"north","confidence":1,"probabilities":{"north":1}}},"usage":{"input_tokens":1,"output_tokens":1}}`,
		"extra_prob_key":   `{"model":"jev-1.16.0","answers":{"action":{"type":"choice","choice":"north","confidence":1,"probabilities":{"north":0.5,"south":0.3,"east":0.2}}},"usage":{"input_tokens":1,"output_tokens":1}}`,
		"null_prob":        `{"model":"jev-1.16.0","answers":{"action":{"type":"choice","choice":"north","confidence":1,"probabilities":{"north":1,"south":null}}},"usage":{"input_tokens":1,"output_tokens":1}}`,
		"bad_prob_sum":     `{"model":"jev-1.16.0","answers":{"action":{"type":"choice","choice":"north","confidence":1,"probabilities":{"north":0.5,"south":0.2}}},"usage":{"input_tokens":1,"output_tokens":1}}`,
		"choice_not_max":   `{"model":"jev-1.16.0","answers":{"action":{"type":"choice","choice":"north","confidence":0.8,"probabilities":{"north":0.2,"south":0.8}}},"usage":{"input_tokens":1,"output_tokens":1}}`,
		"missing_usage":    `{"model":"jev-1.16.0","answers":{"action":{"type":"choice","choice":"north","confidence":1,"probabilities":{"north":1,"south":0}}}}`,
		"missing_out_tok":  `{"model":"jev-1.16.0","answers":{"action":{"type":"choice","choice":"north","confidence":1,"probabilities":{"north":1,"south":0}}},"usage":{"input_tokens":10}}`,
		"negative_tok":     `{"model":"jev-1.16.0","answers":{"action":{"type":"choice","choice":"north","confidence":1,"probabilities":{"north":1,"south":0}}},"usage":{"input_tokens":-1,"output_tokens":1}}`,
	}
	for name, body := range jevNegative {
		if _, err := jev.DecodeResponse([]byte(body), req); err == nil {
			t.Errorf("jev case %s: expected error", name)
		}
	}

	oaiNegative := map[string]string{
		"refusal":          `{"model":"gpt-6-luna","answers":[{"type":"refusal","name":"action"}],"usage":{"input_tokens":10}}`,
		"wrong_type":       `{"model":"gpt-6-luna","answers":[{"type":"predicate","name":"action","probability":0.9}],"usage":{"input_tokens":10}}`,
		"wrong_name":       `{"model":"gpt-6-luna","answers":[{"type":"choice","name":"dept","choice":"north","confidence":1,"probabilities":[{"value":"north","probability":1},{"value":"south","probability":0}]}],"usage":{"input_tokens":10}}`,
		"extra_answer":     `{"model":"gpt-6-luna","answers":[{"type":"choice","name":"action","choice":"north","confidence":1,"probabilities":[{"value":"north","probability":1},{"value":"south","probability":0}]},{"type":"choice","name":"action","choice":"north","confidence":1,"probabilities":[{"value":"north","probability":1},{"value":"south","probability":0}]}],"usage":{"input_tokens":10}}`,
		"non_string_val":   `{"model":"gpt-6-luna","answers":[{"type":"choice","name":"action","choice":1,"confidence":1,"probabilities":[{"value":"north","probability":1},{"value":"south","probability":0}]}],"usage":{"input_tokens":10}}`,
		"unlisted_choice":  `{"model":"gpt-6-luna","answers":[{"type":"choice","name":"action","choice":"west","confidence":1,"probabilities":[{"value":"north","probability":1},{"value":"south","probability":0}]}],"usage":{"input_tokens":10}}`,
		"dup_prob_choice":  `{"model":"gpt-6-luna","answers":[{"type":"choice","name":"action","choice":"north","confidence":1,"probabilities":[{"value":"north","probability":0.5},{"value":"north","probability":0.5}]}],"usage":{"input_tokens":10}}`,
		"missing_prob":     `{"model":"gpt-6-luna","answers":[{"type":"choice","name":"action","choice":"north","confidence":1,"probabilities":[{"value":"north","probability":1},{"value":"south"}]}],"usage":{"input_tokens":10}}`,
		"missing_coverage": `{"model":"gpt-6-luna","answers":[{"type":"choice","name":"action","choice":"north","confidence":1,"probabilities":[{"value":"north","probability":1}]}],"usage":{"input_tokens":10}}`,
		"neg_prob":         `{"model":"gpt-6-luna","answers":[{"type":"choice","name":"action","choice":"north","confidence":1,"probabilities":[{"value":"north","probability":1.2},{"value":"south","probability":-0.2}]}],"usage":{"input_tokens":10}}`,
		"choice_not_max":   `{"model":"gpt-6-luna","answers":[{"type":"choice","name":"action","choice":"south","confidence":0.9,"probabilities":[{"value":"north","probability":0.9},{"value":"south","probability":0.1}]}],"usage":{"input_tokens":10}}`,
		"missing_usage":    `{"model":"gpt-6-luna","answers":[{"type":"choice","name":"action","choice":"north","confidence":1,"probabilities":[{"value":"north","probability":1},{"value":"south","probability":0}]}]}`,
		"cached_overflow":  `{"model":"gpt-6-luna","answers":[{"type":"choice","name":"action","choice":"north","confidence":1,"probabilities":[{"value":"north","probability":1},{"value":"south","probability":0}]}],"usage":{"input_tokens":10,"input_tokens_details":{"cached_tokens":8,"cache_write_tokens":5}}}`,
		"neg_cache_write":  `{"model":"gpt-6-luna","answers":[{"type":"choice","name":"action","choice":"north","confidence":1,"probabilities":[{"value":"north","probability":1},{"value":"south","probability":0}]}],"usage":{"input_tokens":10,"input_tokens_details":{"cache_write_tokens":-1}}}`,
	}
	for name, body := range oaiNegative {
		if _, err := oai.DecodeResponse([]byte(body), req); err == nil {
			t.Errorf("openai case %s: expected error", name)
		}
	}
}
