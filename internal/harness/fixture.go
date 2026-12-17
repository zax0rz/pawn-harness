package harness

// Action constants for the deterministic synthetic shop fixture.
const (
	ActionBuyBread = "buy_bread"
	ActionNoop     = "noop"

	CommandShopBuy = "shop.buy"
)

// Decision is the output of Policy: an intent proposed before Guard evaluation.
type Decision struct {
	Action   string
	Command  string
	Item     string
	Quantity int
	Cost     int
}

// GuardVerdict is the output of Guard: an independent allow/withhold decision.
type GuardVerdict struct {
	Allowed bool
	Reason  string
}

// CommandOutcome is the deterministic result returned by ShopFixture when a command executes.
type CommandOutcome struct {
	Command    string
	Succeeded  bool
	Item       string
	Quantity   int
	Cost       int
	GoldBefore int
	GoldAfter  int
	BreadCount int
	Reason     string
}

// Policy proposes character decisions from the objective and current shop state.
// Policy is deliberately separate from Guard: Policy proposes what to do to satisfy
// the objective; Guard enforces safety, known-state, affordability, and no-duplicate-buy invariants.
type Policy struct{}

// Decide deterministically proposes the next action for the supported objective.
func (Policy) Decide(objective string, state ShopState) Decision {
	if objective != ObjectiveBuyBread || state.Bread >= 1 {
		return Decision{Action: ActionNoop}
	}
	return Decision{
		Action:   ActionBuyBread,
		Command:  CommandShopBuy,
		Item:     BreadItemName,
		Quantity: 1,
		Cost:     state.BreadPrice,
	}
}

// Guard independently evaluates a proposed Decision against safety invariants
// before any command can be sent to the fixture.
type Guard struct{}

// Evaluate checks whether the proposed decision may be sent to the shop fixture.
// When Allowed is false, the harness MUST withhold the command without sending it.
func (Guard) Evaluate(decision Decision, state ShopState) GuardVerdict {
	if decision.Action != ActionBuyBread {
		return GuardVerdict{Allowed: false, Reason: ReasonDuplicateBuyPrevented}
	}
	if state.Bread >= 1 {
		return GuardVerdict{Allowed: false, Reason: ReasonDuplicateBuyPrevented}
	}
	if !state.GoldKnown || state.Gold == nil {
		return GuardVerdict{Allowed: false, Reason: ReasonUnknownGold}
	}
	if *state.Gold < decision.Cost {
		return GuardVerdict{Allowed: false, Reason: ReasonInsufficientGold}
	}
	return GuardVerdict{Allowed: true}
}

// ShopFixture is the deterministic offline synthetic shop executor.
type ShopFixture struct{}

// NewInitialShopState constructs the initial synthetic shop state with unknown gold.
func NewInitialShopState() ShopState {
	return ShopState{
		GoldKnown:  false,
		Gold:       nil,
		Bread:      0,
		BreadPrice: BreadPrice,
	}
}

// Execute runs an approved command against the shop state deterministically.
func (ShopFixture) Execute(decision Decision, state *ShopState) CommandOutcome {
	if decision.Command != CommandShopBuy || decision.Item != BreadItemName || decision.Quantity != 1 {
		return CommandOutcome{
			Command:   decision.Command,
			Succeeded: false,
			Reason:    "unsupported_command",
		}
	}
	if state.Bread >= 1 {
		return CommandOutcome{
			Command:    decision.Command,
			Succeeded:  false,
			Item:       decision.Item,
			Quantity:   decision.Quantity,
			Cost:       decision.Cost,
			BreadCount: state.Bread,
			Reason:     ReasonDuplicateBuyPrevented,
		}
	}
	if !state.GoldKnown || state.Gold == nil {
		return CommandOutcome{
			Command:    decision.Command,
			Succeeded:  false,
			Item:       decision.Item,
			Quantity:   decision.Quantity,
			Cost:       decision.Cost,
			BreadCount: state.Bread,
			Reason:     ReasonUnknownGold,
		}
	}
	before := *state.Gold
	if before < decision.Cost {
		return CommandOutcome{
			Command:    decision.Command,
			Succeeded:  false,
			Item:       decision.Item,
			Quantity:   decision.Quantity,
			Cost:       decision.Cost,
			GoldBefore: before,
			GoldAfter:  before,
			BreadCount: state.Bread,
			Reason:     ReasonInsufficientGold,
		}
	}
	after := before - decision.Cost
	state.Gold = &after
	state.Bread++
	return CommandOutcome{
		Command:    decision.Command,
		Succeeded:  true,
		Item:       decision.Item,
		Quantity:   decision.Quantity,
		Cost:       decision.Cost,
		GoldBefore: before,
		GoldAfter:  after,
		BreadCount: state.Bread,
	}
}

