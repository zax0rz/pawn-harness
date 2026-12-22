# Offline `dp-play-mcp` Combat Replay Adapter

`internal/darkpawns/combat/replay` is an isolated, socketless Go package that
adapts player-visible `dp-play-mcp` wire snapshots and GMCP delta streams into
`internal/darkpawns/combat.Observation` and replays them deterministically
through `combat.Reduce`.

Nothing here connects to a server, dispatches commands, reads a clock, uses
randomness, or modifies `internal/darkpawns/combat`.

## Wire Types Inspected

Verified directly against Dark Pawns `origin/main`:

- `cmd/dp-play-mcp/main.go` (`ObserveResult`, `CommandResult`, MCP tools)
- `pkg/mudclient/types.go` (`StateSnapshot`, `Tracked[T]`, `Event`, GMCP structs)
- `pkg/mudclient/client.go` (`handleGMCP`, `handleText` darkness invalidation, `mayChangeRoomView` -> `markRoomStale`)
- `pkg/mudclient/recorder.go` (`TrajectoryRecord` JSONL rows with `state_after`)
- `pkg/session/gmcp.go`, `pkg/session/gmcp_rich.go`, `pkg/session/manager.go`, `pkg/session/combat_cmds.go`, `pkg/combat/fight_core.go`

## Components

- `wire.go`: Strict offline wire types and JSON/JSONL decoders
  (`DecodeWireSnapshot`, `DecodeTrajectoryJSONL`) supporting `ObserveResult`,
  `CommandResult`, and `TrajectoryRecord` (`state` or `state_after`). Rejects
  missing required fields instead of silently zero-filling; preserves
  observed-empty collections (`[]`, `{}`) vs unknown slots (`known: false`) vs
  malformed `known: true` with omitted `value`.
- `delta.go`: Deterministic `WireSession` mirroring `pkg/mudclient`'s GMCP
  delta retention, room staleness invalidation (`mayChangeRoomView`),
  darkness/blindness room wiping, EOR prompt marking, and disconnect events.
- `adapter.go`: Pure fail-closed `Adapter.Adapt(WireSnapshot)` producing
  `combat.Observation`, machine-readable `Diagnostics`, and non-authoritative
  `TextSignals`. Strips `Room.Info.num`, `Room.Info.exits`,
  `Room.Entities.num`, floor `items`, and `Char.Items.*.vnum` at the boundary.
- `replay.go`: Pure deterministic replay drivers (`RunSnapshots`, `RunJSONL`,
  `RunDeltaScript`) separating observation acceptance/rejection, policy
  proposals, guard holds, approved commands, and `combat.Report`.

## Documented Schema & Protocol Gaps

Every gap below was verified in Dark Pawns `origin/main` and
`internal/darkpawns/combat`, is left un-fabricated by the adapter (fail closed),
and is covered by synthetic regression tests.

