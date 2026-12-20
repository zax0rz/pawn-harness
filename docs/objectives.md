# Ordered objectives (`objectives.v1`)

An objective is an ordered list of legs bound to one durable session. Each leg names a place the character must be observed in. The harness verifies arrival from game observations only. A policy proposal, a sent command or a policy's claim of arrival never completes a leg. The objective finishes only when someone explicitly asks it to finish and every leg already has evidence.

The manager knows nothing about bread, shops, a particular map or a route. It stores legs, budgets, command intents and evidence. A navigation adapter supplies observations. A policy supplies choices. The harness keeps them apart.

## Model

| Field | Meaning |
|---|---|
| `objective_id` | Stable opaque `obj_` ID. The same ID is used by CLI, MCP and the worker. |
| `session_id` | Owning session. While the objective is open the session is `active` and accepts no `assign` or `session.shop`. |
| `legs[]` | Ordered `{label, target}`. `target` has `room_id` and optional `room_name`. Every supplied field must match an observation. A same-name room with a different `room_id` never matches. |
| `current_leg` | Index of the first leg without evidence. Equals `len(legs)` when every leg has evidence. |
| `legs[i].evidence` | `{observation_seq, room_id, room_name, observed_at, step}` of the observation that satisfied the leg. Absent until verified. |
| `budget` | `{max_steps, max_commands}`. A step is one policy decision cycle, including a hold. A command is one durable send reservation. |
| `used` | `{steps, commands}` charged from the durable ledger. |
| `status` | `active`, `paused`, `completed`, `stopped`, `exhausted`. `reason` says why. |
| `pending` | The command intent that was reserved but not yet reconciled, if any. |
| `finish` | `{requests, rejected}`. Requests before all legs have evidence are recorded and rejected. |
| `last_observation` | Latest accepted observation: `seq`, `room_id`, `room_name`, `exits[]`. |
| `history` | Chronological reconciled moves `{from_name, direction, to_name, outcome}` (last 64 kept, last 16 shown to the policy). |
| `uncertain` | Set when the objective ended with an unreconciled intent. The command may or may not have reached the world. |
| `driver_lease_until` | Expiry of the current driver's step lease, if a step is in progress. |

Legs are verified in order. Moving into a later leg's room while an earlier leg is current is recorded as `objective.out_of_order` and earns no credit. Standing in the start room that is also the final leg does not count. A leg may repeat a room from an earlier leg, so a round trip ends with the start room as its last leg.

## Operations

All mutations take `request_id` and `expected_revision` (objective revision; `objective.start` takes `expected_session_revision`). Exact retries return the original result. A changed payload under the same `request_id` returns `conflict`. Exit codes match the rest of the CLI: 0, 2 invalid, 3 denied, 4 conflict, 5 unavailable.

| Operation | Input | Result |
|---|---|---|
| `objective.start` | `session_id`, `request_id`, `expected_session_revision`, `legs`, `budget` | `ObjectiveSnapshot`. Session goes `idle` → `active`. |
| `objective.attach` | `objective_id` | `ObjectiveSnapshot` (read only). |
| `objective.pause` / `objective.resume` / `objective.stop` | `objective_id`, `request_id`, `expected_revision` | `ObjectiveSnapshot`. Stop is terminal and returns the session to `idle`. A stop with an unreconciled intent records `uncertain: true`. |
| `objective.finish` | `objective_id`, `request_id`, `expected_revision` | `ObjectiveSnapshot`. Supervisor finish. Completes only when every leg has evidence and no intent is unreconciled. Otherwise records `objective.finish_rejected` and leaves the objective open. |

`session.stop` stops the open objective too. `session.pause` blocks worker steps exactly like `objective.pause`. Events are appended to the session log, so `session.events` shows the whole history across objectives and runs.

## Worker protocol

`(*Service).ObjectiveStep` runs one step against a `NavAdapter` and a `NavPolicy`. `RunObjective` loops it.

