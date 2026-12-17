package gemini

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type contractReply string

func (data contractReply) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(data))), Request: r}, nil
}

func TestChoiceDistribution(t *testing.T) {
	for _, tc := range []struct {
		name, choice            string
		prob, other, confidence float64
		valid                   bool
	}{
		{"valid", "buy_bread", .8, .2, .8, true},
		{"tie", "buy_bread", .5, .5, .5, true},
		{"wrong tie", "wait", .5, .5, .5, false},
		{"nonunit", "buy_bread", .8, .8, .8, false},
		{"wrong winner", "buy_bread", .3, .7, .3, false},
		{"wrong confidence", "buy_bread", .8, .2, .9, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, err := json.Marshal(map[string]any{"answers": map[string]any{"action": map[string]any{"type": "choice", "choice": tc.choice, "confidence": tc.confidence, "probabilities": map[string]float64{"buy_bread": tc.prob, "wait": tc.other}}}, "usage": map[string]int{"total_input_tokens": 24}})
			if err != nil {
				t.Fatal(err)
			}
			got, err := decide(t.Context(), "dummy-key", "Gold: 5", "Choose one", map[string]string{"buy_bread": "Buy", "wait": "Wait"}, contractReply(body), time.Second, 4096)
			if (err == nil) != tc.valid || tc.valid && got.InputTokens != 24 {
				t.Fatalf("result %+v error %v", got, err)
			}
		})
	}
}

// The official choice example totals 0.999 after rounding.
func TestRoundedExample(t *testing.T) {
	const answer = `{"answers":{"action":{"type":"choice","choice":"billing","probabilities":{"billing":0.99,"shipping":0.004,"other":0.003,"technical":0.002},"confidence":0.99}}}`
	got, err := decide(t.Context(), "dummy-key", "Billed twice", "Pick one", map[string]string{"billing": "", "shipping": "", "other": "", "technical": ""}, contractReply(answer), time.Second, 4096)
	if err != nil || got.Choice != "billing" {
		t.Fatal(got, err)
	}
}
