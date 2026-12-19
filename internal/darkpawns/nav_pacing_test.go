package darkpawns

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestNavCommandPacing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newNavAdapterOverFake(newNavFake())
		start := time.Now()
		if _, err := a.Observe(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := a.Send(t.Context(), "move east"); err != nil {
			t.Fatal(err)
		}
		if time.Since(start) < 200*time.Millisecond {
			t.Fatal("look, exits and move must each be spaced")
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		if _, err := a.Observe(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("cancel: %v", err)
		}
		if got := a.Counts(); got != (NavCommandCounts{Look: 1, Exits: 1, Moves: 1}) {
			t.Fatalf("unexpected sends: %+v", got)
		}
	})
}

func TestSameSecondRestartOnlyAdvancesOnFreshRoom(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newNavFake()
		a := newNavAdapterOverFake(f)
		first, err := a.Observe(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		next, err := a.Observe(t.Context())
		if err != nil || next.Seq <= first.Seq {
			t.Fatalf("second probe: %v %v", next, err)
		}
		fresh := newNavFake()
		b := newNavAdapterOverFake(fresh)
		restarted, err := b.Observe(t.Context())
		if err != nil || restarted.Seq > next.Seq {
			t.Fatalf("expected same-second overlap: %v %v", restarted, err)
		}
		time.Sleep(time.Second)
		fresh.staleRoom = true
		cached, err := b.Observe(t.Context())
		if err != nil || cached.Seq != restarted.Seq {
			t.Fatalf("clock advanced cached room: %v %v", cached, err)
		}
		fresh.staleRoom = false
		recovered, err := b.Observe(t.Context())
		if err != nil || recovered.Seq <= next.Seq {
			t.Fatalf("fresh probe failed to recover: %v %v", recovered, err)
		}
	})
}