0. **Lease.** Take the objective's step lease (default 2 minutes). Another driver holding an unexpired lease gets `busy` and does nothing. Every later write in the step checks that this driver still holds the lease token, so a driver whose lease was taken over after expiry cannot record an observation or reserve a command. Its proposal is recorded as `objective.withheld` with `lease_lost`, uncharged. The lease is released at the end of the step, or immediately when the step itself ends the objective. Reserving a command renews the lease, and `Send` runs with a deadline at three quarters of the renewed lease, so no other driver can take over while the command may still be in flight. A send result that still arrives after another driver reconciled the intent is recorded as `objective.command_late`. This prevents one driver's observation, taken before another driver's send, from reconciling that send. While the most recent objective's driver lease is live, `objective.start`, `assign` and `session.shop` on that session return `conflict`, even after `objective.stop`.
1. **Reconcile.** If an intent is pending from a crashed worker, do not resend. Observe, record the observation, mark the intent `reconciled`, and continue.
2. **Observe.** Fetch a fresh observation. An observation whose `seq` is not greater than the last accepted `seq` is `stale`. It is recorded and ignored for evidence. After a send, a stale observation leaves the intent pending and the step ends.
3. **Verify.** If the observation matches the current leg target, attach evidence and advance. This happens before and independently of any policy call.
4. **Decide.** Charge one step. Build the policy view from the current observation, every visible exit, chronological move history and the leg context. `view_mode` is `current_leg` (only the current leg label) or `itinerary` (all leg labels with reached/pending marks). The policy returns `move <exit>`, `finish` or `hold`. A choice outside the offered options is recorded as `invalid_choice` and nothing is sent.
5. **Reserve, send, record.** Charge one command and persist intent `reserved` before calling `Send`. After `Send` returns, mark it `sent`. If `Send` errors, mark `unknown`. The next step observes before deciding anything; the intent is never resent. A repeat of the same move is a new decision after a fresh observation, charged again.
6. **Finish.** A policy `finish` is recorded as a finish request from the policy and verified like a supervisor finish.

Budgets: the step budget is checked before each decision; when it is spent the objective becomes `exhausted` after recording the last observation. A move when the command budget is spent exhausts the objective without sending. Exhaustion and stop with an unreconciled intent set `uncertain`.

A decision is void, recorded as `objective.withheld` and uncharged, if the objective or session revision changed while the policy was deciding (including a session pause and resume).

Every `objective.decision` event records what the supervisor supplied (`view_mode`, legs shown, history length) and what the policy chose (`choice`, offered `options`). The policy never sees a room id, current or target, nor an observation `seq`: its observation carries only the visible `room_name` and `exits`, and history carries names, directions and outcomes. After a recorded send, a fresh observation in a different room gives `moved`, even if both rooms have the same name. The same room gives `stayed`. Neither identifies a cause. Missing room identifiers, ambiguous sends and legacy history without an outcome give `unconfirmed`. The policy still receives all visible exits in their original order, including a direction it just tried. Room ids and sequence numbers stay in trusted verification state (`last_observation`, leg `evidence`, intents, `objective.observation` events), which supervisors read through `objective.attach` and `session.events` and which must not be rendered into a policy prompt. `objective.start` rejects a leg label that contains any target `room_id` as a word. The policy sees only the reached marks its view mode allows.

## Go surface

```go
type NavObservation struct {
    Seq      uint64   // strictly increasing for fresh observations
    RoomID   string
    RoomName string
    Exits    []NavExit // every visible exit, in game order
}
type NavExit struct { Direction, Name string } // Name may be "" when not visible

type NavAdapter interface {
    Observe(ctx context.Context) (NavObservation, error)
    Send(ctx context.Context, command string) error
}

type NavPolicyView struct {
    ViewMode    string        // "current_leg" | "itinerary"
    CurrentLeg  string        // label
    Itinerary   []NavLegView  // empty in current_leg mode
    Observation NavObservation
    History     []NavMove     // chronological, bounded
    Options     []string      // "move <dir>" for every visible exit, then "finish", "hold"
}
type NavLegView struct { Label string; Reached bool }
type NavMove struct { FromName, Direction, ToName string }
type NavPolicy interface {
    Choose(ctx context.Context, view NavPolicyView) (string, error)
}
```

