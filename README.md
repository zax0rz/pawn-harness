# Pawn Harness

<img src="docs/assets/pawn.svg" alt="A chess pawn at a command prompt" width="96" height="96">

**Give a small model an objective. See what it did, where it got stuck, and who helped it recover.**

Pawn Harness is a Go toolkit for supervised agents in text worlds. A supervisor sets the objective and can step in. A policy proposes an action from what it can observe. Pawn checks the action, sends it if allowed, and records what the world says happened. The CLI and MCP server share the same local SQLite state, so you can start a run with one and inspect or continue it with the other.

A model saying “I bought bread” isn't a receipt.

## Try it in a minute

You need Go 1.25 or newer, `jq`, and a POSIX shell. The default demo uses a scripted policy and a temporary database. After the Go dependencies are downloaded it runs locally, with no model, API key, game account, or GPU.

```sh
git clone https://github.com/zax0rz/pawn-harness.git
cd pawn-harness
mkdir -p bin
go build -o bin/pawn ./cmd/pawn
./examples/shop.sh
```

The scout is asked to buy a loaf. Its balance is unknown, so Pawn blocks the purchase **before any command is sent**. The supervisor supplies five coins. The scout buys one loaf for two coins, leaving three. The JSON trace distinguishes the supervisor's observation, the policy's decision, the command, and the outcome. Reporting a balance of zero is a different case from not knowing the balance at all.

## How it fits together

```text
Supervisor (CLI or MCP)
    | objective, budget, intervention
    v
Pawn Harness <--> Policy (scripted or model)
    | checked command / observed outcome
    v
World (synthetic fixture or game adapter)
```

The harness gives the policy the observations and choices for that task. The policy proposes; the harness decides what to allow. The run record distinguishes proposed actions, dispatched commands, observed outcomes, and help from the supervisor. Session and worker features can continue eligible tasks without a client attached. The experimental Dark Pawns bridge uses a separate run journal; a local database commit does not guarantee a game command ran exactly once.

## Pick your next step

| I want to… | Start here |
| --- | --- |
| Drive a run by hand or connect an MCP client | [Local protocol and examples](docs/protocol.md), [MCP quick config](#connect-an-mcp-client) |
| Use a local model instead of the script | [Local-model guide](docs/model.md) |
| Pause, resume, or reattach across processes | [Durable sessions](docs/sessions.md), [background worker](docs/worker.md) |
| Try a bread errand in a private Dark Pawns instance | [Dark Pawns bridge](docs/darkpawns.md), [local game worker](docs/worker-mcp.md) |
| Understand how to compare policies fairly | [Design and research contract](docs/design.md) |

### Connect an MCP client

Build `go build -o bin/pawn-mcp ./cmd/pawn-mcp`. For a client that uses an `mcpServers` configuration:

```json
{
  "mcpServers": {
    "pawn": {
      "command": "/absolute/path/to/pawn-harness/bin/pawn-mcp",
      "env": {
        "PAWN_DB": "/absolute/path/to/private/shop.db"
      }
    }
  }
}
```

Use the same absolute `PAWN_DB` value in the CLI to inspect those runs. The MCP server runs over stdio. Use a trusted client and keep the database private; this is a single-user local prototype, not a hosted service.

## Project status

- **Try today:** The synthetic shop, shared CLI/MCP state, durable sessions, bounded worker jobs, and optional model policies.
- **Experimental:** [Dark Pawns](https://darkpawns.org/) is the first game adapter. The current examples cover a guarded purchase and a bounded bakery search on a disposable private instance. They're useful for studying decisions and recovery, not proof that a model can play the whole game. Some experiments use a prior journal as read-only memory. Remote-provider experiments are optional; the quickstart never calls one.
- **Navigation:** [Ordered objectives](docs/objectives.md) verify arrival and support explicit recall of a completed map for the same character.
- **Missions (opt-in pilot):** [Compound errands](docs/mission.md) give one character an ordered goal, a step budget, a coin budget and a deadline, with pause, stop and human takeover. The [store](docs/mission-store.md) verifies every observation and charge across client disconnects and worker restarts. Off by default; a [synthetic world](docs/mission.md#synthetic-world-offline-credential-free) supports offline demos and [character-scoped memory](docs/mission-memory.md), and an [independent grader](docs/mission-evaluation.md) checks recorded runs.
- **Planned:** Durable character knowledge, memory decay, offline dreaming and companion play. See the [v1.0 release criteria](docs/ROADMAP.md#v10-release-criteria) and [working specification](docs/SPEC.md).

Pawn is separate from Dark Pawns. The fixture and shared harness don't require the game.

## Contributing

Start with [CONTRIBUTING.md](CONTRIBUTING.md). A small, repeatable example of a wrong choice, a correctly withheld action, or a supervisor intervention is often more useful than a polished success story.

[MIT License](LICENSE).

### Game manuals

The [reference library pilot](docs/reference.md) lets an opted-in Go controller
request a visible help topic and reuse it briefly in the same session.
