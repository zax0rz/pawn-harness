package gemini

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"google.golang.org/genai"
	"google.golang.org/genai/interactions/models/decisions"
	"google.golang.org/genai/interactions/models/operations"
	"google.golang.org/genai/interactions/retry"
)

const (
	modelName    = Model
	questionName = "action"

	apiBaseURL = "https://generativelanguage.googleapis.com"
	apiHost    = "generativelanguage.googleapis.com"
	apiVersion = "v1beta"
	apiPath    = "/v1beta/decisions"

	defaultTimeout          = 30 * time.Second
	defaultMaxResponseBytes = 1 << 20 // 1 MiB

	minOptions     = 2
	maxOptions     = 255
	maxOptionRunes = 128
	maxOptionBytes = 512
)

var (
	errDisallowedEndpoint = errors.New("gemini decision: disallowed request target")
	errRedirectBlocked    = errors.New("gemini decision: redirects are not allowed")
	errResponseTooLarge   = errors.New("gemini decision: response body exceeds size limit")
	errRetryBlocked       = errors.New("gemini decision: retries are not allowed")
)

// Model is the one model this package asks.
const Model = "gemini-decision-2"

// Result holds the validated outcome of a single Gemini Decision 2 choice call.
type Result struct {
	Choice        string
	Confidence    float64
	Probabilities map[string]float64
	InputTokens   int64
	HTTPStatus    int
}

func newBaseTransport() *http.Transport {
	return &http.Transport{
		Proxy: nil, // Never consult HTTP_PROXY/HTTPS_PROXY/NO_PROXY.
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: defaultTimeout,
		ExpectContinueTimeout: 1 * time.Second,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
		},
	}
}

var defaultBaseTransport http.RoundTripper = newBaseTransport()

// Decide evaluates a single choice question named "action" with gemini-decision-2
// against the Google Gemini Developer API (v1beta).
func Decide(ctx context.Context, apiKey string, input string, instructions string, criteria map[string]string) (Result, error) {
	return decide(ctx, apiKey, input, instructions, criteria, defaultBaseTransport, defaultTimeout, defaultMaxResponseBytes)
}

func decide(
	ctx context.Context,
	apiKey string,
	input string,
	instructions string,
	criteria map[string]string,
	base http.RoundTripper,
	timeout time.Duration,
	maxResponseBytes int64,
) (Result, error) {
	res := Result{InputTokens: -1}

	if ctx == nil {
		return res, errors.New("gemini decision: context is required")
	}
	if err := validateAPIKey(apiKey); err != nil {
		return res, err
	}
	if strings.TrimSpace(input) == "" || !utf8.ValidString(input) {
		return res, errors.New("gemini decision: input is required")
	}
	if strings.TrimSpace(instructions) == "" || !utf8.ValidString(instructions) {
		return res, errors.New("gemini decision: instructions are required")
	}
	copiedCriteria, err := validateCriteria(criteria)
	if err != nil {
		return res, err
	}
	if base == nil || timeout <= 0 || maxResponseBytes <= 0 {
		return res, errors.New("gemini decision: invalid transport configuration")
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return res, classifyContextError(ctxErr)
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	guard := &guardTransport{
		base:             base,
		expectedAPIKey:   apiKey,
		maxResponseBytes: maxResponseBytes,
	}

	httpClient := &http.Client{
		Transport: guard,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errRedirectBlocked
		},
	}

	client, err := genai.NewClient(reqCtx, &genai.ClientConfig{
		APIKey:     apiKey,
		Backend:    genai.BackendGeminiAPI,
		HTTPClient: httpClient,
		HTTPOptions: genai.HTTPOptions{
			BaseURL:    apiBaseURL,
			APIVersion: apiVersion,
		},
	})
	if err != nil {
		return res, errors.New("gemini decision: failed to initialize client")
	}

	req := operations.CreateDecisionRequest{
		Body: decisions.CreateDecisionRequest{
			Model: modelName,
			Input: decisions.NewInput(input),
			Questions: map[string]decisions.Question{
				questionName: decisions.NewQuestion(decisions.ChoiceQuestion{
					Instructions: decisions.NewChoiceQuestionInstructions(instructions),
					Criteria:     copiedCriteria,
				}),
			},
		},
	}

	resp, err := client.Decisions.Create(
		reqCtx,
		req,
		operations.WithRetries(retry.Config{Strategy: "none"}),
		operations.WithOperationTimeout(timeout),
	)
	res.HTTPStatus = guard.status()
	if err != nil {
		return res, classifyCallError(reqCtx, err, res.HTTPStatus)
	}
	if res.HTTPStatus != http.StatusOK {
		return res, fmt.Errorf("gemini decision: unexpected HTTP %d", res.HTTPStatus)
	}
	if resp == nil || resp.CreateDecisionResponse == nil {
		return res, errors.New("gemini decision: empty response")
	}

	if pf := resp.CreateDecisionResponse.GetPromptFeedback(); pf != nil && pf.GetBlockReason() != nil && *pf.GetBlockReason() != "" {
		return res, errors.New("gemini decision: prompt blocked")
	}
	if resp.HTTPMeta.Response == nil || resp.HTTPMeta.Response.Body == nil {
		return res, errors.New("gemini decision: missing raw response body")
	}
	if err := validateRawAnswerPresence(resp.HTTPMeta.Response.Body, copiedCriteria, maxResponseBytes); err != nil {
		return res, err
	}

	return extractResult(resp.CreateDecisionResponse, copiedCriteria, res.HTTPStatus)
}

