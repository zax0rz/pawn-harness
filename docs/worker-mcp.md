# Local Persistent Worker + Dark Pawns MCP Adapter (S3a)

Milestone S3a connects the local persistent SQLite worker (`pawn-worker`) to the existing `internal/darkpawns` adapter over official Go MCP SDK stdio transport (`dp-play-mcp`), adding one bounded background shopping operation (`session.shop`) on top of durable sessions (`sessions.v1`).

All S1 durable sessions, S2 synthetic fixture background observations, and interactive `dp_connect`/`dp_shop`/`dp_errand`/`dp_disconnect` tools remain isolated and unchanged in behavior.

## Scope and Safety Model

- **One disposable local character and loopback endpoint per private DB**: Intended for a single trusted local operator running against a private loopback server (`DP_HOST=127.0.0.1`) with a disposable mortal already placed in an open shop listing a loaf of bread.
- **No public servers, real accounts, or paid inference**: Only `127.0.0.1` is permitted for both `DP_HOST` and `PAWN_MODEL_URL`.
- **SQLite replaces the process journal for the worker path**: Unlike interactive `dp_connect`/`dp_shop` (`PAWN_DP_RUN`), `pawn-worker` uses `PAWN_DB` (SQLite) as its durable state and does **not** require or write `PAWN_DP_RUN`.
- **No inline game or model I/O in `session.shop`**: `pawn` and `pawn-mcp` only queue the job in SQLite and return immediately.
- **No credentials, paths, model URLs, or commands in client requests**: `session.shop` accepts only `{session_id, request_id, expected_revision}` with strict unknown-field rejection.
- **No secrets or raw game/model text in persistent state**: Passwords, executable paths, model URLs, raw MUD output, and raw model completions are never written to SQLite (`runs`, `events`, `session_events`, `shop_jobs`, `idempotency_keys`).

## Public Contract (`session.shop`)

Exposed identically over CLI (`pawn session.shop --json`) and MCP (`session.shop` tool), and advertised additively in `capabilities`:

```json
{
  "session_id": "ses_...",
  "request_id": "shop-1",
  "expected_revision": 1
}
```

- **Preconditions**:
  - Session must exist and be in `idle` status with `revision == expected_revision` and no nonterminal run.
  - Database must have **no** unresolved (`claimed`, `purchase_pending`) or `unknown` shop jobs; uncertainty blocks new automatic spending with `conflict` (exit `4`).
- **Response**: Returns `SessionSnapshot` with `status: "active"`, incremented `revision` and `cursor`, `run_id`, and `run` (`status: "queued"`, `fixture: "darkpawns_mcp"`, `objective: "buy bread"`, `max_decisions: 1`, `commands: 0`).
- **Idempotency**: Retrying the exact `{session_id, request_id, expected_revision}` returns the original queued `SessionSnapshot`, even after the worker has finished or the session has stopped. Reusing `request_id` with a different operation or payload returns `conflict` (exit `4`).
- **Isolation**: Session-bound shop runs cannot be advanced via fixture `intervene` (rejected with `conflict`, exit `4`).

## Worker Opt-In and Environment

`pawn-worker` supports both `--once` (drain eligible work and exit `0`) and continuous foreground mode (bounded polling, clean exit `0` on `SIGTERM`/`SIGINT`).

| Variable | Required for `session.shop` | Notes |
| --- | --- | --- |
| `PAWN_DB` | Always required | Private SQLite database path shared with `pawn` and `pawn-mcp`. |
| `PAWN_DP_WORKER` | Must be `1` | Explicit opt-in. Missing or any value other than `1` **never** claims or executes a shop job (S2 fixture observations still run normally). |
| `PAWN_DP_MCP` | Required when `PAWN_DP_WORKER=1` | Absolute path to a trusted local `dp-play-mcp` executable. |
| `DP_HOST` | Required when `PAWN_DP_WORKER=1` | Must be exactly `127.0.0.1`. |
| `DP_PORT` | Required when `PAWN_DP_WORKER=1` | Loopback port (`1..65535`). |
| `DP_CHAR_NAME` | Required when `PAWN_DP_WORKER=1` | Must exactly match the session's `character_id` before login; mismatches block with `character_mismatch` without spawning `dp-play-mcp`. |
| `DP_CHAR_PASS` | Required when `PAWN_DP_WORKER=1` | Passed only to the whitelisted `dp-play-mcp` child environment; never logged or stored. |
| `PAWN_MODEL_URL` | Required when `PAWN_DP_WORKER=1` | Strict loopback URL `http://127.0.0.1:<port>/v1/chat/completions`. |
| `PAWN_MODEL_ID` | Required when `PAWN_DP_WORKER=1` | Local model identifier (see [model.md](model.md)). |

