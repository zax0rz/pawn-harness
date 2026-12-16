package gemini

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/genai"
	"google.golang.org/genai/interactions/models/decisions"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode:    status,
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:        http.Header{"Content-Type": []string{"application/json"}},
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}

func TestDecide_SuccessAndSDKWireFormat(t *testing.T) {
	const dummyKey = "dummy-api-key-test-123"
	const input = `{"order":{"id":"8821"},"message":"Charged twice"}`
	const instructions = "Select the next action for this ticket."
	criteria := map[string]string{
		"refund":       "Issue a refund for duplicate charge.",
		"human review": "",
	}

	var gotMethod string
	var gotURL string
	var gotHeaders http.Header
	var gotBody []byte
	var calls atomic.Int32

	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		gotMethod = req.Method
		gotURL = req.URL.String()
		gotHeaders = req.Header.Clone()
		var err error
		gotBody, err = io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}

		return jsonResponse(http.StatusOK, `{
			"answers": {
				"action": {
					"type": "choice",
					"choice": "refund",
					"probabilities": {
						"refund": 0.99,
						"human review": 0.01
					},
					"confidence": 0.99
				}
			},
			"usage": {
				"total_input_tokens": 324,
				"input_tokens_by_modality": [{"modality": "text", "tokens": 324}],
				"total_output_tokens": 0,
				"total_tokens": 324
			}
		}`), nil
	})

	res, err := decide(context.Background(), dummyKey, input, instructions, criteria, rt, 5*time.Second, defaultMaxResponseBytes)
	if err != nil {
		t.Fatalf("decide returned unexpected error: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 HTTP call, got %d", calls.Load())
	}

	// Verify actual SDK wire path, method, and headers.
	if gotMethod != http.MethodPost {
		t.Fatalf("method = %q, want POST", gotMethod)
	}
	if gotURL != "https://generativelanguage.googleapis.com/v1beta/decisions" {
		t.Fatalf("url = %q, want https://generativelanguage.googleapis.com/v1beta/decisions", gotURL)
	}
	if got := gotHeaders.Get("x-goog-api-key"); got != dummyKey {
		t.Fatalf("x-goog-api-key = %q, want %q", got, dummyKey)
	}
	if got := gotHeaders.Get("Authorization"); got != "" {
		t.Fatalf("unexpected Authorization header: %q", got)
	}
	if got := gotHeaders.Get("Accept"); got != "application/json" {
		t.Fatalf("Accept = %q, want application/json", got)
	}
	if got := gotHeaders.Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	if got := gotHeaders.Get("Api-Revision"); got == "" {
		t.Fatalf("expected SDK Api-Revision header to be set")
	}

	// Verify actual SDK JSON request serialization.
	var payload struct {
		Model     string `json:"model"`
		Input     string `json:"input"`
		Questions map[string]struct {
			Type         string            `json:"type"`
			Instructions string            `json:"instructions"`
			Criteria     map[string]string `json:"criteria"`
		} `json:"questions"`
	}
	if err := json.Unmarshal(gotBody, &payload); err != nil {
		t.Fatalf("failed to parse SDK request body: %v", err)
	}
	if payload.Model != "gemini-decision-2" {
		t.Fatalf("model = %q, want gemini-decision-2", payload.Model)
	}
	if payload.Input != input {
		t.Fatalf("input = %q, want %q", payload.Input, input)
	}
	if len(payload.Questions) != 1 {
		t.Fatalf("questions count = %d, want 1", len(payload.Questions))
	}
	q, ok := payload.Questions["action"]
	if !ok {
		t.Fatalf("expected single question keyed by %q", "action")
	}
	if q.Type != "choice" {
		t.Fatalf("question type = %q, want choice", q.Type)
	}
	if q.Instructions != instructions {
		t.Fatalf("instructions = %q, want %q", q.Instructions, instructions)
	}
	if len(q.Criteria) != 2 || q.Criteria["refund"] != criteria["refund"] || q.Criteria["human review"] != "" {
		t.Fatalf("unexpected serialized criteria: %#v", q.Criteria)
	}

	// Verify Result.
	if res.Choice != "refund" {
		t.Fatalf("Choice = %q, want refund", res.Choice)
	}
	if res.Confidence != 0.99 {
		t.Fatalf("Confidence = %v, want 0.99", res.Confidence)
	}
	if res.InputTokens != 324 {
		t.Fatalf("InputTokens = %d, want 324", res.InputTokens)
	}
	if res.HTTPStatus != http.StatusOK {
		t.Fatalf("HTTPStatus = %d, want 200", res.HTTPStatus)
	}
	if len(res.Probabilities) != 2 || res.Probabilities["refund"] != 0.99 || res.Probabilities["human review"] != 0.01 {
		t.Fatalf("unexpected Probabilities: %#v", res.Probabilities)
	}
}

