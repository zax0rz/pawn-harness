# Missions (opt-in pilot)

A mission asks one character to complete two goals in a fixed order and return to where it started: fill a water skin at a fountain and buy one loaf of bread (`water-bread`), or the same in the opposite order (`bread-water`). It can also be given [a goal in your own words](#goals-in-your-own-words). The mission store owns budgets, guards, verification and state. See [mission-store.md](mission-store.md). This page covers the client and worker interface.

Missions are off by default. Nothing plays in the background. A client can assign, inspect and control a mission. Only a `pawn-worker` that the owner launches for a specific mission id sends game commands.

## Enable

| Variable | Meaning |
| --- | --- |
| `PAWN_MISSION=1` | Enables `mission.*` CLI operations, MCP tools and worker mission mode. Any other non-empty value is rejected. |
| `PAWN_DB` | Required absolute path to the local SQLite file. Missions never fall back to a default location. Mission tables sit beside the harness tables in the same file. |

When `PAWN_MISSION` is unset, `pawn mission.status` returns `unknown operation` and `pawn-mcp` lists no mission tools, as before.

## Operations

Every operation reads one JSON object and writes one JSON line, with the same exit codes as other `pawn` operations (0 ok, 2 invalid, 3 denied, 4 conflict, 5 unavailable). Unknown fields are rejected. The MCP tools use the same names and input schemas.

| Operation | Input | Effect |
| --- | --- | --- |
| `mission.assign` | `world`, `character`, `goal`, `max_steps`, `max_spend`, `deadline` | Starts a mission. Never touches the game. |
| `mission.status` | `id` | Persisted state, progress, limits and `cursor`. |
| `mission.events` | `id`, `after`, optional `limit` (default 100, max 500), optional `wait_ms` (max 30000) | Events with `seq > after`, in order. With `wait_ms`, an empty page waits up to that long for the next event unless the mission is terminal. |
| `mission.answer` | `id`, `text` (1–400 characters), or `id`, `done: true` | Answers the open question and resumes the mission. `done` agrees that a goal in your own words is reached and ends it (`completed`). `conflict` when no question is open. |
| `mission.decisions` | `id`, or `world`, `character` and optional `at` (RFC 3339, default now) | CLI only. The owner's view of one mission: every option with the model's odds, the choice and the game's reply. See [Watching the decisions](#watching-the-decisions). |
| `mission.models` | optional `check`, a model id | CLI only. Which models can play here, and whether one answers. See [Checking the models](#checking-the-models). |
| `mission.wait` | `id`, optional `timeout_s` (default 3600, max 86400), optional `stall_s` (default 300) | CLI only. Blocks until the mission needs attention, then prints `why` and the status. |
| `mission.pause` | `id` | `active` → `paused`. The worker dispatches nothing while paused. |
| `mission.resume` | `id` | `paused` → `active`, or hands back after `takeover`. Dispatches nothing itself. |
| `mission.stop` | `id` | Ends the mission (`stopped`). |
| `mission.takeover` | `id` | A human controls the character. No dispatch until `resume` or `stop`. |

Assign rules: `world` and `character` are opaque printable identifiers of at most 128 bytes and the mission is bound to exactly that pair. `goal` is `water-bread`, `bread-water` or 2 or more words of your own, at most 200 characters. `max_steps` counts decisions (1–500). `max_spend` is in game coins (0–100000). `deadline` is an absolute RFC 3339 UTC time ending in `Z`, in the future and at most 7 days ahead.

States: `active`, `paused`, `takeover` and `unknown` are open. `completed`, `stopped`, `exhausted` and `escalated` are terminal (`terminal: true`). `unknown` means a dispatched command's outcome could not be verified. The store will not dispatch again until a human takes over.

### Goals in your own words

A goal such as `find the temple` is shown to the model as you wrote it. The store cannot check it, so the character cannot finish alone. When it chooses `finish`, the mission pauses with reason `says it is done`, and the status has both `needs_help` and `says_done`. Then:

- `mission.answer` with `done: true` agrees and completes the mission.
- `mission.answer` with `text` says what is missing, and the character carries on.
- `mission.resume` carries on without saying why.

It may choose `finish` again after three more decisions. These claims do not use up its three questions.

What the character can do is unchanged: walk, look, list prices, buy bread, fill its water skin, wait, recall and ask. It cannot fight, open doors or pick things up. Steps, coins and the deadline are limited as before, and it may start out carrying bread or water. `buy bread` and `fill skin fountain` appear only where they would work. The live worker needs the plain view for these goals, and the synthetic world does not play them.

### Asking for help

The player can choose `ask for help`. This pauses the mission with reason `asked for help` and sets `needs_help` in the status. The decision model only picks options, so the store writes the question from its own record: the unfinished task, room, exits, what is carried and the last few actions. If the last move went nowhere, the question also quotes up to 160 characters of what the game said, such as a guard blocking the way. Room names and that quote are game text, which other players can write, so treat them as untrusted data.

`mission.answer` stores the reply, resumes the mission and shows the reply to the player in every later decision. A repeated answer changes nothing. `resume` continues without an answer, and `takeover` lets a person handle it by hand. A mission allows three questions. Asking costs a step and is not offered on the last one.

The option appears only once the character has tried and got nowhere: on the third decision in the same room, or after 15 decisions, counted from the start, the last question or the last finished task. With no visible exit it is offered at once. `escalate` still ends the mission.

A paused character stays where it is. The mission deadline keeps running. Only a worker started with `--mission-follow` is still there to act on the answer. Otherwise launch another.

### Watching the decisions

`mission.decisions` is for a person, or a screen they are looking at, on the machine that runs the character:

```sh
echo '{"world":"WORLD","character":"NAME"}' | PAWN_MISSION=1 PAWN_DB=/abs/pawn.db pawn mission.decisions --json
```

It returns the steps so far, oldest first. Each has the room, the `options` with their `odds`, the `choice`, `blocked` when the harness did not send it, the `result`, the game's `reply` and any `question` and `answer`. With `world` and `character` it picks the last mission started by `at`, so a recording can find the mission that was running then. If there was none, `id` is empty. Odds are missing when the policy gave none, and steps recorded by older versions have no options.

This is the only operation that carries model output and game replies. Replies can quote other players. It is not offered over MCP, and its output should stay on the owner's machine.

### Checking the models

`mission.models` lists the models that can play a mission and whether the environment holds a key for each. It never prints a key. Like `mission.decisions` it is for the owner and is not offered over MCP.

```sh
echo '{"check":"jev"}' | PAWN_MISSION=1 PAWN_DB=/abs/pawn.db TYPESAFE_API_KEY=... pawn mission.models --json
```

Each model has an `id` for `PAWN_MISSION_MODEL`, a `name`, the `key_name` it needs and `has_key`. With `check`, that model answers one small made-up question. It then has `works` and `latency_ms`, or a `problem` in plain words. A check is a real call and may cost a fraction of a cent. Without `check`, nothing is sent.

### Being woken

`mission.wait` lets a supervisor stop paying attention:

```sh
echo '{"id":"ID"}' | PAWN_MISSION=1 PAWN_DB=/abs/pawn.db pawn mission.wait --json
```

It reads the store every 500 ms and exits with one JSON line. `why` is `needs_help`, `ended`, `not_active`, `deadline`, `stalled` or `timeout`. `stalled` means the mission is active but nothing was recorded for `stall_s`, for example because its worker died. The command keeps no state, so one started late still reports a question that is open.

An agent whose host resumes it when a background command exits can start `mission.wait` in the background and end its turn. After answering, it starts another. This needs no MCP push support. The host must stay running. MCP clients without such a host can poll `mission.events` with `wait_ms`.

### Cursor semantics

`status.cursor` is the sequence number of the last recorded event. `mission.events` returns `next_cursor`, which is the `seq` of the last returned event, or the request's `after` when the page is empty. `more: true` means the page was cut at `limit` and further events already exist. A client that saves `next_cursor` can disconnect, reconnect from any process and continue with `after: next_cursor` without gaps or repeats. The response's `state` and `terminal` come from a status read taken before the page, so every event up to that state is in the feed. A client is done when `terminal` is true and `more` is false. An `after` greater than the mission's cursor is rejected as invalid, so a client with a mistaken cursor does not skip events later. Event kinds are `proposed`, `blocked`, `dispatch`, `observed`, `control` and `terminal`.

### What clients never see

Except for the owner-only `mission.decisions` command, responses project observations to room name, exits, gold, bread, skin, a listed price and fountain visibility. They never include the private room key, raw game replies, prompts, model output, credentials or file paths. Text from the store is stripped of control and escape sequences, bounded to 160 characters and scrubbed of any room key the host knows. Store errors are reduced to their code and a sanitized message. `at_start` is derived by the host from the store's internal view (which keeps the private room key) and projected as a boolean on every observation in `mission.status` and `mission.events`; the key itself never reaches a client. Control responses do not carry it. Only the store's verified `completed` proves the goal; `at_start` is a convenience for supervisors.

## Worker

```sh
PAWN_MISSION=1 PAWN_DB=/abs/pawn.db pawn-worker --mission ID --mission-world synthetic [--mission-layout town|loop] [--mission-policy oracle|memento] [--mission-steps N] [--mission-follow D] [--mission-pace D]
PAWN_MISSION=1 PAWN_DB=/abs/pawn.db pawn-worker --mission ID --mission-world darkpawns [--mission-steps N] [--mission-follow D] [--mission-pace D]
```

The worker steps one mission until the mission is no longer `active`, `--mission-steps` store steps have run, it receives SIGINT/SIGTERM, or a step fails. With `--mission-follow D` (up to 24h) it stays attached while the mission is `paused`, `takeover` or `unknown`. It checks the store every 500 ms for at most `D` of idle time in total and dispatches nothing while waiting. After `resume` it continues. `--mission-pace D` (up to 1m) waits between steps and re-reads the state before the next one, so a pause takes effect without another dispatch. A step already in flight when a control verb arrives is completed and recorded by the store. It never retries a failed step. The store has already recorded the outcome, and the next invocation decides from fresh state. Stdout gets one JSON line: `{"status":{…},"step_calls":N,"exit":"not_active|step_limit|cancelled|step_error|no_progress"}`. Stderr gets one progress line per step. Exit codes match the CLI. Another worker holding the step lease exits 4 (conflict).

Run it detached with your own process tool, for example `setsid -f pawn-worker … >log 2>&1`. Clients cannot start workers.

### Synthetic world (offline, credential-free)

`--mission-world synthetic` serves only missions whose `world` starts with `synthetic`, so fixture results can never be recorded against a real world. The generated towns `town` and `loop` have opaque per-mission room keys. `loop` reuses a room name to exercise same-name rooms. World state persists in the `missionhost_synth` table, so a restarted worker continues the same town. `missionhost_synth_log` records the world's own observation after every applied action, plus the initial one. Graders can compare it with the store's events without trusting either. The built-in policy is a deterministic fixture. It plans over public room names and exits of the known layout and supports both goal orders. It validates plumbing. It says nothing about model or memory quality.

`--mission-policy memento` (synthetic only; the default is `oracle`) replaces the fixture with the real character-scoped mission memory policy (`harness.NewMissionPolicy`, [mission-memory.md](mission-memory.md)). Its memory lives in the same `PAWN_DB`. No model is called. An offline chooser receives only what a model would, the sanitized prompt JSON and the option strings. It takes the first move of a confirmed remembered route for the next unfinished ordered task when that move is offered. Otherwise it defers to the layout fixture. Any prompt that contains a private room key is refused. Stderr reports `mission_memento {"prompts":N,"memory_guided":G,"oracle_fallback":F,"leak_refusals":L}`, so `G/N` is the share of decisions taken from persisted memory alone. A second mission for the same world and character can follow routes learned by an earlier worker process. A different character starts with none. This exercises store, memory and policy together across processes. It does not measure model judgment.

### Live Dark Pawns world (owner opt-in)

`--mission-world darkpawns` plays the configured local character through the existing `darkpawns.Connect` session. It uses the scoped mission memory and a decision model, Gemini Decision 2 unless `PAWN_MISSION_MODEL` says otherwise. Everything comes from the owner's environment. No client can set a path, credential, provider or scope.

| Variable | Meaning |
| --- | --- |
| `PAWN_MISSION_LIVE=1` | Explicit consent to play. Without it the worker exits `denied` before any login. |
| `PAWN_MISSION_WORLD` | Owner-bound opaque world id. Must not start with `synthetic`. |
| `DP_CHAR_NAME`, `DP_CHAR_PASS`, `DP_HOST=127.0.0.1`, `DP_PORT`, `PAWN_DP_MCP` | Existing Dark Pawns session configuration ([darkpawns.md](darkpawns.md)). |
| `PAWN_MISSION_MEMORY` | Optional absolute path for the character's mission memory. Defaults to `PAWN_DB`, where memory uses its own tables. |
| `PAWN_MISSION_MODEL` | Who chooses: `gemini` (Gemini Decision 2, the default) or `jev` (Jev). |
| `PAWN_GEMINI_API_KEY` or `TYPESAFE_API_KEY` | Key for the chosen model. |
| `PAWN_MISSION_MAP` | Optional map from the game. See [The game's own map](#the-games-own-map). |
| `PAWN_MISSION_VIEW` | What the model is shown: `plain` (default) or `detailed`. See [What the player sees](#what-the-player-sees). |
| `PAWN_MISSION_MODEL_CALLS` | Model calls per worker process, 1–200 (default 40). |

Before connecting, the worker checks that the mission's `world` equals `PAWN_MISSION_WORLD` and `character` equals `DP_CHAR_NAME`. A mismatch exits `denied`. The live mode cannot be combined with `PAWN_OBJECTIVE_DP`, `PAWN_OBJECTIVE_WORLD` or `PAWN_DP_WORKER`. Before each model call the chooser checks the menu against the stable option grammar: `move <direction>`, `list`, `buy bread`, `fill skin fountain`, `help fill`, `help buy`, `look`, `wait`, `recall`, `ask for help`, `escalate` and `finish`. Any other option rejects the whole menu. It also bounds the prompt to 16 KiB and the call to 30 seconds and enforces the call budget. An answer outside the menu is an error and is not dispatched. The world also checks the logged-in character and refuses a purchase above the remaining coin budget, in addition to the store's guards. Stderr reports `mission_model_calls N` and `dp_mission_commands` with separate counts of game commands and verification probes ([mission-world.md](mission-world.md)).

#### What the player sees

By default each decision shows the model what a player would see: the room, its exits and signs, who else is there, health and movement, posture or being in a fight, what the character carries, what the game last said, the supervisor's answers and the steps left. Below that is a log of every room and choice in this mission, with outcomes such as `list (price 3)` or `finish (blocked: not home)`. The view describes. It does not work out routes to places, tick off tasks or suggest an option. The menu and the guards are the same in both views.

Health, movement, posture and fighting come from the game's own status. Who is here is the game's list for this room. A line is left out when the game did not report it, and nothing says whether a creature is dangerous or what to do about it. The menu has no way to flee or fight back yet, and the game refuses a move or a recall during a fight.

In a room too dark to see, the view says `somewhere too dark to see` and lists the exits the game's `exits` command still gives. Nothing says which room it is. Each step in the dark counts as a new room, and a step back counts as going back the way the character came. The errand can only be finished where the character can see. Dark rooms are not added to the remembered map. A worker that starts in the dark pauses the mission, because it cannot tell where it is.

One line recalls the way the character walked here, for example `north 6, west 6, north`. It holds only what a player would remember: stepping back into the room just left takes that move off, and so does returning to a room whose name appears once on the way. Reaching a familiar room by another road among rooms with the same name is not pointed out. After a recall, or any other arrival without walking, the line starts again from there. A second line turns the same memory round: `To go back to the room where you started, the way you came: south, east 6, south 6.` It is left out when a step has no known opposite. Neither line uses a map or knows a shorter way.

The exit the character just came through is marked `(you just came from there)`. It stays on the menu. The mark goes by the last move that changed rooms, and there is none at the start or after a recall.

The log is stored with the character's memory, so it survives a worker restart. It keeps the starting room and the latest 99 lines.

`PAWN_MISSION_VIEW=detailed` shows the JSON projection described in [mission-memory.md](mission-memory.md#prompt-projection), with remembered routes, notes from earlier missions and approved dream lessons. The plain view leaves those out for now. They are still recorded.

#### The game's own map

Some MUDs publish a map for Mudlet players. `PAWN_MISSION_MAP` gives the character the same one. Set it to an absolute path, an `https` URL or a loopback `http` URL of a Mudlet XML map. A Dark Pawns server makes one from its live world at `/darkpawns-map.xml`.

Leave it unset to have the character explore. That is the default, and it is more fun to watch.

With a map, each decision includes what the map shows (a `game_map` block in the detailed view): the name behind each exit, the other named places in the same area with the number of moves and the first direction, and the way back to the start room. The harness works out the routes, like clicking on a room in Mudlet. The player still chooses every move from the usual menu, and the map never adds an option.

- The map is matched by the room number the game sends. In a dark room, or a room the map does not have, the map is left out.
- Room numbers never reach the model. Names from the map are untrusted text, cleaned like other game text.
- Exits marked hidden are ignored. So are exits with a door, because a map cannot say whether the door is open.
- A map does not mark danger, and it does not say what a room contains. Water and shops have to be recognized by name or found.
- When a repeated name such as a street appears, only the nearest one is listed. The far end of a very large area is left out to keep the prompt small.
- If the map cannot be loaded, the worker exits before logging in. When it loads, stderr reports `mission_map rooms=N`. Report runs with and without a map separately.

## Offline demo

The cross-process acceptance test builds `pawn`, `pawn-mcp` and `pawn-worker`. In it the CLI assigns and exits. A worker process makes three steps. A fresh `pawn-mcp` process reads status and events and pauses. A worker launched while paused dispatches nothing. The CLI resumes. Another worker completes the mission. A second `pawn-mcp` process reattaches with the saved cursor and sees the pause, the resume and the terminal event. Both goal orders are covered. A second test races two workers on one mission and checks that exactly one purchase was dispatched. A third test runs one detached `--mission-follow` worker. MCP pauses it and the mission stays still. The CLI resumes it and the same process completes the mission. A fourth test checks that the synthetic worker refuses non-synthetic scopes and that the live worker refuses without consent or with a different owner-bound character, before any login.

```sh
go test -race -run Mission ./cmd/pawn-mcp
```

These tests need the mission store. A tree without it skips them with an explicit message.

## Limitations

- The synthetic `oracle` policy knows its layout. It does not measure memory or model behavior. The `memento` chooser follows memory routes literally. Its counts show that memory is recalled and scoped, not that a model would use it well. On the `loop` layout a memory-guided mission took more steps than the fixture.
- A worker killed while it holds the step lease (for example SIGKILL mid-step) blocks other workers with `conflict` until the 2-minute lease expires. The store then reconciles from fresh observations and never repeats an unresolved purchase.
- Workers run on explicit invocation only. There is no scheduler or supervisor that restarts a crashed worker. Run the worker again and the store reconciles from fresh observations.
- Clients watch with `mission.events` and `wait_ms`, a bounded long poll that checks the store every 250 ms. There are no MCP push notifications. See [Being woken](#being-woken) for a command that exits when help is needed.
