# Pawn Harness

Give a small agent an objective, see where it gets stuck, and record who helped it recover.

This first experiment runs a synthetic shop in a local Go service. A supervisor asks a scout to buy bread. The scout cannot see its balance. The harness holds the purchase, records a blocker and waits for an observation. Supply five coins and the scout buys one loaf. Supply zero and the harness can distinguish a known shortfall from missing information.

The CLI and the Model Context Protocol (MCP) server use the same SQLite state. You can start a run in one and inspect or continue it in the other. The default demo uses a scripted policy and needs no paid API, game account, weights or GPU. You can also [connect a local model through MCP](docs/model.md) or [opt in to Gemini Decision 2](docs/gemini.md) for the same shop objective.

For a disposable local game, the [Dark Pawns bridge](docs/darkpawns.md) can attempt a single purchase or follow a short operator route to buy and eat bread through a second MCP server. It uses a separate run journal.

## Run the example

For the scripted example, install Go 1.25 or newer and jq for the example script. From the repository root, run

```sh
mkdir -p bin
go build -o bin/pawn ./cmd/pawn
go build -o bin/pawn-mcp ./cmd/pawn-mcp
./examples/shop.sh
```

The example uses a disposable database, checks for a hold before any command, supplies the missing balance and prints the recorded history.

## Drive a run

Set `PAWN_DB` to a private file shared by your clients. Use a new request ID for every mutation. Repeating an identical request returns its original result.

```sh
export PAWN_DB="$PWD/shop.db"
echo '{"request_id":"start-1","character_id":"scout","objective":"buy bread","max_decisions":3}' |
  bin/pawn assign --json
```

Use the returned run ID and revision when continuing. A stale revision protects against a second supervisor acting on an outdated observation.

| Operation | Input |
| --- | --- |
| `capabilities` | Empty object |
| `assign` | Request ID, character ID, objective and optional decision budget |
| `observe` | Run ID |
| `intervene` | Run ID, request ID, expected revision and observed gold |
| `events` | Run ID and an exclusive sequence cursor called `after` |
| `review` | Run ID |

## Connect an MCP client

Launch `bin/pawn-mcp` over stdio with the same absolute database path. For clients using an `mcpServers` configuration, replace the paths in this example.

```json
{
  "mcpServers": {
    "pawn": {
      "command": "/absolute/path/to/bin/pawn-mcp",
      "env": {"PAWN_DB": "/absolute/path/to/shop.db"}
    }
  }
}
```

This is a single-user local prototype. Give access only to trusted clients. An events read returns stored history. Host-triggered wake-ups, live games, parties and training are future work.

## Validate changes

```sh
go build ./...
go vet ./...
go test -race ./...
```

The integration test starts an actual stdio server, connects with the official Go MCP SDK and alternates transports during one run. See the [local contract](docs/protocol.md) for cursor and retry examples and the [design and research roadmap](docs/design.md) for how to separate policy decisions from human assistance.

[MIT license](LICENSE)
