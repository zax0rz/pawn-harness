package darkpawns

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zax0rz/pawn-harness/internal/darkpawns/menu"
	"github.com/zax0rz/pawn-harness/internal/harness"
	"github.com/zax0rz/pawn-harness/internal/mission"
)

const (
	// DefaultMissionQuoteTTL bounds how long a same-room shop quote remains valid
	// without re-listing. Reading help or passively observing never extends it.
	DefaultMissionQuoteTTL = 2 * time.Minute

	defaultMissionPace          = 110 * time.Millisecond
	defaultMissionManualVersion = "darkpawns-mortal-v1"
	defaultMissionManualAccess  = "mortal"
)

// MissionCommandCounts tracks policy-driven game action commands dispatched on
// the wire (excluding read-only verification probes and cached manual hits).
type MissionCommandCounts struct {
	Moves int `json:"moves"`
	List  int `json:"list"`
	Buy   int `json:"buy"`
	Fill  int `json:"fill"`
	Help  int `json:"help"`
	// Recall counts the new player's way back to the temple.
	Recall int `json:"recall"`
}

// Total returns the total number of policy-driven game action commands sent.
func (c MissionCommandCounts) Total() int {
	return c.Moves + c.List + c.Buy + c.Fill + c.Help + c.Recall
}

// MissionProbeCounts tracks read-only observation and pre-buy guard probes sent
// on the wire.
type MissionProbeCounts struct {
	Look      int `json:"look"`
	Exits     int `json:"exits"`
	Inventory int `json:"inventory"`
	Score     int `json:"score"`
	Skin      int `json:"skin"`
}

// Total returns the total number of read-only verification probes sent.
func (c MissionProbeCounts) Total() int {
	return c.Look + c.Exits + c.Inventory + c.Score + c.Skin
}

// MissionCounts separates policy action commands from read-only verification
// probes and non-wire local actions (wait, look-as-observe, cached manual hits).
// Commands.Total() + Probes.Total() equals the exact send_command wire calls
// issued by MissionWorld.
type MissionCounts struct {
	Commands   MissionCommandCounts `json:"commands"`
	Probes     MissionProbeCounts   `json:"probes"`
	Looks      int                  `json:"looks"`
	Waits      int                  `json:"waits"`
	ManualHits int                  `json:"manual_hits"`
}

// MissionOption configures optional MissionWorld guards and test hooks.
type MissionOption func(*missionConfig)

type missionConfig struct {
	maxSpend      int
	maxSpendSet   bool
	quoteTTL      time.Duration
	quoteTTLSet   bool
	now           func() time.Time
	manualVersion string
	manualAccess  string
	expectedChar  string
	expectedSet   bool
	beforeBuy     func() error
	pace          time.Duration
	paceSet       bool
}

// WithMissionMaxSpend enforces a single-purchase coin cap inside MissionWorld
// in addition to the mission store's budget checks.
func WithMissionMaxSpend(maxSpend int) MissionOption {
	return func(c *missionConfig) {
		c.maxSpend = maxSpend
		c.maxSpendSet = true
	}
}

// WithMissionQuoteTTL sets how long a fresh same-room shop list quote stays valid.
func WithMissionQuoteTTL(ttl time.Duration) MissionOption {
	return func(c *missionConfig) {
		c.quoteTTL = ttl
		c.quoteTTLSet = true
	}
}

// WithMissionClock injects a clock for quote expiry checks in tests.
func WithMissionClock(now func() time.Time) MissionOption {
	return func(c *missionConfig) {
		c.now = now
	}
}

// WithMissionManualScope configures the version and access scope passed to Session.Manual.
func WithMissionManualScope(version, access string) MissionOption {
	return func(c *missionConfig) {
		c.manualVersion = version
		c.manualAccess = access
	}
}

// WithMissionCharacter requires the connected Session to match expectedChar via
// GMCP Char.Status identity checks before any command is sent.
func WithMissionCharacter(expectedChar string) MissionOption {
	return func(c *missionConfig) {
		c.expectedChar = expectedChar
		c.expectedSet = true
	}
}

// WithMissionBeforeBuy sets an optional durable intent hook invoked immediately
// before "buy bread" is transmitted on the wire.
func WithMissionBeforeBuy(fn func() error) MissionOption {
	return func(c *missionConfig) {
		c.beforeBuy = fn
	}
}

// WithMissionPace sets the pacing interval between direct MissionWorld commands.
func WithMissionPace(d time.Duration) MissionOption {
	return func(c *missionConfig) {
		c.pace = d
		c.paceSet = true
	}
}

type priceQuote struct {
	valid   bool
	roomNum int
	price   int
	at      time.Time
}

type tappedCommand struct {
	seq     uint64
	command string
	payload toolPayload
	ok      bool
}

