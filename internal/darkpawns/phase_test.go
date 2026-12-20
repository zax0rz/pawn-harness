package darkpawns

import (
	"strings"
	"testing"
)

func TestBreadTaskReevaluatesOnEachObservation(t *testing.T) {
	for _, tc := range []struct {
		label string
		state BreadTask
		want  BreadPhase
	}{
		{"start at home empty", BreadTask{AtHome: true}, Explore},
		{"arrive at shop", BreadTask{AtShop: true}, Purchase},
		{"leave without purchase", BreadTask{}, Explore},
		{"back at shop after receipt", BreadTask{AtShop: true, PurchaseVerified: true}, ReturnHome},
		{"on way home", BreadTask{PurchaseVerified: true}, ReturnHome},
		{"arrive with loaf", BreadTask{AtHome: true, PurchaseVerified: true}, WaitForPlayer},
		{"walk out instead of waiting", BreadTask{PurchaseVerified: true}, ReturnHome},
	} {
		t.Run(tc.label, func(t *testing.T) {
			phase, prompt := tc.state.Directive()
			if phase != tc.want || prompt == "" {
				t.Fatalf("got %q %q, want %q", phase, prompt, tc.want)
			}
			if phase != Explore && strings.Contains(strings.ToLower(prompt), "explore") {
				t.Fatal("stale exploration instruction")
			}
			if phase == WaitForPlayer && !strings.Contains(prompt, "wait") {
				t.Fatal("missing terminal action")
			}
		})
	}
}
