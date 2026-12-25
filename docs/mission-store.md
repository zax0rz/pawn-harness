# Mission Store (`internal/mission`)

The mission store is the durable ledger and safety kernel for the compound
objective pilot: *fill the water skin, buy one loaf, return home, finish* (or
the same in the other order). It owns budgets, ordering, verification, the
event audit and recovery. It never plays by itself: world access happens only
inside `Store.Step`, which a worker calls explicitly. Nothing registers a
background goroutine, a default path or a provider.

The package is independent of the harness, the game adapter and any model
provider. Game vocabulary is limited to the frozen pilot schema in
`contract.go` (`Spec`, `Observation`, `Request`, `Event`, `Status`, `World`,
`Policy`). The Dark Pawns adapter lives in `internal/darkpawns`; the memory
policy lives in `internal/harness`; the CLI, MCP and worker wiring live in
their own packages.

## API

```go
func Open(path string) (*Store, error)
func (s *Store) Close() error
func (s *Store) Start(ctx context.Context, spec Spec) (Status, error)
func (s *Store) Get(ctx context.Context, id string) (Status, error)
func (s *Store) Control(ctx context.Context, id, verb string) (Status, error)
func (s *Store) Answer(ctx context.Context, id, text string) (Status, error)
func (s *Store) Events(ctx context.Context, id string, after int64) ([]Event, error)
func (s *Store) Step(ctx context.Context, id string, w World, p Policy) (Status, error)
// Internal view for offline grading only (keeps the private room key):
func (s *Store) AuditEvents(ctx context.Context, id string, after int64) ([]Event, error)
```

`Open` requires an explicit local SQLite path (the parent directory is
created with `0700`, the file is `0600`). It creates only the tables
`mission_meta`, `missions` and `mission_events`, never touches `user_version`
or any harness table, so the same database file can back the harness, the
mission store and the mission memory. WAL, `busy_timeout` and
`BEGIN IMMEDIATE` serialize competing processes.

### Errors

Every error is a `*mission.Error{Code, Message}` with `Code` in `invalid`,
`denied`, `conflict` or `unavailable` (CLI exit codes 2, 3, 4, 5 as in the
harness). `Error()` is sanitized; the raw cause is reachable only through
`errors.Unwrap` in-process. `mission.CodeOf(err)` classifies any error.

| Sentinel (`errors.Is`) | Meaning |
|---|---|
| `ErrNotFound` | no mission has this ID |
| `ErrBusy` | another live worker holds the step lease; `Step` still returns the current `Status` |
| `ErrScopeOpen` | `Start` found an open mission for the same world and character; that mission's `Status` is returned too |
| `ErrTerminal` | the verb does not apply to a terminal mission |
| `ErrNotActive` | the verb does not apply to the current state |
| `ErrNoQuestion` | `Answer` was called while no question is open |
| `ErrUnresolved` | a dispatched command has an unresolved outcome; `takeover` before `resume` |

A detached worker pauses a mission when it cannot verify the observation
before a decision. It records a pause with reason `observation unavailable`
and exits with code 5. Inspect the character and resume explicitly. This costs
no decision and sends no action. The low-level `Step` API allows its caller
to supply another probe. An unresolved command still requires reconciliation.

World and policy failures surface as `unavailable: observation unavailable`
and `unavailable: policy unavailable`. Their text never reaches a `Status`
or an event.

### Spec