When `PAWN_DP_WORKER=1` is set and any required Dark Pawns or local model variable is missing or invalid—or `PAWN_DP_PROVIDER` is set to anything other than empty or `model` (for example `gemini`)—`pawn-worker` fails closed at startup with a sanitized error before claiming any job. `PAWN_DP_RUN` is neither required nor used by `pawn-worker`.

## Lifecycle, Durability, and Fencing

1. **Queue (`shop.queued`)**: `session.shop` commits the run, `shop_jobs` row (`queued`), `session` transition (`idle` -> `active`), `shop.queued` event, and idempotency record in one `BEGIN IMMEDIATE` transaction.
2. **Pause / stop before claim**:
   - `session.pause` skips the queued job without mutating it; `session.resume` makes it eligible again without inline I/O.
   - `session.stop` before claim cleanly cancels the queued job (`run.status: "cancelled"`, `reason: "session_stopped"`).
3. **Durable claim (`shop.claimed`)**: Before any network or subprocess I/O, a worker atomically claims the job in one `BEGIN IMMEDIATE` transaction (`queued` -> `claimed` with a unique `claim_id`). No SQLite transaction is held across network, subprocess, or model I/O.
   - Concurrent racing workers serialize on SQLite so at most one worker claims and executes a job.
   - There is **no automatic retry**, even after a worker crash (`SIGKILL`, power loss, etc.). Unresolved claims remain visible in `session.attach`/`review`/`session.events` and block new automatic spending.
4. **Pre-login character match and adapter execution**:
   - Outside SQLite transactions, the worker checks `session.character_id == DP_CHAR_NAME` before calling `Connect`.
   - On match, it uses `internal/darkpawns` (`Connect` -> `SetBeforeBuy` -> `Shop` -> `Close`) over official Go SDK stdio transport, executing the fixed sequence `look`, `list`, local model choice, `look`, `buy bread`, `inventory`, `score`.
   - `Close()` always runs with bounded disconnect/SIGTERM/SIGKILL teardown so child processes do not leak.
5. **Pre-spend fence (`shop.purchase_pending`)**:
   - Immediately before `buy bread` can be sent, `SetBeforeBuy` opens a short `BEGIN IMMEDIATE` transaction, verifies the claim is still valid and the session is still `active` (rejecting `paused` or `stopped`), transitions the job to `purchase_pending`, and commits `shop.purchase_pending`.
   - If the session was paused or stopped before `SetBeforeBuy` committed, `buy bread` is never sent and the job finalizes as `shop.blocked` (definitive no spend).
   - If the operator calls `session.stop` **after** `shop.purchase_pending` committed, `session.stop` preserves uncertainty (`run.status: "unknown"`, `shop.unknown`) rather than marking the run cancelled, even if an in-flight worker subsequently finishes.
6. **Outcome recording**:
   - **`shop.succeeded`**: Recorded **only** for a verified receipt (`bread: 0 -> 1` and `gold_after == gold_before - price`). Returns the session to `idle` with `run.status: "succeeded"` and one recorded purchase (`commands: 1`, `state.bread: 1`).
   - **`shop.blocked`**: Recorded for definitive no-spend outcomes before `purchase_pending` (e.g., `character_mismatch`, `insufficient_gold`, `duplicate_buy_prevented`, `model_non_buy_action`, `model_invalid_output`, `session_paused`, `session_stopped`, `connect_failed`). Returns an active or paused session to `idle` (keeps `stopped` as `stopped`).
   - **`shop.unknown`**: Recorded for any uncertain outcome after `purchase_pending` or `buy bread` (e.g., `buy_outcome_unknown`, `receipt_unconfirmed`, `missing_receipt_text`, manual stop or cancellation after reservation). Never fabricates a receipt (`state.bread: 0`), does **not** return the session to `idle`, and blocks all new `session.shop` attempts in the database.

## Decision Accounting (`decisions` vs. `commands`)

For `session.shop` runs (`max_decisions: 1`), `run.decisions` counts **dispatched model decision invocations**, not read-only game probes (`look`, `list`, `inventory`, `score`), not configured `model_id` strings, and not inferred purchase/run status:

- **Explicit invocation evidence only**: The model invoker sets explicit invocation evidence (`model_invoked: true`) only once the context is live and a model request is actually dispatched to the provider. The harness persists `model_invoked` in sanitized `shop.purchase_pending`, `shop.succeeded`, `shop.blocked`, and `shop.unknown` event data and sets `run.decisions = 1` if and only if explicit invocation evidence is present (`0` otherwise).
- **`decisions: 0` (no model call dispatched)**:
  - Queued (`shop.queued`), claimed (`shop.claimed`), or pre-claim `session.stop` (`cancelled`).
  - Pre-login `character_mismatch`, pre-connect cancellation, or `connect_failed`.
  - Any read-only pre-model probe block or error during initial `look` or `list` (for example `shop_item_not_found`, `shop_list_ambiguous`, `shop_list_malformed`, `incomplete_gmcp_state`, `stale_gmcp_state`, `unknown_gold`, `duplicate_buy_prevented`, `room_changed`, `disconnected`, `protocol_error`, `gmcp_disabled`, `missing_prompt`, `non_increasing_seq`, `model_config_unavailable`, or `context_cancelled` before model dispatch).
- **`decisions: 1` (one model request dispatched)**:
  - Any provider error or model output failure after dispatch (`model_provider_error` including `provider_http_error`, `provider_timeout`, `provider_unreachable`, `provider_redirect_rejected`, `provider_invalid_response`, `provider_too_large`, `provider_model_mismatch`, `provider_incomplete_response`; `model_invalid_output`; `model_non_buy_action`).
  - Mid-flight `context_cancelled` after model dispatch began, or cancellation/pause/stop fencing after model inference (e.g., `insufficient_gold`, post-inference revalidation `incomplete_gmcp_state`/`room_changed`/`stale_gmcp_state`, `session_paused`, `session_stopped`, `context_cancelled` at `beforeBuy`).
  - Pre-spend reservation (`shop.purchase_pending`) commits explicit pre-buy invocation evidence atomically, so `decisions: 1` is durably preserved across `shop.succeeded`, `shop.unknown`, post-reservation `session.stop` (`session_stopped_after_purchase_pending`), and worker `SIGKILL` after `purchase_pending`.
- **`commands` remains purchase-spend accounting**: `run.commands` stays `0` for all no-spend outcomes and `1` only when `buy bread` was sent (`shop.succeeded`, or `shop.unknown` with `buy_sent: true`). Read-only probes (`look`, `list`, `inventory`, `score`) remain listed in sanitized event `data.commands` without inflating `run.decisions` or `run.commands`.

## Reproducible Local Steps

### 1. Run the Hermetic Verification Suite (No Servers or Credentials Needed)

All tests use a hermetic fake stdio `dp-play-mcp` executable and a fake loopback HTTP model server:

```sh
go build ./...
go vet ./...
go test -race ./...
```

To run only the S3a worker-MCP unit and end-to-end tests:

```sh
go test -race -v ./internal/harness -run 'TestSessionShop|TestShopWorker'
go test -race -v ./internal/darkpawns -run 'TestNewWorkerAdapter|TestToHarnessShopResult'
go test -race -v ./integration -run 'TestWorkerMCP'
```

### 2. Local Loopback Walkthrough (Private Server + Local Model)

Prerequisites:
- A private loopback Dark Pawns server listening on `127.0.0.1:<DP_PORT>` with a disposable character `<DP_CHAR_NAME>` placed in an open shop listing a loaf of bread.
- A trusted local `dp-play-mcp` executable at an absolute path.
- A local OpenAI-compatible loopback model server (see [model.md](model.md)).

Build all three binaries and select a private database file:

```sh
mkdir -p bin
go build -o bin/pawn ./cmd/pawn
go build -o bin/pawn-mcp ./cmd/pawn-mcp
go build -o bin/pawn-worker ./cmd/pawn-worker

export PAWN_DB="$(mktemp -d)/worker-mcp.db"
```

Start a session matching `DP_CHAR_NAME` and queue one bounded shop (clients may exit immediately):

```sh
START_JSON=$(printf '{"request_id":"s3a-start-1","character_id":"%s"}\n' "$DP_CHAR_NAME" | bin/pawn session.start --json)
echo "$START_JSON"
SID=$(printf '%s\n' "$START_JSON" | jq -r '.session_id')

SHOP_JSON=$(printf '{"session_id":"%s","request_id":"s3a-shop-1","expected_revision":1}\n' "$SID" | bin/pawn session.shop --json)
echo "$SHOP_JSON"
RUN_ID=$(printf '%s\n' "$SHOP_JSON" | jq -r '.run_id')
```