func TestDecide_ExportedEntryPointAndBaseTransportConfig(t *testing.T) {
	bt := newBaseTransport()
	if bt.Proxy != nil {
		t.Fatalf("expected base transport Proxy to be nil")
	}
	if bt.TLSClientConfig == nil || bt.TLSClientConfig.MinVersion < tls.VersionTLS12 {
		t.Fatalf("expected base transport TLS MinVersion >= TLS 1.2")
	}

	orig := defaultBaseTransport
	t.Cleanup(func() { defaultBaseTransport = orig })

	defaultBaseTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return jsonResponse(http.StatusOK, `{
			"answers": {
				"action": {
					"type": "choice",
					"choice": "allow",
					"probabilities": {"allow": 0.8, "deny": 0.2},
					"confidence": 0.8
				}
			}
		}`), nil
	})

	res, err := Decide(context.Background(), "dummy-key", "hello", "pick", map[string]string{"allow": "yes", "deny": "no"})
	if err != nil {
		t.Fatalf("Decide failed: %v", err)
	}
	if res.Choice != "allow" || res.Confidence != 0.8 || res.InputTokens != -1 || res.HTTPStatus != 200 {
		t.Fatalf("unexpected Result: %+v", res)
	}
}

func TestDecide_InputTokens(t *testing.T) {
	criteria := map[string]string{"a": "", "b": ""}
	cases := []struct {
		name       string
		body       string
		wantTokens int64
		wantErr    bool
	}{
		{
			name:       "usage omitted",
			body:       `{"answers":{"action":{"type":"choice","choice":"a","probabilities":{"a":0.7,"b":0.3},"confidence":0.7}}}`,
			wantTokens: -1,
		},
		{
			name:       "usage without total_input_tokens",
			body:       `{"answers":{"action":{"type":"choice","choice":"a","probabilities":{"a":0.7,"b":0.3},"confidence":0.7}},"usage":{"total_output_tokens":0}}`,
			wantTokens: -1,
		},
		{
			name:       "usage total_input_tokens zero",
			body:       `{"answers":{"action":{"type":"choice","choice":"a","probabilities":{"a":0.7,"b":0.3},"confidence":0.7}},"usage":{"total_input_tokens":0}}`,
			wantTokens: 0,
		},
		{
			name:       "usage total_input_tokens negative",
			body:       `{"answers":{"action":{"type":"choice","choice":"a","probabilities":{"a":0.7,"b":0.3},"confidence":0.7}},"usage":{"total_input_tokens":-1}}`,
			wantTokens: -1,
			wantErr:    true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return jsonResponse(http.StatusOK, tc.body), nil
			})
			res, err := decide(context.Background(), "dummy-key", "in", "inst", criteria, rt, time.Second, defaultMaxResponseBytes)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				if res.HTTPStatus != http.StatusOK || res.InputTokens != -1 {
					t.Fatalf("unexpected error result: %+v", res)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.InputTokens != tc.wantTokens {
				t.Fatalf("InputTokens = %d, want %d", res.InputTokens, tc.wantTokens)
			}
		})
	}
}