| # | Gap | Real Wire Behavior (`darkpawns`) | Current `combat` Reducer Behavior | Adapter Handling (No Invention) |
| --- | --- | --- | --- | --- |
| 1a | **CircleMUD negative HP on downed/dead states** | `GetPositionFromHP` sets `stunned` (`<=0`), `incapacitated` (`<=-3`), `mortally wounded` (`<=-6`), `dead` (`<=-11`). `Char.Vitals` emits raw negative `hp` (e.g. `-14`). | `combat.reject` checks `v.HP < 0` *before* `down(position)`, returning `ReasonInvalidVitals` (blocking proposals) instead of halting `ReasonCharacterDead`/`ReasonCharacterDown`. | Preserves raw negative `HP` verbatim; emits `negative_hp` and `schema_gap_negative_hp_downed`. Never clamps to `0`. |
| 1b | **Death-to-menu suppresses `gmcpSync` / `Char.Progression`** | On lethal hit, `DamageFunc` emits `gmcpVitals()` (`Char.Vitals` + `Char.Combat`), then `HandleDeath` moves the player to the menu (`IsMenuActive() == true`), where `FlushAsyncPrompts`/`SendPrompt` is skipped. `Char.Progression` never updates to `"dead"`, `prompt_received` is `false`, and `StateSnapshot` has no `menu_active`/`con_state` field. | Cannot halt `ReasonCharacterDead` without `position == "dead"` and non-negative HP. | Fails closed via `no_prompt`, `negative_hp`, and `death_without_gmcp_update` (`Fresh=false`), surfacing `death_text_observed` / `menu_text_observed`. Never invents `position="dead"`. |
| 2 | **Async combat damage skew (`gmcpVitals()` omits `Char.Progression`)** | `DamageFunc` calls `s.gmcpVitals()`, emitting only `Char.Vitals` and `Char.Combat` (`fighting: true`). `Char.Progression` is only updated on `gmcpSync()` (ahead of prompt or `point_update`). Mid-pulse captures before `FlushAsyncPrompts` see `combat.fighting=true` alongside stale `progression.fighting=false, position="standing"` (both marked `fresh: true` by `mudclient`). | Rejects with `ReasonContradictoryObservation` and clears readiness until `gmcpSync` arrives. | Preserves both slots verbatim; emits `async_combat_skew` (and `no_prompt` if pre-EOR). Fails closed until prompt sync reconciles them. |
| 3 | **Failed `flee` leaves `Room` and `Entities` stale (`mayChangeRoomView`)** | `mudclient.SendCommand("flee")` marks `state.room.fresh=false` and `state.entities.fresh=false` *before* sending. On failed flee (`"PANIC!  You couldn't escape!"`), the player does not move, so Dark Pawns emits no `Room.Info`/`Room.Entities`. | Rejecting the stale snapshot (`ReasonStaleObservation`) blocks proposals and **prevents `FailedFlees` from incrementing** toward `ReasonFleeExhausted` until a fresh room render (`look`) arrives. | Refuses to fabricate freshness (`Fresh=false`, `room_stale`, `entities_stale`, `flee_failed_text_observed`). Fails closed and surfaces the stall explicitly. |
| 4 | **`Char.Combat.health_bucket` omitted when `0` (`omitempty`)** | Both `pkg/session/gmcp_rich.go` and `pkg/mudclient/types.go` tag `HealthBucket int` with `json:"health_bucket,omitempty"`. A 100%-HP target (`diagBucket == 0`, `"is in excellent condition"`) omits `"health_bucket"` on the wire. | `combat.Combat.HealthBucket` is `*int` (`nil` accepted; unused for decisions). | Keeps `HealthBucket == nil` when omitted (never fabricates `&0`); emits informational `combat_health_bucket_omitted` when `fighting == true`. |
| 5 | **`Room.Entities` not re-emitted during combat** | `Room.Entities` is only emitted after `look_at_room`. During combat or after a kill, `entities.fresh` remains `true` while mobs die or new mobs/players enter unseen. | Uses `Char.Combat.target` first during fights and checks `Entities.Mobs` for allow-list/recovery safety; cannot detect an unseen player arrival mid-fight. | Passes fresh `Entities` verbatim and records informational `entities_older_than_combat` when `entities.seq < combat.seq` during a fight. |
| 6 | **Conflicting duplicate `Seq`** | `dp-play-mcp` `EventBuffer` assigns strictly monotonic `Seq`, so repeating `Seq` normally indicates no new events. A corrupted capture reusing `Seq` with altered state would bypass `combat.Observe` because `ReasonDuplicateObservation` returns `duplicate=true` before inspecting fields. | Ignores exact `o.Seq == s.LastSeq` without clearing `s.ready`. | `Adapter` compares repeated-`Seq` adapted observations and flags `conflicting_duplicate_seq` (`ConflictingDupSeq=true`), causing `RunSnapshots` to suppress proposals. |
| 7 | **`gmcp_enabled` and `prompt_received` absent from `combat.Observation`** | `dp-play-mcp` exposes `state.gmcp_enabled` and top-level `prompt_received`. | `combat.Observation` models only `Fresh` and `Connected`. | Maps `!gmcp_enabled` (`gmcp_disabled` + omitted GMCP slots) and `!prompt_received` (`no_prompt`, under default `RequirePrompt: true`) into `Fresh=false` so the reducer fails closed. |

## Checks

```sh
go vet ./internal/darkpawns/combat/replay/...
go test -race ./internal/darkpawns/combat/replay/...
```
