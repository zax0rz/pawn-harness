package darkpawns

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zax0rz/pawn-harness/internal/harness"
)

// NavAdapter exposes one connected Session to the objective manager as a
// harness.NavAdapter. The caller owns Connect and Close. It stores no credentials,
// raw game text or model output, only the last accepted observation.
type NavAdapter struct {
	s           *Session
	mu          sync.Mutex
	nextCommand time.Time
	last        harness.NavObservation
	// epoch places this adapter's sequence numbers above those of any earlier
	// adapter: the GMCP room slot seq restarts with every dp-play-mcp process,
	// but a restarted worker must still produce seqs above the persisted one.
	// Seconds keep every Seq below 2^53, so it survives JSON number decoding in
	// event data. A restart within the same second yields stale observations,
	// never false freshness.
	epoch   uint64
	lastRaw uint64

	looks, exits, moves, postures int
	physical                      Prompt
	refusal                       string
}

// navSeqBits is how many low bits of an observation Seq carry the GMCP slot seq.
const navSeqBits = 20

// NavCommandCounts is how many commands a NavAdapter has sent, by kind.
// Look and Exits are observation probes; Moves are direction commands.
type NavCommandCounts struct {
	Look     int `json:"look"`
	Exits    int `json:"exits"`
	Moves    int `json:"moves"`
	Postures int `json:"postures,omitempty"`
}

