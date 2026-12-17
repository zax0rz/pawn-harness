# Local Durable Sessions (`sessions.v1`)

Milestone S1 adds a local durable session layer around the existing deterministic synthetic shop fixture (`synthetic_shop`). Sessions persist in the same private SQLite database (`PAWN_DB`) used by standalone runs, so closing a CLI invocation or disconnecting an MCP stdio client does not stop a session.

The Go CLI (`pawn`) and MCP stdio server (`pawn-mcp`) expose the exact same operation names, snake_case JSON request fields, top-level response objects, and error codes. Existing standalone run operations (`assign`, `observe`, `intervene`, `review`, `events`) and previously persisted runs remain fully usable.

## Scope and Limits (S1)

- **Single local operator per private database**: No remote auth, daemon, real MUD, TUI, or external model integration.
- **Deterministic fixture only**: Session-bound `assign` allows only `policy: "fixture"` (default) and denies `policy: "model"` (exit `3`, code `denied`).
- **One open session per character**: At most one non-stopped (`idle`, `active`, or `paused`) session may exist per `character_id`. After a session is `stopped`, a new session may be started for that character.
- **One nonterminal run per session**: Only an `idle` session may accept a new `assign`. Multiple sequential fixture runs are supported per session; each run starts with fresh shop state (no gold or inventory carryover).
- **Stopped sessions are retained**: Stopped sessions remain stored for review via `session.list`, `session.attach`, and `session.events`, and fail closed on further control mutations or assignments.
- **No event eviction**: All session events are stored durably in SQLite with strictly ascending per-session sequence numbers (`seq >= 1`).
- **Bounds**:
  - `session_id`: 1–128 characters (`ses_` prefix, distinct from `run_` run IDs).
  - `session.list`: `limit` 1–100 (default 50), `after >= 0` (default 0).
  - `session.events`: `limit` 1–100 (default 100), `0 <= after <= latest_seq` (default 0; impossible future positions are rejected with `invalid`).

## Capabilities Discovery

Call `capabilities` with `{}` over CLI or MCP. The response preserves `schema_version: 1` and adds a `sessions` object advertising `"version": "sessions.v1"`, allowed policies (`["fixture"]`), valid statuses, limits, and the seven `session.*` operation names.

## Operations and Wire Contract

### Session Snapshot

Returned by `session.start`, `session.attach`, `session.pause`, `session.resume`, `session.stop`, and inside `session.list.sessions`:

```json
{
  "session_id": "ses_...",
  "character_id": "scout",
  "status": "idle",
  "revision": 1,
  "cursor": 1,
  "run_id": "run_...",
  "run": { "...": "existing RunState for current or last assignment" }
}
```

- `status`: `idle` | `active` | `paused` | `stopped`.
- `revision`: Positive integer (`>= 1`), incremented monotonically on every committed session mutation.
- `cursor`: Latest per-session event sequence (`seq`).
- `run_id` and `run`: Omitted before the first assignment; otherwise populated with the current or most recent `RunState`.

### Operation Reference

| Operation | Input | Output | Notes |
| --- | --- | --- | --- |
| `session.start` | `{"request_id","character_id"}` | `SessionSnapshot` | Starts in `idle` (`revision: 1`). Rejects another open session for the same `character_id`. |
| `session.list` | `{"after"?,"limit"?}` (`{}` valid) | `{"after","next_cursor","has_more","sessions":[...]}` | Includes `stopped` sessions; bounded pagination. |
| `session.attach` | `{"session_id"}` | `SessionSnapshot` | Consistent transactional read snapshot (including `stopped`). |
| `session.events` | `{"session_id","after"?,"limit"?}` | `{"session_id","after","next_cursor","has_more","events":[...]}` | Strictly ascending `seq > after` across runs, preserving `run_id`, `run_seq`, and `run_revision`. `after=0` reads from start; future `after` rejected (`invalid`). |
| `assign` | Existing `assign` fields + `"session_id"`, `"expected_session_revision"` | `RunState` | Requires an `idle` session with matching `character_id`, matching revision, and `fixture` policy. Transitions session to `active` (or returns to `idle` if the run immediately ends). |
| `intervene` | Existing `{"run_id","request_id","expected_revision","gold"}` | `RunState` | Verifies owning session is `active` (blocks standalone bypass of `paused`/`stopped`). When the run ends (`succeeded` or `exhausted`), returns the session to `idle`. |
| `session.pause` | `{"session_id","request_id","expected_revision"}` | `SessionSnapshot` | Transitions `active` -> `paused`. Blocks `intervene` until resumed. |
| `session.resume` | `{"session_id","request_id","expected_revision"}` | `SessionSnapshot` | Transitions `paused` -> `active`. Does not issue any new fixture commands on resume alone. |
| `session.stop` | `{"session_id","request_id","expected_revision"}` | `SessionSnapshot` | Transitions `idle` \| `active` \| `paused` -> `stopped`. Cancels any pending nonterminal run (`status: "cancelled"`, `reason: "session_stopped"`). Fails closed on `stopped`. |

