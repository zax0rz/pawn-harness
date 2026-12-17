# Local Background Worker (`background.v1`)

Milestone S2 adds an opt-in local background worker (`pawn-worker`) on top of durable sessions (`sessions.v1`) and the deterministic synthetic shop fixture (`synthetic_shop`). Independent CLI (`pawn`), MCP stdio (`pawn-mcp`), and worker (`pawn-worker`) processes share only a single private SQLite database (`PAWN_DB`), allowing queued synthetic shop observations to be processed automatically with zero attached clients.

All S1 standalone and session behaviors remain unchanged by default. Background execution is strictly opt-in per assignment.

## Capabilities Discovery

Call `capabilities` with `{}` over CLI or MCP. The response preserves `schema_version: 1`, existing operations, and `sessions.v1`, and additively includes a `background` object advertising `"version": "background.v1"`, `"opt_in_only": true`, `"session_bound": true`, `"allowed_policies": ["fixture"]`, and the integer `fixture_gold` range (`0`..`1000000`).

## Wire Contract (`assign` opt-in field)

Session-bound deterministic fixture assignments accept an optional `background` object identically over CLI and MCP:

```json
{
  "request_id": "bg-assign-1",
  "character_id": "scout",
  "objective": "buy bread",
  "session_id": "ses_...",
  "expected_session_revision": 1,
  "background": {
    "fixture_gold": 5
  }
}
```

- `background.fixture_gold`: Required integer in `0..1000000` whenever `background` is provided (`0` is valid and exercises known-shortfall semantics).
- **Single delayed observation, not an instruction to buy or new budget**: `assign` executes normally, charges decision `1` (`status: "blocked"`, `reason: "unknown_gold"`, `commands: 0`), persists the pending observation atomically in the same SQLite transaction, and returns immediately without running the observation inline.
- **Validation**: Invalid values (missing, negative, `> 1000000`, non-integer, unknown fields) and standalone (no `session_id`) usage are rejected with `invalid` (CLI exit `2`). External/model policies (`policy: "model"`) with `background` are rejected with `denied` (CLI exit `3`).
- **Idempotency**: Legacy requests without `background` keep their exact canonical request hash. Exact retries of a background assignment return the original blocked `RunState` without enqueueing a duplicate observation; changing `fixture_gold` or omitting `background` under the same `request_id` returns `conflict` (CLI exit `4`).

## Worker Binary (`cmd/pawn-worker`)

- `PAWN_DB` is **required** (fails closed with exit `2` if unset or empty).
- `pawn-worker` (no arguments): runs continuously in the foreground with zero attached clients, using bounded idle waits (no hot polling), and exits `0` cleanly on `SIGTERM` or `SIGINT`.
- `pawn-worker --once`: drains all currently eligible pending observations and exits `0` (including when the queue is empty or only paused sessions have pending observations).
- No network sockets, TCP servers, or sensitive state logging.

### Transaction, Concurrency, and Suppression Rules

- **Single SQLite transaction**: Each observation is consumed inside one `BEGIN IMMEDIATE` transaction that rechecks active session status, run ownership, fixture policy, run revision, unknown-gold state, and decision budget before applying the observation, recording events, updating the session, and marking the observation `consumed`.
- **At most once per local run**: Concurrent `pawn-worker` processes serialize on SQLite `BEGIN IMMEDIATE`; a crash or rollback before `COMMIT` leaves the observation `pending` for retry after restart, and once committed a restart will never reapply it.
- **No user-collidable internal request IDs**: Worker transitions do not write to `idempotency_keys`.
- **Pause/resume**: Paused sessions are skipped without mutating the queued observation; `session.resume` makes the pending observation eligible again without executing commands inline.
- **Permanent suppression**: `session.stop` or any manual `intervene` (including a manual `gold: 0`) permanently suppresses the pending background observation.
- **Guard and budget semantics**: Existing fixture guard and decision budget rules apply unchanged (`fixture_gold: 0` or `< 2` withholds with `insufficient_gold` and does not retry automatically; reaching `max_decisions` exhausts the run; completed or exhausted runs return the session to `idle`).
- **Attribution**: Automatic consumption records a separate `worker.observation` event (`actor: "worker"`, `data.origin: "worker"`, carrying `run_id`) exactly once on consumption alongside ordinary run review and session events. Automatic observations are never attributed to `supervisor` / `supervisor.observed`.