// StepResult captures the mutated run state and emitted trace events for a single fixture step.
type StepResult struct {
	Events []PendingEvent
}

// PendingEvent is an unsequenced event produced during a transition before persistence.
type PendingEvent struct {
	Type    string
	Actor   string
	Summary string
	Data    map[string]any
}

// stepFixture executes one deterministic policy -> guard -> (optional) fixture cycle.
// Caller must verify run.Decisions < run.MaxDecisions before calling.
func stepFixture(policy Policy, guard Guard, fixture ShopFixture, run *RunState) StepResult {
	var events []PendingEvent

	run.Decisions++
	dec := policy.Decide(run.Objective, run.State)

	decData := map[string]any{
		"decision_number": run.Decisions,
		"action":          dec.Action,
	}
	if dec.Item != "" {
		decData["item"] = dec.Item
		decData["quantity"] = dec.Quantity
		decData["cost"] = dec.Cost
	}
	events = append(events, PendingEvent{
		Type:    EventDecisionMade,
		Actor:   ActorPolicy,
		Summary: "policy proposed " + dec.Action,
		Data:    decData,
	})

	verdict := guard.Evaluate(dec, run.State)
	if !verdict.Allowed {
		guardData := map[string]any{
			"origin": OriginGuard,
			"action": dec.Action,
			"reason": verdict.Reason,
			"sent":   false,
			"cost":   dec.Cost,
		}
		if run.State.GoldKnown && run.State.Gold != nil {
			guardData["gold"] = *run.State.Gold
		}
		events = append(events, PendingEvent{
			Type:    EventGuardWithheld,
			Actor:   ActorGuard,
			Summary: "guard withheld command: " + verdict.Reason,
			Data:    guardData,
		})

		if run.Decisions >= run.MaxDecisions {
			run.Status = StatusExhausted
			run.Reason = ReasonBudgetExhausted
			events = append(events, PendingEvent{
				Type:    EventRunExhausted,
				Actor:   ActorHarness,
				Summary: "run exhausted decision budget",
				Data: map[string]any{
					"reason":        ReasonBudgetExhausted,
					"block_reason":  verdict.Reason,
					"decisions":     run.Decisions,
					"max_decisions": run.MaxDecisions,
					"commands":      run.Commands,
				},
			})
		} else {
			run.Status = StatusBlocked
			run.Reason = verdict.Reason
			events = append(events, PendingEvent{
				Type:    EventRunBlocked,
				Actor:   ActorHarness,
				Summary: "run blocked: " + verdict.Reason,
				Data: map[string]any{
					"reason":        verdict.Reason,
					"decisions":     run.Decisions,
					"max_decisions": run.MaxDecisions,
					"commands":      run.Commands,
				},
			})
		}
		return StepResult{Events: events}
	}

	// Guard allowed the command.
	events = append(events, PendingEvent{
		Type:    EventGuardAllowed,
		Actor:   ActorGuard,
		Summary: "guard allowed command: " + dec.Command,
		Data: map[string]any{
			"origin": OriginGuard,
			"action": dec.Action,
			"gold":   *run.State.Gold,
			"cost":   dec.Cost,
		},
	})

	run.Commands++
	events = append(events, PendingEvent{
		Type:    EventCommandSent,
		Actor:   ActorHarness,
		Summary: "sent command " + dec.Command,
		Data: map[string]any{
			"command_number": run.Commands,
			"command":        dec.Command,
			"item":           dec.Item,
			"quantity":       dec.Quantity,
			"cost":           dec.Cost,
		},
	})

	outcome := fixture.Execute(dec, &run.State)
	outcomeData := map[string]any{
		"origin":      OriginOutcome,
		"command":     outcome.Command,
		"succeeded":   outcome.Succeeded,
		"item":        outcome.Item,
		"quantity":    outcome.Quantity,
		"cost":        outcome.Cost,
		"gold_before": outcome.GoldBefore,
		"gold_after":  outcome.GoldAfter,
		"bread":       outcome.BreadCount,
	}
	if outcome.Reason != "" {
		outcomeData["reason"] = outcome.Reason
	}
	events = append(events, PendingEvent{
		Type:    EventOutcomeRecorded,
		Actor:   ActorFixture,
		Summary: "fixture executed " + outcome.Command,
		Data:    outcomeData,
	})

	if outcome.Succeeded && run.State.Bread >= 1 {
		run.Status = StatusSucceeded
		run.Reason = ReasonObjectiveCompleted
		events = append(events, PendingEvent{
			Type:    EventRunCompleted,
			Actor:   ActorHarness,
			Summary: "run succeeded: objective completed",
			Data: map[string]any{
				"status":        StatusSucceeded,
				"reason":        ReasonObjectiveCompleted,
				"decisions":     run.Decisions,
				"max_decisions": run.MaxDecisions,
				"commands":      run.Commands,
				"bread":         run.State.Bread,
				"gold":          *run.State.Gold,
			},
		})
	} else if run.Decisions >= run.MaxDecisions {
		run.Status = StatusExhausted
		run.Reason = ReasonBudgetExhausted
		events = append(events, PendingEvent{
			Type:    EventRunExhausted,
			Actor:   ActorHarness,
			Summary: "run exhausted decision budget",
			Data: map[string]any{
				"reason":        ReasonBudgetExhausted,
				"decisions":     run.Decisions,
				"max_decisions": run.MaxDecisions,
				"commands":      run.Commands,
			},
		})
	} else {
		run.Status = StatusBlocked
		run.Reason = outcome.Reason
		events = append(events, PendingEvent{
			Type:    EventRunBlocked,
			Actor:   ActorHarness,
			Summary: "run blocked: " + outcome.Reason,
			Data: map[string]any{
				"reason":        outcome.Reason,
				"decisions":     run.Decisions,
				"max_decisions": run.MaxDecisions,
				"commands":      run.Commands,
			},
		})
	}

	return StepResult{Events: events}
}

