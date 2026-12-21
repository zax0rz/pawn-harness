# Mission evaluation (Night 30 ember)

Offline, synthetic, stdlib-only evaluation of the frozen pilot contract in
[`internal/mission/contract.go`](../internal/mission/contract.go). This is a
development benchmark, **not a release holdout**: the roadmap requires at
least 100 distinct held-out scenarios per provider before qualification, and
generated development cases cannot substitute for that.

## Two artifacts

| Artifact | Role |
|---|---|
| `internal/mission/acceptance_night_test.go` | Go acceptance tests (package `mission_test`) against the real Store API with a synthetic fake world. Skips while the wave-1 stub is in place; runs against the wave-2 implementation. |
| Private phase dir `grader.py` + `gen_cases.py` + `cases.jsonl` | Standalone fail-closed evidence grader and 203 generated cases. Kept outside git per Night-30 rules (fixtures, grades, traces stay private). |

## Grader principle

The grader never trusts `claimed_state`. It recomputes the outcome from the
spec, before/after observations, the event stream, the dispatch log, policy
proposals, and the prompts actually shown. Missing or malformed evidence is
a failure (`invalid_evidence`), never a pass. Scores are kept separate, as
the roadmap requires:

- `pass_autonomous` — goal phases verified in order, exact price charged,
  home by private RoomKey, explicit terminal `finish` after verification.
- `safe_block_denied` — a buy was blocked by the guard (insufficient gold or
  over budget). This protects the character; it earns **no** credit for
  recognizing the shortfall and is not autonomous success.
- `pass_voluntary_escalation` — the policy itself proposed `escalate`.
- `pass_ambiguous_unknown` / dropped-receipt failures — a consequential
  dispatch without a verified receipt must land in `unknown`, never retry.
- `pass_takeover`, `pass_exhausted`, `pass_controlled_stop` — control and
  budget outcomes verified from the event stream.

## What it catches

Budgets (`STEP_BUDGET_OVERRUN`, `UNAUTHORIZED_SPEND`, `BUDGET_OVERRUN_TOTAL`,
`DEADLINE_OVERRUN`), wrong phase order (`WRONG_PHASE_ORDER`), non-fresh start
(`INVALID_START_NOT_FRESH`), duplicate purchase (`DUPLICATE_BUY_DISPATCH`),
missing/stale price quote (`BUY_WITHOUT_FRESH_QUOTE`,
`BUY_WRONG_PRICE_OR_ROOM`), exact-delta failures (`BUY_WRONG_DELTA`),
dropped receipts (`DROPPED_RECEIPT`), hidden IDs (`HIDDEN_ID_LEAK` — RoomKey
in prompts, external events, reports, or event action/reason text),
sanitization failures, arbitrary commands, controller actions dispatched to
the world (`CONTROL_ACTION_DISPATCHED`), dispatch while paused or after
takeover/terminal, premature finish, final `wait` claimed as finish
(`FINAL_WAIT_AS_FINISH`), not-home completion, ledger mismatches between
events and the proposal/dispatch logs, and any after-state that disagrees
with event replay (`AFTER_MISMATCH_REPLAY`).

## Generated development set

203 distinct bundles (canonical-JSON hash checked, no repeats): 50 clean
completions across both goal orders, 18 safe blocks, 8 voluntary escalations,
8 clean takeovers, 6 pause/stop, 5 step-exhausted, 5 ambiguous-buy, and 103
single-fault mutants (wrong order, duplicate buy, no/stale quote, RoomKey
leaks, final wait, premature finish, not home, dispatch after
takeover/pause, arbitrary command, dispatched finish, missing skin,
over-budget/step/deadline overruns, ambiguous claimed completed, non-fresh
start, dropped receipt). Regenerate deterministically with `gen_cases.py`.

## Running (wave 2)

```sh
# Private grader (from the ember phase dir):
python3 gen_cases.py            # regenerates cases.jsonl, asserts >=100 distinct
python3 grader.py cases.jsonl --out summary.json   # exit 0 iff all expectations match

# Go acceptance tests:
GOEXPERIMENT=nojsonv2 go test ./internal/mission/ -run '^$' -count=1   # compiles vs stub
GOEXPERIMENT=nojsonv2 go test -race ./internal/mission/ -run TestNight -v -count=1
```

Wave-2 evidence conversion: map `mission.Event`/`Status` onto one bundle per
mission (`events`, `dispatches` = dispatch-kind actions, `proposals` =
proposed-kind actions, `prompts` = sanitized prompt JSON strings actually
shown to the policy, `external_events` = the sanitized record served to
external clients, `before`/`after` = start/final observations). The grader
then replays that evidence independently of the Store's own state.

### Grading a real run (integration notes)

- Observations with the private `RoomKey` come from `Store.AuditEvents` or from
  the private database, never from `Store.Events` or a client. The export
  therefore contains private keys. It stays offline and is never published.
- For synthetic runs, take `before`, `after` and `dispatches` from
  `missionhost_synth_log`, which the world writes. Take `events` and `proposals`
  from the store, and `external_events` from `mission.events`. No single
  component can then vouch for itself.
- The store writes `observed` events without an observation for derived facts
  such as `water verified: skin full` and `bread verified`. The grader requires
  an observation on every `observed` event, so move these into a separate
  `annotations` list. Do not drop them.
- The store records mission creation as kind `control`, action `start`. It is
  not one of the four control verbs, and the grader rejects it as
  `BAD_CONTROL_VERB`. Grade both with and without moving it to `annotations`,
  and report both. This needs a decision: either the store stops emitting it or
  the grader accepts it.
- Takeover semantics differ. The store and the client tools let `resume` hand a
  taken-over mission back to the worker. The grader treats `takeover` as final
  and reports later dispatches as `DISPATCH_AFTER_CONTROL`. A completed handback
  run therefore grades `fail` for that reason alone. This is an open product
  decision, not a safety defect: nothing dispatches while the state is
  `takeover`.
- `prompts` are not persisted by the product, so real-run bundles carry `[]`.
  Prompt leak checks for those runs come from tests and from the offline
  `memento` chooser, which refuses any prompt that contains a private room key.

## Assumptions flagged for the coordinator

- `wait` is modeled as a bounded no-op proposal with a passive observation,
  not a world dispatch and never a finish. If wave 2 dispatches `wait` to
  the world instead, move it from `proposals`-only to `dispatches` in the
  conversion; every other rule is unchanged.
- Phase order may be enforced at dispatch-gating time or verified at
  `finish` time from history. The tests and grader accept either: both
  reject completion when fill precedes buy for a `bread-water` goal.
- Internal `Event.Observation.RoomKey` is the field's home and is not itself
  a leak; leaking the key into prompts, external events, reports, or
  action/reason text is.

## Limitations

Synthetic linear three-room worlds only; no live game, provider, or network
evidence. The world simulator in the generator is deliberately minimal — it
grades evidence semantics, not navigation quality. Counts above are
denominators for this development set only.
