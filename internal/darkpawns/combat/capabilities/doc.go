// Package capabilities is an offline, evidence-driven action menu and
// validator for class-appropriate skills and spells. It is pure: no I/O,
// clock, randomness or shared state, and it never sends a command. The only
// thing an adapter may act on is Verdict.Command from an approved proposal.
//
// # Two gates, kept apart
//
// Class eligibility answers "may this character, by class and level, ever
// use this action today". The package holds no class table. It reads the
// player-visible `practice` listing, which the server already filters to the
// class's catalog at the character's level. An action absent from a complete
// listing taken at the same class and level is ineligible. An action absent
// from an incomplete or older listing is unverified, never ineligible.
//
// Positive learned evidence answers "has this character practiced it". The
// listing prints a band after each name; only a band other than
// "not learned" counts. Eligibility without learning is not usable, and
// learning without eligibility cannot be observed, because an unlisted
// action has no band to read.
//
// Use conditions come last: position, an opener that needs no current fight,
// a wielded weapon, a visible allow-listed idle target, printed mana cost
// against current mana, and an adapter-tracked cooldown. A failure here is
// "held": the action is the character's and learned, just not now.
//
// # Signals
//
// Available from GMCP: Char.Status (class, level), Char.Vitals (mana),
// Char.Progression (position, fighting), Char.Combat, Char.Items.Eq (wield
// slot), Char.Affects and Room.Entities. Available only as text: the
// `practice` listing (name, band, mana cost). Missing: per-skill cooldown
// and wait state, which the server keeps as pulse counts and never sends;
// exact percentages when only a band is printed; spell targets' hidden
// state. The package models none of them.
//
// # Fail-closed rules
//
//   - Disconnected, stale, incomplete, out-of-range or immortal evidence is
//     rejected; nothing is approved or even listed until good evidence
//     arrives.
//   - A skill listing that is older than MaxListingAge observations, comes
//     from the future, or was captured at another class or level is stale
//     evidence and rejects the whole snapshot.
//   - An action outside the catalog is unknown even if the listing shows
//     it: the package cannot evaluate what it has no rules for.
//   - A proposal must name a catalog action exactly and bind to the current
//     sequence. At most one command is approved per sequence.
//   - Commands are assembled from a catalog verb, a validated listing name
//     and a validated target keyword. No proposal text reaches a command.
package capabilities
