# One loaf through two MCP servers

A supervisor connects over stdio to pawn-mcp. Pawn Harness launches a trusted local dp-play-mcp binary over stdio using the Go MCP SDK. Only that child logs into the loopback game. Use a disposable mortal on a private test server. A successful command spends in-game coins.

Start a [local model](model.md) and export PAWN_MODEL_URL and PAWN_MODEL_ID. Supply DP_CHAR_NAME and DP_CHAR_PASS through the operator environment. Keep credentials out of prompts, command arguments and tracked files. Provide an existing character in an open shop that lists a loaf of bread.

```sh
mkdir -p bin
go build -o bin/pawn-mcp ./cmd/pawn-mcp
go build -o bin/dp-shop ./examples/dp-shop
export PAWN_DP_MCP=/absolute/path/to/dp-play-mcp
export DP_HOST=127.0.0.1 DP_PORT=7777
export PAWN_DP_RUN="$(mktemp -d)/run.jsonl"
./bin/dp-shop
```

The example prints structured results. Use `-pause` to wait for a newline after login while a test operator places the mortal. The harness has no admin tool. The model receives numerical shop inputs in the existing shop task. It cannot supply a game command.

Setting PAWN_DP_MCP adds three tools. Each takes an empty JSON object.

* `dp_connect` reserves a new absolute journal path and logs in.
* `dp_shop` reads the shop and attempts at most one purchase. Inspect the returned status and receipt. The example calls twice to demonstrate cached replay.
* `dp_disconnect` closes the player session. Exiting the server also cleans up.

Use one trusted supervisor per process. Keep the journal in a private local directory. It records a synced purchase_pending entry before a buy can leave the harness. After a crash or an ambiguous receipt, check the actual character before authorizing another run. A new path is a new authorization. The journal prevents reuse of the same path across restarts. It cannot provide atomicity with the game or protect against another controller using a different path.

The existing six fixture tools and their SQLite history remain separate. The default shop mode assumes the mortal is already in the shop. Neither mode earns coins or runs in the background.

## Guided food errand

With a fresh run path, set `PAWN_DP_ROUTE` to one through four space-separated directions. The process offers `dp_errand` in place of `dp_shop`. The example uses whichever mode the operator enabled.

```sh
export PAWN_DP_RUN="$(mktemp -d)/run.jsonl"
export PAWN_DP_ROUTE="east north"
./bin/dp-shop
```

This example route starts in Market Square. The operator chooses the route. The harness reads the initial room and equipment, walks the route and verifies each room change. It cannot tell whether a valid move took the intended path. Only the purchase decision goes to the local model. The harness issues `eat bread` after a confirmed purchase and checks the receipt and inventory. Use a hungry test character. There is no independent hunger check.

Inspect the top-level status and the nested movement, shop, eat and equipment evidence. A purchase can succeed even if eating fails. No automatic retry occurs. Success requires matching visible worn equipment and matching carried item names and identifiers before and after the trip. This comparison cannot detect a swap between identical items or changes to hidden properties.

Unset PAWN_DP_ROUTE to return to the single purchase demo. Both modes require a fresh journal for each run.

## Opt-in autonomous bakery exploration

With a fresh run path and `PAWN_DP_ROUTE` unset, set `PAWN_DP_EXPLORE=1` (or build and run `./examples/find-bread`) to enable `dp_find_bread` in place of `dp_shop`.

```sh
go build -o bin/pawn-mcp ./cmd/pawn-mcp
go build -o bin/find-bread ./examples/find-bread
export PAWN_DP_RUN="$(mktemp -d)/run.jsonl"
./bin/find-bread
```

The harness gives the local model (`PAWN_MODEL_URL` + `PAWN_MODEL_ID`) only the mortal-observed room name, visible exit directions, and bounded compact history (no room or destination IDs). It caps navigation at 12 model calls, prevents repeating traversed edges, auto-inspects `list` on entering a visible bakery, and reuses the single guarded purchase decision and synced journal fence to buy and keep one loaf of bread without eating it.

### Opt-in remote decision providers (`jev`, `openai`, `gemini`)