`(*Service).ObjectiveStep(ctx, objectiveID, adapter, policy, ObjectiveStepOptions{ViewMode, LeaseTTL})` performs one step and returns an `ObjectiveStepResult` with outcome `terminal`, `paused`, `busy`, `stale`, `hold`, `invalid_choice`, `policy_error`, `sent`, `send_unknown`, `finish_completed`, `finish_rejected`, `exhausted` or `withheld`. `RunObjective` loops until the objective ends, pauses, exhausts, another driver holds the lease, or three stale observations arrive in a row. Sequence zero is stale even on the first probe. The default retries wait 250 ms and 500 ms outside the step lease. After the third stale observation, the runner reports unavailable (worker exit 5). The objective remains resumable and any pending intent awaits fresh evidence.

## CLI, MCP and worker

The six operations are exposed as `pawn <op> --json` (one JSON object on stdin, one JSON line on stdout) and as MCP tools with the same names. Both use `ObjectiveStartRequest`, `ObjectiveAttachRequest` and `ObjectiveControlRequest` and return `ObjectiveSnapshot`. The CLI rejects unknown fields (exit 2). Exit codes are 0, 2, 3, 4, 5 as elsewhere.

`capabilities` lists the six operations in its top-level `operations` and adds an `objectives` block with the version, operations, limits and view modes.

`pawn-worker` drives objectives only when opted in. `PAWN_OBJECTIVE_WORLD` (absolute path to a JSON state file) selects the synthetic `navworld` Town and its `Seeker` policy. `PAWN_OBJECTIVE_VIEW` is `current_leg` (default) or `itinerary`; anything else exits 2. `--objective-steps N` caps objective steps for the life of that process; `--once` still exits 0 when the cap is reached, and a later worker process continues from durable state. Without `PAWN_OBJECTIVE_WORLD` the worker is unchanged. In each drain pass the worker takes the oldest runnable objective whose step lease is free, runs one step at a time, and stops after three consecutive stale outcomes or when a step is `busy` or `paused`. Only steps that reach a decision or an exhaustion count against `--objective-steps`.

### Driving one objective on a private Dark Pawns server

`PAWN_OBJECTIVE_DP=1` (unset or exactly `1`; anything else exits 2) makes `pawn-worker` drive objectives through `darkpawns.NavAdapter` against a loopback server. It is mutually exclusive with `PAWN_OBJECTIVE_WORLD` and with `PAWN_DP_WORKER=1` (both exit 2). It uses the shop adapter's environment checks: `PAWN_DP_MCP` (absolute executable), `DP_HOST=127.0.0.1`, `DP_PORT`, `DP_CHAR_NAME`, `DP_CHAR_PASS`; credentials come only from the environment and are never logged. Only objectives whose `character_id` equals `DP_CHAR_NAME` are run; others are skipped untouched. The session connects lazily on the first step of a matching objective and is closed on exit. Before navigation and on each response the worker checks the fresh GMCP `Char.Status` name against the configured character, ignoring case. An absent or mismatched identity blocks further commands on that connection. The adapter spaces all navigation commands, including observation probes, by at least 110 ms to stay below ten commands per second. `PAWN_OBJECTIVE_SCRIPT` (absolute path to a JSON array of option strings) selects the `scripted` policy; otherwise the `mock_seeker` policy runs. No model policy is available. `--objective-steps N` and `PAWN_OBJECTIVE_VIEW` apply. At exit the worker prints one stderr line `pawn-worker: dp_commands {"look":N,"exits":M,"moves":K}` counting commands sent.