func TestDecide_IgnoresEnvOverridesAndGlobalBaseURL(t *testing.T) {
	t.Setenv("GOOGLE_GEMINI_BASE_URL", "https://evil.example.com")
	t.Setenv("GOOGLE_VERTEX_BASE_URL", "https://evil-vertex.example.com")
	t.Setenv("GOOGLE_GENAI_API_VERSION", "v1")
	t.Setenv("GOOGLE_GENAI_USE_VERTEXAI", "true")
	t.Setenv("GOOGLE_GENAI_USE_ENTERPRISE", "true")
	t.Setenv("GOOGLE_API_KEY", "env-google-key")
	t.Setenv("GEMINI_API_KEY", "env-gemini-key")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")

	genai.SetDefaultBaseURLs(genai.BaseURLParameters{
		GeminiURL: "https://evil-global.example.com",
		VertexURL: "https://evil-global-vertex.example.com",
	})
	t.Cleanup(func() {
		genai.SetDefaultBaseURLs(genai.BaseURLParameters{})
	})

	var gotURL string
	var gotKey string
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		gotURL = req.URL.String()
		gotKey = req.Header.Get("x-goog-api-key")
		return jsonResponse(http.StatusOK, `{
			"answers": {
				"action": {
					"type": "choice",
					"choice": "ok",
					"probabilities": {"ok": 0.9, "no": 0.1},
					"confidence": 0.9
				}
			}
		}`), nil
	})

	res, err := decide(context.Background(), "explicit-dummy-key", "in", "inst", map[string]string{"ok": "", "no": ""}, rt, time.Second, defaultMaxResponseBytes)
	if err != nil {
		t.Fatalf("decide failed despite explicit config: %v", err)
	}
	if gotURL != "https://generativelanguage.googleapis.com/v1beta/decisions" {
		t.Fatalf("URL = %q, want hardcoded v1beta Google endpoint", gotURL)
	}
	if gotKey != "explicit-dummy-key" {
		t.Fatalf("x-goog-api-key = %q, want explicit-dummy-key", gotKey)
	}
	if res.Choice != "ok" {
		t.Fatalf("Choice = %q, want ok", res.Choice)
	}
}

func TestGuardTransport_EnforcesEndpointAndNeverLeaksKey(t *testing.T) {
	const key = "dummy-secret-key"

	makeReq := func(method, rawURL string) *http.Request {
		req, err := http.NewRequest(method, rawURL, nil)
		if err != nil {
			t.Fatalf("NewRequest(%q, %q): %v", method, rawURL, err)
		}
		req.Header.Set("x-goog-api-key", key)
		return req
	}

	cases := []struct {
		name string
		req  func() *http.Request
	}{
		{"wrong host", func() *http.Request { return makeReq(http.MethodPost, "https://evil.example.com/v1beta/decisions") }},
		{"non-default port", func() *http.Request {
			return makeReq(http.MethodPost, "https://generativelanguage.googleapis.com:8443/v1beta/decisions")
		}},
		{"http scheme", func() *http.Request {
			return makeReq(http.MethodPost, "http://generativelanguage.googleapis.com/v1beta/decisions")
		}},
		{"wrong api version", func() *http.Request {
			return makeReq(http.MethodPost, "https://generativelanguage.googleapis.com/v1/decisions")
		}},
		{"wrong path", func() *http.Request {
			return makeReq(http.MethodPost, "https://generativelanguage.googleapis.com/v1beta/interactions")
		}},
		{"raw path mismatch", func() *http.Request {
			r := makeReq(http.MethodPost, "https://generativelanguage.googleapis.com/v1beta/decisions")
			r.URL.RawPath = "/v1beta%2fdecisions"
			return r
		}},
		{"query string present", func() *http.Request {
			return makeReq(http.MethodPost, "https://generativelanguage.googleapis.com/v1beta/decisions?key=leak")
		}},
		{"userinfo present", func() *http.Request {
			return makeReq(http.MethodPost, "https://user@generativelanguage.googleapis.com/v1beta/decisions")
		}},
		{"host header override", func() *http.Request {
			r := makeReq(http.MethodPost, "https://generativelanguage.googleapis.com/v1beta/decisions")
			r.Host = "evil.example.com"
			return r
		}},
		{"wrong method", func() *http.Request {
			return makeReq(http.MethodGet, "https://generativelanguage.googleapis.com/v1beta/decisions")
		}},
		{"missing key header", func() *http.Request {
			r := makeReq(http.MethodPost, "https://generativelanguage.googleapis.com/v1beta/decisions")
			r.Header.Del("x-goog-api-key")
			return r
		}},
		{"wrong key header", func() *http.Request {
			r := makeReq(http.MethodPost, "https://generativelanguage.googleapis.com/v1beta/decisions")
			r.Header.Set("x-goog-api-key", "other-key")
			return r
		}},
		{"unexpected authorization header", func() *http.Request {
			r := makeReq(http.MethodPost, "https://generativelanguage.googleapis.com/v1beta/decisions")
			r.Header.Set("Authorization", "Bearer leaked")
			return r
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var innerCalls atomic.Int32
			guard := &guardTransport{
				base: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					innerCalls.Add(1)
					return jsonResponse(http.StatusOK, `{}`), nil
				}),
				expectedAPIKey:   key,
				maxResponseBytes: defaultMaxResponseBytes,
			}

			_, err := guard.RoundTrip(tc.req())
			if !errors.Is(err, errDisallowedEndpoint) {
				t.Fatalf("err = %v, want errDisallowedEndpoint", err)
			}
			if innerCalls.Load() != 0 {
				t.Fatalf("inner transport was called %d times; key must never be sent", innerCalls.Load())
			}
		})
	}

	// Verify guardTransport itself blocks a second attempt.
	var innerCalls atomic.Int32
	guard := &guardTransport{
		base: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			innerCalls.Add(1)
			return jsonResponse(http.StatusOK, `{}`), nil
		}),
		expectedAPIKey:   key,
		maxResponseBytes: defaultMaxResponseBytes,
	}
	if _, err := guard.RoundTrip(makeReq(http.MethodPost, "https://generativelanguage.googleapis.com/v1beta/decisions")); err != nil {
		t.Fatalf("first valid attempt failed: %v", err)
	}
	if _, err := guard.RoundTrip(makeReq(http.MethodPost, "https://generativelanguage.googleapis.com/v1beta/decisions")); !errors.Is(err, errRetryBlocked) {
		t.Fatalf("second attempt err = %v, want errRetryBlocked", err)
	}
	if innerCalls.Load() != 1 {
		t.Fatalf("innerCalls = %d, want 1", innerCalls.Load())
	}
}