Autonomous `dp_find_bread` defaults to the local loopback model (`PAWN_DP_PROVIDER` unset or `model`). To run `dp_find_bread` (via `pawn-mcp` or `./examples/find-bread`) against a remote decision API, you must explicitly select one provider AND opt in with `PAWN_DP_ALLOW_REMOTE=1` in the operator environment:

| `PAWN_DP_PROVIDER` | Operator Key Env Var | Pinned Model | Pinned Endpoint |
|---|---|---|---|
| `jev` | `TYPESAFE_API_KEY` | `jev-1.16.0` | `https://api.typesafe.ai/v1/systemone` |
| `openai` | `OPENAI_API_KEY` | `gpt-6-luna` | `https://api.openai.com/v1/decisions` |
| `gemini` | `PAWN_GEMINI_API_KEY` | `gemini-decision-2` | `https://generativelanguage.googleapis.com/v1beta/decisions` |

```sh
export PAWN_DP_PROVIDER=jev
export PAWN_DP_ALLOW_REMOTE=1
export TYPESAFE_API_KEY=... # from operator secret manager
export PAWN_DP_OPEN_ACTIONS=1
export PAWN_DP_RUN="$(mktemp -d)/run.jsonl"
./bin/find-bread
```

* **Mandatory opt-in:** Remote exploration without `PAWN_DP_ALLOW_REMOTE=1` fails closed (`remote_explore_not_allowed`) before creating a journal or issuing game commands. Standalone `dp_shop` with `PAWN_DP_PROVIDER=gemini` and strictly local-only `pawn-worker` remain unchanged.
* **Single-provider pinning, no fallback, no retries:** One provider, pinned endpoint, pinned model, and operator credential are locked for the entire session across both navigation and purchase phases. Any refusal, HTTP/transport error, redirect, timeout, oversized body, or invalid response fails closed without retrying or falling back to another provider.
* **Credential and prompt boundaries:** Operator API keys are read from the parent environment only and never forwarded to the `dp-play-mcp` game child process, logs, tool arguments, results, or errors. Navigation requests send only the bounded sanitized visible observation and supplied actions (`go north`, ..., `inspect shop list here`); purchase requests send the same synthetic shop observation and four choices (`inventory`, `buy_bread`, `look`, `wait`) used by standalone Gemini shop. Choice APIs require at least two options per call (setting `PAWN_DP_OPEN_ACTIONS=1` guarantees >=2 options in any room with at least one visible exit).
* **Nonsecret evaluation evidence:** `dp_find_bread` records `provider` and `model_id` at the top level and per-decision `model_id` plus `choice_evidence` (`confidence`, `probabilities`, `input_tokens`, `latency_ms`) on each navigation step and on `shop`.

### Open-actions mode and Memento v1 (offline read-only journal memory)

Set `PAWN_DP_OPEN_ACTIONS=1` in autonomous `dp_find_bread` mode to offer every visible exit (including previously tried exits) in canonical order plus `inspect_shop` (even if already inspected) on every navigation decision without repeated-choice veto, while keeping the 12-call navigation cap, identical recent-history policy, automatic bakery `list`, and single guarded purchase limit.

To supply offline local character memory from a previously completed successful `dp_find_bread` journal (`reserved`, `purchase_pending`, `completed` with balanced bread receipt) without dreaming or new MCP parameters, set the operator-only environment variables:

```sh
export PAWN_DP_OPEN_ACTIONS=1
export PAWN_MEMENTO_WORLD=kir-test-v1
export PAWN_MEMENTO_SOURCE=/absolute/path/to/prior-journal.jsonl
export PAWN_MEMENTO_OWNER=Pippin
export PAWN_MEMENTO_SOURCE_WORLD=kir-test-v1
```

