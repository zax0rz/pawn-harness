package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zax0rz/pawn-harness/internal/darkpawns"
)

type player interface {
	SetBeforeBuy(func() error)
	Shop(context.Context) (darkpawns.Result, error)
	Close() error
}

const (
	defaultPlayTimeout    = time.Minute
	defaultExploreTimeout = 10 * time.Minute
)

type play struct {
	mu        sync.Mutex
	open      func(context.Context) (player, error)
	path      string
	session   player
	journal   *os.File
	attempted bool
	result    *darkpawns.Result
	route     []string
	food      *darkpawns.ErrandResult
	explore   *darkpawns.ExploreResult
	configErr bool
}
type connection struct {
	Connected bool `json:"connected"`
}
type empty struct{}

var errPlay = errors.New("local play unavailable")

// EnablePlay binds a single operator-owned run to this stdio process.
func EnablePlay(s *mcp.Server, path string) func() {
	p := &play{path: path, open: func(ctx context.Context) (player, error) { return darkpawns.Connect(ctx) }}
	exploreRaw := os.Getenv(darkpawns.EnvExploreOptIn)
	routeRaw := os.Getenv("PAWN_DP_ROUTE")

	registerTool(s, &mcp.Tool{Name: "dp_connect", Description: "Log in the configured local mortal once and reserve this run."}, p.connect)
	switch {
	case exploreRaw != "":
		if exploreRaw != "1" || routeRaw != "" {
			p.configErr = true
		}
		if _, err := darkpawns.ValidateOpenActionsEnv(); err != nil {
			p.configErr = true
		}
		if err := darkpawns.ValidateExploreProviderEnv(); err != nil {
			p.configErr = true
		}
		registerTool(s, &mcp.Tool{Name: "dp_find_bread", Description: "Autonomously explore rooms using the configured model or opted-in decision provider to find a bakery and buy one loaf of bread (kept, not eaten). Repeats return the saved result."}, p.findBread)
	case routeRaw != "":
		p.route = strings.Fields(routeRaw)
		registerTool(s, &mcp.Tool{Name: "dp_errand", Description: "Follow the operator route, attempt one bread purchase and eat the confirmed loaf. Repeats return the saved result."}, p.errand)
	default:
		registerTool(s, &mcp.Tool{Name: "dp_shop", Description: "Attempt one supervised bread purchase. Repeated calls return the saved result."}, p.shop)
	}
	registerTool(s, &mcp.Tool{Name: "dp_disconnect", Description: "End the local player session."}, p.disconnect)
	return func() { _, _ = p.disconnect(context.Background(), empty{}) }
}

func (p *play) record(event string, result any) error {
	if err := json.NewEncoder(p.journal).Encode(struct {
		Event  string `json:"event"`
		Result any    `json:"result,omitempty"`
	}{event, result}); err != nil {
		return errPlay
	}
	if p.journal.Sync() != nil {
		return errPlay
	}
	return nil
}

func (p *play) connect(ctx context.Context, _ empty) (connection, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.configErr || p.journal != nil || p.attempted || !filepath.IsAbs(p.path) {
		return connection{}, errPlay
	}
	f, err := os.OpenFile(p.path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return connection{}, errPlay
	}
	p.journal = f
	if p.record("reserved", nil) != nil {
		return connection{}, errPlay
	}
	// Persist the new directory entry before the player can act.
	dir, err := os.Open(filepath.Dir(p.path))
	if err != nil {
		return connection{}, errPlay
	}
	syncErr := dir.Sync()
	if dir.Close() != nil || syncErr != nil {
		return connection{}, errPlay
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	session, err := p.open(ctx)
	if err != nil {
		return connection{}, errPlay
	}
	p.session = session
	session.SetBeforeBuy(func() error { return p.record("purchase_pending", nil) })
	return connection{true}, nil
}

type walker interface {
	Errand(context.Context, []string) (darkpawns.ErrandResult, error)
}

func (p *play) errand(ctx context.Context, _ empty) (darkpawns.ErrandResult, error) {
	return once(ctx, p, &p.food, func(ctx context.Context) (darkpawns.ErrandResult, error) {
		return p.session.(walker).Errand(ctx, p.route)
	})
}

type explorer interface {
	FindBread(context.Context) (darkpawns.ExploreResult, error)
}

func (p *play) findBread(ctx context.Context, _ empty) (darkpawns.ExploreResult, error) {
	return onceWithTimeout(ctx, p, defaultExploreTimeout, &p.explore, func(ctx context.Context) (darkpawns.ExploreResult, error) {
		exp, ok := p.session.(explorer)
		if !ok {
			return darkpawns.ExploreResult{}, errPlay
		}
		return exp.FindBread(ctx)
	})
}

func (p *play) shop(ctx context.Context, _ empty) (darkpawns.Result, error) {
	return once(ctx, p, &p.result, func(ctx context.Context) (darkpawns.Result, error) {
		return p.session.Shop(ctx)
	})
}

func once[T any](ctx context.Context, p *play, cache **T, run func(context.Context) (T, error)) (T, error) {
	return onceWithTimeout(ctx, p, defaultPlayTimeout, cache, run)
}

func onceWithTimeout[T any](ctx context.Context, p *play, timeout time.Duration, cache **T, run func(context.Context) (T, error)) (T, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var zero T
	if p.configErr {
		return zero, errPlay
	}
	if *cache != nil {
		return **cache, nil
	}
	if p.session == nil || p.attempted {
		return zero, errPlay
	}
	p.attempted = true
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	r, err := run(ctx)
	event := "completed"
	if err != nil {
		event = "failed"
	}
	if p.record(event, &r) != nil {
		return zero, errPlay
	}
	*cache = &r
	return r, nil
}

func (p *play) disconnect(context.Context, empty) (connection, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var err error
	if p.session != nil {
		err = p.session.Close()
		p.session = nil
	}
	if p.journal != nil {
		err = errors.Join(err, p.journal.Close())
		p.journal = nil
	}
	if err != nil {
		return connection{}, errPlay
	}
	return connection{}, nil
}