func validateAPIKey(apiKey string) error {
	if apiKey == "" || strings.TrimSpace(apiKey) != apiKey || !utf8.ValidString(apiKey) {
		return errors.New("gemini decision: invalid api key")
	}
	for _, r := range apiKey {
		if r < 0x20 || r == 0x7f {
			return errors.New("gemini decision: invalid api key")
		}
	}
	return nil
}

func validateCriteria(criteria map[string]string) (map[string]string, error) {
	if len(criteria) < minOptions || len(criteria) > maxOptions {
		return nil, errors.New("gemini decision: criteria must have between 2 and 255 options")
	}
	copied := make(map[string]string, len(criteria))
	for k, v := range criteria {
		if err := validateOptionKey(k); err != nil {
			return nil, err
		}
		if !utf8.ValidString(v) {
			return nil, errors.New("gemini decision: invalid criteria description")
		}
		copied[k] = v
	}
	return copied, nil
}

func validateOptionKey(k string) error {
	if k == "" || !utf8.ValidString(k) {
		return errors.New("gemini decision: invalid option key")
	}
	if len(k) > maxOptionBytes || utf8.RuneCountInString(k) > maxOptionRunes {
		return errors.New("gemini decision: option key exceeds length limit")
	}
	if k[0] == ' ' || k[len(k)-1] == ' ' {
		return errors.New("gemini decision: invalid option key")
	}
	for _, r := range k {
		if unicode.IsControl(r) || (unicode.IsSpace(r) && r != ' ') {
			return errors.New("gemini decision: invalid option key")
		}
	}
	return nil
}

type guardTransport struct {
	base             http.RoundTripper
	expectedAPIKey   string
	maxResponseBytes int64

	mu         sync.Mutex
	attempts   int
	statusCode int
}

func (g *guardTransport) status() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.statusCode
}

func (g *guardTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	g.mu.Lock()
	g.attempts++
	attempt := g.attempts
	g.mu.Unlock()
	if attempt > 1 {
		return nil, errRetryBlocked
	}

	if err := validateRequest(req, g.expectedAPIKey); err != nil {
		return nil, err
	}

	resp, err := g.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, errors.New("gemini decision: empty HTTP response")
	}

	g.mu.Lock()
	g.statusCode = resp.StatusCode
	g.mu.Unlock()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
		return nil, errRedirectBlocked
	}
	if resp.ContentLength > g.maxResponseBytes {
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
		return nil, errResponseTooLarge
	}
	if resp.Body != nil {
		resp.Body = &boundedReadCloser{
			rc:        resp.Body,
			remaining: g.maxResponseBytes,
		}
	}
	return resp, nil
}

func validateRequest(req *http.Request, expectedAPIKey string) error {
	if req == nil || req.URL == nil {
		return errDisallowedEndpoint
	}
	if req.Method != http.MethodPost {
		return errDisallowedEndpoint
	}
	if req.URL.Scheme != "https" || req.URL.User != nil || req.URL.Opaque != "" {
		return errDisallowedEndpoint
	}
	if req.URL.Host != apiHost {
		return errDisallowedEndpoint
	}
	if req.Host != "" && req.Host != apiHost {
		return errDisallowedEndpoint
	}
	if req.URL.Path != apiPath || (req.URL.RawPath != "" && req.URL.RawPath != apiPath) {
		return errDisallowedEndpoint
	}
	if req.URL.RawQuery != "" || req.URL.Fragment != "" {
		return errDisallowedEndpoint
	}
	keys := req.Header.Values("x-goog-api-key")
	if len(keys) != 1 || keys[0] != expectedAPIKey {
		return errDisallowedEndpoint
	}
	if req.Header.Get("Authorization") != "" {
		return errDisallowedEndpoint
	}
	return nil
}

type boundedReadCloser struct {
	rc        io.ReadCloser
	remaining int64
}

func (b *boundedReadCloser) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if b.remaining <= 0 {
		var probe [1]byte
		n, err := b.rc.Read(probe[:])
		if n > 0 {
			return 0, errResponseTooLarge
		}
		if err == nil {
			return 0, nil
		}
		return 0, err
	}
	if int64(len(p)) > b.remaining {
		p = p[:b.remaining]
	}
	n, err := b.rc.Read(p)
	b.remaining -= int64(n)
	return n, err
}

func (b *boundedReadCloser) Close() error {
	return b.rc.Close()
}

type rawChoiceEnvelope struct {
	Answers map[string]*struct {
		Choice        *string             `json:"choice"`
		Confidence    *float64            `json:"confidence"`
		Probabilities map[string]*float64 `json:"probabilities"`
	} `json:"answers"`
}