* Leaving `PAWN_MEMENTO_SOURCE` unset keeps memory OFF and never opens any memory file.
* `PAWN_MEMENTO_OWNER` and `PAWN_MEMENTO_SOURCE_WORLD` provide explicit operator consent and attribution for legacy journals lacking owner/world metadata. Cross-character, cross-world, self-referential (`PAWN_DP_RUN`), malformed, truncated, unbalanced, scripted, or conflicting journals fail closed before issuing game commands.
* Only verified observed movement edges and the actual balanced bread receipt are extracted. Relevant past experience for the current room (such as the loop-erased prior successful path suffix from the last matching visit) is presented inside a delimited memory block as fallible prior-run facts, never with room IDs, file paths, credentials, raw text, option re-ordering, or hints outside the memory block. Live observations take precedence when exits or shop stock conflict with stale memory.
* When active, `dp_find_bread` emits sanitized `memory` metadata (`schema_version`, `mode`, `source_digest`, `memory_digest`, and `references`) on the exploration result and per-decision step references without paths, passwords, raw text, or future-event fields.

**Limitations (v1 vertical slice):** Read-only import of a single prior `dp_find_bread` journal only; no dreaming, remote consolidation, automatic journal discovery, multi-journal merging, or interactive forgetting/review workflow. Location lookup uses internal GMCP room numbers (never shown to the model), so renumbered rooms will not match prior experience.

### Experimental bread errand instructions

A decision policy can use `darkpawns.BreadTask.Directive()` to select the
instruction for the next decision. Build the task again on each fresh
observation. Use the current location and a confirmed purchase receipt.

| Evidence | Phase | Goal |
| --- | --- | --- |
| No purchase, outside the bakery | EXPLORE | Find the bakery |
| No purchase, inside the bakery | PURCHASE | List stock and buy a loaf |
| Verified purchase, away from home | RETURN | Carry the loaf home |
| Verified purchase, currently home | WAIT | Stay for the player |

For example, after the policy has validated its current observation and
receipt state, construct the instructions as follows.

```go
phase, directive := (darkpawns.BreadTask{
    AtShop: atShop, AtHome: atHome, PurchaseVerified: receiptVerified,
}).Directive()
instructions := string(phase) + ". " + directive
```

Use the bakery as `current_leg` before purchase and home after purchase.
Keep all eligible actions available. An uncertain purchase stops the
driver for reconciliation. A wait choice away from home earns no credit.
If the player leaves home again with the loaf, the next phase is RETURN.

This helper only provides instructions. It does not store receipts,
authorize purchases, drive a session or enable a new CLI or MCP command.
The caller remains responsible for those checks and for confirming that
the character actually waited at home.

### Multi-stop errands

Use `ErrandPlan.Next(verified)` inside the adapter on each observation.
Give each task a unique key, a current `Here` flag, and separate travel and
arrival instructions. Two tasks can use the same location. Pass the ordered
keys of completed tasks from independently verified game evidence. Skipping
a task returns an error. A complete prefix covering every task returns
`remaining=false`.

`ProvisionTask.Directive()` illustrates buying bread, filling a water skin
and returning home to wait. The caller verifies purchase and refill, checks
inventory again at delivery and confirms the wait. Visiting a fountain or
drinking directly cannot establish that the player carries water.
The helper only selects instructions. The caller owns action availability,
command limits, receipts and termination. This adds no CLI command.

### Physical state and movement refusals

The navigation policy can read `observation.vitals` from the same accepted
observation as the exits. The six fields are `hp`, `maxhp`, `mp`, `maxmp`,
`mv` and `maxmv`. The entire group is optional. A genuine zero survives.
Unknown, incomplete or stale vitals disappear. The optional `position`
comes from fresh progression data. The adapter never estimates these
numbers from raw text.

`observation.last_failure` on the next fresh observation can be
`exhausted`, `posture`, `combat`, `blocked`, `boat_required`, `closed`
or `no_exit`. This is a best-effort classification of the movement reply
using the same vocabulary as exploration and shopping. Async lines can
confuse text matching. The stored movement outcome still comes from the
room observation. Exhaustion, posture and combat refusals do not invalidate
a learned road. No refusal grants arrival credit.

For a custom errand driver, call `LazyNavAdapter.Prompt()` after observing
and offer its nonempty `PostureAction()` alongside normal choices. Standing
allows rest. Sitting or resting allows stand. Reserve a decision and charge
a separate action budget before calling `ChangePosture(ctx, prompt, action)`
once. Reobserve before deciding again and check the new position. A
successful send alone proves nothing about recovery. The adapter counts
these sends under `postures`. The stock navigation worker remains
movement-only. It does not automatically rest, wait or stand.