// missionCallerTap wraps a Session's toolCaller so MissionWorld can reuse
// NavAdapter unmodified without double-sending "look" or losing move reply text.
type missionCallerTap struct {
	inner toolCaller

	mu       sync.Mutex
	seq      uint64
	lastCmd  tappedCommand
	lastLook tappedCommand
}

func (t *missionCallerTap) CallTool(ctx context.Context, name string, args map[string]any) (*mcp.CallToolResult, error) {
	res, err := t.inner.CallTool(ctx, name, args)
	if name == "send_command" {
		cmd, _ := args["command"].(string)
		var parsed toolPayload
		ok := false
		if err == nil && res != nil {
			if p, pErr := parseToolPayload(res); pErr == nil {
				parsed = p
				ok = true
			}
		}
		t.mu.Lock()
		t.seq++
		rec := tappedCommand{
			seq:     t.seq,
			command: cmd,
			payload: parsed,
			ok:      ok,
		}
		t.lastCmd = rec
		if cmd == "look" {
			t.lastLook = rec
		}
		t.mu.Unlock()
	}
	return res, err
}

func (t *missionCallerTap) Close() error {
	return t.inner.Close()
}

func (t *missionCallerTap) lastCmdSeq() uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lastCmd.seq
}

func (t *missionCallerTap) getLastCmd() tappedCommand {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lastCmd
}

func (t *missionCallerTap) lastLookSeq() uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lastLook.seq
}

func (t *missionCallerTap) getLastLook() tappedCommand {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lastLook
}

func installMissionTap(s *Session) *missionCallerTap {
	if s == nil {
		return nil
	}
	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.caller == nil {
		return nil
	}
	if existing, ok := s.caller.(*missionCallerTap); ok {
		return existing
	}
	tap := &missionCallerTap{inner: s.caller}
	s.caller = tap
	return tap
}

// MissionWorld adapts an opt-in Dark Pawns MCP Session to mission.World.
// It reuses NavAdapter, character-scoped Manual, identity checks, and protocol
// parsers while enforcing strict verification, quote expiry, single-purchase
// guards, lost-reply locking, and separate command/probe accounting.
type MissionWorld struct {
	s             *Session
	nav           *NavAdapter
	tap           *missionCallerTap
	initErr       error
	maxSpend      int
	quoteTTL      time.Duration
	now           func() time.Time
	manualVersion string
	manualAccess  string
	beforeBuy     func() error
	paceInterval  time.Duration
	run           string // keeps dark rooms of different worker processes apart

	mu             sync.Mutex
	nextCommand    time.Time
	manual         *Manual
	lastNavSeq     uint64
	lastRoomRawSeq uint64
	lastRoomNum    int
	hasLastRoom    bool
	hereKey        string // the current room, empty while an arrival is unconfirmed
	darkRooms      int
	lastSkin       string // skin state last seen, for rooms too dark to look into it
	quote          priceQuote
	lastReply      string
	bought         bool
	buyUncertain   bool
	counts         MissionCounts
}

var _ mission.World = (*MissionWorld)(nil)

// NewMissionWorld wraps an already connected Dark Pawns Session as a
// mission.World with default safety guards. The caller owns Connect and Close.
func NewMissionWorld(s *Session) mission.World {
	return NewMissionWorldWithOptions(s)
}

