# Combat pilot (synthetic, offline)

`internal/darkpawns/combat` is a pure reducer with a guarded proposal gate for
a level-one character earning experience toward level two. It executes
nothing: the only output an adapter may act on is `Effect.Command` from an
approved proposal. Everything here runs without a game account, model, key or
network. The Dark Pawns vocabulary stays inside this package; nothing in
`internal/harness` imports it.

## Wire-up

1. `New(cfg)` with an allow-list of mob keywords. `DefaultConfig()` supplies
   the starting bounds. The zero `State` holds everything.
2. On each prompt, build an `Observation` from already-parsed GMCP slots
   (`Char.Vitals`, `Char.Status`, `Char.Progression`, `Char.Combat`,
   `Char.Items.Eq`, `Room.Info`, `Room.Entities`) and call
   `Observe`. Set `Seq` from the adapter's sequence, `Fresh` and `Connected`
   from the link. Omit a field the adapter does not have; the pilot fails
   closed. `Room.Info.num`, exit destinations and item `vnum` are world
   identifiers and have no field here.
3. Offer the policy the actions for the resulting phase plus the visible mob
   keywords. Submit its choice as `Proposal{Seq: LastSeq, ...}` through
   `Guard` (or feed both through `Reduce`).
4. Send `Effect.Command` only when `Effect.Accepted` is true and the command
   is nonempty, under the harness's command budget and send journal. Then
   observe again. A held proposal carries `Effect.Reason` and no command.
5. On `PhaseHalted`, stop. `Report()` is the player-visible summary;
   `HaltReason` is the escalation.

Phases and what they approve:

| Phase | Approved | Everything else |
| --- | --- | --- |
| `idle` | `kill <keyword>`, `wait` | held |
| `pending` | `wait` | `pending` |
| `engaged` | `wait` | held: already fighting, fighting, flee not required |
| `escape` | `flee` | `low_hp_flee_required` or `flee_required` |
| `recover` | `rest` while hurt and standing or sitting; `stand` once recovered; `wait` | held |
| `halted` | nothing | `halted` |

Halts: `character_dead`, `character_down`, `level_reached`, `flee_exhausted`,
`combat_stalled`, `engage_unconfirmed`, `recovery_unsafe`,
`posture_unavailable`, `unexpected_combat`, `no_progress`, `budget_exhausted`.

A weak opponent can die to the opening blow, so the game never reports
fighting. Experience gained since the `kill` settles it: the kill counts and
the pilot moves on. With no fighting and no experience it halts with
`engage_unconfirmed`.

`level_reached` waits for the fight to end. Below level two each landed hit
grants experience, so the level can change while the opponent is alive.
`goal_reached` in the report records it at once. An adapter must keep observing
and proposing until `PhaseHalted`, not disconnect when the level changes.

## Checks

```sh
go test -race ./internal/darkpawns/combat/
```

The fixtures are invented (a character called Pilot, a rat, a wolf). The
suite covers every rule in `doc.go`, including the negative controls: a
rejected snapshot blocks proposals until a good one arrives, a later healthy
snapshot cannot resume a halted pilot, inverting the opponent health band
changes no verdict, and held proposals never spend command budget.

## Limitations

- Synthetic only. No live capture has been replayed through it. Before any
  live use, confirm against a recorded session that `Char.Progression.position`
  is `fighting` exactly when `Char.Combat.fighting` is true; the pilot rejects
  a snapshot where they disagree.
- `Room.Entities` is sent on room renders, not during combat. The adapter must
  supply the last rendered entities; the pilot matches the opponent by
  `Char.Combat.target` first and falls back to entities only for allow-list
  checks.
- Experience evidence is `Char.Progression.tnl`/`exp` or a level change since
  engagement. Experience from another source during a fight is counted as a
  kill. A fight that ends with none counts as unverified; the fourth halts.
- Recovery trusts the allow-list. An allow-listed mob that aggros while
  resting is adopted as a fight if HP is above the flee threshold.
- The server's `health_bucket` polarity is not assumed. It is recorded for
  evidence and never read for a decision.
- No movement, fleeing toward a chosen exit, spellcasting, group awareness or
  equipment changes. A halted pilot is terminal; resuming is a supervisor
  decision and a new `State`.

### Target identity

The offline guard rejects a visible player name matching the mob name
or the base command keyword, including numbered targets. If the reported
opponent changes to another allowed mob, the pilot enters escape. Identical
display names still cannot establish individual identity. A stale entity list
cannot rule out a new player arrival. Keep the pilot offline until the adapter
can reconcile these cases.

## Offline combat workflow

Run `go test -race ./internal/darkpawns/combat/...` from the module root.
The combined fixture is `replay/TestAutomaticFleeNeedsNewRoomAndFightEnd`
in [wimpy_test.go](replay/wimpy_test.go). It exercises an invented warrior
with a learned kick, a low-health automatic escape, and a known safe room.
No package sends commands.

1. [Replay](replay/README.md) projects visible GMCP and text into an
   observation. A proposal must refer to the current observation.
2. [Capabilities](capabilities/README.md) builds a diagnostic menu from a
   trusted, isolated practice response and current character state. Give
   the model only ready actions. Validate a chosen action again. Class and
   level on the listing must match the character. Rebuild after training.
3. A server escape needs new automatic-attempt and success lines, fresh
   room and entity data, combat ending and a changed room name. It increments
   ServerEscapes separately from pilot-requested Escapes. Missing or split
   evidence can leave an escape unclassified. Relocation alone does not
   identify the cause.
4. [Recovery](recovery/recovery.go) can suggest reorienting, moving along a
   supplied safe route, resting, waiting, standing or escalating. It never
   infers a reverse route from a flee. The combined fixture requires agreement
   before rest. Recovery routes are not yet supplied by Memento.

The integration is a synthetic test. The current mission worker cannot dispatch
these abilities. Before enabling live combat, verify capture timing against
real sessions, distinguish incapacitation from stale state, provide a single
command budget and supervisor handoff during unresolved combat, and check that
equipment and mount evidence are available to the player.