func TestDecide_BlocksRedirects(t *testing.T) {
	var calls atomic.Int32
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{
			StatusCode: http.StatusFound,
			Status:     "302 Found",
			Header: http.Header{
				"Location":     []string{"https://evil.example.com/steal-key"},
				"Content-Type": []string{"text/plain"},
			},
			Body: io.NopCloser(strings.NewReader("SECRET_REDIRECT_BODY")),
		}, nil
	})

	res, err := decide(context.Background(), "dummy-key", "in", "inst", map[string]string{"a": "", "b": ""}, rt, time.Second, defaultMaxResponseBytes)
	if !errors.Is(err, errRedirectBlocked) {
		t.Fatalf("err = %v, want errRedirectBlocked", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 call (no redirect follow), got %d", calls.Load())
	}
	if res.HTTPStatus != http.StatusFound {
		t.Fatalf("HTTPStatus = %d, want 302", res.HTTPStatus)
	}
	if strings.Contains(err.Error(), "evil.example.com") || strings.Contains(err.Error(), "SECRET_REDIRECT_BODY") {
		t.Fatalf("error leaked raw redirect details: %v", err)
	}
}

type fakeTimeoutNetError struct{}

func (fakeTimeoutNetError) Error() string   { return "SECRET_NET_ERR dummy-key" }
func (fakeTimeoutNetError) Timeout() bool   { return false }
func (fakeTimeoutNetError) Temporary() bool { return true }