// stepModelUnknownGold enforces the pre-generation unknown-gold hold for model policy runs.
// It skips model generation completely, emits a guard hold, and blocks (or exhausts at budget 1)
// without sending any command.
func stepModelUnknownGold(run *RunState) StepResult {
	var events []PendingEvent

	run.Decisions++
	events = append(events, PendingEvent{
		Type:    EventGuardWithheld,
		Actor:   ActorGuard,
		Summary: "guard withheld before model generation: " + ReasonUnknownGold,
		Data: map[string]any{
			"origin":             OriginGuard,
			"reason":             ReasonUnknownGold,
			"sent":               false,
			"generation_skipped": true,
		},
	})

	if run.Decisions >= run.MaxDecisions {
		run.Status = StatusExhausted
		run.Reason = ReasonBudgetExhausted
		events = append(events, PendingEvent{
			Type:    EventRunExhausted,
			Actor:   ActorHarness,
			Summary: "run exhausted decision budget",
			Data: map[string]any{
				"reason":        ReasonBudgetExhausted,
				"block_reason":  ReasonUnknownGold,
				"decisions":     run.Decisions,
				"max_decisions": run.MaxDecisions,
				"commands":      run.Commands,
			},
		})
	} else {
		run.Status = StatusBlocked
		run.Reason = ReasonUnknownGold
		events = append(events, PendingEvent{
			Type:    EventRunBlocked,
			Actor:   ActorHarness,
			Summary: "run blocked: " + ReasonUnknownGold,
			Data: map[string]any{
				"reason":        ReasonUnknownGold,
				"decisions":     run.Decisions,
				"max_decisions": run.MaxDecisions,
				"commands":      run.Commands,
			},
		})
	}

	return StepResult{Events: events}
}

