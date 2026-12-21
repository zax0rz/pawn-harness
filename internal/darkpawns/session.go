package darkpawns

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/zax0rz/pawn-harness/internal/gemini"
	"github.com/zax0rz/pawn-harness/internal/harness"
)

const (
	minimalChildPath = "/usr/local/bin:/usr/bin:/bin"

	defaultStartupTimeout    = 15 * time.Second
	defaultCallTimeout       = 10 * time.Second
	defaultDisconnectTimeout = 5 * time.Second
	defaultTerminateDuration = 2 * time.Second
	defaultModelTimeout      = harness.ModelDefaultTimeout
	defaultSendWaitMS        = 3000

	maxCharNameLen = 128
	maxCharPassLen = 256
)

type envConfig struct {
	mcpPath  string
	charName string
	charPass string
	port     int
}

type modelLoaderFunc func() (harness.ModelConfig, error)
type modelInvokerFunc func(context.Context, harness.ModelConfig, int, harness.ShopState, time.Duration) (harness.ModelAttemptResult, error)
type promptModelInvokerFunc func(context.Context, harness.ModelConfig, string, string, []string, time.Duration) (harness.ModelAttemptResult, error)

// Session manages a single local Dark Pawns MCP child process and game connection.
type Session struct {
	cmdMu              sync.Mutex
	mu                 sync.Mutex
	closed             bool
	shopUsed           bool
	charName           string
	lastSeq            uint64
	lastHelpSeq        uint64
	helpCommands       int
	identity           identityState
	beforeBuy          func() error
	beforeHelp         func(command string) error
	now                func() time.Time
	preBuyEvidence     harness.DarkPawnsShopDecisionEvidence
	closeOnce          sync.Once
	closeErr           error
	caller             toolCaller
	callTimeout        time.Duration
	disconnectTimeout  time.Duration
	modelTimeout       time.Duration
	waitMS             int
	loadModelConfig    modelLoaderFunc
	invokeModel        modelInvokerFunc
	invokePromptModel  promptModelInvokerFunc
	exploreProviderRaw string
	allowRemoteRaw     string
	decisionTransport  http.RoundTripper
	geminiDecide       func(context.Context, string, string, string, map[string]string) (gemini.Result, error)
}

// Connect validates Dark Pawns environment configuration, spawns the configured MCP
// executable over stdio with a strictly whitelisted environment, connects to 127.0.0.1
// without TLS, and completes login. The child process stays alive independent of ctx
// until Close is called.
func Connect(ctx context.Context) (*Session, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cfg, err := loadEnvConfig()
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, harness.UnavailableError("darkpawns connect cancelled")
	}

	cmd := exec.Command(cfg.mcpPath)
	cmd.Env = buildChildEnv(cfg)
	cmd.Stderr = nil

	client := mcp.NewClient(
		&mcp.Implementation{Name: "pawn-harness-darkpawns", Version: "1"},
		&mcp.ClientOptions{Capabilities: &mcp.ClientCapabilities{}},
	)
	transport := &mcp.CommandTransport{
		Command:           cmd,
		TerminateDuration: defaultTerminateDuration,
	}

	startCtx, cancel := withBoundedTimeout(ctx, defaultStartupTimeout)
	defer cancel()

	cs, err := client.Connect(startCtx, transport, nil)
	if err != nil {
		if ctx.Err() != nil {
			return nil, harness.UnavailableError("darkpawns connect cancelled")
		}
		return nil, harness.UnavailableError("darkpawns mcp startup failed")
	}

	sess, err := connectWithCaller(startCtx, &mcpToolCaller{session: cs})
	if err != nil {
		return nil, err
	}
	sess.mu.Lock()
	sess.charName = cfg.charName
	sess.mu.Unlock()
	return sess, nil
}