func TestDecide_NoRetriesOnTransientStatusesOrTransportError(t *testing.T) {
	statuses := []int{408, 409, 429, 500, 503}
	for _, code := range statuses {
		t.Run(fmt.Sprintf("HTTP_%d", code), func(t *testing.T) {
			var calls atomic.Int32
			rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls.Add(1)
				return jsonResponse(code, `{"error":{"code":"internal","message":"SECRET_UPSTREAM_FAILURE"}}`), nil
			})

			res, err := decide(context.Background(), "dummy-key", "in", "inst", map[string]string{"a": "", "b": ""}, rt, time.Second, defaultMaxResponseBytes)
			if err == nil {
				t.Fatalf("expected error for HTTP %d", code)
			}
			if calls.Load() != 1 {
				t.Fatalf("HTTP %d triggered %d calls; retries must be disabled", code, calls.Load())
			}
			if res.HTTPStatus != code {
				t.Fatalf("HTTPStatus = %d, want %d", res.HTTPStatus, code)
			}
			if strings.Contains(err.Error(), "SECRET_UPSTREAM_FAILURE") || strings.Contains(err.Error(), "dummy-key") {
				t.Fatalf("error leaked raw upstream details: %v", err)
			}
		})
	}

	t.Run("transport_error_no_retry", func(t *testing.T) {
		var calls atomic.Int32
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls.Add(1)
			return nil, fakeTimeoutNetError{}
		})
		res, err := decide(context.Background(), "dummy-key", "in", "inst", map[string]string{"a": "", "b": ""}, rt, time.Second, defaultMaxResponseBytes)
		if err == nil {
			t.Fatalf("expected error")
		}
		if calls.Load() != 1 {
			t.Fatalf("transport error triggered %d calls, want 1", calls.Load())
		}
		if res.HTTPStatus != 0 {
			t.Fatalf("HTTPStatus = %d, want 0", res.HTTPStatus)
		}
		if strings.Contains(err.Error(), "SECRET_NET_ERR") || strings.Contains(err.Error(), "dummy-key") {
			t.Fatalf("error leaked raw transport error: %v", err)
		}
	})
}

func TestDecide_TimeoutAndCancel(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		var calls atomic.Int32
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls.Add(1)
			<-req.Context().Done()
			return nil, req.Context().Err()
		})

		start := time.Now()
		res, err := decide(context.Background(), "dummy-key", "in", "inst", map[string]string{"a": "", "b": ""}, rt, 40*time.Millisecond, defaultMaxResponseBytes)
		elapsed := time.Since(start)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded", err)
		}
		if elapsed > 2*time.Second {
			t.Fatalf("timeout took too long: %v", elapsed)
		}
		if calls.Load() != 1 || res.HTTPStatus != 0 || res.InputTokens != -1 {
			t.Fatalf("unexpected state: calls=%d res=%+v", calls.Load(), res)
		}
	})

	t.Run("canceled_before_call", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		var calls atomic.Int32
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls.Add(1)
			return jsonResponse(http.StatusOK, `{}`), nil
		})
		_, err := decide(ctx, "dummy-key", "in", "inst", map[string]string{"a": "", "b": ""}, rt, time.Second, defaultMaxResponseBytes)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if calls.Load() != 0 {
			t.Fatalf("expected 0 calls for canceled context, got %d", calls.Load())
		}
	})
}

type countingReader struct {
	data   []byte
	offset int
	read   int
	closed bool
}

func (c *countingReader) Read(p []byte) (int, error) {
	if c.offset >= len(c.data) {
		return 0, io.EOF
	}
	n := copy(p, c.data[c.offset:])
	c.offset += n
	c.read += n
	return n, nil
}

func (c *countingReader) Close() error {
	c.closed = true
	return nil
}