`Scope.World` and `Scope.Character` are exact opaque strings (1–128 printable
bytes, no whitespace). One open mission per scope is enforced by a partial
unique index across processes. `Goal` is `water-bread`, `bread-water` or, in the live world, [your own words](mission.md#goals-in-your-own-words); the
phases must be achieved in that order. `MaxSteps` (1–1 000 000) counts policy
decisions. `MaxSpend` (0–1 000 000 000) is game coins. `Deadline` is an
absolute instant, stored in UTC, and must lie in the future.

`Start` does not touch the world. The first accepted observation of the first
`Step` becomes `Start` (home) and must show `Bread == 0` and `Skin ==
"empty"`; otherwise the mission ends `escalated` with reason
`precondition: fresh start requires zero bread and empty skin`.

An exact retry of `Start` with the same normalized spec returns the open
mission (idempotent). A different spec for the same scope returns
`ErrScopeOpen` together with the open mission's status.

### States and control

| State | Step does | Control |
|---|---|---|
| `active` | observe, decide, at most one dispatch | `pause`, `stop`, `takeover` |
| `paused` | nothing | `resume` (→ `active`, or `exhausted`/`deadline`), `stop`, `takeover` |
| `takeover` | nothing (a human holds the character) | `resume` (handback → `active`), `stop` |
| `unknown` | re-observe and reconcile only; no policy, no dispatch | `takeover`, `stop`; `resume`/`pause` are rejected with `ErrUnresolved` |
| `completed`, `stopped`, `exhausted`, `escalated` | nothing | terminal; repeats of `stop` are idempotent |

`ask for help` moves `active` to `paused` with reason `asked for help`.
`Answer` moves it back to `active`. Any verb that leaves that pause closes the
question unanswered. Questions and answers live in the mission's progress
record, so no table changed.

Every applied verb writes a `control` event whose `Reason` is the previous
state. `resume` from `paused` or `takeover` closes a pending move, fill or
list on record (`takeover (closed pending move north)`). A pending purchase is
never closed blind on handback (`takeover (pending buy bread kept for
verification)`): the next `Step` first settles it from a fresh observation, so
the ledger equals what the world debited. Exact deltas keep the charge
(`purchase verified`); no debit and no bread refunds it (`purchase denied`); a
loaf at another price takes the observed debit (`purchase verified after
handback: paid 30, listed 28`); anything else is closed with the charge kept
(`purchase closed by handback: outcome ambiguous`) because the operator's
resume is the decision to continue. The policy then decides again from fresh
facts (a new `list` before any new `buy`), and a budget that cannot cover
another purchase ends the mission `exhausted`/`spend`. The charge stays
reserved while the mission is `takeover` or `paused`.

## Step

One `Step` is one bounded unit of work. No SQLite transaction is held across
world or policy I/O.

1. **Lease.** A transaction takes the step lease (random token, default TTL
   2 minutes). Terminal, paused and taken-over missions return untouched; a
   live foreign lease returns `ErrBusy`. The deadline, step and spend caps are
   checked before any world access.
2. **Observe.** `World.Observe` must return a complete observation: a missing
   room key or room name, a skin that is not `empty`/`full`, negative or
   absurd numbers, empty or duplicate exit directions are errors, never
   zeros. Zero gold, zero bread and price `0` are known values; adapters
   report unknown values by returning an error. An accepted observation is
   recorded, reconciles any intent a lost worker left behind, and updates the
   quote and verified progress.
3. **Decide.** `Policy.Choose` receives a sanitized `Request`: no room key in
   `Start` or `Current`, sanitized reply, `Price` equal to the store's valid
   quote or `0`, `Options` = `move <direction>` for every visible exit (in
   observation order) followed by `list, buy bread, fill skin fountain, help
   fill, help buy, look, wait, ask for help, escalate, finish`, the last 12
   history entries, and every question asked so far with its answer. `ask for
   help` is left out after three questions, on the last step, and until the
   character has made two decisions in the current room or 15 in all since the
   start, the last question or the last finished task. With no visible exit it
   is offered at once. `recall`
   follows `wait` when the observation says the character may use it, and is
   settled like a move.
4. **Record.** A transaction fenced by the lease token and by the revision the
   policy saw writes one `proposed` event and charges one step for every
   recorded outcome (invalid option, blocked proposal, policy error or
   accepted action). A proposal made across a pause, takeover, stop, lease
   loss or cancellation is recorded uncharged as `withheld` and has no effect.
5. **Dispatch.** For an accepted command the store writes the `dispatch`
   event and the reserved intent before calling `World.Act`. A purchase is
   charged (`Spent += price`) before the effect. The policy call is bounded
   at two thirds of the lease and `Act` at three quarters (80 s and 90 s with
   the default 2-minute lease), so a hung model or socket cannot outlive the
   lease that protects its decision.
6. **Verify.** The result is recorded even if the caller cancelled or the
   mission was stopped or taken over meanwhile; a terminal state never
   changes. A positive reply settles a move (room changed), a fill (skin
   full) or a purchase (exact deltas) directly. Anything else is verified by
   one fresh observation, because an adapter may return a pre-action
   snapshot.

`wait`, `ask for help`, `finish` and `escalate` are controller actions: they are recorded and
charged, never dispatched, and produce no `dispatch` event.

### Guards

| Proposal | Blocked when |
|---|---|
| `buy bread` | a purchase was already verified (`already purchased`); bread is carried (`bread already carried`); the goal is `water-bread` and the skin was never verified full (`order: fill skin first`); no valid quote for this room (`no fresh price: list first`); `Gold < price` (`insufficient gold`); `Spent + price > MaxSpend` (`spend budget`) |
| `fill skin fountain` | the goal is `bread-water` and no bread was ever observed (`order: buy bread first`); no fountain here (`no fountain here`); the skin is full (`skin already full`) |
| `finish` | skin not full (`skin not full`); no bread (`no bread`) or more than one loaf (`unexpected bread count`); a phase is unverified (`order violated`); the current room key differs from the start room key (`not home`) |
| anything not in `Options` | `invalid option` |

A goal in your own words has no order, bread or water checks of its own. There
`finish` is withheld only on the first decision and for three decisions after an
earlier claim. Choosing it pauses the mission with `says it is done`, and only
the guide can complete it.

Opening a schema 1 database upgrades it to schema 2 in one transaction, so that
`goal` can hold these words. Older binaries refuse a schema 2 database.

A quote is valid only in the room where `list` produced it, until the room
changes, the adapter reports a different price (including `0` after a
restart), or a purchase is attempted. A denied or refused purchase therefore
requires a new `list` before another attempt.

### Caps

`exhausted` is terminal with reason `steps`, `spend` or `deadline`. The step
cap counts every recorded decision, so the policy is called at most `MaxSteps`
times per mission. A mission whose bread phase still needs a purchase while
`Spent >= MaxSpend` (for example `MaxSpend == 0`) exhausts on its first step
without consulting the policy. The deadline is checked before every world
access and on `resume`.

## Outcomes: verified, denied, ambiguous

| Result of `buy bread` | Ledger | State |
|---|---|---|
| fresh observation shows `Gold == before - price` and `Bread == before + 1` | charge kept, `Bought` set | continues (`purchase verified`) |
| reply received and a fresh observation shows no change | charge released, quote dropped | continues (`purchase denied`) |
| `Act` returned a refusal without delivery | charge released | continues (`blocked: world did not send`) |
| anything else (lost reply, unexpected deltas) | charge kept | `unknown` until a human takes over |

An `Act` error is a refusal without delivery when it implements
`mission.NotSent` (`mission.NotSentError(reason)`) or when it is a harness
`code: message` error with a refusal code (`invalid`, `denied`,
`conflict`). Every other error — `unavailable`, transport errors, bare
errors — is treated as possibly delivered. Adapters that decline to send
must say so through one of those forms.

A lost purchase is resolved only by the exact success deltas. The store never
concludes "it did not happen" from an unchanged observation, because a wrong
conclusion would buy a second loaf; a human decides through `takeover` and
then `resume` or `stop`. A lost move is idempotent enough to resolve from
observations: `unknown` until a later observation shows a different room
(`moved`) or a second observation shows the same room (`no movement`). A
lost fill resolves either way from the next observation.

## Loss, restart and competing workers

- Every dispatched command is a durable intent (`reserved`) before `Act`. A
  worker lost before or after the send leaves that intent behind; the next
  `Step` reconciles it from an observation and never resends. A step that
  reconciles an intent makes no proposal.
- An expired lease is taken by the next worker. The stale worker's late
  result is recorded as evidence (`result from fenced worker recorded after
  <state>`) and it receives `ErrBusy`.
- `stop` during an in-flight command keeps the evidence (the world may have
  changed) but never resumes play. `pause`, `takeover` or `stop` during a
  policy call voids the decision, as does a `pause`/`resume` cycle, because
  the revision the policy saw no longer matches.
- A restart keeps the ledger, events, quote and pending intent. The lease of a
  crashed process expires by the clock; there is no background reaper.

## Events and cursor

Events are numbered per mission from 1. `Status.Cursor` is the latest
sequence; `Events(after)` returns events with `Seq > after` in order (at most
1000 per call; page with the last `Seq`). Kinds:

| Kind | When | `Action` | `Reason` |
|---|---|---|---|
| `observed` | an observation was accepted, or a derived fact was recorded (nil `Observation`) | the command being verified, else empty | `fresh`, `after <cmd>`, `moved`, `no movement`, `skin full`, `skin still empty`, `purchase verified`, `purchase denied`, `purchase unverified`, `purchase outcome ambiguous`, `send outcome unknown`, `water verified: skin full`, `bread verified`, `order violated: …`, `recorded after <state>` … |
| `proposed` | the policy returned or failed | raw choice (bounded) | `accepted`, `invalid option`, `policy error`, `rejected: <why>`, `blocked: <why>`, `withheld: …` |
| `blocked` | a guard withheld a proposal, `finish` was rejected, or the world refused to send | the proposal | the guard reason, or `world did not send: …` |
| `dispatch` | reservation committed immediately before `World.Act` | the command | `reserved (step N)` |
| `control` | a verb was applied (`start` included) | the verb, `ask for help` or `answer` | previous state, the question, or the answer |
| `terminal` | the mission entered a terminal state | `finish` / `escalate` when proposed | `completed`, `stopped`, `steps`, `spend`, `deadline`, `voluntary escalation`, `precondition: …`, `order violated: …` |

Exactly one `dispatch` event exists per `World.Act` call and it is written
before the call. `voluntary escalation` is the only escalation credit: it is
always preceded by a `proposed` event with `Action == escalate`. Harness
initiated escalations (precondition, order violation) have no proposal.

## Privacy boundary

`Observation.RoomKey` is private. It is blanked in every `Status`, `Request`
and `Events` result; replies are stripped of control characters, bounded to
400 runes and redacted where the key appears as a word (keys shorter than
three characters are redacted only when they are the whole reply; adapters
should prefer keys that cannot occur in ordinary game text). The ledger
database keeps the key because home is verified by key, and `AuditEvents`
exposes it for offline grading only.

## Testing

Tests are offline and synthetic (`fake_test.go`: a three-room world with one
fountain and one shop, a scripted policy, an injected clock). They cover both
goal orders, stale and changed prices, missing and contradictory
observations, lost and refused purchases, stale adapter snapshots, deliberate
and premature finish, the final wait, history, voluntary and harness
escalations, every cap, every control transition, restart, paging,
sanitization, competing workers on two store handles, stop/takeover during
in-flight commands and decisions, lost workers before and after dispatch, an
expired lease, and a real process crash (`os.Exit` inside `Act`) recovered by
a new process.

```sh
GOEXPERIMENT=nojsonv2 go test -race -count=1 ./internal/mission/
```

### Limitations

- The store trusts the adapter's `Observe` to be a fresh round trip and to
  preserve a same-room quote across passive observations. A stale adapter can
  produce a wrong refusal record; the double check (reply, then one fresh
  observation) narrows but does not remove that.
- A purchase that never happened but lost its reply needs a human; this is
  deliberate (zero duplicate purchases over convenience).
- After a handback the first reservation stays charged, so the ledger can
  over-count spend by at most one price.
- There is at most one verified purchase per mission; bread that disappears
  afterwards cannot be bought again.
