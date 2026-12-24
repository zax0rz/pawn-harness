# Dark Pawns `mission.World` adapter

`darkpawns.NewMissionWorld(s *Session) mission.World` is an opt-in adapter that exposes an already connected Dark Pawns MCP player session (`*darkpawns.Session`) as a `mission.World` for the compound water-and-bread mission pilot.

It performs no background play, opens no connections on its own, and accepts no client-supplied paths or credentials. The owner explicitly configures the operator environment (`PAWN_DP_MCP`, `DP_HOST=127.0.0.1`, `DP_PORT`, `DP_CHAR_NAME`, `DP_CHAR_PASS`), calls `darkpawns.Connect(ctx)`, wraps the session with `NewMissionWorld`, and owns `s.Close()`.

## Constructors and options

```go
world := darkpawns.NewMissionWorld(sess)
```

For explicit adapter-side limits, test clocks, or accounting access, use `NewMissionWorldWithOptions`:

```go
mw := darkpawns.NewMissionWorldWithOptions(
    sess,
    darkpawns.WithMissionMaxSpend(maxSpend),
    darkpawns.WithMissionQuoteTTL(2*time.Minute),
    darkpawns.WithMissionCharacter(expectedChar),
    darkpawns.WithMissionBeforeBuy(beforeBuyHook),
)
```

