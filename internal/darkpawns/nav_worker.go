package darkpawns

import (
	"context"
	"sync"

	"github.com/zax0rz/pawn-harness/internal/harness"
)

// LazyNavAdapter is a harness.NavAdapter that opens the Dark Pawns session on
// first use, so a worker with no matching objective never connects. The caller
// owns Close. It holds no credentials; Connect reads them from the environment.
type LazyNavAdapter struct {
	charName string
	connect  func(context.Context) (*Session, error)

	mu     sync.Mutex
	nav    *NavAdapter
	sess   *Session
	closed bool

	// identityErr is the terminal identity failure, if any.
	identityErr error
}

var _ harness.NavAdapter = (*LazyNavAdapter)(nil)

// NewLazyNavAdapterFromEnv validates the same Dark Pawns environment as the shop
// worker adapter (PAWN_DP_MCP, DP_HOST, DP_PORT, DP_CHAR_NAME, DP_CHAR_PASS)
// without connecting. It returns the character name objectives must match.
func NewLazyNavAdapterFromEnv() (*LazyNavAdapter, string, error) {
	cfg, err := loadEnvConfig()
	if err != nil {
		return nil, "", harness.SanitizeError(err)
	}
	return &LazyNavAdapter{charName: cfg.charName, connect: Connect}, cfg.charName, nil
}

func (l *LazyNavAdapter) ensure(ctx context.Context) (*NavAdapter, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, harness.UnavailableError("darkpawns session is closed")
	}
	if l.nav != nil {
		return l.nav, nil
	}
	if l.identityErr != nil {
		return nil, l.identityErr
	}
	sess, err := l.connect(ctx)
	if err != nil {
		return nil, harness.SanitizeError(err)
	}
	// Every (re)connect must prove it is the expected character before the
	// session is exposed. No look, exits or move is sent for a wrong character;
	// a mismatch is terminal so a bad login is not retried.
	if l.charName != "" {
		if err := sess.requireCharacter(l.charName); err != nil {
			_ = sess.Close()
			l.identityErr = err
			return nil, err
		}
	}
	l.sess = sess
	l.nav = NewNavAdapter(sess)
	return l.nav, nil
}

// Connected reports whether a session was opened.
func (l *LazyNavAdapter) Connected() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.nav != nil
}

func (l *LazyNavAdapter) Observe(ctx context.Context) (harness.NavObservation, error) {
	n, err := l.ensure(ctx)
	if err != nil {
		return harness.NavObservation{}, err
	}
	return n.Observe(ctx)
}

func (l *LazyNavAdapter) Send(ctx context.Context, command string) error {
	n, err := l.ensure(ctx)
	if err != nil {
		return err
	}
	return n.Send(ctx, command)
}

// Counts returns the commands sent so far; zero when never connected.
func (l *LazyNavAdapter) Counts() NavCommandCounts {
	l.mu.Lock()
	n := l.nav
	l.mu.Unlock()
	return n.Counts()
}

// Close ends the session if one was opened and forbids reconnecting.
func (l *LazyNavAdapter) Close() error {
	l.mu.Lock()
	l.closed = true
	sess := l.sess
	l.mu.Unlock()
	if sess == nil {
		return nil
	}
	return sess.Close()
}
