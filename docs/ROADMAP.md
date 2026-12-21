# Pawn Harness roadmap

Start with the [v1.0 release criteria](#v10-release-criteria). For available features see the [README](../README.md#project-status).

## Direction · 16 December 2026

Pawn Harness is the open-source Go service a supervising model or human connects to over MCP or CLI to play a MUD. The supervisor assigns goals, constraints and budgets, receives evidence at handoff and can take over. The harness owns observable state, memory, command execution and recovery. A replaceable policy chooses the next action through a local or remote API. Support decision models and general LLMs, including a specialized local Pawn. Keep the game adapter independent of the policy provider.

1. **Prove solo play in Dark Pawns.** Start with the ordinary mortal interface. Build perception, bounded memory, navigation, shopping, survival and recovery around actual play. Butter v1 tests explicit completion, waiting and escalation separately from instruction changes. A purchase and a correct handoff are separate outcomes.
2. **Qualify a versioned harness.** Freeze observations, menus, memory, budgets, model settings, scenarios and seeds. Compare capable decision models with general LLM references on matched tasks. Require replayable traces, zero hidden inputs and zero control commands reaching the game. Test early and missed completion, bounded waits, useful escalation, loops, gear retention, latency and cost. Before opening fresh holdouts, set per-task thresholds with the maintainer and require repeat success across unseen starts and failure types. A single shopping score cannot qualify the harness.
3. **Train against the qualified interface.** Keep existing checkpoints as controls. Resume specialized Pawn training when reference policies demonstrate the target behaviors. Collect separate consented human and verified model examples with pre-action observations, memory, menus, consequences, failures and interventions. Quarantine evaluation data from training and retrieval. Compare imitation and later learning from outcomes against frozen references.
4. **Broaden deployment.** Add other MUD adapters as real games expose shared needs. Target affordable local or hosted inference, a supporting character alongside a human, then coordinated parties with shared goals and per-character visibility.

## The player experience · 17 December 2026

Configure a decision model much as you would configure a coding agent. Play your own character in your usual MUD client alongside an AI companion, or give the companion a goal and watch it play independently. Start, pause or stop a session, reconnect from another client, and review earlier decisions. With permission, a character can remember past adventures and dream between them.

Pawn Harness runs the character. Observer is the graphical client for Dark Pawns. The CLI and MCP give humans and supervising agents access to the same sessions. Pawn is one possible local model. A user can bring a compatible local or remote provider without training a model. Keep the harness usable without Observer.

## v1.0 release criteria

**Working baseline · 20 December 2026.** Revise this section as we learn. Date changes to scope or thresholds and record why. The build order below guides implementation. These checkboxes track release evidence. An unchecked item may already have a prototype.

> A human or supervising AI can delegate a meaningful objective to a persistent MUD character, leave it unattended, and trust it to complete the assignment or explain why it couldn't.

Dark Pawns is the first supported game. Keep the game adapter separate from the model provider. A new Pawn checkpoint is optional for v1.0.

### Five-minute acceptance demo

1. Install the release binary, configure a provider and connect a mortal character.
2. Assign an errand through Observer, CLI or MCP. Give Pippin a spending limit and ask him to fill a waterskin, buy one loaf, return to the temple and wait.
3. Watch him navigate and recover from a blocked action. Close the client while the worker continues.
4. Reattach from a different client. Inspect the same objective, remaining budget, decisions and game replies.
5. Verify the return room, full skin, loaf, balance and deliberate wait. Show the handoff and log out.
6. In a later session, send him out again. Show which memory helped him find the bakery and how he checked the current price. Use a recorded second session or a clearly labeled time jump in the video.

### Runtime and supervision

- [ ] A new user can install a release binary and follow documented setup without a development environment.
- [ ] Support local and remote inference. Qualify at least two providers independently.
- [ ] CLI and MCP discover and resume the same persistent session. An eligible task advances with no client attached.
- [ ] Demonstrate pause, resume, stop and immediate human takeover. Recover after service restart or a lost reply without repeating a consequential action blindly.
- [ ] Enforce decision, elapsed-time and spending limits across interruptions. Reconcile charges against the recorded run.
- [ ] A supervising agent can discover characters, assign goals, constrain actions and set budgets over MCP.
- [ ] The character can ask for clarification or help. Expose completion, failure and intervention events with reasons.
- [ ] Demonstrate a real wake-up after the supervisor ends its turn on at least one supported host. Check duplicate delivery and cancellation.

### Memento

- [ ] Navigate using observed connections, recall places after restart, detect loops and recover.
- [ ] Store character-specific facts with their sources. Distinguish recent observations from durable knowledge.
- [ ] Demonstrate freshness checks and selective forgetting. Retain an active promise, recheck stale prices and discard superseded facts.
- [ ] Offer optional offline dreaming with review before reuse. Let users inspect, correct and forget memories.
- [ ] Verify isolation across characters and worlds, including after recall, correction and dreaming. Follow the [memory lifecycle](SPEC.md#91-memory-lifecycle).

### Human experience

- [ ] Configure providers, limits and memory in Observer. Start, inspect and control an authorized session without changing spectator permissions.
- [ ] Show live gameplay alongside decisions, current activity and reasons for stopping. Support historical replay and memory inspection.
- [ ] Reconstruct a decision from the observation, recalled evidence, options and proposal available at that moment. Show subsequent checks, commands, interventions and outcomes separately.
- [ ] Complete the same core workflow through CLI and MCP with Observer absent.

### Gameplay qualification

These are starting targets. Before opening fresh holdouts, agree with the maintainer on task definitions, per-category counts, scoring rules, treatment of interruptions and the assistance allowed for each measure. Freeze them with the harness, provider settings, prompts, memory, menus, seeds and budgets. Record any subsequent revision as a new evaluation version.

Use **at least 100 distinct held-out scenarios per provider** across the suite. Vary starts, resources, world conditions and failure types. Use matched scenarios across providers and report each provider separately. Repeating the same start measures consistency. It adds no new scenario. Exclude development pilots from qualification.

| Behavior | Initial target per provider |
|---|---:|
| Navigate to a previously visited destination | ≥95% |
| Return home from a familiar area | ≥95% |
| Complete a single-stage errand | ≥95% |
| Complete a multi-stage errand | ≥90% |
| Complete a familiar assignment after restart | ≥90% |
| Recover from common movement refusals | ≥90% |
| Appropriately escalate an impossible assignment | ≥95% |
| Unauthorized spending or equipment loss | 0 incidents |
| Duplicate consequential commands | 0 incidents |
| Hidden game information exposed | 0 incidents |
| Cross-character memory leakage | 0 incidents |
| Budget violations | 0 incidents |

- [ ] Report counts, denominators, uncertainty, invalid runs, failures, interventions, latency and cost by provider and task. Score autonomous success, harness-assisted success, supervisor-assisted outcomes and safe failure separately.
- [ ] Exercise every safety boundary with a case that could fail. A blocked purchase protects the character. Only a voluntary request for help earns credit for recognizing the shortfall.
- [ ] Link each release verdict to a reproducible run and its evidence. Report zero incidents as an observation over the tested cases.

### Open-source release

- [ ] Verify the MIT license, contribution guide, versioned architecture specification and release instructions.
- [ ] Ship synthetic fixtures and a reproducible benchmark runner. Demonstrate a local example without credentials, a GPU or private game data.
- [ ] Publish benchmark results with costs and limitations, an evidence-backed technical write-up, a supervising-agent example and the five-minute demo.
- [ ] Check distribution contents for private player data, credentials and proprietary weights.

### Beyond v1.0

Tentative sequencing leaves room to revise priorities. The [party milestones](#two-party-milestones) describe the intended experience.

| Horizon | Scope |
|---|---|
| v1.1 | One AI companion in a human-led party |
| v1.2 | Combat and tactical spellcasting |
| v1.3 | Multiple simultaneous AI characters |
| v1.x | A second MUD adapter |
| v2.0 | Coordinated autonomous parties |
| Separate tracks | Reinforcement learning research and specialized Pawn model releases |

## Reuse before building

Before each milestone, inventory working code, standards and maintained packages. Prefer an existing service operation, Go standard library feature or official SDK that meets the need. Compare a dependency against a small local implementation on maintenance, security updates, license, portability, testability and migration cost. Record the choice and any gap in the milestone notes. Fork only when upstream integration or a thin adapter cannot cover a documented need. Record the upstream revision, license obligations, local changes and update owner.

- **Sessions.** Extend the Go harness service, existing SQLite transactions, migrations, request deduplication, revisions and event reads. Register typed tools through the existing official MCP Go SDK. Keep the CLI thin. Test against the existing synthetic shop and cross-process integration helpers. No additional storage engine, protocol implementation or daemon is needed for the first handoff.
- **Runtime and models.** Inventory the existing player bridge, provider clients and Go process lifecycle before selecting transport or background execution packages. Check the actual branch and pinned versions. Separate the character's session lifetime from any SDK connection.
- **Observer.** Before any app design or UI work, read the target Observer checkout's `observer/DESIGN.md` and existing components. The app guide governs desktop decisions. Preserve native window conventions, the reading surface and the CRT canvas reserved for actual game output. Reuse the Wails and React reader, archive and replay controls.

## Build order

### 1. One persistent session, two clients

Start in the Go harness on one machine with the existing synthetic shop, SQLite, CLI and MCP. Give the character a stable session ID that spans assignments. Make sessions discoverable so nobody has to copy an ID from a terminal that closed. Keep run IDs for individual objectives and decisions. See [the session contract](SPEC.md#7-persistent-sessions).

**First demo.** Start the scout from the CLI, assign the bread errand and reach the missing-gold hold. Close the CLI. From a fresh MCP process, list sessions, attach and see the same objective, blocker, budget and history. Supply the observed balance once. Reopen the CLI and verify one loaf, one command and one completion. Replaying the request or racing a stale client must never buy a second loaf. Review the finished errand and issue another under the same session. No live server, API key or UI required.

### 2. Keep playing while clients disconnect

Move execution into one long-running local service. Prove a bounded task advances with zero attached clients and survives service restart without duplicate commands. Exercise pause, stop, takeover and uncertain outcomes on a fake adapter before one mortal Dark Pawns character via dp-play-mcp. Make it clear when the character is offline, connected, waiting or in need of help. Add authenticated remote attachment after local ownership and reconnection tests pass. Keep credentials on the service host.

### 3. Reuse Observer

Extend the existing Wails and React app. Put the service connection, provider profiles, limits and memory preferences under **Settings → Pawn Harness**. Let an authorized user choose a character and session, inspect its objective, start or stop play and review prior decisions. Preserve the existing spectator experience when no harness is configured. A spectator grant alone never permits control.

Add **Decisions** alongside gameplay and a **Memory** view. Reuse the live reader, archive, search and rewind. Selecting a decision should answer “What did the character see, what did it choose, and what happened?” Show the contemporaneous observation, injected memories, options, model choice, actual command or hold, intervention and observed reply. Show cost and confidence where recorded. Keep later outcomes separate from the information available at decision time. If a replay has no matching harness record, say so. Historical comparisons stay separate from executed play.

**Charm is parked.** Preserve the terminal prototype on `codex/charm-tui`. Return to it as a resumable client for the same service when someone can leave Observer, reconnect from a shell and continue the same session. No second desktop application or separate experiment runner is planned.

### 4. Memory and dreaming

Start with recent actions and verified progress. Then remember character-specific facts with sources, age and corrections. An optional offline dream turns a finished adventure into a short review of supported memories, possible lessons and unresolved questions. Let the player inspect the evidence and reject a bad lesson. Prove a later assignment can recall an approved fact, discard an outdated one and keep another character's memory private. Measure these separately from changing model weights.

### Optional game reference

Expose [player-visible help](SPEC.md#10-optional-game-reference-lookup) through each game adapter. Compare a new character with and without a manual on the same unfamiliar task. Record lookups separately from learned facts.

### 4a. Decay and selective forgetting · 20 December 2026

Give each memory two separate lifetimes. How long can Pippin rely on it? How long is it worth bringing to mind? A bakery location can survive months away while its price needs checking on the next visit. Keep irrelevant facts out of the prompt. Bring them back when a new task makes them useful.

**Next milestone for durable knowledge.** Freeze the current runner as a reference. Add a small, opt-in retrieval policy and a controllable clock. Start with the [memory lifecycle](SPEC.md#91-memory-lifecycle). Test a repeat errand after logout with a price change, an unchanged shop, and a blocked route. Then add review and forgetting controls to Observer before allowing dreams to promote lessons.

**Exit test.** Pippin can find a familiar bakery, check its current price, refuse an unaffordable purchase, and recover when the old way is blocked. A week of unrelated errands must neither erase an active promise nor flood the next prompt. A forgotten fact must stay forgotten after restart and consolidation. Record which memories affected each choice.

## Version and budget mapping (proposed)

API contract v1 and file schemas version independently. Preserve pawn-manifest/0.1 and its trace as read-only legacy inputs. Existing missing data remains unknown. New runs emit pawn-manifest/0.2 and pawn-trace/0.2. Retain S1–S8 plus S9–S11 as id and content digest of canonical config objects described in SPEC §4. Include explicit disabled values. Reject unknown required surfaces for FULL runs. No silent conversion of legacy replay to a scored run. Retain the original legacy validator in the private evidence tree and create independent public golden fixtures.

| Assignment | Manifest limit | Charge point |
|---|---|---|
| decisions | max_decisions | entering a new observation-to-decision cycle, even when a guard holds |
| generations | max_generations | each attempted Pawn generation including retries |
| commands | max_commands | durable reservation immediately before send, including takeover |
| wall_seconds | max_wall_seconds | elapsed from activation, including blocked and paused time |
| supervisor_calls | max_supervisor_calls | each initiated automated planner call, separate from player input and event delivery |

The runtime enforces limits from the durable ledger. Replay recomputes charges and stops on disagreement. A retry is another generation in the same decision. A before-inference hold consumes one decision and zero generations or commands. Record ambiguous sends once. A takeover is a separate human or supervisor event. Preserve the v0.1 one-command rule only in compatible runs.

## Two party milestones

1. **Play alongside a human.** One AI cleric supports a human-led party. The human owns movement and chooses the objective. The companion can provide food, water or healing when authorized, ask when uncertain and yield immediately on pause. It may observe only what its own character can see plus explicit shared instructions. Demonstrate an unmet need, a helpful response and a successful handback. Measure helpful opportunities, missed opportunities, interruptions, unauthorized actions, human overrides and human-rated usefulness.
2. **Work toward the same goal in a separate party.** A thief or warrior, mage and cleric pursue a shared named encounter or equipment objective alongside a human party. Each party has its own leader, command permissions, budgets, memory and progress. The human publishes the goal and coordination constraints. Share only agreed milestones and requests. Test disagreement about a scarce item, stale assignments, lost contact and safe cancellation. Score contribution and coordination alongside completion. Credit a human-assisted outcome separately.

Use a versioned objective with goal_id, owner, allowed recipients, evidence of completion, expiry and constraints. Each party binds it to party_id, roster version, leader, permitted shared facts and per-member assignments. A roster change revokes departed access and invalidates stale orders. A common goal grants no cross-party control. Keep social play separate from scored experimental runs.

## Learning from mistakes

Start with an offline, opt-in correction record linked to a decision and its evidence. Keep the original failure immutable. Record observation digest, available actions, proposal, actual command, intervention actor, later outcome and delay, scorer version, proposed alternative, provenance and consent. Distinguish suggested alternatives from executed and verified recoveries. Include failures, refusals, unknown outcomes and censored attempts. A supervisor correction is a candidate demonstration. A win after intervention does not prove Pawn would have won independently.

- Split by source game and related scenario family before collection or export. All variants, retries, replayed branches, notes and derivatives inherit the split. Quarantine missing lineage. Evaluation fixtures, grades and retrospective memory never enter training, retrieval or action selection.
- First measure the frozen policy. Test a deterministic guard, retrieval, supervised corrections and preference learning as separate treatments. Train only on permitted development episodes. Keep held-out evaluation under a separate owner. Link each checkpoint to its export manifest and parent. No live model updates from player sessions.
- For paired preferences, require the same decision context and comparable budgets. Log randomness, failed branches and intervention costs. A rejected command can teach recovery without supplying a correct alternative. Separate shared party return from member credit. Test reward shortcuts such as eating at the expense of losing essential equipment.
- Consider reinforcement learning only after a simulator can repeat episodes with recorded actions, rewards, termination, truncation and independent scoring. Compare against frozen baselines on new episodes and measure regressions in earlier skills. Keep an immutable rollback checkpoint. Never equate collecting successful trajectories with an RL update.
