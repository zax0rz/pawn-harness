# Local contract v1

Use one JSON object per CLI invocation. The same fields are MCP tool arguments. Each command that changes state commits its updated snapshot, ordered events and retry result together in SQLite. This fixture is for a trusted user on one machine. A character ID labels an isolated run and does not authenticate the caller or link separate runs.

## Example conversation

1. Call `capabilities` with `{}` to check the fixture and limits.
2. Call `assign` with `{"request_id":"a","character_id":"scout","objective":"buy bread","max_decisions":3}`. This spends one decision. The status is `blocked`, the reason is `unknown_gold`, and commands are zero.
3. Call `observe` with `{"run_id":"RUN"}`, replacing RUN with the returned ID. Read the current revision before any intervention.
4. Call `intervene` with `{"request_id":"b","run_id":"RUN","expected_revision":1,"gold":0}`. The status remains blocked with `insufficient_gold`. A missing or negative balance would instead reject the request.
5. Call `intervene` with `{"request_id":"c","run_id":"RUN","expected_revision":2,"gold":5}`. The fixture records one purchase, a balance of three and one loaf. The status is `succeeded`.
6. Call `review` with `{"run_id":"RUN"}` to inspect the final snapshot and ordered events.

The decision budget is 1–10, default 3. A hold at the last decision exhausts the run. Success on that last decision still counts. Exhausted and succeeded runs are terminal. The only supported objective is `buy bread`.

## Retry and resume

Request IDs are shared across mutations within a database. After an ambiguous response, repeat the original request with the same ID. A valid retry returns the snapshot produced at that time, even if the run has advanced. Use `observe` for current state. Reusing an ID for a different operation or payload, or acting from a stale revision, results in a conflict.

Read `events` with `{"run_id":"RUN","after":0,"limit":25}`. Save `next_cursor` after processing the page. Request the next page with that value as `after`. The limit is 1–100. Sequence numbers belong to a run. Consumers should deduplicate by run and sequence. An empty page has an empty array and preserves the cursor.

## Errors

The CLI prints JSON on stdout. Status zero means the operation completed, including a normal hold. Errors have an `error` object with `code` and `message`. Exit statuses are 2 for invalid input, 3 for a denied objective, 4 for conflict and 5 for storage unavailable. MCP clients should check protocol errors and the tool error flag before reading structured results.

Without `PAWN_DB` the database is in the platform user configuration directory under `pawn-harness/state.db`. Use a private directory. The database persists until the owner removes it. It is a local fixture store with no encryption or tenant isolation.

## Optional inference

`assign` accepts `policy` set to `fixture` (default), `model` (local) or [`gemini`](gemini.md) (remote). Query `capabilities` for policy configuration. Only the scripted fixture is deterministic by contract. A successful configuration check does not establish provider availability. See [model setup](model.md) for the endpoint, sample supervisor and concurrency limits.
