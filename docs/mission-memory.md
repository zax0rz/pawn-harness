# Mission Memento and policy memory

Status: local v1 acceptance candidate (Night 30). Implements `SPEC.md` §9 / §9.1 for the compound mission pilot.

## Binding and storage

```go
func harness.NewMissionPolicy(
    memoryPath string,
    choose func(context.Context, string, []string) (string, error),
) mission.Policy
```

`choose` receives a compact sanitized prompt JSON string and the **unchanged** raw option strings (`[]string`). It must return exactly one string from that menu; any other return value is rejected as an error and never dispatched. A `nil` callback or storage-open failure is surfaced as an error on `Choose`.

`NewMissionPolicyWithOptions(memoryPath, MissionPolicyOptions{...}, choose)` returns `*MissionPolicy`, exposing `Close()` and `Memory()` (`*MissionMemory`). `MissionPolicyOptions` supports:

| Option | Purpose |
|---|---|
| `Clock func() time.Time` | Injected UTC clock for deterministic TTL and decay tests. |
| `DisableRecall bool` | Negative control: no durable routes or historical notes are projected. |
| `DisableDecay bool` | Negative control: recall without aging (expired topology remains routable). |
| `QuoteTTL time.Duration` | Lifetime of a remembered shop quote (default 10m). |
| `MapTTL time.Duration` | Confidence window for unvisited rooms/edges (default 30d). |
| `Locate func(ctx) (here, start string, ok bool)` | Opaque keys for the current and start rooms, used instead of blank ones. The live worker sets it. |
| `GameMap func(ctx) (mudletmap.View, bool)` | The game's own map seen from the current room, names only. |

Memory uses separate `mission_memory_scopes`, `mission_memory_facts`, and `mission_memory_dreams` tables on the explicit `memoryPath`. It never modifies `schema_meta` or `PRAGMA user_version`, so it shares a SQLite file safely with `harness.OpenStore` and `mission.Open`. An empty `memoryPath` uses an ephemeral in-process SQLite database; no global config or environment path is consulted.

## Information boundary

- Every record is keyed by the exact opaque `(Scope.World, Scope.Character)`. Empty, padded or control-character scopes are rejected. No cross-character or cross-world fallback exists, including after restart, correction, warm-seeding or dreaming.
- `Observation.RoomKey` is private verification data. It keys the in-memory/SQLite `travelMap` and fact rows, has `json:"-"` on exported facts, and is never included in prompts, `RouteStep` values or dream payloads. Rooms are shown to the policy only by visible name (untrusted label) and a sequential character-local alias (`place_1`, `place_2`, ...).
- `mission.Store` blanks `RoomKey` in `Request` before calling the policy. When `RoomKey` is blank and `Locate` is not set, the policy derives a private local map key (`pub_*`) **solely from public observation data**: visible room name plus the sorted set of visible exit directions and exit signs. Same-name rooms with different exits/signs (such as two `Long Hall` rooms) therefore remain distinct without any hidden ID, and missing room names still return an error. Rooms that look exactly alike, such as stretches of one road, count as one room in this mode, so a walk along them reads as standing still.
- The live worker avoids that with `Locate`. The host hashes the room number the game sends, with the world and character, into a `room_*` key. The model still sees only names and `place_N` labels. Routes a character learned under `pub_*` keys are not reused by the live worker, so it learns them again.
- Fountains and bread sources are learned **only** from real evidence: `Observation.Fountain == true`, a positive `Observation.Price` from a same-room shop listing, or a verified bread increase on the observation that directly follows a `buy bread` decision in the same room. Rooms the bread is later carried through are not bread sources.
- `Request.History` entries come from the store and may carry an outcome note (`move north (no movement)`, `buy bread (bought for 6)`, `list (price 6)`). The policy maps a noted entry back to its option before attributing moves, refusals and purchases. Entries for commands that never reached the world (`(blocked: ...)`, `(not sent)`, `invalid option`) are not treated as sent. Room names, help text and dream lessons never establish a fountain or shop.
- A remembered price is **never** a live quote. `current.fresh_bread_quote` reflects only the current verified observation (`0` = no valid quote). Prior listings appear solely in `memory.historical_notes` with observation time, expiry state and an instruction to `list` again before buying.

## Spatial memory and navigation

We reuse the existing `travelMap`, `route`, `backtrack` and `originWalk` breadcrumbs rather than maintaining a second graph:

- Only a confirmed move intent (`ObjectiveIntent{Status: IntentSent}`) from the previously observed room records a directed edge. Reverse edges are never synthesized.
- Passive observations, teleports, reconnects in an unexpected room and cross-mission resets clear motion continuity (`markWalkLost`) without creating edges. Successful moves supersede prior refusal records for that exit.
- Refused moves increment `Stayed` and retain no destination. Transient refusals (e.g. exhaustion) preserve existing topology.
- Same-name rooms remain distinct by private `RoomKey`. `routeToRoom` / `nearestRoomToAny` perform BFS over confirmed directed edges to exact target keys (e.g. `Start.RoomKey` for home), checking visible exits and exit-sign consistency. `backtrack` provides the guarded single-hop tentative reverse only when the origin name is unique and no contradiction exists.
- Rooms and edges unvisited for longer than `MapTTL` stop contributing confident routes under selective decay; the active goal and start-room binding survive any TTL.

## Fact lifecycle