## Memento v2 · an observed map

Set `PAWN_OBJECTIVE_MEMENTO=2` on each navigation worker, or set
`Memento: true` in Go on `ObjectiveWorkerConfig` or `ObjectiveStepOptions`.
Set it to `2.1` for wayfinding as described below. Leave it unset for the original view. Other values are invalid.
This is separate from the offline shop journal in Memento v1.

The map belongs to one objective in the existing SQLite store. It survives
worker restarts. The first fresh observation made with memory disabled
clears that objective's map. A new objective starts empty, including for
the same character. Do not switch worlds under an open objective.

Each accepted room observation updates the visible exits. An intent marked
sent followed by a fresh observation connects the previous room to the
new one in the direction attempted. Room identity comes from the adapter,
so two places can have the same name. No reverse connection is assumed.
A return to the same room increments the stayed count and clears the old
destination for that direction. A stale read changes nothing. Ambiguous
delivery or an unexpected relocation breaks the trail. A recorded send
cannot prove why a room changed, and a past path can become impassable.

The policy and the supervisor's `objective.decision` event receive a
`memento` block with the following fields when a room can be identified.

| Field | Meaning |
| --- | --- |
| `version` | 2 |
| `places_seen`, `visits_here` | Distinct rooms seen and arrivals here, including the initial visit. Waiting does not add visits. |
| `exits` | Currently visible directions in game order, with confirmed send counts, stays and last observed destination names. Zero attempts means untried on this map. |
| `repeated_cycle_length` | Shortest repeated circuit of 2–6 transitions after two complete laps, when present. |
| `known_path_to_other_untried_exits` | A shortest recorded path of at most eight moves to another room with an untried exit, when known. Ties follow observed exit order. |

The graph uses private room keys. The block carries no keys, hidden exits,
target coordinates or directions inferred from the world. It never changes
the available actions, advances a leg, or sends a command. Existing scripted
and mock policies can ignore it. Inspect `session.events` for the evidence
shown at each decision. Only the policy view is suitable for a model.

### Memento 2.1 · returning to a visited place

Set `PAWN_OBJECTIVE_MEMENTO=2.1` or `Wayfinding: true` on the objective
worker or step options. This enables the base map and adds `minor: 1` to
the version 2 block. Keep the setting across worker restarts.

If the current leg label exactly matches one previously visited room name,
the policy can receive a `return_route` of up to 16 hops. Each hop has a
`direction`, a visible `destination` name and a `tentative` flag. The
supervisor updates the route on each fresh observation, after advancing
the leg. The search has no access to the target ID.

1. Search visible directions for a shortest path using recorded moves.
2. If none fits, allow an untried direction whose last visible exit sign
   matches a unique visited room. Mark that hop tentative. A name can
   still refer to an unseen duplicate. The map never invents a reverse exit.
3. Skip directions that disappeared, contradict the remembered destination
   or most recently left the player in place. Ties follow observed exit order.

A missing route is normal for a new destination, an ambiguous name,
an already reached destination or a disconnected map. Tentative matches
never become confirmed edges until supported by an actual send and fresh
observation. The policy chooses each action, including when to finish.
Neither matching a name nor receiving a route earns checkpoint credit.

### Carry a map across logins

Set the optional `recall_from` field on `objective.start` to the ID of a
completed objective with a map for the same character in this database.
Keep a separate database per world and character namespace. The service
cannot distinguish two servers using identical character and room IDs.

The new objective gets a private copy of observed rooms, visits, exit signs
and directed travel evidence. It starts with an empty movement history and
cycle trail. It inherits no commands, budget use, goals or pending actions.
Reusing the request ID with a different source is a conflict. A missing,
incomplete, mapless or other character's source is rejected. Omit the field
for a cold start. To retain the copy, enable Memento on the driver from the
first step. Enable Wayfinding for route hints. A step without memory clears
the map on its next accepted observation.