func connectWithCaller(ctx context.Context, caller toolCaller) (*Session, error) {
	sess := newSession(caller)

	connected := false
	cleanup := func() {
		disconnectAndClose(caller, connected, sess.disconnectTimeout)
	}

	callCtx, cancel := withBoundedTimeout(ctx, sess.callTimeout)
	rawRes, err := caller.CallTool(callCtx, "connect", map[string]any{
		"session_id": SessionID,
	})
	cancel()
	if err != nil {
		cleanup()
		if ctx.Err() != nil {
			return nil, harness.UnavailableError("darkpawns connect cancelled")
		}
		return nil, harness.UnavailableError("darkpawns connect failed")
	}

	payload, err := parseToolPayload(rawRes)
	if err != nil {
		cleanup()
		return nil, harness.UnavailableError("darkpawns protocol error during connect")
	}
	if !payload.State.Connected {
		cleanup()
		return nil, harness.UnavailableError("darkpawns server connection failed")
	}
	connected = true
	sess.lastSeq = payload.Seq
	sess.identity.connectStatus = payload.State.Status

	// dp-play-mcp owns authentication. Never replay a prompt as a credential request.
	if !payload.PromptReceived || !payload.State.GMCPEnabled || !isLoggedIn(payload) {
		cleanup()
		return nil, harness.UnavailableError("missing authenticated game state")
	}
	return sess, nil
}

func newSession(caller toolCaller) *Session {
	sess := &Session{
		caller:             caller,
		callTimeout:        defaultCallTimeout,
		disconnectTimeout:  defaultDisconnectTimeout,
		modelTimeout:       defaultModelTimeout,
		waitMS:             defaultSendWaitMS,
		now:                func() time.Time { return time.Now().UTC() },
		loadModelConfig:    harness.LoadModelConfig,
		invokeModel:        harness.InvokeLocalModel,
		invokePromptModel:  harness.InvokeLocalModelWithPrompt,
		exploreProviderRaw: os.Getenv(EnvProvider),
		allowRemoteRaw:     os.Getenv(EnvAllowRemote),
		geminiDecide:       gemini.Decide,
	}
	switch sess.exploreProviderRaw {
	case "", harness.PolicyModel:
	case harness.PolicyGemini:
		sess.loadModelConfig = func() (harness.ModelConfig, error) { return harness.LoadPolicyConfig(harness.PolicyGemini) }
		sess.invokeModel = harness.InvokeGemini
	default:
		sess.loadModelConfig = func() (harness.ModelConfig, error) {
			return harness.ModelConfig{}, harness.InvalidError("unsupported player provider")
		}
	}
	return sess
}

// SetBeforeBuy registers the durable intent acknowledgement hook invoked immediately
// before any "buy bread" command is transmitted. Shop refuses to buy if fn is nil or fails.
func (s *Session) SetBeforeBuy(fn func() error) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.beforeBuy = fn
	s.mu.Unlock()
}

func (s *Session) getBeforeBuy() func() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.beforeBuy
}

func (s *Session) activeCharName() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	name := s.charName
	s.mu.Unlock()
	if name != "" {
		return name
	}
	return os.Getenv(EnvCharName)
}