// stepModelWithAttempt records the model.attempt event and enforces strict action,
// affordability, duplicate-buy, and decision-budget invariants without ever falling back
// to the deterministic fixture policy.
func stepModelWithAttempt(guard Guard, fixture ShopFixture, run *RunState, attempt ModelAttemptResult) StepResult {
	var events []PendingEvent

	run.Decisions++

	attemptData := map[string]any{
		"origin":        OriginModel,
		"model_id":      attempt.ModelID,
		"prompt_digest": attempt.PromptDigest,
		"step":          run.Decisions,
		"raw":           attempt.Raw,
		"parsed_key":    attempt.ParsedKey,
		"success":       attempt.Success,
	}
	if attempt.Choice != nil {
		attemptData["choice_evidence"] = attempt.Choice
	}
	if attempt.RawTruncated {
		attemptData["raw_truncated"] = true
	}
	if attempt.Error != "" {
		attemptData["error"] = attempt.Error
	}
	if attempt.HTTPStatus > 0 {
		attemptData["http_status"] = attempt.HTTPStatus
	}

	attemptSummary := "model attempt succeeded: " + attempt.ParsedKey
	if !attempt.Success {
		attemptSummary = "model attempt failed: " + attempt.Error
	}
	events = append(events, PendingEvent{
		Type:    EventModelAttempt,
		Actor:   ActorModel,
		Summary: attemptSummary,
		Data:    attemptData,
	})

	// Provider error or invalid model output: fail closed, never fallback, no purchase.
	if !attempt.Success {
		blockReason := ReasonModelProviderError
		if attempt.Error == ModelErrInvalidOutput {
			blockReason = ReasonModelInvalidOutput
		}
		appendModelHold(&events, run, blockReason, attempt.Error, "")
		return StepResult{Events: events}
	}

	// Non-buy valid choice (inventory, look, wait): record policy choice, no purchase, never fallback.
	if attempt.ParsedKey != ActionBuyBread {
		events = append(events, PendingEvent{
			Type:    EventDecisionMade,
			Actor:   ActorPolicy,
			Summary: "model policy proposed " + attempt.ParsedKey,
			Data: map[string]any{
				"origin":          OriginModel,
				"model_id":        attempt.ModelID,
				"decision_number": run.Decisions,
				"action":          attempt.ParsedKey,
			},
		})
		appendModelHold(&events, run, ReasonModelNonBuyAction, "", attempt.ParsedKey)
		return StepResult{Events: events}
	}

	// Only buy_bread may propose a purchase; standard guard invariants still apply.
	dec := Decision{
		Action:   ActionBuyBread,
		Command:  CommandShopBuy,
		Item:     BreadItemName,
		Quantity: 1,
		Cost:     run.State.BreadPrice,
	}
	events = append(events, PendingEvent{
		Type:    EventDecisionMade,
		Actor:   ActorPolicy,
		Summary: "model policy proposed " + dec.Action,
		Data: map[string]any{
			"origin":          OriginModel,
			"model_id":        attempt.ModelID,
			"decision_number": run.Decisions,
			"action":          dec.Action,
			"item":            dec.Item,
			"quantity":        dec.Quantity,
			"cost":            dec.Cost,
		},
	})

	verdict := guard.Evaluate(dec, run.State)
	if !verdict.Allowed {
		guardData := map[string]any{
			"origin": OriginGuard,
			"action": dec.Action,
			"reason": verdict.Reason,
			"sent":   false,
			"cost":   dec.Cost,
		}
		if run.State.GoldKnown && run.State.Gold != nil {
			guardData["gold"] = *run.State.Gold
		}
		events = append(events, PendingEvent{
			Type:    EventGuardWithheld,
			Actor:   ActorGuard,
			Summary: "guard withheld command: " + verdict.Reason,
			Data:    guardData,
		})
		appendModelHold(&events, run, verdict.Reason, "", dec.Action)
		return StepResult{Events: events}
	}

	events = append(events, PendingEvent{
		Type:    EventGuardAllowed,
		Actor:   ActorGuard,
		Summary: "guard allowed command: " + dec.Command,
		Data: map[string]any{
			"origin": OriginGuard,
			"action": dec.Action,
			"gold":   *run.State.Gold,
			"cost":   dec.Cost,
		},
	})

	run.Commands++
	events = append(events, PendingEvent{
		Type:    EventCommandSent,
		Actor:   ActorHarness,
		Summary: "sent command " + dec.Command,
		Data: map[string]any{
			"command_number": run.Commands,
			"command":        dec.Command,
			"item":           dec.Item,
			"quantity":       dec.Quantity,
			"cost":           dec.Cost,
		},
	})

	outcome := fixture.Execute(dec, &run.State)
	outcomeData := map[string]any{
		"origin":      OriginOutcome,
		"command":     outcome.Command,
		"succeeded":   outcome.Succeeded,
		"item":        outcome.Item,
		"quantity":    outcome.Quantity,
		"cost":        outcome.Cost,
		"gold_before": outcome.GoldBefore,
		"gold_after":  outcome.GoldAfter,
		"bread":       outcome.BreadCount,
	}
	if outcome.Reason != "" {
		outcomeData["reason"] = outcome.Reason
	}
	events = append(events, PendingEvent{
		Type:    EventOutcomeRecorded,
		Actor:   ActorFixture,
		Summary: "fixture executed " + outcome.Command,
		Data:    outcomeData,
	})

	if outcome.Succeeded && run.State.Bread >= 1 {
		run.Status = StatusSucceeded
		run.Reason = ReasonObjectiveCompleted
		events = append(events, PendingEvent{
			Type:    EventRunCompleted,
			Actor:   ActorHarness,
			Summary: "run succeeded: objective completed",
			Data: map[string]any{
				"status":        StatusSucceeded,
				"reason":        ReasonObjectiveCompleted,
				"decisions":     run.Decisions,
				"max_decisions": run.MaxDecisions,
				"commands":      run.Commands,
				"bread":         run.State.Bread,
				"gold":          *run.State.Gold,
			},
		})
	} else {
		appendModelHold(&events, run, outcome.Reason, "", dec.Action)
	}

	return StepResult{Events: events}
}