func validateRawAnswerPresence(body io.Reader, criteria map[string]string, maxBytes int64) error {
	data, err := io.ReadAll(io.LimitReader(body, maxBytes+1))
	if err != nil {
		return errors.New("gemini decision: failed to read response body")
	}
	if int64(len(data)) > maxBytes {
		return errResponseTooLarge
	}

	var env rawChoiceEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		return errors.New("gemini decision: invalid response payload")
	}
	if len(env.Answers) != 1 {
		return errors.New("gemini decision: unexpected answer count")
	}
	rawAns, ok := env.Answers[questionName]
	if !ok || rawAns == nil {
		return errors.New("gemini decision: missing action answer")
	}
	if rawAns.Choice == nil {
		return errors.New("gemini decision: missing choice")
	}
	if rawAns.Confidence == nil {
		return errors.New("gemini decision: missing confidence")
	}
	if len(rawAns.Probabilities) != len(criteria) {
		return errors.New("gemini decision: invalid probability keys")
	}
	for k := range criteria {
		v, exists := rawAns.Probabilities[k]
		if !exists || v == nil {
			return errors.New("gemini decision: invalid probability keys")
		}
	}
	return nil
}

func extractResult(body *decisions.CreateDecisionResponse, criteria map[string]string, status int) (Result, error) {
	res := Result{
		InputTokens: -1,
		HTTPStatus:  status,
	}
	if body == nil {
		return res, errors.New("gemini decision: empty response")
	}

	answers := body.GetAnswers()
	if len(answers) != 1 {
		return res, errors.New("gemini decision: unexpected answer count")
	}
	ans, ok := answers[questionName]
	if !ok || ans.Type != decisions.AnswerTypeChoice || ans.ChoiceAnswer == nil {
		return res, errors.New("gemini decision: missing or invalid choice answer")
	}

	ca := ans.ChoiceAnswer
	if ca.Choice == "" {
		return res, errors.New("gemini decision: missing choice")
	}
	if _, valid := criteria[ca.Choice]; !valid {
		return res, errors.New("gemini decision: choice not in criteria")
	}
	if !isValidUnitFloat(ca.Confidence) {
		return res, errors.New("gemini decision: invalid confidence")
	}
	if len(ca.Probabilities) != len(criteria) {
		return res, errors.New("gemini decision: invalid probability keys")
	}

	probs := make(map[string]float64, len(criteria))
	var sum float64
	winner := ca.Choice
	for k, v := range ca.Probabilities {
		if _, valid := criteria[k]; !valid {
			return res, errors.New("gemini decision: unexpected probability key")
		}
		if !isValidUnitFloat(v) {
			return res, errors.New("gemini decision: invalid probability value")
		}
		sum += v
		if v > ca.Probabilities[winner] || (v == ca.Probabilities[winner] && k < winner) {
			winner = k
		}
		probs[k] = v
	}

	// Google sorts option IDs by UTF-8 bytes and resolves exact ties to the first.
	// Allow small rounding errors in the sum and reported confidence.
	const tolerance = 0.0050001 // half a percentage point per rounded value
	if math.Abs(sum-1) > min(0.020001, tolerance*float64(len(probs))) || winner != ca.Choice || math.Abs(ca.Confidence-probs[winner]) > tolerance {
		return res, errors.New("gemini decision: inconsistent choice distribution")
	}
	inputTokens := int64(-1)
	if usage := body.GetUsage(); usage != nil && usage.TotalInputTokens != nil {
		if *usage.TotalInputTokens < 0 {
			return res, errors.New("gemini decision: invalid input token count")
		}
		inputTokens = int64(*usage.TotalInputTokens)
	}

	conf := ca.Confidence
	if conf == 0 {
		conf = 0
	}

	res.Choice = ca.Choice
	res.Confidence = conf
	res.Probabilities = probs
	res.InputTokens = inputTokens
	return res, nil
}

func isValidUnitFloat(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 && v <= 1
}

func classifyContextError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("gemini decision: request timed out: %w", context.DeadlineExceeded)
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("gemini decision: request canceled: %w", context.Canceled)
	}
	return errors.New("gemini decision: request failed")
}

func classifyCallError(ctx context.Context, err error, status int) error {
	switch {
	case errors.Is(err, errDisallowedEndpoint):
		return errDisallowedEndpoint
	case errors.Is(err, errRedirectBlocked):
		return errRedirectBlocked
	case errors.Is(err, errResponseTooLarge):
		return errResponseTooLarge
	case errors.Is(err, errRetryBlocked):
		return errRetryBlocked
	}

	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("gemini decision: request timed out: %w", context.DeadlineExceeded)
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return fmt.Errorf("gemini decision: request timed out: %w", context.DeadlineExceeded)
	}
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return fmt.Errorf("gemini decision: request canceled: %w", context.Canceled)
	}
	if status >= 400 {
		return fmt.Errorf("gemini decision: upstream HTTP %d", status)
	}
	if status >= 300 {
		return fmt.Errorf("gemini decision: unexpected HTTP %d", status)
	}
	if status != 0 {
		return errors.New("gemini decision: invalid response payload")
	}
	return errors.New("gemini decision: request failed")
}