`MissionFact` records `Kind`, `RoomName`, `Subject`, `Value`, `Provenance`, `SourceRef`, `ObservedAt`, `ExpiresAt`, `Confidence`, `SupersededBy` and `ForgottenAt`.

- **Active promise**: `MissionFactGoal` plus `missionScopeState.ActiveGoal` track ordered progress (`water-bread` or `bread-water`) and survive restarts, reconnects and TTLs until a new run replaces them.
- **Supersession**: a changed price or corrected value inserts a new fact and links the prior row via `superseded_by`. History remains auditable.
- **Correction**: `(*MissionMemory).Correct(ctx, scope, factID, newValue, note)` supersedes an active fact with `Provenance: "user_correction"`.
- **Forgetting**: `(*MissionMemory).Forget(ctx, scope, MissionForgetFilter{FactID | RoomKey | Kind | All})` tombstones matching rows (clearing stored values), purges affected rooms/edges from cached topology in the same transaction, and excludes them from future prompts and dream proposals across restarts. A genuinely new observation can teach the fact again.

## Warm-seeding helper (controlled experiments)

Warm-seeding replays **prior public observations only** through the exact same `travelMap` ingestion and fact-recording path as live play. It never reads world files, map dumps, hidden room IDs or held-out logs.

```go
mem, err := harness.OpenMissionMemory(memoryPath)
if err != nil { ... }
defer mem.Close()

err = mem.WarmSeed(ctx, mission.Scope{World: "lab-world", Character: "Pippin"}, []harness.MissionReplayStep{
    {ObservedAt: t0, RoomKey: "s1", Room: "At the Temple Altar",
        Exits: []mission.Exit{{Direction: "south", Name: "Temple Square"}}},
    {ObservedAt: t0.Add(time.Minute), RoomKey: "s2", Room: "Market Square",
        Exits: []mission.Exit{{Direction: "north", Name: "At the Temple Altar"}}, MovedFromPrev: "south", Fountain: true},
    {ObservedAt: t0.Add(2 * time.Minute), RoomKey: "s3", Room: "Bakery",
        Exits: []mission.Exit{{Direction: "west", Name: "Market Square"}}, MovedFromPrev: "east", ListedPrice: 4},
})
```

`MovedFromPrev` is a canonical direction (`"south"`), `"list"`, `"buy"`, or `""` for the initial/passive observation. `ListedPrice > 0` and `BreadBought` seed historical facts only; they never create a live quote.

## Offline dream proposals (review-only)

- `(*MissionMemory).ProposeDream(ctx, scope, sourceRunID)` consolidates active facts into `SupportedFacts`, `TentativeLessons` and `OpenQuestions` with status `proposed`. It sends no commands, spends no play budget, and writes **no** active facts.
- `(*MissionMemory).Dreams(ctx, scope)` lists proposals for the exact scope.
- `(*MissionMemory).ReviewDream(ctx, scope, proposalID, approve)` either stores approved lessons as `dream_lesson` facts (later projected inside `<<<UNTRUSTED MEMORY EXCERPT>>>` wrappers) or marks the proposal `rejected` without touching active facts. Forgotten sources are filtered out of existing proposals; a rejected proposal regenerates only if the permitted source set changed.

## Prompt projection

Live missions show the [plain view](mission.md#what-the-player-sees) by default. This section describes the detailed view, set with `PAWN_MISSION_VIEW=detailed`. Its prompt (`mission-prompt.v1`) contains:

- `goal`, `ordered_steps` (task, verified `done`, decision `step`), `active_goal_survived`, `at_start_room`, `start_room`.
- `current`: visible `room`, local `place` alias, `exits` (with `sign_untrusted`), verified `gold`, `bread`, `skin` (`empty`/`full`), `fountain_here`, `fresh_bread_quote`, `quote_note`.
- `budget`: used/max/remaining steps and coins, UTC deadline and seconds remaining.
- `recent_actions`, `refusals`, and `pacing`: `consecutive_unchanged` counts identical observation fingerprints (room, gold, bread, skin, quote, fountain). Moving south through distinct rooms resets it to zero; only unchanged state or a detected loop triggers pacing guidance. When `recall` is offered and not in the recent history, that guidance also suggests it.
- `memory`: `route_home` (the start is found by its key, so other rooms may share its name), `route_to_fountain`, `route_to_bread_shop`, `at_known_fountain`, `at_known_bread_shop`, bounded `historical_notes`, and `untrusted_excerpts`.
- `last_reply_untrusted`: wrapped in `<<<UNTRUSTED GAME TEXT ...>>>` after stripping ANSI escapes, control characters and angle brackets (delimiter breakouts).
- `rules`: single-menu choice, untrusted-data handling, fresh-list requirement before buying, ordered completion and home return before `finish`, `ask for help` when stuck, and `escalate` only when the errand cannot be done.
- `game_map`: optional. The game's own map seen from the current room ([mission.md](mission.md#the-games-own-map)).
- `guide_answers`: replies from the supervisor to earlier questions, newest last.

## Verification

Synthetic offline tests in `internal/harness/mission_policy_test.go` and `mission_memory_test.go` cover exact API validation, cross-restart world/character isolation, repeated room names, teleport/reconnect/refusal safety, selective decay vs negative controls, changed prices, lost purchase replies, ordered progress, prompt injection, state-based pacing, correction, forgetting, dream review and warm-seeding.

```sh
GOEXPERIMENT=nojsonv2 go test -race ./internal/harness -run TestMission -count=1
GOEXPERIMENT=nojsonv2 go test -race ./internal/harness -count=1
```
