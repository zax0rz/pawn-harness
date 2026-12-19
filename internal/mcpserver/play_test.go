package mcpserver

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zax0rz/pawn-harness/internal/darkpawns"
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

type fakeExplorer struct {
	fakePlayer
	calls int
}

func (f *fakeExplorer) FindBread(context.Context) (darkpawns.ExploreResult, error) {
	f.calls++
	if err := f.before(); err != nil {
		return darkpawns.ExploreResult{Status: darkpawns.StatusBlocked}, err
	}
	return darkpawns.ExploreResult{
		Status:            darkpawns.StatusSucceeded,
		Reason:            darkpawns.ReasonObjectiveCompleted,
		PurchaseDecisions: 1,
		ShopChosenBy:      darkpawns.ChosenByModel,
	}, nil
}

func TestExploreUsesSingleRunAndCachesReplay(t *testing.T) {
	f := new(fakeExplorer)
	path := filepath.Join(t.TempDir(), "explore.jsonl")
	p := &play{path: path, open: func(context.Context) (player, error) { return f, nil }}
	ctx := context.Background()
	if _, err := p.connect(ctx, empty{}); err != nil {
		t.Fatal(err)
	}
	defer p.disconnect(ctx, empty{})
	for range 2 {
		r, err := p.findBread(ctx, empty{})
		if err != nil || r.Status != darkpawns.StatusSucceeded {
			t.Fatalf("unexpected explore result: %+v err=%v", r, err)
		}
	}
	if f.calls != 1 {
		t.Fatalf("expected 1 FindBread call, got %d", f.calls)
	}
	if _, err := p.shop(ctx, empty{}); err == nil {
		t.Fatal("shared session authorized another purchase")
	}
}

func TestEnablePlayModesAndFailClosedConfig(t *testing.T) {
	listTools := func(t *testing.T, explore, route, journalPath string) (*mcp.ClientSession, []string) {
		t.Helper()
		t.Setenv(darkpawns.EnvExploreOptIn, explore)
		t.Setenv("PAWN_DP_ROUTE", route)
		srv := mcp.NewServer(&mcp.Implementation{Name: "test-play", Version: "1"}, nil)
		cleanup := EnablePlay(srv, journalPath)
		t.Cleanup(cleanup)

		ct, st := mcp.NewInMemoryTransports()
		ss, err := srv.Connect(context.Background(), st, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ss.Close() })

		client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
		cs, err := client.Connect(context.Background(), ct, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cs.Close() })

		listed, err := cs.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		names := make([]string, 0, len(listed.Tools))
		for _, tool := range listed.Tools {
			names = append(names, tool.Name)
		}
		slices.Sort(names)
		return cs, names
	}

	// Preserve existing default dp_shop mode.
	_, shopTools := listTools(t, "", "", filepath.Join(t.TempDir(), "shop.jsonl"))
	if !slices.Equal(shopTools, []string{"dp_connect", "dp_disconnect", "dp_shop"}) {
		t.Fatalf("unexpected default mode tools: %v", shopTools)
	}

	// Preserve existing dp_errand mode.
	_, errandTools := listTools(t, "", "east north", filepath.Join(t.TempDir(), "errand.jsonl"))
	if !slices.Equal(errandTools, []string{"dp_connect", "dp_disconnect", "dp_errand"}) {
		t.Fatalf("unexpected errand mode tools: %v", errandTools)
	}

	// Opt-in dp_find_bread mode.
	_, exploreTools := listTools(t, "1", "", filepath.Join(t.TempDir(), "explore.jsonl"))
	if !slices.Equal(exploreTools, []string{"dp_connect", "dp_disconnect", "dp_find_bread"}) {
		t.Fatalf("unexpected explore mode tools: %v", exploreTools)
	}

	// Conflicting or invalid PAWN_DP_EXPLORE / PAWN_DP_OPEN_ACTIONS / remote provider config
	// must fail closed without creating journal.
	for _, tc := range []struct {
		name        string
		explore     string
		route       string
		openActions string
		provider    string
		allowRemote string
	}{
		{"explore_with_route", "1", "east north", "", "", ""},
		{"invalid_explore_value", "true", "", "", "", ""},
		{"invalid_open_actions_value", "1", "", "true", "", ""},
		{"remote_jev_without_opt_in", "1", "", "", "jev", ""},
		{"remote_openai_without_opt_in", "1", "", "", "openai", ""},
		{"remote_gemini_without_opt_in", "1", "", "", "gemini", ""},
		{"invalid_allow_remote_value", "1", "", "", "jev", "true"},
		{"unknown_provider_with_opt_in", "1", "", "", "unknown", "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(darkpawns.EnvOpenActions, tc.openActions)
			t.Setenv(darkpawns.EnvProvider, tc.provider)
			t.Setenv(darkpawns.EnvAllowRemote, tc.allowRemote)
			path := filepath.Join(t.TempDir(), "should-not-exist.jsonl")
			cs, _ := listTools(t, tc.explore, tc.route, path)
			res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "dp_connect", Arguments: map[string]any{}})
			if err == nil && (res == nil || !res.IsError) {
				t.Fatalf("expected dp_connect to fail closed, got %+v", res)
			}
			res2, err2 := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "dp_find_bread", Arguments: map[string]any{}})
			if err2 == nil && (res2 == nil || !res2.IsError) {
				t.Fatalf("expected dp_find_bread to fail closed, got %+v", res2)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("journal must not be created on config error: %v", err)
			}
		})
	}

	// Opted-in remote providers in explore mode pass EnablePlay config validation.
	for _, provider := range []string{darkpawns.ProviderJev, darkpawns.ProviderOpenAI, darkpawns.ProviderGemini} {
		t.Run("opted_in_explore_"+provider, func(t *testing.T) {
			t.Setenv(darkpawns.EnvOpenActions, "")
			t.Setenv(darkpawns.EnvProvider, provider)
			t.Setenv(darkpawns.EnvAllowRemote, "1")
			if err := darkpawns.ValidateExploreProviderEnv(); err != nil {
				t.Fatalf("expected valid opted-in explore provider %q, got %v", provider, err)
			}
			_, tools := listTools(t, "1", "", filepath.Join(t.TempDir(), "opted-in.jsonl"))
			if !slices.Equal(tools, []string{"dp_connect", "dp_disconnect", "dp_find_bread"}) {
				t.Fatalf("unexpected tools for opted-in %q: %v", provider, tools)
			}
		})
	}

	// Standalone dp_shop with PAWN_DP_PROVIDER=gemini must remain intact WITHOUT PAWN_DP_ALLOW_REMOTE.
	t.Run("standalone_gemini_shop_no_allow_remote", func(t *testing.T) {
		t.Setenv(darkpawns.EnvProvider, darkpawns.ProviderGemini)
		t.Setenv(darkpawns.EnvAllowRemote, "")
		_, tools := listTools(t, "", "", filepath.Join(t.TempDir(), "gemini-shop.jsonl"))
		if !slices.Equal(tools, []string{"dp_connect", "dp_disconnect", "dp_shop"}) {
			t.Fatalf("unexpected tools for standalone gemini shop: %v", tools)
		}
	})
}
