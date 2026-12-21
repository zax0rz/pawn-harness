package reference

import (
	"strings"
	"sync"
	"time"
)

// Library is a bounded in-memory cache of reference entries. Use New. The
// zero value keeps nothing.
//
// All methods are safe for concurrent use.
type Library struct {
	mu      sync.Mutex
	ttl     time.Duration
	entries map[key]Entry
}

// New returns a Library whose entries remain reusable for ttl after the time
// they were shown. A ttl of zero or less keeps nothing: every Lookup misses,
// which is the safe result for an adapter that has not chosen a lifetime.
func New(ttl time.Duration) *Library {
	return &Library{ttl: ttl}
}

// Remember stores e for scope, replacing any earlier entry for the same
// scope and topic. The caller has already established that the game showed
// this text to this character.
//
// Remember validates; it never fetches. It returns ErrInvalidScope,
// ErrUnsafeTopic, ErrUnsupportedSource, ErrEntryTooLarge, ErrInvalidEntry or
// ErrStaleEntry, and stores nothing in those cases. On success the stored
// Text is the inert form of e.Text.
func (l *Library) Remember(scope Scope, e Entry) error {
	sc, err := normalizeScope(scope)
	if err != nil {
		return err
	}
	topic, err := NormalizeTopic(e.Topic)
	if err != nil {
		return err
	}
	if !referenceSource(e.Source) {
		return ErrUnsupportedSource
	}
	if e.At.IsZero() {
		return ErrInvalidEntry
	}
	text, err := inertText(e.Text)
	if err != nil {
		return err
	}
	e.Topic = strings.TrimSpace(e.Topic)
	e.Text = text
	k := key{sc.Game, sc.Version, sc.Character, sc.Access, topic}

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.entries == nil {
		l.entries = make(map[key]Entry)
	}
	if old, ok := l.entries[k]; ok {
		if old.At.After(e.At) {
			return ErrStaleEntry
		}
	} else if len(l.entries) >= MaxEntries {
		l.evictOldestLocked()
	}
	l.entries[k] = e
	return nil
}

// Lookup returns the entry remembered for topic in scope when all of these
// hold, and reports false otherwise:
//
//   - topic normalizes to the same single word as the resolved topic;
//   - every Scope field matches, so a changed version or access context
//     never reuses an older entry;
//   - now is not earlier than the entry's At and less than ttl after it;
//   - allowed, called with the normalized resolved topic, returns true.
//
// allowed is the fresh authorization check and is required: a nil allowed
// never hits. A topic that has since been withdrawn is also dropped from the
// cache. Lookup has no other effect: it never changes At, so reading cannot
// extend an entry's life.
func (l *Library) Lookup(scope Scope, topic string, now time.Time, allowed func(string) bool) (Entry, bool) {
	if l.ttl <= 0 || now.IsZero() || allowed == nil {
		return Entry{}, false
	}
	sc, err := normalizeScope(scope)
	if err != nil {
		return Entry{}, false
	}
	normalized, err := NormalizeTopic(topic)
	if err != nil {
		return Entry{}, false
	}
	k := key{sc.Game, sc.Version, sc.Character, sc.Access, normalized}

	l.mu.Lock()
	e, ok := l.entries[k]
	if ok && (now.Before(e.At) || now.Sub(e.At) >= l.ttl) {
		delete(l.entries, k)
		ok = false
	}
	l.mu.Unlock()
	if !ok {
		return Entry{}, false
	}

	// Authorization is the caller's decision, so it runs outside the lock.
	if !allowed(normalized) {
		l.mu.Lock()
		if cur, still := l.entries[k]; still && cur.At.Equal(e.At) {
			delete(l.entries, k)
		}
		l.mu.Unlock()
		return Entry{}, false
	}
	return e, true
}

// Len reports how many entries are held, including any that have expired but
// not yet been looked up or evicted.
func (l *Library) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.entries)
}

// evictOldestLocked drops the entry shown earliest, breaking ties by key so
// eviction is deterministic. It does not refresh any remaining entry.
func (l *Library) evictOldestLocked() {
	var oldest key
	var oldestAt time.Time
	for k, e := range l.entries {
		if oldestAt.IsZero() || e.At.Before(oldestAt) || e.At.Equal(oldestAt) && k.less(oldest) {
			oldest, oldestAt = k, e.At
		}
	}
	delete(l.entries, oldest)
}

func referenceSource(s string) bool {
	switch s {
	case SourceHelp, SourceMessage, SourceManual:
		return true
	}
	return false
}
