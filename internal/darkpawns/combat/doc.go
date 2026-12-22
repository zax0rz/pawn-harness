// Package combat is an offline, synthetic combat pilot for a low-level Dark
// Pawns character working toward its second level. It is a pure reducer over
// player-visible GMCP snapshots and guarded policy proposals. Nothing here
// connects to a game, sends a command, reads a clock or shares state.
//
// The pilot owns the safety envelope; a policy only proposes. Each accepted
// observation moves the pilot through phases: idle, pending (a kill was
// approved, the game has not shown fighting yet), engaged, escape, recover
// and the terminal halted. A proposal bound to the current observation is
// approved with the exact command an adapter may send, or held with a reason.
// At most one command is approved per observation, and a wait approves no
// command.
//
// # Information boundary
//
// Observations carry only what a mortal character can see: its own vitals,
// status and progression, the qualitative opponent band and condition text
// from Char.Combat, worn equipment, the room's name and the visible players
// and mobs with their keywords. Room numbers, exit destinations, item
// identifiers and exact opponent hit points are never modelled. The
// opponent's health band is recorded as evidence and drives no decision.
//
// # Fail-closed rules
//
//   - A snapshot that is disconnected, stale, out of sequence, incomplete,
//     self-contradictory or out of range is rejected and blocks proposals
//     until the next good snapshot. An exact duplicate of the current
//     sequence is ignored without blocking.
//   - A dead, mortally wounded, incapacitated, stunned or zero-HP character
//     halts the pilot for good. A later healthy snapshot cannot resume it.
//   - A kill is approved only for a visible mob whose keyword is on the
//     operator's allow-list, that is not already fighting, that is not
//     "Someone", and that does not share a player's name. Anything else,
//     including a player, is an unsafe target.
//   - A kill requires a wielded weapon unless configured otherwise, and a
//     standing posture.
//   - At or below FleeBelowPct of HP while fighting, only flee is approved.
//     At most MaxFleeAttempts flees are approved per fight; the snapshot that
//     shows the last one failed halts the pilot (flee_exhausted).
//   - Above that threshold a flee is held, unless AllowEarlyFlee opts in.
//     EarlyFlees counts those separately from forced ones.
//   - Below MinMovement movement points a kill is held and rest is approved,
//     because the game refuses to flee without them. The reserve is checked
//     before a fight; a character already fighting keeps the flee rules.
//   - An opponent other than the approved target, or any fight the pilot did
//     start with an unlisted mob, is unexpected: the pilot flees and halts
//     once the fight ends (unexpected_combat).
//   - Recovery requires a room whose visible mobs are all allow-listed and
//     idle. Rest is approved only while hurt; standing only once recovered;
//     a kill only once standing at or above RecoverToPct.
//   - Reaching GoalLevel mid-fight sets GoalReached but does not halt. The
//     pilot keeps its fight and flee rules, then halts (level_reached) on
//     the first snapshot out of combat. A character lost or stuck before
//     then halts with that reason instead.
//   - Fights, pending waits, unverified fight ends, commands and
//     observations are each bounded; exceeding a bound halts the pilot.
//
// A halt is the pilot's escalation. It carries a reason in Effect.Halt and
// Report.HaltReason for a supervisor to act on; the pilot never resumes.
//
// Integration notes are in README.md next to this file.
package combat