func TestDecide_BoundedResponse(t *testing.T) {
	criteria := map[string]string{"a": "", "b": ""}
	validBody := `{"answers":{"action":{"type":"choice","choice":"a","probabilities":{"a":0.6,"b":0.4},"confidence":0.6}}}`

	t.Run("exact_limit_succeeds", func(t *testing.T) {
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return jsonResponse(http.StatusOK, validBody), nil
		})
		res, err := decide(context.Background(), "dummy-key", "in", "inst", criteria, rt, time.Second, int64(len(validBody)))
		if err != nil {
			t.Fatalf("expected exact limit to succeed, got: %v", err)
		}
		if res.Choice != "a" {
			t.Fatalf("Choice = %q, want a", res.Choice)
		}
	})

	t.Run("content_length_exceeds_limit", func(t *testing.T) {
		cr := &countingReader{data: bytes.Repeat([]byte("x"), 1024)}
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode:    http.StatusOK,
				Header:        http.Header{"Content-Type": []string{"application/json"}},
				Body:          cr,
				ContentLength: int64(len(cr.data)),
			}, nil
		})
		res, err := decide(context.Background(), "dummy-key", "in", "inst", criteria, rt, time.Second, 256)
		if !errors.Is(err, errResponseTooLarge) {
			t.Fatalf("err = %v, want errResponseTooLarge", err)
		}
		if res.HTTPStatus != http.StatusOK {
			t.Fatalf("HTTPStatus = %d, want 200", res.HTTPStatus)
		}
		if cr.read != 0 || !cr.closed {
			t.Fatalf("expected body closed without reading, read=%d closed=%v", cr.read, cr.closed)
		}
	})

	t.Run("streaming_body_exceeds_limit", func(t *testing.T) {
		cr := &countingReader{data: bytes.Repeat([]byte("a"), 10*1024)}
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode:    http.StatusOK,
				Header:        http.Header{"Content-Type": []string{"application/json"}},
				Body:          cr,
				ContentLength: -1,
			}, nil
		})
		res, err := decide(context.Background(), "dummy-key", "in", "inst", criteria, rt, time.Second, 256)
		if !errors.Is(err, errResponseTooLarge) {
			t.Fatalf("err = %v, want errResponseTooLarge", err)
		}
		if res.HTTPStatus != http.StatusOK {
			t.Fatalf("HTTPStatus = %d, want 200", res.HTTPStatus)
		}
		if cr.read > 257 {
			t.Fatalf("read %d bytes, expected <= 257", cr.read)
		}
		if !cr.closed {
			t.Fatalf("expected oversized response body to be closed")
		}
	})
}

func TestDecide_NeverLeaksRawPayloadsOrSecrets(t *testing.T) {
	const key = "dummy-secret-api-key-999"
	criteria := map[string]string{"a": "", "b": ""}

	cases := []struct {
		name   string
		resp   *http.Response
		secret string
	}{
		{
			name:   "http_400_safety",
			resp:   jsonResponse(http.StatusBadRequest, `{"error":{"code":"safety","message":"SECRET_SAFETY_TEXT"}}`),
			secret: "SECRET_SAFETY_TEXT",
		},
		{
			name:   "http_200_malformed_json",
			resp:   jsonResponse(http.StatusOK, `{"SECRET_MALFORMED_JSON":`),
			secret: "SECRET_MALFORMED_JSON",
		},
		{
			name: "http_200_wrong_content_type",
			resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/plain"}},
				Body:       io.NopCloser(strings.NewReader("SECRET_PLAIN_PAYLOAD")),
			},
			secret: "SECRET_PLAIN_PAYLOAD",
		},
		{
			name:   "http_200_prompt_feedback_blocked",
			resp:   jsonResponse(http.StatusOK, `{"prompt_feedback":{"block_reason":"safety","block_reason_message":"SECRET_BLOCK_REASON"}}`),
			secret: "SECRET_BLOCK_REASON",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return tc.resp, nil
			})
			_, err := decide(context.Background(), key, "in", "inst", criteria, rt, time.Second, defaultMaxResponseBytes)
			if err == nil {
				t.Fatalf("expected error")
			}
			if strings.Contains(err.Error(), tc.secret) || strings.Contains(err.Error(), key) {
				t.Fatalf("error leaked sensitive content: %v", err)
			}
		})
	}
}