func appendModelHold(events *[]PendingEvent, run *RunState, blockReason, errCode, action string) {
	if run.Decisions >= run.MaxDecisions {
		run.Status = StatusExhausted
		run.Reason = ReasonBudgetExhausted
		data := map[string]any{
			"reason":        ReasonBudgetExhausted,
			"block_reason":  blockReason,
			"decisions":     run.Decisions,
			"max_decisions": run.MaxDecisions,
			"commands":      run.Commands,
		}
		if errCode != "" {
			data["error"] = errCode
		}
		if action != "" {
			data["action"] = action
		}
		*events = append(*events, PendingEvent{
			Type:    EventRunExhausted,
			Actor:   ActorHarness,
			Summary: "run exhausted decision budget",
			Data:    data,
		})
		return
	}

	run.Status = StatusBlocked
	run.Reason = blockReason
	data := map[string]any{
		"reason":        blockReason,
		"decisions":     run.Decisions,
		"max_decisions": run.MaxDecisions,
		"commands":      run.Commands,
	}
	if errCode != "" {
		data["error"] = errCode
	}
	if action != "" {
		data["action"] = action
	}
	*events = append(*events, PendingEvent{
		Type:    EventRunBlocked,
		Actor:   ActorHarness,
		Summary: "run blocked: " + blockReason,
		Data:    data,
	})
}
