# Capabilities (synthetic, offline)

`internal/darkpawns/combat/capabilities` builds a player action menu and
validates proposals for class-appropriate skills and spells. It is pure and
executes nothing: the only output an adapter may act on is `Verdict.Command`
from an approved proposal. It reuses the combat pilot's GMCP-shaped types so
the information boundary is identical.

## Three gates, in order

| Gate | Question | Source | Failure status |
| --- | --- | --- | --- |
| Class eligibility | may this class, at this level, use it? | the `practice` listing, which the server filters to the class catalog at the character's level | `ineligible` when absent from a complete same-class same-level listing; `unverified` when the listing cannot say |
| Learned evidence | has this character practiced it? | the band printed after the name; only a band other than `not learned` counts | `not_learned` |
| Use conditions | can it be used right now? | posture, opener outside a fight, wielded weapon, visible allow-listed idle target, printed mana cost against current mana, adapter-tracked cooldown | `held` with one or more reasons |

The package holds no class table. `Catalog` maps a listing name to the little
it needs beyond the listing: command verb and use conditions. `DefaultCatalog`
covers a handful of verbs; an operator adds more. A listed action with no
catalog entry is `unverified`, or `not_learned` when its band says so.

## Wire-up

1. `New(cfg)` with `SafeTargets` and a `Catalog`. The zero `Validator` holds
   everything.
2. On each prompt build an `Evidence` from the already-parsed GMCP slots
   (`Char.Status`, `Char.Vitals`, `Char.Progression`, `Char.Combat`,
   `Char.Items.Eq`, `Room.Entities`). When the `practice` listing was
   rendered, parse it with `ParsePractice(text, seq, class, level)` where
   seq, class and level are the `Char.Status` values at that moment, and keep
   it until the next listing.
3. `Menu(ev)` returns every catalog action with a status and reasons, plus
   listed actions it has no rules for. A nonempty reason means the evidence
   was rejected; the menu is empty and proposals are held.
4. Submit the policy's choice as `Proposal{Seq: ev.Seq, Action, Target}`
   through `Validate(ev, p)` with the same `ev`. Send `Verdict.Command` only
   when `Approved`. One command per evidence sequence.

## Checks

```sh
go test -race ./internal/darkpawns/combat/capabilities/
go vet ./internal/darkpawns/combat/capabilities/
```

Synthetic cases: a level-one warrior cannot backstab (and an incomplete
listing yields `unverified`, not `ineligible`); a thief's backstab is ready
only with posture, positive evidence of a wielded piercing weapon, being on foot and an idle visible target, and one condition
failing at a time holds it; a mage and a cleric may cast only their own
listed spells, never a level-15 spell at level one, and not below the printed
mana cost; injection-shaped targets and action names never reach a command;
stale, future, other-level, other-class, immortal and self-contradictory
evidence is rejected and blocks proposals until good evidence arrives.

## Signals

Available: class and level from `Char.Status`; mana from `Char.Vitals`;
posture and fighting from `Char.Progression`/`Char.Combat`; the wield slot
from `Char.Items.Eq`; visible mobs and players from `Room.Entities`. Only as
text: the `practice` listing (name, band, mana cost). There is no
`Char.Skills` GMCP module.

Missing, and not modelled: per-skill cooldown and wait state (server pulse
counts, never sent); exact proficiency when only a band is printed; per-spell
position minimums (the posture class is the package's coarse rule); what a
spell target secretly is.

## Limitations

- Synthetic only. Nothing here has been replayed against a recorded session.
- Multiword spell names are quoted (`cast 'flame arrow' rat`). Confirm the
  server's parser accepts that form before any live use.
- The server's own gate for several combat skills is a nonzero skill only,
  with no class check. The class gate here is a policy choice that protects
  the character from proposing what its class never listed.
- A listing taken at another level or class is stale evidence and rejects
  the whole snapshot: re-run `practice` after a level or class change.
- Absence proves ineligibility only for a complete listing. An overflow
  marker makes it incomplete, and every absent action becomes `unverified`.
- The target must be the exact keyword `Room.Entities` reports; the package
  never invents a numeric prefix. Identical display names still cannot
  establish individual identity.

Only pass the result of Menu.Ready to the policy. Keep the complete menu for
diagnostics. Parse the character's own practice response in isolation and
invalidate it on a character, session, class or level change. Equipment names
alone do not establish damage type. Leave PiercingWielded and OnFoot false
without current evidence. In solo mode cure light takes no mob target.