The room cap remains 201 across imports. At capacity a previously unseen
room gets no map view. Start cold to discard stale knowledge. Maps are
snapshots, so select the latest completed trip explicitly to carry updates
forward. Remembered exits can change. Check current observations before
moving and verify arrival independently.

### Travel guidance · `harness.Guide`

`Guide(view NavPolicyView) Guidance` is an opt-in, stateless helper for
policies that build model prompts. It reads only the policy view and
returns `Mode`, `Direction` and a fixed-template `Instruction`. It never
echoes room names, signs or failure text, and it exposes no IDs.

- `RECOVER` takes precedence. It is returned on any `last_failure`, or
  when the character is not standing (fighting, resting, sitting and so
  on). `Direction` is empty, and the instruction is specific to the
  reason. Exhaustion, posture and combat state that known routes remain
  valid. A transient refusal never removes the edge from the map.
- `NAVIGATE` is returned only for a confirmed route to the current leg:
  no tentative hops, every hop named, the route ending at the leg and not
  passing through it earlier. The first exit must be visible exactly once,
  without a conflicting sign, offered as `move <dir>`, and agree with exit
  memory. The newest history entry from this room in that direction must
  not contradict it. A move that arrived elsewhere always conflicts. A
  stay conflicts unless the edge still records zero stays and the
  character stands with at least 8 MV. Missing vitals or exit memory fail
  closed.
- `EXPLORE` covers everything else. Untried frontier exits are never
  treated as a route.

`Guidance.CueFor(option)` returns the fixed `GuidanceCue` for the one
matching NAVIGATE option, so callers can append it to that option's
description. Every other option is returned unchanged, and nothing is
filtered or forced. Send the offered option itself, never the annotated
description. For errands, `darkpawns.GuideTravel(directive, view)` applies
Guide only to travel phases (EXPLORE, RETURN, SEEK_WATER). It keeps the
directive's goal sentence and replaces the remaining, possibly conflicting
travel advice with the guidance. PURCHASE, REFILL and WAIT pass through
unchanged, so a recovery or stale route cue never replaces a purchase or
a delivery wait. Existing workers and prompts do not call Guide, and their
behaviour is unchanged.

On RETURN without a confirmed route, GuideTravel uses the EXPLORE mode
with a different instruction. Retrace successful moves in recent history.
If the trail still reaches home, the helper removes loops and looks for
a unique visible sign naming the preceding room. A matching offered exit
is a suggestion only. It gets no confirmed cue. The helper never assumes
that reversing a compass direction leads back. Truncated history, duplicate
names, and changed exits can make retracing ambiguous. RECOVER and confirmed
routes still take priority.

## Remembering the walk home

A map stores directed travel evidence. A separate bounded walk remembers how the character reached the current room from its observed starting point. Revisiting a room removes the intervening loop. The short cycle detector and the policy's recent movement history still start fresh after recall.

With Wayfinding enabled, a policy may receive a single `backtrack` suggestion when the active goal identifies the observed origin unambiguously. Its `confirmed` flag distinguishes a known route from a tentative reverse step. Walking east successfully does not establish that west leads back. A tentative step needs a compatible visible exit. Check the next observation before relying on it. Lost continuity, conflicting signs and refusals can suppress the suggestion. A route suggestion alone never verifies arrival.

Go callers can opt into `LocalIdentity` on `ObjectiveStepOptions` or `ObjectiveWorkerConfig`. Keep the setting enabled throughout the walk and return. Two rooms with the same name can then appear as distinct labels such as `place_1` and `place_2`. A remembered exit can identify a previously observed destination. Labels follow observation order within the selected map. They have no meaning across unrelated maps. With this option, a blocked movement breaks the cycle trail.

Explicit same-character recall carries the walk and previously assigned labels alongside the map. A cold start discards them. Keep a separate database per world and character namespace. See the synthetic replay in [the return tests](../internal/harness/replay24_test.go) for the same walk with recall, without recall and after unexpected relocation.
