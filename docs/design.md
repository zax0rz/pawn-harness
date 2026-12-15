# A supervisor, a policy and a world

A supervisor assigns an objective and decides when to intervene. A small policy proposes a local action. The harness checks the observation, enforces limits, records who did what and passes authorized commands to the world. Each role can change independently.

The first example deliberately uses a tiny deterministic world. Bread costs two coins. The initial balance is unknown. The harness must defer before any purchase. An explicit observation of zero is different from an absent observation. The supervisor can supply a balance, and the fixture records the result. We can test this boundary without a model, game account or paid service.

## Research contract

A useful trace distinguishes the observation, policy proposal, guard decision, actual command, game evidence and supervisor intervention. When the harness supplies a fact, corrects a proposal or handles a missing field, attribute that help. A withheld action can be a safe deferral while the objective remains incomplete.

Compare policies at the same pre-intervention state. Keep seeds, software versions, model and prompt digests, budgets, costs, failed attempts and truncated episodes. Give a live game connection a single writer. Persist an intent before sending. A lost reply leaves an uncertain outcome that requires observation before retry. Local SQLite atomicity cannot guarantee exactly-once effects on a remote game.

## Roadmap

1. Replay synthetic fixtures through CLI and MCP with equivalent results. Validate stale revisions, duplicate requests, restart and cursor recovery.
2. Add model and game adapters behind the same recording boundary. Preserve player-visible information limits. Measure autonomous success, supervisor cost and interruptions.
3. Support event-driven supervision. A host that can wake an idle agent must demonstrate a complete ended-turn test including duplicate delivery and cancellation. A cursor read alone does not provide wake-up.
4. Support an AI companion in a human-led party. Give the human immediate handback and an explicit delegation scope.
5. Coordinate a separate AI party on a shared objective, such as finding a rare item. Share authorized milestones while keeping observations, budgets and memories scoped to each member.

## Learning from mistakes

Keep the failed decision and the correction as distinct records. A candidate alternative needs outcome evidence before it becomes a demonstration. Split by originating game and scenario family before export. Keep all retries, branches, notes and derived records in the same split. Exclude evaluation episodes from training and retrieval. Do not export player data without explicit permission.

Start with offline comparisons of frozen policies. Measure whether a newly trained policy can retire an intervention on fresh tasks without losing other skills. Preference learning requires comparable choices. Reinforcement learning additionally needs an environment, reward definition and explicit treatment of termination and truncation. A successful transcript alone provides none of those guarantees.