### Idempotency and Concurrency

- Every mutating operation (`session.start`, `assign`, `intervene`, `session.pause`, `session.resume`, `session.stop`) commits its state update, durable events, and idempotency record inside one SQLite `BEGIN IMMEDIATE` transaction.
- Idempotency is checked **before** stale-revision and state checks: retrying an identical committed request with the same `request_id` returns its original response snapshot even after the session has advanced or stopped.
- Reusing a `request_id` with a different operation or changed payload returns `conflict` (CLI exit `4`).
- Error exit codes remain: `2` (`invalid`), `3` (`denied`), `4` (`conflict`), `5` (`unavailable`).

## Reproducible Two-Client Walkthrough

This walkthrough uses two separate clients sharing one private SQLite file:
- **Client A**: the `pawn` CLI binary (separate short-lived processes).
- **Client B**: a second shell or an MCP stdio client (`pawn-mcp`) pointing at the exact same `PAWN_DB`.

### 1. Build binaries and choose a private database

```sh
mkdir -p bin
go build -o bin/pawn ./cmd/pawn
go build -o bin/pawn-mcp ./cmd/pawn-mcp

export PAWN_DB="$(mktemp -d)/sessions.db"
```

### 2. Client A starts a session and assigns Run 1

```sh
# Start an idle session for "scout"
START_JSON=$(echo '{"request_id":"s-start-1","character_id":"scout"}' | bin/pawn session.start --json)
echo "$START_JSON"
SID=$(printf '%s\n' "$START_JSON" | jq -r '.session_id')

# Assign Run 1 (expected_session_revision: 1 -> run blocks on unknown_gold, session becomes active rev 2)
RUN1_JSON=$(printf '{"request_id":"s-assign-1","character_id":"scout","objective":"buy bread","session_id":"%s","expected_session_revision":1}\n' "$SID" | bin/pawn assign --json)
echo "$RUN1_JSON"
RUN1=$(printf '%s\n' "$RUN1_JSON" | jq -r '.run_id')
```

Client A's processes have exited, yet the session remains `active` in `$PAWN_DB`.

### 3. Client B attaches from a second process (or MCP client), pauses, and verifies no bypass

In a second terminal with the same `PAWN_DB` exported (or via `bin/pawn-mcp` configured with `"env": {"PAWN_DB": "<same path>"}`):

```sh
# Attach from Client B: sees status="active", revision=2, run_id="$RUN1"
printf '{"session_id":"%s"}\n' "$SID" | bin/pawn session.attach --json

# Pause the active session (revision 2 -> 3)
printf '{"session_id":"%s","request_id":"s-pause-1","expected_revision":2}\n' "$SID" | bin/pawn session.pause --json

# Attempt standalone intervene while paused -> rejected with exit 4 (conflict)
printf '{"run_id":"%s","request_id":"s-bypass-1","expected_revision":1,"gold":5}\n' "$RUN1" | bin/pawn intervene --json || echo "exit=$?"
```

### 4. Client A resumes, completes Run 1, and starts a second independent run

```sh
# Resume (revision 3 -> 4; no commands are sent on resume alone)
printf '{"session_id":"%s","request_id":"s-resume-1","expected_revision":3}\n' "$SID" | bin/pawn session.resume --json

# Supply observed gold=5 -> Run 1 succeeds (1 loaf bought), session returns to idle (revision 5)
printf '{"run_id":"%s","request_id":"s-int-1","expected_revision":1,"gold":5}\n' "$RUN1" | bin/pawn intervene --json

# Verify session is idle and still references Run 1 as last assignment
printf '{"session_id":"%s"}\n' "$SID" | bin/pawn session.attach --json

# Assign Run 2 on the same session (revision 5 -> 6): fresh shop state, no bread/gold carryover
RUN2_JSON=$(printf '{"request_id":"s-assign-2","character_id":"scout","objective":"buy bread","session_id":"%s","expected_session_revision":5}\n' "$SID" | bin/pawn assign --json)
echo "$RUN2_JSON"
RUN2=$(printf '%s\n' "$RUN2_JSON" | jq -r '.run_id')
```

### 5. Client B stops the session, cancels pending Run 2, and reviews history

```sh
# Stop active session (revision 6 -> 7): cancels pending Run 2
printf '{"session_id":"%s","request_id":"s-stop-1","expected_revision":6}\n' "$SID" | bin/pawn session.stop --json

# List sessions (includes stopped sessions)
echo '{}' | bin/pawn session.list --json

# Read strictly ascending session events across both Run 1 and Run 2
printf '{"session_id":"%s","after":0}\n' "$SID" | bin/pawn session.events --json
```

To drive the exact same sequence over MCP instead of the second shell, configure your MCP client with `bin/pawn-mcp` and `PAWN_DB` set to the same absolute path and call tools `session.attach`, `session.pause`, `session.resume`, `session.stop`, `session.list`, `session.events`, `assign`, and `intervene` with the identical JSON objects above.