## Copyable CLI + Worker Walkthrough

### 1. Build binaries and create a private database

```sh
mkdir -p bin
go build -o bin/pawn ./cmd/pawn
go build -o bin/pawn-mcp ./cmd/pawn-mcp
go build -o bin/pawn-worker ./cmd/pawn-worker

export PAWN_DB="$(mktemp -d)/worker.db"
```

### 2. Start a session, queue an opted-in background assignment, and close all clients

```sh
START_JSON=$(echo '{"request_id":"w-start-1","character_id":"scout"}' | bin/pawn session.start --json)
echo "$START_JSON"
SID=$(printf '%s\n' "$START_JSON" | jq -r '.session_id')

ASSIGN_JSON=$(printf '{"request_id":"w-assign-1","character_id":"scout","objective":"buy bread","session_id":"%s","expected_session_revision":1,"background":{"fixture_gold":5}}\n' "$SID" | bin/pawn assign --json)
echo "$ASSIGN_JSON"
RUN_ID=$(printf '%s\n' "$ASSIGN_JSON" | jq -r '.run_id')
```

At this point all CLI processes have exited (`status: "blocked"`, `reason: "unknown_gold"`, `decisions: 1`, `commands: 0`) and zero clients are attached.

### 3. Run the worker with zero clients attached

Run one drain pass:

```sh
bin/pawn-worker --once
```

Or run the continuous foreground worker in its own terminal (stop cleanly with `Ctrl-C` or `SIGTERM`):

```sh
bin/pawn-worker
```

### 4. Reattach (via CLI or `bin/pawn-mcp`) and review the completed run

```sh
# Session is now idle with the completed purchase (1 bread, 3 gold remaining, 1 command)
printf '{"session_id":"%s"}\n' "$SID" | bin/pawn session.attach --json

# Inspect full run audit trace (contains worker.observation, command.sent, run.completed; no supervisor.observed)
printf '{"run_id":"%s"}\n' "$RUN_ID" | bin/pawn review --json

# Inspect per-session event stream (contains exactly one worker.observation with run_id and session.idle)
printf '{"session_id":"%s","after":0}\n' "$SID" | bin/pawn session.events --json
```

To inspect the same database over MCP instead of CLI, configure your MCP client with `bin/pawn-mcp` and `"env": {"PAWN_DB": "<same absolute path>"}` and call `session.attach`, `review`, and `session.events` with the same JSON payloads.

## Limitations (S2)

- **Local synthetic shop only**: Only the offline deterministic `synthetic_shop` fixture is supported. External models, live games, credentials, TCP/HTTP daemons, UIs, and paid services are out of scope.
- **Single operator per private SQLite file**: SQLite serves as a local queue for one trusted operator on one machine; there is no tenant isolation, authentication, or encryption.
- **Local SQLite atomicity only (not network exactly-once)**: Single-transaction SQLite atomicity guarantees at-most-once state and command transitions inside the local synthetic fixture database. It does **not** claim or provide distributed/network exactly-once delivery for future remote game or external API adapters.
- **Single delayed observation per assignment**: `background.fixture_gold` configures at most one delayed synthetic observation per run; shortfalls (`0` or `< 2`) are not automatically retried and require manual supervision if budget remains.
- **Bounded polling**: Continuous mode uses bounded SQLite polling (25ms–200ms backoff) rather than OS-level push notifications or cross-process IPC.