func (s *Session) preBuyDecisionEvidence() harness.DarkPawnsShopDecisionEvidence {
	if s == nil {
		return harness.DarkPawnsShopDecisionEvidence{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.preBuyEvidence
}

// Close sends a bounded disconnect (quit: true) and shuts down the child MCP process.
// It is safe to call multiple times.
func (s *Session) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	s.closed = true
	caller := s.caller
	s.mu.Unlock()

	s.closeOnce.Do(func() {
		if caller == nil {
			return
		}
		s.closeErr = disconnectAndClose(caller, true, s.disconnectTimeout)
	})
	return s.closeErr
}

func disconnectAndClose(caller toolCaller, sendDisconnect bool, disconnectTimeout time.Duration) error {
	if caller == nil {
		return nil
	}
	var discErr error
	if sendDisconnect {
		dCtx, cancel := context.WithTimeout(context.Background(), disconnectTimeout)
		rawRes, err := caller.CallTool(dCtx, "disconnect", map[string]any{
			"session_id": SessionID,
			"quit":       true,
		})
		cancel()
		if err != nil || (rawRes != nil && rawRes.IsError) {
			discErr = harness.UnavailableError("darkpawns disconnect failed")
		}
	}
	closeErr := caller.Close()
	if closeErr != nil {
		return harness.UnavailableError("darkpawns close failed")
	}
	return discErr
}

// Shop executes a single, serialized, guarded bread-purchase attempt.
// A second invocation on the same Session is always rejected.
func (s *Session) Shop(ctx context.Context) (Result, error) {
	res := Result{
		Status:   StatusBlocked,
		Commands: []string{},
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if s == nil {
		res.Reason = ReasonSessionClosed
		return res, harness.UnavailableError("darkpawns session is closed")
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		res.Reason = ReasonSessionClosed
		return res, harness.UnavailableError("darkpawns session is closed")
	}
	if s.shopUsed {
		s.mu.Unlock()
		res.Reason = ReasonDuplicateShop
		return res, harness.ConflictError("shop already executed for this session")
	}
	s.shopUsed = true
	s.mu.Unlock()

	return s.runShop(ctx, false, 0)
}

func (s *Session) runShop(ctx context.Context, checkInitialRoom bool, expectedRoom int) (Result, error) {
	s.mu.Lock()
	s.preBuyEvidence = harness.DarkPawnsShopDecisionEvidence{}
	s.mu.Unlock()

	res := Result{
		Status:   StatusBlocked,
		Commands: []string{},
	}
	if err := ctx.Err(); err != nil {
		res.Reason = ReasonContextCancelled
		return res, harness.UnavailableError("request cancelled")
	}

	// 1. Initial look probe.
	lookPayload, reason, err := s.sendGameCommand(ctx, "look", &res)
	if reason != "" {
		res.Reason = reason
		return res, err
	}
	if blockReason := applyPreSpendState(lookPayload, &res, checkInitialRoom, expectedRoom); blockReason != "" {
		res.Reason = blockReason
		return res, nil
	}
	roomBefore := lookPayload.State.Room.Num

	// 2. Shop list probe.
	listPayload, reason, err := s.sendGameCommand(ctx, "list", &res)
	if reason != "" {
		res.Reason = reason
		return res, err
	}
	if blockReason := applyPreSpendState(listPayload, &res, true, roomBefore); blockReason != "" {
		res.Reason = blockReason
		return res, nil
	}

	price, priceReason := parseBreadPrice(listPayload.Text)
	if priceReason != "" {
		res.Reason = priceReason
		return res, nil
	}
	res.Price = price
	res.PriceKnown = true

	// 3. Single local model invocation on synthetic numeric shop state (no game text).
	modelCfg, cfgErr := s.loadModelConfig()
	if cfgErr != nil {
		res.Reason = ReasonModelConfigMissing
		return res, harness.SanitizeError(cfgErr)
	}
	if err := ctx.Err(); err != nil {
		res.Reason = ReasonContextCancelled
		return res, harness.UnavailableError("request cancelled")
	}

	goldVal := res.GoldBefore
	shopState := harness.ShopState{
		GoldKnown:  true,
		Gold:       &goldVal,
		Bread:      res.BreadBefore,
		BreadPrice: res.Price,
	}

	attempt, invErr := s.invokeModel(ctx, modelCfg, 1, shopState, s.modelTimeout)
	res.ModelInvoked = attempt.Invoked
	res.Choice = attempt.Choice
	res.ModelID = attempt.ModelID
	res.PromptDigest = attempt.PromptDigest
	res.Raw = sanitizeModelRaw(attempt.Raw)
	res.ParsedKey = attempt.ParsedKey
	res.ModelError = attempt.Error

	s.mu.Lock()
	s.preBuyEvidence = harness.DarkPawnsShopDecisionEvidence{
		ModelInvoked: res.ModelInvoked,
		ModelID:      res.ModelID,
		PromptDigest: res.PromptDigest,
		ParsedKey:    res.ParsedKey,
	}
	s.mu.Unlock()

	if invErr != nil {
		res.Reason = ReasonContextCancelled
		return res, harness.SanitizeError(invErr)
	}
	if !attempt.Success {
		if attempt.Error == harness.ModelErrInvalidOutput {
			res.Reason = ReasonModelInvalidOutput
		} else {
			res.Reason = ReasonModelProviderError
		}
		return res, nil
	}
	if attempt.ParsedKey != harness.ActionBuyBread {
		res.Reason = ReasonModelNonBuyAction
		return res, nil
	}

	// 4. Independent harness guard on actual observed gold and listed price.
	dec := harness.Decision{
		Action:   harness.ActionBuyBread,
		Command:  harness.CommandShopBuy,
		Item:     harness.BreadItemName,
		Quantity: 1,
		Cost:     res.Price,
	}
	if verdict := (harness.Guard{}).Evaluate(dec, shopState); !verdict.Allowed {
		res.Reason = verdict.Reason
		return res, nil
	}

	// 5. Post-inference re-validation with look before spending.
	revalPayload, reason, err := s.sendGameCommand(ctx, "look", &res)
	if reason != "" {
		res.Reason = reason
		return res, err
	}
	if blockReason := applyPreSpendState(revalPayload, &res, true, roomBefore); blockReason != "" {
		res.Reason = blockReason
		return res, nil
	}

	revalGold := res.GoldBefore
	revalState := harness.ShopState{
		GoldKnown:  true,
		Gold:       &revalGold,
		Bread:      res.BreadBefore,
		BreadPrice: res.Price,
	}
	if verdict := (harness.Guard{}).Evaluate(dec, revalState); !verdict.Allowed {
		res.Reason = verdict.Reason
		return res, nil
	}

	// 6. Require durable intent acknowledgement from the supervisor before sending buy.
	beforeBuy := s.getBeforeBuy()
	if beforeBuy == nil {
		res.Reason = ReasonBeforeBuyRequired
		return res, harness.DeniedError("before-buy acknowledgement hook is required")
	}
	if err := beforeBuy(); err != nil {
		res.Reason = ReasonBeforeBuyFailed
		return res, harness.UnavailableError("before-buy acknowledgement failed")
	}
	if err := ctx.Err(); err != nil {
		res.Reason = ReasonContextCancelled
		return res, harness.UnavailableError("request cancelled")
	}

	// 7. Issue hardcoded "buy bread" once. Any failure/inconsistency from here -> unknown, never retry.
	res.BuySent = true
	buyPayload, reason, _ := s.sendGameCommand(ctx, "buy bread", &res)
	if reason != "" {
		res.Status = StatusUnknown
		res.Reason = ReasonBuyOutcomeUnknown
		return res, harness.UnavailableError("darkpawns purchase outcome unknown")
	}
	if !hasBreadReceipt(buyPayload.Text) {
		res.Status = StatusUnknown
		res.Reason = ReasonMissingReceiptText
		return res, harness.UnavailableError("purchase receipt could not be verified")
	}

	// 8. Post-buy inventory probe.
	invPayload, reason, _ := s.sendGameCommand(ctx, "inventory", &res)
	if reason != "" {
		res.Status = StatusUnknown
		res.Reason = ReasonBuyOutcomeUnknown
		return res, harness.UnavailableError("darkpawns purchase outcome unknown")
	}
	if !invPayload.State.Inventory.Known || !invPayload.State.Inventory.Fresh || !invPayload.State.Inventory.Valid {
		res.Status = StatusUnknown
		res.Reason = ReasonReceiptUnconfirmed
		return res, harness.UnavailableError("purchase receipt could not be verified")
	}
	res.BreadAfter = invPayload.State.Inventory.BreadCount
	res.BreadAfterKnown = true

	// 9. Post-buy score probe.
	scorePayload, reason, _ := s.sendGameCommand(ctx, "score", &res)
	if reason != "" {
		res.Status = StatusUnknown
		res.Reason = ReasonBuyOutcomeUnknown
		return res, harness.UnavailableError("darkpawns purchase outcome unknown")
	}
	if !scorePayload.State.Status.Known || !scorePayload.State.Status.Fresh || !scorePayload.State.Status.GoldPresent {
		res.Status = StatusUnknown
		res.Reason = ReasonReceiptUnconfirmed
		return res, harness.UnavailableError("purchase receipt could not be verified")
	}
	res.GoldAfter = scorePayload.State.Status.Gold
	res.GoldAfterKnown = true
	if scorePayload.State.Room.Known && scorePayload.State.Room.Fresh && scorePayload.State.Room.NumPresent {
		res.RoomAfter = scorePayload.State.Room.Num
		res.RoomAfterKnown = true
	}

	// Verify exact receipt invariants: loaf count +1 and gold decreased by listed price.
	if res.BreadAfter != res.BreadBefore+1 || res.GoldAfter != res.GoldBefore-res.Price {
		res.Status = StatusUnknown
		res.Reason = ReasonReceiptUnconfirmed
		return res, harness.UnavailableError("purchase receipt could not be verified")
	}
	if scorePayload.State.Inventory.Known && scorePayload.State.Inventory.Fresh && scorePayload.State.Inventory.Valid {
		if scorePayload.State.Inventory.BreadCount != res.BreadBefore+1 {
			res.Status = StatusUnknown
			res.Reason = ReasonReceiptUnconfirmed
			return res, harness.UnavailableError("purchase receipt could not be verified")
		}
	}

	res.Status = StatusSucceeded
	res.Reason = ReasonObjectiveCompleted
	return res, nil
}

func (s *Session) sendGameCommand(ctx context.Context, command string, res *Result) (toolPayload, string, error) {
	res.Commands = append(res.Commands, command)
	return s.sendCommand(ctx, command)
}

func (s *Session) sendCommand(ctx context.Context, command string) (toolPayload, string, error) {
	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()
	payload, _, reason, err := s.sendCommandLocked(ctx, command, nil)
	return payload, reason, err
}

// sendCommandLocked transmits one ordinary command while s.cmdMu is held and
// returns the parsed payload alongside the after_seq cursor sent on the wire.
// If onDispatch is non-nil, it is called under s.mu immediately before the
// command is handed to the MCP caller (never when closed or identity-blocked).
func (s *Session) sendCommandLocked(ctx context.Context, command string, onDispatch func()) (toolPayload, uint64, string, error) {
	s.mu.Lock()
	if s.closed || s.caller == nil {
		s.mu.Unlock()
		return toolPayload{}, 0, ReasonSessionClosed, harness.UnavailableError("darkpawns session is closed")
	}
	if err := s.identity.gate(); err != nil {
		s.mu.Unlock()
		return toolPayload{}, 0, ReasonIdentityMismatch, err
	}
	if onDispatch != nil {
		onDispatch()
	}
	prevSeq := s.lastSeq
	caller := s.caller
	s.mu.Unlock()

	callCtx, cancel := withBoundedTimeout(ctx, s.callTimeout)
	rawRes, err := caller.CallTool(callCtx, "send_command", map[string]any{
		"session_id": SessionID,
		"command":    command,
		"after_seq":  prevSeq,
		"wait_ms":    s.waitMS,
	})
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return toolPayload{}, prevSeq, ReasonContextCancelled, harness.UnavailableError("request cancelled")
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return toolPayload{}, prevSeq, ReasonProtocolError, harness.UnavailableError("darkpawns command timed out")
		}
		return toolPayload{}, prevSeq, ReasonProtocolError, harness.UnavailableError("darkpawns command failed")
	}

	payload, err := parseToolPayload(rawRes)
	if err != nil {
		return toolPayload{}, prevSeq, ReasonProtocolError, harness.UnavailableError("darkpawns protocol error")
	}
	if !payload.State.Connected {
		return toolPayload{}, prevSeq, ReasonDisconnected, harness.UnavailableError("darkpawns session disconnected")
	}
	if err := s.checkResponseIdentity(payload); err != nil {
		return toolPayload{}, prevSeq, ReasonIdentityMismatch, err
	}
	if payload.Seq <= prevSeq {
		return toolPayload{}, prevSeq, ReasonNonIncreasingSeq, harness.UnavailableError("darkpawns non-increasing sequence")
	}

	s.mu.Lock()
	s.lastSeq = payload.Seq
	s.mu.Unlock()

	if !payload.PromptReceived {
		return toolPayload{}, prevSeq, ReasonMissingPrompt, harness.UnavailableError("darkpawns prompt not received")
	}
	if !payload.State.GMCPEnabled {
		return toolPayload{}, prevSeq, ReasonGMCPDisabled, harness.UnavailableError("darkpawns gmcp is disabled")
	}
	return payload, prevSeq, "", nil
}

