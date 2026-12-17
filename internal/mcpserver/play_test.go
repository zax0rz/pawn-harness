package mcpserver

import (
	"context"
	"github.com/zax0rz/pawn-harness/internal/darkpawns"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

type fakePlayer struct {
	before func() error
	sends  int
}

func (f *fakePlayer) SetBeforeBuy(fn func() error) { f.before = fn }
func (f *fakePlayer) Close() error                 { return nil }
func (f *fakePlayer) Shop(context.Context) (darkpawns.Result, error) {
	if err := f.before(); err != nil {
		return darkpawns.Result{}, err
	}
	f.sends++
	return darkpawns.Result{Status: "succeeded"}, nil
}

func TestPlayReservation(t *testing.T) {
	for _, broken := range []bool{false, true} {
		f := new(fakePlayer)
		p := &play{path: filepath.Join(t.TempDir(), "run.jsonl"), open: func(context.Context) (player, error) { return f, nil }}
		ctx := context.Background()
		if _, err := p.connect(ctx, empty{}); err != nil {
			t.Fatal(err)
		}
		if broken {
			_ = p.journal.Close()
		}
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				r, err := p.shop(ctx, empty{})
				if (err != nil) != broken || (!broken && r.Status != "succeeded") {
					t.Errorf("unexpected result %v %v", r, err)
				}
			})
		}
		wg.Wait()
		if broken && f.sends != 0 || !broken && f.sends != 1 {
			t.Fatal(f.sends)
		}
		_, _ = p.disconnect(ctx, empty{})
		if _, err := p.connect(ctx, empty{}); err == nil {
			t.Fatal("reused journal")
		}
		info, err := os.Stat(p.path)
		if err != nil || info.Mode().Perm()&0077 != 0 {
			t.Fatal("unsafe journal")
		}
	}
}