func TestDecide_RejectsInvalidResponses(t *testing.T) {
	criteria := map[string]string{"allow": "permit", "deny": "block"}

	cases := []struct {
		name   string
		status int
		body   string
	}{
		{"unexpected_201", http.StatusCreated, `{"answers":{"action":{"type":"choice","choice":"allow","probabilities":{"allow":0.9,"deny":0.1},"confidence":0.9}}}`},
		{"empty_object", http.StatusOK, `{}`},
		{"wrong_question_key", http.StatusOK, `{"answers":{"other":{"type":"choice","choice":"allow","probabilities":{"allow":0.9,"deny":0.1},"confidence":0.9}}}`},
		{"extra_question_key", http.StatusOK, `{"answers":{"action":{"type":"choice","choice":"allow","probabilities":{"allow":0.9,"deny":0.1},"confidence":0.9},"extra":{"type":"noul","noul":0.5,"confidence":0.5}}}`},
		{"wrong_answer_type_noul", http.StatusOK, `{"answers":{"action":{"type":"noul","noul":0.9,"confidence":0.9}}}`},
		{"wrong_answer_type_unknown", http.StatusOK, `{"answers":{"action":{"type":"mystery","choice":"allow","probabilities":{"allow":0.9,"deny":0.1},"confidence":0.9}}}`},
		{"missing_choice", http.StatusOK, `{"answers":{"action":{"type":"choice","probabilities":{"allow":0.9,"deny":0.1},"confidence":0.9}}}`},
		{"empty_choice", http.StatusOK, `{"answers":{"action":{"type":"choice","choice":"","probabilities":{"allow":0.9,"deny":0.1},"confidence":0.9}}}`},
		{"invalid_choice_not_in_criteria", http.StatusOK, `{"answers":{"action":{"type":"choice","choice":"escalate","probabilities":{"allow":0.9,"deny":0.1},"confidence":0.9}}}`},
		{"missing_confidence", http.StatusOK, `{"answers":{"action":{"type":"choice","choice":"allow","probabilities":{"allow":0.9,"deny":0.1}}}}`},
		{"null_confidence", http.StatusOK, `{"answers":{"action":{"type":"choice","choice":"allow","probabilities":{"allow":0.9,"deny":0.1},"confidence":null}}}`},
		{"negative_confidence", http.StatusOK, `{"answers":{"action":{"type":"choice","choice":"allow","probabilities":{"allow":0.9,"deny":0.1},"confidence":-0.01}}}`},
		{"confidence_above_one", http.StatusOK, `{"answers":{"action":{"type":"choice","choice":"allow","probabilities":{"allow":0.9,"deny":0.1},"confidence":1.01}}}`},
		{"missing_probabilities", http.StatusOK, `{"answers":{"action":{"type":"choice","choice":"allow","confidence":0.9}}}`},
		{"null_probability_value", http.StatusOK, `{"answers":{"action":{"type":"choice","choice":"allow","probabilities":{"allow":null,"deny":1.0},"confidence":0.9}}}`},
		{"negative_probability", http.StatusOK, `{"answers":{"action":{"type":"choice","choice":"allow","probabilities":{"allow":0.9,"deny":-0.1},"confidence":0.9}}}`},
		{"probability_above_one", http.StatusOK, `{"answers":{"action":{"type":"choice","choice":"allow","probabilities":{"allow":1.1,"deny":0.0},"confidence":0.9}}}`},
		{"missing_probability_key", http.StatusOK, `{"answers":{"action":{"type":"choice","choice":"allow","probabilities":{"allow":1.0},"confidence":1.0}}}`},
		{"extra_probability_key", http.StatusOK, `{"answers":{"action":{"type":"choice","choice":"allow","probabilities":{"allow":0.8,"deny":0.1,"extra":0.1},"confidence":0.8}}}`},
		{"wrong_probability_key", http.StatusOK, `{"answers":{"action":{"type":"choice","choice":"allow","probabilities":{"allow":0.8,"other":0.2},"confidence":0.8}}}`},
		{"overflow_float_in_json", http.StatusOK, `{"answers":{"action":{"type":"choice","choice":"allow","probabilities":{"allow":1e309,"deny":0.0},"confidence":0.9}}}`},
		{"prompt_blocked", http.StatusOK, `{"prompt_feedback":{"block_reason":"safety"}}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
				return jsonResponse(tc.status, tc.body), nil
			})
			res, err := decide(context.Background(), "dummy-key", "in", "inst", criteria, rt, time.Second, defaultMaxResponseBytes)
			if err == nil {
				t.Fatalf("expected error for case %q, got Result=%+v", tc.name, res)
			}
			if res.HTTPStatus != tc.status {
				t.Fatalf("HTTPStatus = %d, want %d", res.HTTPStatus, tc.status)
			}
		})
	}
}

func TestExtractResult_RejectsNonFiniteFloats(t *testing.T) {
	criteria := map[string]string{"allow": "", "deny": ""}

	nonFinite := []struct {
		name string
		val  float64
	}{
		{"NaN", math.NaN()},
		{"PosInf", math.Inf(1)},
		{"NegInf", math.Inf(-1)},
	}

	for _, nf := range nonFinite {
		t.Run("confidence_"+nf.name, func(t *testing.T) {
			resp := &decisions.CreateDecisionResponse{
				Answers: map[string]decisions.Answer{
					questionName: decisions.NewAnswer(decisions.ChoiceAnswer{
						Choice:        "allow",
						Confidence:    nf.val,
						Probabilities: map[string]float64{"allow": 0.6, "deny": 0.4},
					}),
				},
			}
			if _, err := extractResult(resp, criteria, http.StatusOK); err == nil {
				t.Fatalf("expected error for non-finite confidence %s", nf.name)
			}
		})

		t.Run("probability_"+nf.name, func(t *testing.T) {
			resp := &decisions.CreateDecisionResponse{
				Answers: map[string]decisions.Answer{
					questionName: decisions.NewAnswer(decisions.ChoiceAnswer{
						Choice:        "allow",
						Confidence:    0.6,
						Probabilities: map[string]float64{"allow": nf.val, "deny": 0.4},
					}),
				},
			}
			if _, err := extractResult(resp, criteria, http.StatusOK); err == nil {
				t.Fatalf("expected error for non-finite probability %s", nf.name)
			}
		})
	}
}

func TestDecide_InputValidation(t *testing.T) {
	validCriteria := map[string]string{"a": "alpha", "b": "beta"}

	tooMany := make(map[string]string, 256)
	for i := 0; i < 256; i++ {
		tooMany[fmt.Sprintf("opt_%d", i)] = ""
	}

	cases := []struct {
		name         string
		ctx          context.Context
		apiKey       string
		input        string
		instructions string
		criteria     map[string]string
	}{
		{"nil_ctx", nil, "dummy", "in", "inst", validCriteria},
		{"empty_key", context.Background(), "", "in", "inst", validCriteria},
		{"whitespace_key", context.Background(), "   ", "in", "inst", validCriteria},
		{"key_with_spaces", context.Background(), " dummy ", "in", "inst", validCriteria},
		{"key_with_newline", context.Background(), "dummy\nkey", "in", "inst", validCriteria},
		{"empty_input", context.Background(), "dummy", "", "inst", validCriteria},
		{"whitespace_input", context.Background(), "dummy", " \t\n ", "inst", validCriteria},
		{"empty_instructions", context.Background(), "dummy", "in", "", validCriteria},
		{"nil_criteria", context.Background(), "dummy", "in", "inst", nil},
		{"one_option", context.Background(), "dummy", "in", "inst", map[string]string{"only": ""}},
		{"too_many_options", context.Background(), "dummy", "in", "inst", tooMany},
		{"empty_option_key", context.Background(), "dummy", "in", "inst", map[string]string{"": "", "b": ""}},
		{"leading_space_key", context.Background(), "dummy", "in", "inst", map[string]string{" a": "", "b": ""}},
		{"trailing_space_key", context.Background(), "dummy", "in", "inst", map[string]string{"a ": "", "b": ""}},
		{"control_char_key", context.Background(), "dummy", "in", "inst", map[string]string{"a\nb": "", "b": ""}},
		{"tab_key", context.Background(), "dummy", "in", "inst", map[string]string{"a\tb": "", "b": ""}},
		{"non_ascii_space_key", context.Background(), "dummy", "in", "inst", map[string]string{"a\u00a0b": "", "b": ""}},
		{"option_key_too_long_runes", context.Background(), "dummy", "in", "inst", map[string]string{strings.Repeat("a", 129): "", "b": ""}},
		{"invalid_utf8_input", context.Background(), "dummy", string([]byte{0xff}), "inst", validCriteria},
		{"invalid_utf8_desc", context.Background(), "dummy", "in", "inst", map[string]string{"a": string([]byte{0xff}), "b": ""}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls.Add(1)
				return jsonResponse(http.StatusOK, `{}`), nil
			})
			res, err := decide(tc.ctx, tc.apiKey, tc.input, tc.instructions, tc.criteria, rt, time.Second, defaultMaxResponseBytes)
			if err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
			if calls.Load() != 0 {
				t.Fatalf("expected 0 HTTP calls on validation error, got %d", calls.Load())
			}
			if res.HTTPStatus != 0 || res.InputTokens != -1 {
				t.Fatalf("unexpected result on validation failure: %+v", res)
			}
		})
	}
}