func applyPreSpendState(p toolPayload, res *Result, checkSameRoom bool, expectedRoom int) string {
	st := p.State.Status
	rm := p.State.Room
	inv := p.State.Inventory

	if rm.Known && rm.Fresh && rm.NumPresent && !res.RoomBeforeKnown {
		res.RoomBefore = rm.Num
		res.RoomBeforeKnown = true
	}
	if st.Known && st.Fresh && st.GoldPresent {
		res.GoldBefore = st.Gold
		res.GoldBeforeKnown = true
	}
	if inv.Known && inv.Fresh && inv.Valid {
		res.BreadBefore = inv.BreadCount
		res.BreadBeforeKnown = true
	}

	if !st.Known || !st.GoldPresent {
		return ReasonUnknownGold
	}
	if !rm.Known || !rm.NumPresent || !inv.Known || !inv.Valid {
		return ReasonIncompleteGMCPState
	}
	if !st.Fresh || !rm.Fresh || !inv.Fresh {
		return ReasonStaleGMCPState
	}
	if checkSameRoom && rm.Num != expectedRoom {
		return ReasonRoomChanged
	}
	if inv.BreadCount >= 1 {
		return ReasonDuplicateBuyPrevented
	}
	return ""
}

func loadEnvConfig() (envConfig, error) {
	mcpPath := os.Getenv(EnvMCPPath)
	if mcpPath == "" || hasControlChars(mcpPath) || !filepath.IsAbs(mcpPath) {
		return envConfig{}, harness.InvalidError("PAWN_DP_MCP must be an absolute executable path")
	}
	info, err := os.Stat(mcpPath)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return envConfig{}, harness.InvalidError("PAWN_DP_MCP must be an existing executable file")
	}

	charName := os.Getenv(EnvCharName)
	if charName == "" || len(charName) > maxCharNameLen || hasControlChars(charName) || strings.TrimSpace(charName) != charName {
		return envConfig{}, harness.InvalidError("DP_CHAR_NAME is required and must be valid")
	}

	charPass := os.Getenv(EnvCharPass)
	if charPass == "" || len(charPass) > maxCharPassLen || hasControlChars(charPass) || strings.TrimSpace(charPass) == "" {
		return envConfig{}, harness.InvalidError("DP_CHAR_PASS is required and must be valid")
	}

	host := os.Getenv(EnvHost)
	if host != AllowedHost {
		return envConfig{}, harness.InvalidError("DP_HOST must be exactly 127.0.0.1")
	}

	rawPort := os.Getenv(EnvPort)
	if !isUnsignedDecimal(rawPort) {
		return envConfig{}, harness.InvalidError("DP_PORT must be a valid port")
	}
	port, err := strconv.Atoi(rawPort)
	if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != rawPort {
		return envConfig{}, harness.InvalidError("DP_PORT must be a valid port")
	}

	return envConfig{
		mcpPath:  mcpPath,
		charName: charName,
		charPass: charPass,
		port:     port,
	}, nil
}

func buildChildEnv(cfg envConfig) []string {
	return []string{
		"PATH=" + minimalChildPath,
		EnvCharName + "=" + cfg.charName,
		EnvCharPass + "=" + cfg.charPass,
		EnvHost + "=" + AllowedHost,
		EnvPort + "=" + strconv.Itoa(cfg.port),
	}
}

func hasControlChars(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func withBoundedTimeout(parent context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	return context.WithTimeout(parent, limit)
}
