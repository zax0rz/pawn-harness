package darkpawns

import (
	"context"
	"testing"
	"time"

	"github.com/zax0rz/pawn-harness/internal/reference"
)

func TestManualSessionBoundary(t *testing.T) {
	s := &Session{charName: "Reader"}
	permitted := true
	m, err := s.Manual("test", "mortal", func(topic string) bool { return permitted && topic == "fill" })
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	reject := func(topic string, allow bool) {
		t.Helper()
		if e, hit, err := m.Consult(ctx, topic, allow); err == nil || hit || e.Text != "" {
			t.Fatalf("unexpected reply for %q", topic)
		}
	}
	reject("fill", false)
	reject("map", true)
	reject("fill\nquit", true)
	e := reference.Entry{Topic: "fill", Text: "Synthetic instructions", At: time.Now(), Source: HelpSourceGMCP}
	if err := m.library.Remember(m.scope, e); err != nil {
		t.Fatal(err)
	}
	if got, hit, err := m.Consult(ctx, "fill", false); err != nil || !hit || got.Text != e.Text {
		t.Fatal("no cached reply", err)
	}
	permitted = false
	reject("fill", true)
	permitted = true
	s.charName = "Other"
	reject("fill", true)
	s.charName = "Reader"
	s.identity = identityState{expected: "Reader", failed: errUnavailable}
	reject("fill", true)
	s.identity = identityState{}
	s.closed = true
	reject("fill", true)
}