// NewMissionWorldWithOptions wraps an already connected Dark Pawns Session as a
// *MissionWorld with optional explicit guards and test hooks.
func NewMissionWorldWithOptions(s *Session, opts ...MissionOption) *MissionWorld {
	cfg := missionConfig{
		quoteTTL:      DefaultMissionQuoteTTL,
		now:           func() time.Time { return time.Now().UTC() },
		manualVersion: defaultMissionManualVersion,
		manualAccess:  defaultMissionManualAccess,
		pace:          defaultMissionPace,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	w := &MissionWorld{
		s:             s,
		maxSpend:      cfg.maxSpend,
		quoteTTL:      cfg.quoteTTL,
		now:           cfg.now,
		manualVersion: cfg.manualVersion,
		manualAccess:  cfg.manualAccess,
		beforeBuy:     cfg.beforeBuy,
		paceInterval:  cfg.pace,
		run:           strconv.FormatInt(time.Now().UnixNano(), 36),
	}
	if w.now == nil {
		w.now = func() time.Time { return time.Now().UTC() }
	}
	if cfg.maxSpendSet && cfg.maxSpend < 0 {
		w.initErr = harness.InvalidError("mission max spend must be non-negative")
		return w
	}
	if cfg.quoteTTLSet && cfg.quoteTTL <= 0 {
		w.initErr = harness.InvalidError("mission quote ttl must be positive")
		return w
	}
	if cfg.paceSet && cfg.pace < 0 {
		w.initErr = harness.InvalidError("mission pace must be non-negative")
		return w
	}
	if s == nil {
		w.initErr = harness.UnavailableError("darkpawns session is unavailable")
		return w
	}

	if cfg.expectedSet {
		if err := s.requireCharacter(cfg.expectedChar); err != nil {
			w.initErr = err
			return w
		}
	} else {
		// Automatically enforce identity when Connect() populated both charName and connectStatus.
		s.mu.Lock()
		charName := s.charName
		expectedAlready := s.identity.expected
		hasConnectStatus := s.identity.connectStatus.Present
		s.mu.Unlock()
		if expectedAlready == "" && charName != "" && hasConnectStatus {
			if err := s.requireCharacter(charName); err != nil {
				w.initErr = err
				return w
			}
		}
	}

	w.tap = installMissionTap(s)
	w.nav = NewNavAdapter(s)
	return w
}

// Counts returns a snapshot of action commands, verification probes, and cached
// manual hits performed by this MissionWorld.
func (w *MissionWorld) Counts() MissionCounts {
	if w == nil {
		return MissionCounts{}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.counts
}

// Observe verifies the character's current room, exits, visible fountain,
// status gold, carried bread count, and actual water skin contents ("empty" or
// "full"). It preserves a valid unexpired same-room shop quote across passive
// observations and invalidates it on room change, expiry, or restart. It also
// preserves the latest sanitized action reply for the next policy turn.
func (w *MissionWorld) Observe(ctx context.Context) (mission.Observation, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if w == nil || w.s == nil {
		return mission.Observation{}, harness.UnavailableError("darkpawns session is unavailable")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.initErr != nil {
		return mission.Observation{}, w.initErr
	}
	obs, _, err := w.observeLocked(ctx)
	return obs, err
}

// Act validates and executes one allowed mission action, then returns a freshly
// verified Observation carrying the sanitized action reply.
func (w *MissionWorld) Act(ctx context.Context, action string) (mission.Observation, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if w == nil || w.s == nil {
		return mission.Observation{}, harness.UnavailableError("darkpawns session is unavailable")
	}
	parsed, err := parseMissionAction(action)
	if err != nil {
		return mission.Observation{}, err
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	if w.initErr != nil {
		return mission.Observation{}, w.initErr
	}
	if err := ctx.Err(); err != nil {
		return mission.Observation{}, harness.UnavailableError("request cancelled")
	}

	switch parsed.kind {
	case actionMove:
		return w.actMoveLocked(ctx, action, parsed.direction)
	case actionList:
		return w.actListLocked(ctx)
	case actionBuyBread:
		return w.actBuyBreadLocked(ctx)
	case actionFillSkin:
		return w.actFillSkinLocked(ctx)
	case actionHelp:
		return w.actHelpLocked(ctx, parsed.helpTopic)
	case actionLook:
		return w.actLookLocked(ctx)
	case actionWait:
		return w.actWaitLocked(ctx)
	case actionRecall:
		return w.actRecallLocked(ctx)
	default:
		return mission.Observation{}, harness.InvalidError("unsupported mission action")
	}
}

func (w *MissionWorld) actMoveLocked(ctx context.Context, action, dir string) (mission.Observation, error) {
	// Any movement attempt invalidates a prior shop quote before touching the wire.
	w.quote = priceQuote{}

	if err := w.paceLocked(ctx); err != nil {
		return mission.Observation{}, err
	}
	beforeNav := w.nav.Counts()
	beforeTapSeq := w.tap.lastCmdSeq()
	from := w.hereKey
	w.hereKey = ""
	err := w.nav.Send(ctx, action)
	afterNav := w.nav.Counts()
	w.counts.Commands.Moves += afterNav.Moves - beforeNav.Moves
	w.bumpPaceLocked()
	if err != nil {
		return mission.Observation{}, err
	}

	rawMoveReply := ""
	if cmdTap := w.tap.getLastCmd(); cmdTap.seq > beforeTapSeq && cmdTap.ok {
		rawMoveReply = cmdTap.payload.Text
		w.arriveLocked(from, rawMoveReply)
	}

	obs, _, err := w.observeLocked(ctx)
	if err != nil {
		return mission.Observation{}, err
	}
	reply := sanitizeMissionReply(rawMoveReply)
	if reply == "" {
		reply = "Moved " + dir + " to " + obs.Room
	}
	w.lastReply = reply
	obs.Reply = reply
	return obs, nil
}

// arriveLocked settles where a command left the character. The game describes a
// room on arrival only, so its line for the dark means a new dark room. A room
// that can be seen gets its key from the next observation.
func (w *MissionWorld) arriveLocked(from, reply string) {
	w.hereKey = from
	if hasDarkLine(reply) {
		w.darkRooms++
		w.hereKey = "dark-" + w.run + "-" + strconv.Itoa(w.darkRooms)
	}
}

// actRecallLocked sends recall once. The room observed afterwards shows whether
// it worked: the game says nothing but the new room.
func (w *MissionWorld) actRecallLocked(ctx context.Context) (mission.Observation, error) {
	w.quote = priceQuote{}
	from := w.hereKey
	w.hereKey = ""
	payload, err := w.sendWorldCommandLocked(ctx, "recall", &w.counts.Commands.Recall)
	if err != nil {
		return mission.Observation{}, err
	}
	w.arriveLocked(from, payload.Text)
	obs, _, err := w.observeLocked(ctx)
	if err != nil {
		return mission.Observation{}, err
	}
	reply := sanitizeMissionReply(payload.Text)
	if reply == "" {
		reply = "Recalled to " + obs.Room
	}
	w.lastReply = reply
	obs.Reply = reply
	return obs, nil
}

func (w *MissionWorld) actListLocked(ctx context.Context) (mission.Observation, error) {
	hadPriorRoom := w.hasLastRoom
	priorRoom := w.lastRoomNum
	w.quote = priceQuote{}

	listPayload, err := w.sendWorldCommandLocked(ctx, "list", &w.counts.Commands.List)
	if err != nil {
		return mission.Observation{}, err
	}
	// In Dark Pawns GMCP, "list" does not emit a fresh Room.Info packet, so
	// rm.Fresh is normally false; verify known room consistency here and then
	// bind the quote only after the post-list fresh Observe ("look") confirms
	// the character remained in the same room.
	rm := listPayload.State.Room
	if !rm.Known || !rm.NumPresent {
		return mission.Observation{}, harness.UnavailableError("darkpawns room state unavailable for shop list")
	}
	if hadPriorRoom && rm.Num != priorRoom {
		return mission.Observation{}, harness.UnavailableError("darkpawns room changed during shop list")
	}
	listedRoom := rm.Num
	listedAt := w.now()

	obs, _, err := w.observeLocked(ctx)
	if err != nil {
		return mission.Observation{}, err
	}
	price, priceReason := parseBreadPrice(listPayload.Text)
	if w.lastRoomNum == listedRoom && (!hadPriorRoom || w.lastRoomNum == priorRoom) && priceReason == "" && price > 0 {
		w.quote = priceQuote{
			valid:   true,
			roomNum: w.lastRoomNum,
			price:   price,
			at:      listedAt,
		}
		obs.Price = w.activeQuoteLocked(w.lastRoomNum)
	} else {
		w.quote = priceQuote{}
		obs.Price = 0
	}
	reply := sanitizeMissionReply(listPayload.Text)
	if reply == "" {
		reply = "listed"
	}
	w.lastReply = reply
	obs.Reply = reply
	return obs, nil
}

func (w *MissionWorld) actBuyBreadLocked(ctx context.Context) (mission.Observation, error) {
	if w.bought {
		return mission.Observation{}, harness.ConflictError("bread purchase already completed")
	}
	if w.buyUncertain {
		return mission.Observation{}, harness.UnavailableError("previous purchase outcome unknown; refusing duplicate buy")
	}
	if !w.hasLastRoom {
		return mission.Observation{}, harness.DeniedError("fresh observation required before purchase")
	}
	price := w.activeQuoteLocked(w.lastRoomNum)
	if price <= 0 {
		return mission.Observation{}, harness.DeniedError("fresh same-room bread quote required before purchase")
	}
	if w.maxSpend > 0 && price > w.maxSpend {
		return mission.Observation{}, harness.DeniedError("bread price exceeds configured spend cap")
	}
	expectedRoom := w.quote.roomNum

	// Fresh pre-buy re-validation probes immediately before sending "buy bread".
	lookPayload, err := w.sendWorldCommandLocked(ctx, "look", &w.counts.Probes.Look)
	if err != nil {
		return mission.Observation{}, err
	}
	rm := lookPayload.State.Room
	if !rm.Known || !rm.Fresh || !rm.NumPresent || rm.Seq <= w.lastRoomRawSeq {
		return mission.Observation{}, harness.UnavailableError("darkpawns pre-buy room state stale or incomplete")
	}
	w.lastRoomRawSeq = rm.Seq
	if rm.Num != expectedRoom {
		w.quote = priceQuote{}
		return mission.Observation{}, harness.DeniedError("room changed before purchase")
	}

	invPayload, err := w.sendWorldCommandLocked(ctx, "inventory", &w.counts.Probes.Inventory)
	if err != nil {
		return mission.Observation{}, err
	}
	if err := checkRoomConsistent(invPayload.State.Room, expectedRoom); err != nil {
		w.quote = priceQuote{}
		return mission.Observation{}, err
	}
	inv := invPayload.State.Inventory
	if !inv.Known || !inv.Fresh || !inv.Valid {
		return mission.Observation{}, harness.UnavailableError("darkpawns pre-buy inventory unavailable")
	}
	if inv.BreadCount != 0 {
		return mission.Observation{}, harness.ConflictError("character already carries bread")
	}

	scorePayload, err := w.sendWorldCommandLocked(ctx, "score", &w.counts.Probes.Score)
	if err != nil {
		return mission.Observation{}, err
	}
	if err := checkRoomConsistent(scorePayload.State.Room, expectedRoom); err != nil {
		w.quote = priceQuote{}
		return mission.Observation{}, err
	}
	if inv2 := scorePayload.State.Inventory; inv2.Known && inv2.Fresh && inv2.Valid && inv2.BreadCount != inv.BreadCount {
		return mission.Observation{}, harness.UnavailableError("darkpawns inventory changed before purchase")
	}
	st := scorePayload.State.Status
	if !st.Known || !st.Fresh || !st.GoldPresent {
		return mission.Observation{}, harness.UnavailableError("darkpawns pre-buy gold unavailable")
	}

	// Re-check quote freshness and affordability after all pre-buy probes.
	price = w.activeQuoteLocked(expectedRoom)
	if price <= 0 {
		return mission.Observation{}, harness.DeniedError("bread quote expired before purchase")
	}
	if w.maxSpend > 0 && price > w.maxSpend {
		return mission.Observation{}, harness.DeniedError("bread price exceeds configured spend cap")
	}
	goldBefore := st.Gold
	if goldBefore < price {
		return mission.Observation{}, harness.DeniedError("insufficient gold for purchase")
	}

	// Invoke optional durable intent hooks before transmitting "buy bread".
	if w.beforeBuy != nil {
		if err := w.beforeBuy(); err != nil {
			return mission.Observation{}, harness.UnavailableError("before-buy acknowledgement failed")
		}
	}
	if sessHook := w.s.getBeforeBuy(); sessHook != nil {
		if err := sessHook(); err != nil {
			return mission.Observation{}, harness.UnavailableError("before-buy acknowledgement failed")
		}
	}
	if err := ctx.Err(); err != nil {
		return mission.Observation{}, harness.UnavailableError("request cancelled")
	}

	// Fence before send: invalidate quote and lock against duplicate sends before
	// handing "buy bread" to the wire. Any failure from here stays uncertain.
	w.quote = priceQuote{}
	w.buyUncertain = true

	buyPayload, err := w.sendWorldCommandLocked(ctx, "buy bread", &w.counts.Commands.Buy)
	if err != nil {
		return mission.Observation{}, harness.UnavailableError("darkpawns purchase outcome unknown")
	}
	if !hasExactBreadReceipt(buyPayload.Text) {
		return mission.Observation{}, harness.UnavailableError("purchase receipt could not be verified")
	}

	obs, _, err := w.observeLocked(ctx)
	if err != nil {
		return mission.Observation{}, harness.UnavailableError("darkpawns purchase outcome unknown")
	}
	if obs.Bread != 1 || obs.Gold != goldBefore-price {
		return mission.Observation{}, harness.UnavailableError("purchase receipt could not be verified")
	}

	w.buyUncertain = false
	w.bought = true
	reply := sanitizeMissionReply(buyPayload.Text)
	if reply == "" {
		reply = breadReceiptLine
	}
	w.lastReply = reply
	obs.Reply = reply
	return obs, nil
}

func (w *MissionWorld) actFillSkinLocked(ctx context.Context) (mission.Observation, error) {
	fillPayload, err := w.sendWorldCommandLocked(ctx, "fill skin fountain", &w.counts.Commands.Fill)
	if err != nil {
		return mission.Observation{}, err
	}
	obs, _, err := w.observeLocked(ctx)
	if err != nil {
		return mission.Observation{}, err
	}
	reply := sanitizeMissionReply(fillPayload.Text)
	if reply == "" {
		reply = "skin is " + obs.Skin
	}
	w.lastReply = reply
	obs.Reply = reply
	return obs, nil
}

func (w *MissionWorld) actHelpLocked(ctx context.Context, topic string) (mission.Observation, error) {
	manual, err := w.ensureManualLocked()
	if err != nil {
		return mission.Observation{}, harness.UnavailableError("help reference unavailable")
	}
	if err := w.paceLocked(ctx); err != nil {
		return mission.Observation{}, err
	}
	beforeHelp := w.s.HelpCommands()
	entry, hit, err := manual.Consult(ctx, topic, true)
	afterHelp := w.s.HelpCommands()
	if afterHelp > beforeHelp {
		w.counts.Commands.Help += afterHelp - beforeHelp
		w.bumpPaceLocked()
	} else if err == nil && hit {
		w.counts.ManualHits++
	}
	if err != nil {
		return mission.Observation{}, err
	}

	obs, _, err := w.observeLocked(ctx)
	if err != nil {
		return mission.Observation{}, err
	}
	reply := sanitizeMissionReply(entry.Text)
	if reply == "" {
		reply = "help " + topic
	}
	w.lastReply = reply
	obs.Reply = reply
	return obs, nil
}

func (w *MissionWorld) actLookLocked(ctx context.Context) (mission.Observation, error) {
	obs, lookText, err := w.observeLocked(ctx)
	if err != nil {
		return mission.Observation{}, err
	}
	w.counts.Looks++
	reply := sanitizeMissionReply(lookText)
	if reply == "" {
		reply = obs.Room
	}
	w.lastReply = reply
	obs.Reply = reply
	return obs, nil
}

func (w *MissionWorld) actWaitLocked(ctx context.Context) (mission.Observation, error) {
	obs, _, err := w.observeLocked(ctx)
	if err != nil {
		return mission.Observation{}, err
	}
	w.counts.Waits++
	w.lastReply = "waited"
	obs.Reply = "waited"
	return obs, nil
}

func (w *MissionWorld) observeLocked(ctx context.Context) (mission.Observation, string, error) {
	obs, look, err := w.observeOnceLocked(ctx)
	if errors.Is(err, errDarkInterrupted) {
		return w.observeOnceLocked(ctx)
	}
	return obs, look, err
}

// errDarkInterrupted means the room changed or other text got in the way while
// the exits of a dark room were read, for example when somebody passed with a
// light. Looking again is safe.
var errDarkInterrupted = harness.UnavailableError("darkpawns exits unavailable in the dark")

func (w *MissionWorld) observeOnceLocked(ctx context.Context) (mission.Observation, string, error) {
	if err := ctx.Err(); err != nil {
		return mission.Observation{}, "", harness.UnavailableError("request cancelled")
	}
	if w.tap == nil || w.nav == nil {
		return mission.Observation{}, "", harness.UnavailableError("darkpawns session is unavailable")
	}
	if err := w.paceLocked(ctx); err != nil {
		return mission.Observation{}, "", err
	}

	beforeNav := w.nav.Counts()
	beforeLookTapSeq := w.tap.lastLookSeq()
	navObs, err := w.nav.Observe(ctx)
	afterNav := w.nav.Counts()
	w.counts.Probes.Look += afterNav.Look - beforeNav.Look
	w.counts.Probes.Exits += afterNav.Exits - beforeNav.Exits
	w.bumpPaceLocked()
	if err != nil {
		return mission.Observation{}, "", err
	}
	if look := w.tap.getLastLook(); look.seq > beforeLookTapSeq && look.ok && !look.payload.State.Room.Known && hasDarkLine(look.payload.Text) {
		return w.observeDarkLocked(ctx, look.payload.Text)
	}
	if navObs.Seq == 0 || navObs.Seq <= w.lastNavSeq || navObs.RoomID == "" || navObs.RoomName == "" {
		return mission.Observation{}, "", harness.UnavailableError("darkpawns room observation stale or incomplete")
	}
	// Advance lastNavSeq immediately so a failed later probe cannot make this
	// cached navObs look fresh on a subsequent stale Observe.
	w.lastNavSeq = navObs.Seq

	roomNum, err := strconv.Atoi(navObs.RoomID)
	if err != nil || roomNum < 0 {
		return mission.Observation{}, "", harness.UnavailableError("darkpawns room key invalid")
	}
	rawRoomSeq := navObs.Seq & ((1 << navSeqBits) - 1)
	if rawRoomSeq <= w.lastRoomRawSeq {
		return mission.Observation{}, "", harness.UnavailableError("darkpawns room observation stale or incomplete")
	}
	lookTap := w.tap.getLastLook()
	if lookTap.seq <= beforeLookTapSeq || !lookTap.ok ||
		!lookTap.payload.State.Room.Known || !lookTap.payload.State.Room.Fresh ||
		!lookTap.payload.State.Room.NumPresent || lookTap.payload.State.Room.Num != roomNum ||
		lookTap.payload.State.Room.Seq != rawRoomSeq {
		return mission.Observation{}, "", harness.UnavailableError("darkpawns room look evidence mismatch")
	}
	w.lastRoomRawSeq = rawRoomSeq
	fountain := hasVisibleFountain(lookTap.payload.Text, navObs.RoomName)

	carried, err := w.probeCarriedLocked(ctx, roomNum)
	if err != nil {
		return mission.Observation{}, "", err
	}

	w.lastRoomNum = roomNum
	w.hasLastRoom = true
	w.hereKey = navObs.RoomID
	price := w.activeQuoteLocked(roomNum)

	exits := make([]mission.Exit, 0, len(navObs.Exits))
	for _, x := range navObs.Exits {
		exits = append(exits, mission.Exit{
			Direction: x.Direction,
			Name:      x.Name,
		})
	}

	obs := mission.Observation{
		RoomKey:   navObs.RoomID,
		Room:      navObs.RoomName,
		Exits:     exits,
		Gold:      carried.gold,
		Bread:     carried.bread,
		Skin:      carried.skin,
		Price:     price,
		Fountain:  fountain,
		Recall:    menu.CanRecall(carried.level),
		Condition: missionCondition(carried.state),
		Here:      w.othersHere(carried.state, roomNum),
		Reply:     w.lastReply,
	}
	return obs, lookTap.payload.Text, nil
}

// carriedState is what the inventory, score and skin probes verified. state is
// the game state of the last of them.
type carriedState struct {
	gold, bread, level int
	skin               string
	state              gameState
}

// probeCarriedLocked checks what the character carries. roomNum is the room the
// probes must stay in, or noRoom in the dark.
func (w *MissionWorld) probeCarriedLocked(ctx context.Context, roomNum int) (carriedState, error) {
	// Probe inventory for fresh verified bread count (zero is valid known zero).
	invPayload, err := w.sendWorldCommandLocked(ctx, "inventory", &w.counts.Probes.Inventory)
	if err != nil {
		return carriedState{}, err
	}
	if err := checkRoomConsistent(invPayload.State.Room, roomNum); err != nil {
		return carriedState{}, err
	}
	inv := invPayload.State.Inventory
	if !inv.Known || !inv.Fresh || !inv.Valid {
		return carriedState{}, harness.UnavailableError("darkpawns inventory observation unavailable")
	}
	bread := inv.BreadCount

	// Probe score for fresh verified gold (zero is valid known zero).
	scorePayload, err := w.sendWorldCommandLocked(ctx, "score", &w.counts.Probes.Score)
	if err != nil {
		return carriedState{}, err
	}
	if err := checkRoomConsistent(scorePayload.State.Room, roomNum); err != nil {
		return carriedState{}, err
	}
	if inv2 := scorePayload.State.Inventory; inv2.Known && inv2.Fresh && inv2.Valid && inv2.BreadCount != bread {
		return carriedState{}, harness.UnavailableError("darkpawns inventory changed during observation")
	}
	st := scorePayload.State.Status
	if !st.Known || !st.Fresh || !st.GoldPresent {
		return carriedState{}, harness.UnavailableError("darkpawns gold observation unavailable")
	}
	gold := st.Gold

	if roomNum == noRoom {
		// The game does not let anyone look into a skin they cannot see. Only
		// filling it changes it here, so the last look still holds.
		if w.lastSkin == "" {
			return carriedState{}, harness.UnavailableError("water skin was not seen before the dark")
		}
		return carriedState{gold: gold, bread: bread, level: st.Level, skin: w.lastSkin, state: scorePayload.State}, nil
	}

	// Probe actual skin state via "look in skin" with strict ambient handling.
	skinPayload, err := w.sendWorldCommandLocked(ctx, "look in skin", &w.counts.Probes.Skin)
	if err != nil {
		return carriedState{}, err
	}
	if err := checkRoomConsistent(skinPayload.State.Room, roomNum); err != nil {
		return carriedState{}, err
	}
	if inv3 := skinPayload.State.Inventory; inv3.Known && inv3.Fresh && inv3.Valid && inv3.BreadCount != bread {
		return carriedState{}, harness.UnavailableError("darkpawns inventory changed during observation")
	}
	if st3 := skinPayload.State.Status; st3.Known && st3.Fresh && st3.GoldPresent && st3.Gold != gold {
		return carriedState{}, harness.UnavailableError("darkpawns gold changed during observation")
	}
	skin, err := parseSkinState(skinPayload.Text)
	if err != nil {
		return carriedState{}, err
	}
	w.lastSkin = skin
	return carriedState{gold: gold, bread: bread, level: st.Level, skin: skin, state: skinPayload.State}, nil
}

// noRoom matches no room number, so a room that turns up between two probes
// made in the dark fails the observation.
const noRoom = -1

// observeDarkLocked observes a room the game says is too dark to see. A player
// there can still list the exits and count coins, and remembers the skin. The room gets
// a key of its own when it was walked into, and keeps its key when the light
// went out. Without either there is nothing to tell moving from staying by.
func (w *MissionWorld) observeDarkLocked(ctx context.Context, lookText string) (mission.Observation, string, error) {
	w.quote = priceQuote{}
	if w.hereKey == "" {
		return mission.Observation{}, "", harness.UnavailableError("darkpawns room is dark and was not walked into")
	}
	exitsPayload, err := w.sendWorldCommandLocked(ctx, "exits", &w.counts.Probes.Exits)
	if err != nil {
		return mission.Observation{}, "", err
	}
	dirs, ok := parseExitsFromText(exitsPayload.Text)
	if !ok || exitsPayload.State.Room.Known {
		return mission.Observation{}, "", errDarkInterrupted
	}
	names := parseExitNames(exitsPayload.Text)
	exits := make([]mission.Exit, 0, len(dirs))
	for _, d := range dirs {
		exits = append(exits, mission.Exit{Direction: d, Name: names[d]})
	}
	carried, err := w.probeCarriedLocked(ctx, noRoom)
	if err != nil {
		return mission.Observation{}, "", err
	}
	return mission.Observation{
		RoomKey:   w.hereKey,
		Room:      mission.DarkRoom,
		Exits:     exits,
		Gold:      carried.gold,
		Bread:     carried.bread,
		Skin:      carried.skin,
		Recall:    menu.CanRecall(carried.level),
		Condition: missionCondition(carried.state),
		Reply:     w.lastReply,
	}, lookText, nil
}

// hasDarkLine reports the game's own line for a room too dark to see.
func hasDarkLine(text string) bool {
	for _, line := range splitCleanLines(text) {
		if strings.HasPrefix(strings.TrimSpace(line), "It is too dark here to see") {
			return true
		}
	}
	return false
}

func missionCondition(s gameState) *mission.Condition {
	if s.Physical == nil {
		return nil
	}
	v := s.Physical
	return &mission.Condition{
		Health: v.HP, MaxHealth: v.MaxHP, Movement: v.MV, MaxMovement: v.MaxMV,
		Posture: v.Position, Fighting: s.Fighting || v.Position == "fighting",
	}
}

// othersHere names who else is in the room, or nil when the game's list is
// missing or belongs to another room.
func (w *MissionWorld) othersHere(s gameState, roomNum int) []string {
	if !s.Others.Known || s.Others.Num != roomNum {
		return nil
	}
	w.s.mu.Lock()
	self := w.s.charName
	w.s.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(s.Others.Names), func(n string) bool { return strings.EqualFold(n, self) })
}

func (w *MissionWorld) sendWorldCommandLocked(ctx context.Context, cmd string, counter *int) (toolPayload, error) {
	if err := w.paceLocked(ctx); err != nil {
		return toolPayload{}, err
	}
	beforeSeq := w.tap.lastCmdSeq()
	payload, reason, err := w.s.sendCommand(ctx, cmd)
	if w.tap.lastCmdSeq() > beforeSeq && counter != nil {
		*counter++
	}
	w.bumpPaceLocked()
	if reason != "" || err != nil {
		if err != nil {
			return toolPayload{}, err
		}
		return toolPayload{}, harness.UnavailableError("darkpawns command failed")
	}
	return payload, nil
}

func (w *MissionWorld) activeQuoteLocked(roomNum int) int {
	if !w.quote.valid || w.quote.price <= 0 {
		w.quote = priceQuote{}
		return 0
	}
	if w.quote.roomNum != roomNum {
		w.quote = priceQuote{}
		return 0
	}
	now := w.now()
	if now.Before(w.quote.at) || now.Sub(w.quote.at) > w.quoteTTL {
		w.quote = priceQuote{}
		return 0
	}
	return w.quote.price
}

func (w *MissionWorld) ensureManualLocked() (*Manual, error) {
	if w.manual != nil {
		return w.manual, nil
	}
	m, err := w.s.Manual(w.manualVersion, w.manualAccess, missionHelpAllowed)
	if err != nil {
		return nil, err
	}
	w.manual = m
	return m, nil
}

func missionHelpAllowed(topic string) bool {
	if !HelpTopicAllowed(topic) {
		return false
	}
	canonical, _, err := normalizeHelpTopic(topic)
	if err != nil {
		return false
	}
	return canonical == "fill" || canonical == "buy"
}

func checkRoomConsistent(rm roomSlot, expectedRoom int) error {
	if rm.Known && rm.Fresh && rm.NumPresent && rm.Num != expectedRoom {
		return harness.UnavailableError("darkpawns room changed during observation")
	}
	return nil
}

func (w *MissionWorld) paceLocked(ctx context.Context) error {
	if w.paceInterval <= 0 {
		return ctx.Err()
	}
	if delay := time.Until(w.nextCommand); delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
	}
	return ctx.Err()
}

func (w *MissionWorld) bumpPaceLocked() {
	if w.paceInterval > 0 {
		w.nextCommand = time.Now().Add(w.paceInterval)
	}
}