- `WithMissionMaxSpend(coins)` enforces a single-purchase coin cap inside `MissionWorld` in addition to `mission.Store`'s budget checks.
- `WithMissionQuoteTTL(ttl)` bounds how long a same-room `list` quote stays valid (default `2m`). Passive observations, `look`, `wait`, and `help` never extend this timestamp.
- `WithMissionClock(now)` injects a clock for deterministic expiry testing.
- `WithMissionManualScope(version, access)` sets the `reference.Scope` version/access passed to `Session.Manual` (defaults: `"darkpawns-mortal-v1"`, `"mortal"`).
- `WithMissionCharacter(name)` enforces GMCP `Char.Status` character identity verification before any command is sent. When omitted, `NewMissionWorld` still auto-enforces identity whenever `Connect(ctx)` populated both `charName` and `connectStatus`.
- `WithMissionBeforeBuy(fn)` adds an optional pre-send durable intent hook in addition to `sess.SetBeforeBuy(...)`.
- `WithMissionPace(d)` overrides the inter-command pacing delay (default `110ms`, matching Dark Pawns's 10 commands/second budget).

## Observation invariants (`Observe`)

Every `Observe(ctx)` verifies live game state through the real MCP `Session` and fails closed on missing, stale, or split observations:

1. **Room and exits** via reused `NavAdapter.Observe` (`look` + `exits`). Requires a fresh, strictly advancing GMCP room slot, matching room across `look` and `exits`, and visible exits in canonical order (`north`, `east`, `south`, `west`, `up`, `down`) with room-number annotations stripped and GMCP destination room IDs never read.
   - `Observation.RoomKey` carries the private opaque room key (`strconv.Itoa(rm.Num)`). Callers must keep `RoomKey` out of model prompts, external events, and reports.
   - `Observation.Room` carries the sanitized visible room title.
   - A room the game reports as too dark to see (no room slot and its own line for darkness) is still observed. `Room` is `mission.DarkRoom`, exits come from the `exits` command, and `Fountain`, `Price` and `Here` stay empty. `RoomKey` is `dark-…` after a step that ended in the dark, which tells steps apart without saying which room it is. It is unchanged when the light goes out in place. The game does not let anyone look into a skin in the dark, so `Skin` is the last state seen. Starting in the dark, or losing the reply to a step into it, fails closed.
2. **Visible fountain** (`Observation.Fountain`) parsed from the exact `look` output of the current room, ignoring the room title, exit blocks, prompts, distant/negated mentions, and ambient tells/says.
3. **Bread count** (`Observation.Bread`) via read-only `inventory` probe (`State.Inventory.Known && Fresh && Valid`). Zero is valid known zero; missing or stale inventory returns an error.
4. **Gold** (`Observation.Gold`) via read-only `score` probe (`State.Status.Known && Fresh && GoldPresent`). Zero is valid known zero; missing or stale gold returns an error.
5. **Water skin** (`Observation.Skin`) via read-only `look in skin` probe. Accepts only a single unambiguous line-anchored `"empty"` (`It is empty.`) or `"full"` (`It's full...` with clear or crystal clear liquid/water, as the Market Square fountain reports) confirmation. Ambient arrivals, prompts, and spoofed tells/says are ignored; missing skin, partial fullness, non-water liquid, or contradictory lines fail closed.
6. **Split-observation checks**: if any subsequent probe reports a fresh room number, bread count, or gold balance inconsistent with earlier probes in the same `Observe`, `Observe` returns an error.
7. **Quote preservation & invalidation** (`Observation.Price`): preserves a valid, unexpired same-room bread quote across passive `Observe`, `look`, `wait`, `help`, and `fill` actions; invalidates immediately on movement, room change, expiry, purchase, or process restart (`Price == 0`).
8. **Condition and others** (`Observation.Condition`, `Observation.Here`): health, movement, posture and fighting from `Char.Vitals`, `Char.Progression` and `Char.Combat`, and the other players and creatures from `Room.Entities` for this room. Missing, stale or malformed state leaves them nil. It never fails the observation, and it is never guessed.
9. **Safe reply preservation** (`Observation.Reply`): preserves the latest sanitized action reply across subsequent passive `Observe` calls so the next policy turn sees the result of the previous action. Replies strip ANSI escapes, control/format characters, room-number tags (`[3001]`, `(#3005)`), and prompt lines, and are bounded to 1024 UTF-8 bytes.

## Allowed actions (`Act`)

`Act(ctx, action)` accepts only the frozen mission option strings and rejects controller actions (`"finish"`, `"escalate"`) and arbitrary commands with `harness.InvalidError` before touching the wire:

| Action | Behavior |
|---|---|
| `"move <direction>"` | Canonical directions (`north`, `south`, `east`, `west`, `up`, `down`) only. Invalidates any active quote before sending, delegates to `NavAdapter.Send`, then re-observes and preserves the sanitized move/refusal reply. |
| `"list"` | Sends `"list"`, checks the known room state (Dark Pawns emits no fresh `Room.Info` for `list`, so freshness is not required here), parses bread price via `parseBreadPrice`, then re-observes: the positive quote is stored bound to that room only if the fresh post-list observation confirms the character is still there (otherwise it stays `0`), and is cleared on non-shop/malformed/ambiguous output. |
| `"buy bread"` | Fails closed if already bought, uncertain from a prior lost reply, missing a fresh unexpired same-room quote, or above `WithMissionMaxSpend`. Re-probes fresh `look` (same room), `inventory` (`BreadCount == 0`), and `score` (`Gold >= Price`), re-checks expiry and `beforeBuy` hooks, invalidates the quote and sets a sticky uncertain-buy lock **before** sending `"buy bread"` once, verifies an exact line-anchored receipt (`You now have a loaf of bread.`), and re-observes to verify exact `Bread == 1` and `Gold == GoldBefore - Price`. Never retries on lost reply or failed verification. |
| `"fill skin fountain"` | Sends `"fill skin fountain"` once, then re-observes (`look in skin` independently verifies whether the skin is `"full"` or still `"empty"`). |
| `"help fill"`, `"help buy"` | Consults character-scoped `Session.Manual` (`internal/reference`, allowlisted to `fill` and `buy`). Serves cached hits with zero wire commands and misses via single GMCP `Help.Topic` `ReadHelp`, preserving an active quote without extending its TTL. |
| `"recall"` | Sends `"recall"` once, clears any quote, then re-observes. Offered only while the game reports a level from 1 to 5. |
| `"look"` | Runs a fresh verified `Observe` and preserves the sanitized visible room text as `Reply`. |
| `"wait"` | Bounded no-op (no sleeping): runs a fresh verified `Observe` and sets `Reply` to `"waited"`. |

## Command and probe accounting

`mw.Counts()` returns `MissionCounts`, separating policy-driven wire action commands (`Commands`: `Moves`, `List`, `Buy`, `Fill`, `Help`), read-only verification probes (`Probes`: `Look`, `Exits`, `Inventory`, `Score`, `Skin`), and non-wire local/cached actions (`Looks`, `Waits`, `ManualHits`). For an open session, `Counts().Commands.Total() + Counts().Probes.Total()` matches the exact number of `send_command` MCP calls transmitted.

## Integration guidance

1. Connect the player session with `sess, err := darkpawns.Connect(ctx)` using operator-only environment variables (`PAWN_DP_MCP`, `DP_HOST=127.0.0.1`, `DP_PORT`, `DP_CHAR_NAME`, `DP_CHAR_PASS`). Never accept MCP paths or credentials from MCP/CLI client arguments.
2. Construct the world with `w := darkpawns.NewMissionWorld(sess)` (or `darkpawns.NewMissionWorldWithOptions(sess, darkpawns.WithMissionMaxSpend(spec.MaxSpend))` to mirror the mission spend cap at the adapter boundary).
3. Pass `w` into `store.Step(ctx, missionID, w, policy)`. `mission.Store` owns `finish`, `escalate`, step/spend budgets, ordering (`water-bread` vs `bread-water`), and home verification via `Observation.RoomKey`.
4. Never pass `Observation.RoomKey` to model prompts, external client events, or public reports.
5. On a lost-reply or unverified-receipt error from `Act(ctx, "buy bread")`, `MissionWorld` permanently locks further `"buy bread"` sends on that instance; treat the run as uncertain/unknown and reconcile via `Observe` before authorizing any new session.

## Limitations

- Single-purchase pilot: `MissionWorld` allows at most one verified `"buy bread"` per instance and requires `Bread == 0` immediately before purchase.
- Skin verification checks `"look in skin"` for exact `"empty"` or `"full"` clear-liquid (including the fountain's "crystal clear liquid")/water lines; partially full skins or non-water liquids fail closed.
- `Manual` caching is in-memory per `MissionWorld` instance, requires a non-empty character scope (`sess.charName`), and rejects paged (`more: true`) help replies.
- Fountain detection inspects visible `"look"` text and excludes distant/negated mentions and ambient speech; non-standard room prose without the word `"fountain"` will report `Fountain: false`.