Run the opted-in worker once (or omit `--once` for continuous foreground mode; stop with `Ctrl-C` / `SIGTERM`):

```sh
export PAWN_DP_WORKER=1
export PAWN_DP_MCP=/absolute/path/to/dp-play-mcp
export DP_HOST=127.0.0.1
export DP_PORT=7777
export DP_CHAR_NAME=disposable_mortal
export DP_CHAR_PASS='...'
export PAWN_MODEL_URL=http://127.0.0.1:8080/v1/chat/completions
export PAWN_MODEL_ID=local-model

bin/pawn-worker --once
```

Reattach via CLI (or `bin/pawn-mcp` pointed at the same `PAWN_DB`) and review the audit log:

```sh
printf '{"session_id":"%s"}\n' "$SID" | bin/pawn session.attach --json
printf '{"session_id":"%s","after":0}\n' "$SID" | bin/pawn session.events --json
printf '{"run_id":"%s"}\n' "$RUN_ID" | bin/pawn review --json
```

## Explicit Limitations

- **Not distributed exactly-once**: SQLite transactions provide at-most-once execution attempts within a single private database, **not** distributed atomicity with the game server. A crash, disconnect, or manual stop after `shop.purchase_pending` leaves the true game-server spend state unknown.
- **Unavoidable decision-accounting unknowns**:
  - **Worker crash between `shop.claimed` and `shop.purchase_pending`/finalization**: Because no SQLite transaction is held across child-process, game, or model I/O, an abrupt worker crash (`SIGKILL`, power loss) while `shop_jobs.status == "claimed"` leaves `run.decisions: 0` in SQLite (and `session_stopped_in_flight` if manually stopped). Whether a model request was dispatched before the crash cannot be determined from SQLite alone (whereas a live worker racing with `session.stop` while `claimed` finalizes `shop.blocked` with exact invocation evidence at the `beforeBuy` fence).
  - **In-flight model cancellation or transport failure**: Once the local model client checks that the context is live and starts dispatching the HTTP request, it records `model_invoked: true` (`decisions: 1`). On a concurrent cancellation racing with TCP dial/write, `provider_unreachable`, or `provider_timeout`, the harness cannot prove whether the model endpoint accepted or completed inference; counting the dispatched attempt as `decisions: 1` matches `model.attempt` semantics across the harness.
  - **No inference without explicit evidence**: The service never infers `decisions: 1` from `commands`, `model_id`, `buy_sent`, `purchase_pending`, or `status: "succeeded"`. Custom/injected adapters must supply explicit invocation evidence (`ModelInvoked` / `PreBuyDecisionEvidence`) for `run.decisions` to increment.
- **No fabricated receipts or automatic recovery**: After a crash in `claimed`/`purchase_pending` or any `shop.unknown` event, `pawn-worker` never retries automatically and `session.shop` refuses new automatic spending. Inspect the actual character in-game before authorizing a fresh database/session.
- **Single operator, character, and loopback endpoint per DB**: There is no multi-tenant isolation, authentication, or database encryption. Another controller or process using a different database or `PAWN_DP_RUN` journal is not coordinated by this SQLite file.
- **One bounded shop task only**: `session.shop` only executes the fixed `buy bread` sequence in `internal/darkpawns`. It does not navigate to a shop, earn gold, handle general play, or accept caller-supplied commands.
- **Bounded polling**: Continuous mode polls SQLite with 25ms–200ms backoff rather than OS-level push IPC.

### Reconnecting a disposable character

Check the character's actual location before the handoff. A refused `quit` followed by a dropped connection leaves the character in the world. A reconnect takes over that character in place. Changing the saved login room alone will not move it. An accepted safe quit can replace the saved room, and forcing a logout outside a safe room can cost the character its equipment.

With Dark Pawns build `5f7ac826`, a fresh login with empty inventory can return an MCP inventory marked known and fresh with no `value`. The server sent an empty list in a local probe, but the client omitted the empty slice when encoding JSON. The worker requires an explicit list before spending. It blocks with `incomplete_gmcp_state` if the value is missing. Keep missing inventory distinct from an explicit `[]` when diagnosing blocked jobs.
