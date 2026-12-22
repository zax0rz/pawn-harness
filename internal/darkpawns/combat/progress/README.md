# Progress grader (synthetic, offline)

`internal/darkpawns/combat/progress` grades recorded experience and level
observations of one character. It is a pure reducer with no commands, clock,
network or global state. It answers: did the character reach the target level,
what experience was gained or lost, and how much of that is verified.

1. `New(target)`; the zero `Grader` rejects everything (`no_target`).
2. For each player-visible snapshot call `Observe(Reading)`. Fill `Level`
   from `Char.Status.level`, `Exp`/`TNL`/`Position`/`Fighting` from
   `Char.Progression`, `Seq` from the adapter's arrival order, and `Login` from
   the connection identity. Set `FightEnded` or `DeathSeen` only when
   player-visible text or slots since the previous reading showed it. Omit
   nothing you have; a missing level rejects the reading.
3. Read `Report()`. `Verdict` is `success`, `failed`, `unverified` or
   `incomplete`; `Reasons` says which rule decided. The experience ledger is
   `GainXP`, `LossXP` (split into `DeathLossXP` and `OtherLossXP`), `UnknownXP`
   across dropped evidence, and `NetXP`.

The only game fact it relies on is that experience is a running total and
"to next level" is the level threshold minus that total, so `exp+tnl` is
constant within a level. No experience table is encoded.

```sh
go test -race ./internal/darkpawns/combat/progress/
```

Limitations: synthetic fixtures only; `Login` identity is trusted from the
adapter; a gain in a window with any fight evidence is attributed to combat,
so experience from another source during a fight is still counted as combat;
nothing in the repository feeds it yet.
