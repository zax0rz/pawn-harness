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

type fakeWalker struct {
	fakePlayer
	routes [][]string
}

func (f *fakeWalker) Errand(_ context.Context, route []string) (darkpawns.ErrandResult, error) {
	f.routes = append(f.routes, route)
	return darkpawns.ErrandResult{}, f.before()
}

func TestErrandUsesSingleRun(t *testing.T) {
	f := new(fakeWalker)
	p := &play{route: []string{"east", "north"}, path: filepath.Join(t.TempDir(), "run.jsonl"), open: func(context.Context) (player, error) { return f, nil }}
	ctx := context.Background()
	if _, err := p.connect(ctx, empty{}); err != nil {
		t.Fatal(err)
	}
	defer p.disconnect(ctx, empty{})
	for range 2 {
		if _, err := p.errand(ctx, empty{}); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.routes) != 1 || len(f.routes[0]) != 2 || f.routes[0][0] != "east" || f.routes[0][1] != "north" {
		t.Fatal(f.routes)
	}
	if _, err := p.shop(ctx, empty{}); err == nil {
		t.Fatal("shared session authorized another purchase")
	}
}
