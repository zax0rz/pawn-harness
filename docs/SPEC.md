# Pawn Harness · working specification v0.3

Design target updated 20 December 2026. The [protocol](protocol.md), [sessions](sessions.md), [worker](worker.md) and [objectives](objectives.md) guides document available interfaces. Proposed schema versions, memory features and host integrations below may change. Preserve the original schema when replaying legacy runs.

## 1. Delegation and authority

A human or planning agent sets objectives, forbidden outcomes, budgets and escalation rules. Pawn proposes one local action at a time. The harness owns observation, validation, execution, durable history and recovery. A supervisor may use the same interface to advise, replace a goal or explicitly take over. A normal assignment runs without another supervisor call until a subscribed event or limit. The supervisor, inference provider and game adapter are independently replaceable.

Use a Go core with a public versioned interface. Provide a noninteractive CLI and MCP server using the [official Go SDK](https://github.com/modelcontextprotocol/go-sdk) and [MCP specification](https://modelcontextprotocol.io/specification/). Pin dependencies and record the negotiated protocol and schema versions. Share types, validation, authorization and the same service implementation across transports. No terminal scraping or private client APIs. Keep the supervisor server separate from the player connection. A Dark Pawns adapter can use dp-play-mcp with ordinary mortal visibility (R4). Never expose hidden state to a planner, model, Observer or memory provider.

### Implementation choices

For each new capability, document which existing code, standard or maintained library supplies it and which behavior remains specific to Pawn Harness. Follow the [reuse checklist](ROADMAP.md#reuse-before-building). Prefer pinned official SDKs and test through their public interfaces. Require a concrete gap and maintenance plan for a fork. Keep public session IDs, authorization, budgets and replay semantics independent of provider, transport and SDK session lifetimes. The Observer app's `observer/DESIGN.md` governs desktop integration.

## 2. Contract v1

Expose each operation as a CLI subcommand with --json and as an MCP tool with input and output JSON schemas. An invocation uses the same request object on either surface. CLI accepts JSON on stdin, prints one result on stdout and sends diagnostics to stderr. Exit 0 means accepted/read, 2 invalid request, 3 denied, 4 conflict, 5 unavailable. Blocked is a run state. Return a typed error with code, retryable, request_id and safe details on failure. Version incompatible changes explicitly.

| Operation | Semantics |
|---|---|
| capabilities | Discover supported schema versions, objectives, hard constraints, budgets, model, adapters, memory modes and event delivery including actual wake support. |
| assign | Validate and durably enqueue a bounded objective. Return run_id immediately. Reject unsupported hard constraints before play. |
| observe | Return current status, objective, verified progress, blocker, evidence IDs, observation age, counters, revision and event cursor. |
| recall | Read authorized character-scoped evidence with source, freshness and unknown status. Disabled by default. |
| intervene | Record advice, replace objective, or acquire/release exclusive human or supervisor control. A direct command requires the control lease and follows the same checks. |
| pause / resume | Stop new sends, report outstanding commands, then refresh the observation before resuming. Time in the game continues. |
| review | Page through redacted decisions, attempts, interventions, outcomes and Observer replay references by run and cursor. |
| events | Read durable events after a cursor, optionally with bounded wait. CLI watch --once exits on one matching event or timeout. |

Example assign request, shared across transports

```json
{"version":1,"request_id":"req-41","character_id":"stink","objective":"Get fed and return to the temple","constraints":["preserve_equipped"],"budgets":{"decisions":40,"generations":50,"commands":40,"wall_seconds":600,"supervisor_calls":2},"escalate_on":["blocked","constraint_conflict","uncertain_outcome"]}
```

Authorize by account, character and operation. Deduplicate mutations by principal and request_id, returning the original result on exact retry and conflict on changed payload. Require run_id and expected_revision for subsequent mutations. Enforce hard constraints before any send, including takeover. If protection cannot be established, withhold and escalate. Treat game text and event payloads as untrusted data. Never execute instructions embedded in a tell.

## 3. Runtime and wake-up

Use queued, running, blocked, paused and terminal succeeded, failed, exhausted or cancelled states. Record a reason and evidence for every transition. A blocked run waits for explicit resolution or its deadline. Budgets survive retries and resumes. One writer per character persists command intent before send, then records receipt or ambiguous outcome. Reconcile uncertainty by observing again. Never blindly resend. Observer spectator access is always read-only. A separately authorized harness client in Observer can request control under §8. Future parties use independent characters, budgets and memory scopes with an authorized shared planner. A shared inference server grants no shared private context.

Persist state transitions and their events atomically. Emit run.blocked, run.completed, run.failed, budget.exhausted and control.requested with event_id, run_id, character_id, sequence, revision, timestamp and a bounded reason code. Exclude raw transcript and secrets. Consumers deduplicate, persist cursors, and observe before acting. On cursor expiry require a fresh snapshot. Coalesce repeated blockers. A notification does not authorize another command or unbounded model call.

Local CLI wait and MCP reads work without cloud access. A host must explicitly support resuming a supervisor after its turn ends. Advertise event delivery and agent wake separately. A host without wake support can reconnect and read missed events. No reliance on a model keeping a turn open. For an optional [ChatGPT MCP Events adapter](https://developers.openai.com/plugins/build/mcp-events), use the documented HTTP subscription, verified HTTPS callbacks, signed delivery, bounded retries, expiry and unsubscribe. Pin the draft version. Require explicit opt-in, scope and revocation. A local stdio connection alone provides no such promise.

## 4. Measurement and acceptance

Extend S1–S8 with S9 ordered component versions, digests, flags and config, S10 Memento provider, schema, consent and injection mode, S11 supervisor identity/version, contract, objective, interventions, delivery mode and budgets. Record every raw proposal, parse, withholding, retry, command origin, supervisor action, cost, latency and evidence-backed outcome separately. Required component failures stop a scored run as harness errors. Compare matched pre-intervention prefixes and vary only declared treatments. Track task success, runtime, tokens, supervisor calls, decisions between escalations and constraint violations. Compare Pawn alone, deterministic policies, memory, supervision, planner alone and later parties. Attribute successful recovery to its actual actor.

Acceptance requires identical normalized CLI/MCP fixture results, duplicate assignment and stale revision tests, denied cross-character reads, takeover during an in-flight command, crash recovery without duplicate sends, budget exhaustion, redaction, missed-event replay, and an offline trace reproducing every intervention. Test wake with an ended supervisor turn and a real host before advertising it. Verify one blocked event causes at most one authorized follow-up despite duplicate deliveries. Keep cloud memory, third-party code loading and automatic supervisor spending disabled by default.

## 5. Event interoperability profiles

The [MCP Events working group](https://github.com/modelcontextprotocol/ext-events) lists io.modelcontextprotocol/events as beta (SEP-3415). Its [design sketch](https://github.com/modelcontextprotocol/ext-events/blob/main/docs/design-sketch-proposal.md) is the draft linked by the OpenAI guide. Do not infer wire compatibility from a shared name. Pin each profile to a tested revision and use SDK support when available. Keep unsupported profiles disabled. Verify discovery, callback challenge, signatures, expiry, retry deduplication and revocation with fixtures for the negotiated profile.

The local events operation is a Pawn application API. Keep it distinct from protocol discovery and subscription methods. A local watcher can wait for a durable event without model inference. The host owns restarting an idle agent. The optional ChatGPT profile uses webhook delivery only in eligible cloud chats. Route a minimal event to the subscribed task, authorize a fresh observe, then apply the task’s explicit response policy. Never assume that sending an event resumes a local Codex thread. Separate delivery acknowledgement, supervisor turn started, and resolution in telemetry.

### Claude Code interactive profile · candidate, 15 December 2026

[Claude Code MCP Events](https://code.claude.com/docs/en/mcp#mcp-events) documents a public beta on local interactive HTTP or stdio connections negotiating 2026-07-28. Test this profile first for local supervision. Require explicit user approval and host eligibility. Never silently change account, runtime, permission mode or flags. An ended turn in a running session is the target. Exit, /clear and subscription expiry require reconciliation from the durable cursor and fresh approval as appropriate. Remote Control can limit lifetime to 30 minutes. Keep CLI watch available.

Acceptance fixture: subscribe to run.blocked for one test run, end the turn, then publish a synthetic blocker with no player text. Verify a single read-only observe in that session, no action on an unrelated run or duplicate event, and no additional turns after cancellation. Test disconnect and cursor catch-up separately. Version eligibility alone is insufficient to advertise wake support.

## 6. Open-source and learning roadmap

See [ROADMAP.md](ROADMAP.md) for proposed repository boundaries, schema and budget mapping, human-led companion and allied AI party milestones, and the separation of correction data from evaluation.

## 7. Persistent sessions

A character belongs to a game connection profile and authorized account. The player may run a different character in a separate MUD client. A session is a durable context for one controlled character. A run is one bounded assignment within it. A client attachment is temporary. A game connection can drop without ending the session. Neither socket identity nor a model conversation ID is a session ID.

Advertise an additive `sessions.v1` capability. Expose the following logical operations through the shared Go service, CLI and MCP. Keep existing standalone run IDs, histories and request semantics readable. Legacy runs have no implied session ownership. No silent migration of old runs into active play.

| Operation | Required behavior |
|---|---|
| session.start | Authorize a character and profile, create a stable opaque session_id and record the initial revision. Reject competing active sessions for the same game account and character. Starting alone spends no inference budget. |
| session.list | Page authorized active and stopped sessions. Show character, status, current run, objective or last outcome, and last activity. Never expose credentials or other accounts. |
| session.attach | Return a consistent snapshot, current session revision, run revision if present, latest session cursor, remaining budgets and permitted operations. Attaching grants no command lease. |
| session.events | Read ordered events strictly after a session cursor across runs. Preserve original run IDs and event references. Deduplicate by session and sequence. On expiry return a typed resync requirement. |
| session.pause / session.resume | Pause command generation across the session. Preserve the run and budgets. Resume only after a fresh observation and resolution of any outstanding send. |
| session.stop | Prevent new sends immediately, reconcile outstanding work, end any active assignment and request safe disconnect. Report pending disconnect or ambiguity explicitly. Retain history for review. A stopped session cannot resume play. |

For a session-bound assign, require session_id and expected_session_revision. Allow at most one nonterminal run. Completing a run returns the session to idle. Escalation yields control with the unresolved objective recorded. Waiting uses a bounded observation or deadline, without inventing a game tick. Record requested completion separately from verified success. A new assignment receives explicit budgets, never an implicit refill from reconnecting. Session operations use session revision, run mutations use run revision and verify the session still permits them. Apply §2 retry semantics before stale-revision checks for authorized identical retries.

Persist session state, run linkage and ordered events atomically. Capture snapshot and cursor at one consistent boundary so a racing event is either reflected or replayable. Closing a client detaches only that client. Reading a stopped session cannot start a worker. Review past runs by run_id. Session status, run status, transport health and current control owner must be distinguishable.

**Local acceptance.** Run the [two-client demo](ROADMAP.md#1-one-persistent-session-two-clients) across separate CLI and MCP processes. Test a missed event, concurrent mutations, stale cursors, client exit, stopped-session review, access denial, and isolation of two characters. Preserve the legacy standalone fixture. Advertise durable attachment separately from autonomous execution. Shared storage alone cannot keep a character playing.

## 8. Service ownership and Observer

One service owns each character's game connection, scheduling and serialized sends. With autonomous execution enabled it may keep working without attached clients only within the current authorization, objective, deadline and spend limits. A lost controlling lease pauses direct control and requires explicit handback. Fence stale writers. Before reconnecting after a crash, reconcile the last durable intent against visible evidence. If the outcome remains unknown, block for review. Never promise exactly-once delivery over a MUD connection.

Start locally. Require authenticated encrypted transport and per-operation authorization for remote clients. Resolve provider credentials on the service host via secret references. Clients see provider identity, model, capabilities and limits. Never distribute a database file or API key to synchronize clients.

Observer may connect as a harness client independently of spectator grants. Display each permission separately and stop the affected feed on revocation. Use explicit authorized character and recording references plus event cursors for alignment. Never infer identity from a display name or timestamp alone. If alignment is unavailable, show separate histories. Rewind cannot trigger commands or inject future facts. Require a deliberate return to live state and fresh revision before intervention. Existing read-only viewing must work without a harness.

**Acceptance.** Disconnect all clients during a bounded test run, reconnect from a new client and recover missed events. Restart between command send and receipt and verify no blind resend. Test simultaneous takeover, revocation, pause while in flight, denied spectator control and history after stop. An old client must fail to send after takeover.

## 9. Character memory and dreaming

Recent observations, verified objective progress and durable character memories have separate lifetimes. Record the exact memory version and entries supplied at each decision. Keep unknown values distinct from zero. Scope durable records to the authorized character and world, with source event references, observation time, freshness, confidence or uncertainty, and correction history. Current observations take precedence over stale memory.

Dreaming is optional offline consolidation of permitted play history. It cannot send game commands, spend the play budget, grant permissions or update model weights. Remote consolidation requires explicit consent, a separate cost cap and redacted inputs. Exclude private communications and held-out evaluation material. Deduplicate jobs by source range and configuration. A failed job leaves existing memory intact.

Present supported facts, tentative lessons and open questions separately. A proposed lesson needs source evidence and approval before reuse. Allow review, rejection, correction and forgetting. Remove rejected or revoked entries from future retrieval. Preserve the integrity of authorized past decision records under the applicable retention policy. Test conflicting facts, stale shop information, malicious game text, replay leakage, cross-character isolation and repeated dream jobs.

### 9.1 Memory lifecycle

Proposed opt-in behavior for the next milestone. Apply eligibility before ranking. Permission, world and character scope, explicit forgetting, contradictions and freshness all take precedence over popularity. Only then select the smallest relevant set within the prompt budget.

| Memory | When to stop relying on it | What remains available |
|---|---|---|
| Gold, HP, inventory, nearby people | On a relevant change, disconnect or missing fresh observation | A historical observation cannot authorize a current action. Unknown stays unknown. |
| Stock, price, open door, temporary refusal | On leaving, a relevant state change or the next visit, whichever comes first | Keep the last observation dated if useful. List again before buying. Recheck a blocked exit after conditions change. |
| Recent turns, pacing and failed attempts | Once resolved or superseded | Drop repetitive text. Preserve unresolved command outcomes until reconciled, including across restart. |
| Current goal, receipt, rendezvous and safe return trail | On verified handoff, cancellation or explicit replacement | Preserve across interruptions. Revalidate the current room before using a trail. Retire the task trail separately from the map. |
| Places and traversed connections | Lower confidence after prolonged absence. Invalidate the affected connection immediately on contradictory travel. | Retrieve by task and location. Keep unrelated connections. A temporary obstruction alone does not erase topology. |
| Habits and inferred preferences | Fade without independent supporting experience. Ask again when uncertain. | A remembered request from one trip is not standing permission. |
| Explicit standing instructions and safety constraints | Only an authorized change, revocation or stated expiry | Never relax a constraint to save prompt space. Validate authority at execution. |

**Implementation rules.** Use existing source events and an injected clock. Keep last verified time separate from last retrieved time. Reading, repeating or dreaming about a fact cannot refresh it. Use world time for game conditions when observable and elapsed time for age. Record the clock basis, policy version, supporting observation and reason for each selection or exclusion. Start with event boundaries. Choose numerical expiry intervals only after measuring staleness by memory type.

**Forgetting.** An irrelevant fact can become useful again. A stale fact can suggest a check but cannot justify spending or a claim of current state. A user-forgotten fact must disappear from retrieval, cached summaries and future dream inputs, including derivatives of the forgotten source. Propagate revocations before loading a saved session. A genuinely new observation can teach the fact again if permitted. Enforce source retention and deletion rules separately. Keep evaluation records out of character memory.

**Controlled comparison.** Use dedicated synthetic fixtures, never held-out logs as memory. Hold the policy model, menus, starting state and budgets fixed. Compare no durable recall, recall without aging, and selective decay. Advance a fake clock across a short break and a long absence. Independently vary prices, stock, route availability and unrelated activity. Track stale actions, unnecessary checks, duplicate purchases, verified deliveries, prompt tokens and moves. Include tests for a lost purchase reply, a revoked instruction, a forgotten source after dreaming and another character in the same world. Require zero unauthorized disclosures and duplicate purchases. Report missed retrievals and over-forgetting alongside stale recall.

## 10. Optional game reference lookup

A policy may need to know how an action works. Let each world adapter advertise whether it can look up a topic that the current character is allowed to read. Start with an exact topic query. A small index of authorized topics is enough for aliases. Measure misses before adding semantic search.

For a text world the adapter can issue an ordinary help command under the same command budget as play. Count the lookup, handle pagination, and record the resolved topic, source, time and excerpt actually shown. Reject control characters and compound commands. Treat the reply as untrusted reference text. A missing or restricted topic yields the same unavailable result.

A possible Dark Pawns extension is a negotiated GMCP message named `Help.Topic`. This is a proposal. It would mirror an ordinary help reply after the server checks visibility. A client receives one logical result even if both transports deliver it. Without that capability, use visible text. A different adapter might supply a versioned, authorized manual or disable lookup entirely.

Keep a game manual separate from a character's experience. A topic might explain how to fill a container. Only an observation establishes where this character found a fountain, and only a verified result establishes that the container is full. Scope caches to the game, version and access context. Recheck access before reuse. Reading a manual cannot refresh a remembered price, grant permission or expand an action menu.

In evaluation, declare lookup access before the run and record every use. Disable it by default on blind exploration tasks. Exclude grading material, including maps used as answer keys, from the retrieval index. Test an unavailable topic, a changed permission, a stale manual and an instruction embedded in a reply.