// Counts returns the commands handed to the session so far. Failed sends count.
func (a *NavAdapter) Counts() NavCommandCounts {
	if a == nil {
		return NavCommandCounts{}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return NavCommandCounts{Look: a.looks, Exits: a.exits, Moves: a.moves, Postures: a.postures}
}

var _ harness.NavAdapter = (*NavAdapter)(nil)

// NewNavAdapter wraps an already connected Session.
func NewNavAdapter(s *Session) *NavAdapter {
	return &NavAdapter{s: s}
}

// Observe sends the player commands "look" and "exits" and maps a fresh GMCP room
// slot to a NavObservation. Seq is the room slot's own sequence. When the room slot
// is stale, unknown, incomplete or not newer than the last observation, the previous
// observation is returned unchanged so the harness treats it as stale. A newer Seq
// is never fabricated. Destination room ids are never read.
func (a *NavAdapter) Observe(ctx context.Context) (harness.NavObservation, error) {
	if a == nil || a.s == nil {
		return harness.NavObservation{}, harness.UnavailableError("darkpawns session is unavailable")
	}
	a.mu.Lock()
	defer a.mu.Unlock()

	if err := a.pace(ctx); err != nil {
		return harness.NavObservation{}, err
	}
	a.physical = Prompt{}
	a.looks++
	look, reason, err := a.s.sendCommand(ctx, "look")
	if reason != "" || err != nil {
		return harness.NavObservation{}, navTransportError(err)
	}
	rm := look.State.Room
	if !rm.Known || !rm.Fresh || !rm.NumPresent || !rm.NamePresent || rm.Name == "" || uint64(rm.Seq) <= a.lastRaw || uint64(rm.Seq) >= 1<<navSeqBits {
		return cloneNavObservation(a.last), nil
	}

	if err := a.pace(ctx); err != nil {
		return harness.NavObservation{}, err
	}
	a.exits++
	ex, reason, err := a.s.sendCommand(ctx, "exits")
	if reason != "" || err != nil {
		return harness.NavObservation{}, navTransportError(err)
	}
	if erm := ex.State.Room; erm.Known && erm.Fresh && erm.NumPresent && erm.Num != rm.Num {
		// The character moved between the two commands; do not mix their evidence.
		return cloneNavObservation(a.last), nil
	}
	dirs, ok := parseVisibleExits(look)
	if !ok {
		dirs, ok = parseVisibleExits(ex)
	}
	if !ok {
		return cloneNavObservation(a.last), nil
	}
	names := parseExitNames(ex.Text)

	exits := make([]harness.NavExit, 0, len(dirs))
	for _, d := range dirs {
		exits = append(exits, harness.NavExit{Direction: d, Name: names[d]})
	}
	// A restart in the same second can initially trail the previous worker.
	// Advance the epoch only after an independently fresh room probe. Never
	// re-stamp a cached observation just because the clock ticked.
	a.epoch = max(a.epoch, uint64(max(time.Now().Unix(), 0))<<navSeqBits)
	a.lastRaw = uint64(rm.Seq)
	a.physical = Prompt{Vitals: ex.State.Physical, LastFailure: a.refusal, seq: a.epoch | uint64(rm.Seq)}
	a.refusal = ""
	var vitals *harness.NavVitals
	if v := a.physical.Vitals; v != nil {
		vitals = &harness.NavVitals{HP: v.HP, MaxHP: v.MaxHP, MP: v.MP, MaxMP: v.MaxMP, MV: v.MV, MaxMV: v.MaxMV, Position: v.Position}
	}
	a.last = harness.NavObservation{
		Vitals: vitals, LastFailure: a.physical.LastFailure,
		TransientFailure: a.physical.LastFailure == "exhausted" || a.physical.LastFailure == "combat" || a.physical.LastFailure == "posture",
		Seq:              a.epoch | uint64(rm.Seq),
		RoomID:           strconv.Itoa(rm.Num),
		RoomName:         rm.Name,
		Exits:            exits,
	}
	return cloneNavObservation(a.last), nil
}

// Send accepts only "move <direction>" with a canonical direction and sends the bare
// direction exactly once. A nil error means the command was handed to the game, not
// that the character arrived. It never retries.
func (a *NavAdapter) Send(ctx context.Context, command string) error {
	if a == nil || a.s == nil {
		return harness.UnavailableError("darkpawns session is unavailable")
	}
	rest, ok := strings.CutPrefix(command, "move ")
	if !ok || rest == "" || strings.ContainsAny(rest, " \t\r\n") {
		return harness.InvalidError("only 'move <direction>' is supported")
	}
	dir, ok := canonicalDirection(rest)
	if !ok {
		return harness.InvalidError("unsupported direction")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.pace(ctx); err != nil {
		return err
	}
	a.moves++
	a.physical = Prompt{}
	reply, reason, err := a.s.sendCommand(ctx, dir)
	a.refusal = movementFailure(reply.Text)
	if reason != "" || err != nil {
		return navTransportError(err)
	}
	return nil
}

func navTransportError(err error) error {
	if err != nil {
		return err
	}
	return harness.UnavailableError("darkpawns command failed")
}

func cloneNavObservation(o harness.NavObservation) harness.NavObservation {
	if o.Vitals != nil {
		v := *o.Vitals
		o.Vitals = &v
	}
	o.Exits = slices.Clone(o.Exits)
	return o
}

// parseExitNames reads visible neighbour names from the "Obvious exits:" block of
// the player exits command ("north - Some Room"). Only text the player sees is used.
func parseExitNames(text string) map[string]string {
	out := map[string]string{}
	lines := splitCleanLines(text)
	header := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.EqualFold(strings.TrimSpace(lines[i]), "Obvious exits:") {
			header = i
			break
		}
	}
	if header < 0 {
		return out
	}
	for _, raw := range lines[header+1:] {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			if len(out) > 0 {
				break
			}
			continue
		}
		left, right, found := strings.Cut(trimmed, "-")
		if !found {
			break
		}
		dir, ok := canonicalDirection(strings.ToLower(strings.TrimSpace(left)))
		if !ok {
			break
		}
		name := strings.TrimSpace(roomNumberTag.ReplaceAllString(sanitizeRoomName(right), ""))
		if name == "" || strings.Contains(strings.ToLower(name), "too dark") {
			out[dir] = ""
			continue
		}
		out[dir] = name
	}
	return out
}

// roomNumberTag matches room-number annotations such as "[3001]" or "(#3001)"
// that privileged output can append to exit names; they must not reach a policy.
var roomNumberTag = regexp.MustCompile(`\s*[\[(]#?\s*\d+\s*[\])]`)

// pace includes look and exits in the game's ten commands/second allowance.
// Hold a.mu so concurrent callers cannot reserve the same send time.
func (a *NavAdapter) pace(ctx context.Context) error {
	if delay := time.Until(a.nextCommand); delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	a.nextCommand = time.Now().Add(110 * time.Millisecond)
	return nil
}
