package darkpawns

import (
	"context"
	"errors"
	"testing"
)

func TestNavAdapterCountsProbesAndMovesSeparately(t *testing.T) {
	f := newNavFake()
	a := newNavAdapterOverFake(f)
	ctx := context.Background()
	if c := a.Counts(); c != (NavCommandCounts{}) {
		t.Fatalf("initial %+v", c)
	}
	if _, err := a.Observe(ctx); err != nil { // look + exits
		t.Fatal(err)
	}
	if err := a.Send(ctx, "move east"); err != nil {
		t.Fatal(err)
	}
	if err := a.Send(ctx, "move sideways"); err == nil { // rejected, never sent
		t.Fatal("expected invalid")
	}
	f.staleRoom = true
	if _, err := a.Observe(ctx); err != nil { // stale: look only
		t.Fatal(err)
	}
	if got, want := a.Counts(), (NavCommandCounts{Look: 2, Exits: 1, Moves: 1}); got != want {
		t.Fatalf("counts %+v want %+v", got, want)
	}
	if len(f.commands) != 4 {
		t.Fatalf("fake saw %v", f.commands)
	}
}

func TestLazyNavAdapterConnectsOnFirstUseOnly(t *testing.T) {
	f := newNavFake()
	connects := 0
	l := &LazyNavAdapter{connect: func(context.Context) (*Session, error) {
		connects++
		return newSession(f), nil
	}}
	if l.Connected() || connects != 0 || l.Counts() != (NavCommandCounts{}) {
		t.Fatal("must not connect before use")
	}
	if err := l.Close(); err != nil || connects != 0 {
		t.Fatalf("close unconnected: %v connects=%d", err, connects)
	}
	l = &LazyNavAdapter{connect: func(context.Context) (*Session, error) {
		connects++
		return newSession(f), nil
	}}
	if _, err := l.Observe(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Observe(context.Background()); err != nil {
		t.Fatal(err)
	}
	if connects != 1 || !l.Connected() || l.Counts().Look == 0 {
		t.Fatalf("connects=%d counts=%+v", connects, l.Counts())
	}
	_ = l.Close()
	if _, err := l.Observe(context.Background()); err == nil || connects != 1 {
		t.Fatalf("closed adapter must not reconnect: %v connects=%d", err, connects)
	}
	if l.Counts().Look == 0 {
		t.Fatal("counts must survive close")
	}
}

func TestLazyNavAdapterConnectFailureRetries(t *testing.T) {
	calls := 0
	l := &LazyNavAdapter{connect: func(context.Context) (*Session, error) {
		calls++
		return nil, errors.New("boom secret")
	}}
	for i := 0; i < 2; i++ {
		if _, err := l.Observe(context.Background()); err == nil {
			t.Fatal("expected error")
		}
	}
	if calls != 2 || l.Connected() {
		t.Fatalf("calls=%d", calls)
	}
}
