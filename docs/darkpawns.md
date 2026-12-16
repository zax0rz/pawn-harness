# One loaf through two MCP servers

A supervisor connects over stdio to pawn-mcp. Pawn Harness launches a trusted local dp-play-mcp binary over stdio using the Go MCP SDK. Only that child logs into the loopback game. Use a disposable mortal on a private test server. A successful command spends in-game coins.

Start a [local model](model.md) and export PAWN_MODEL_URL and PAWN_MODEL_ID. Supply DP_CHAR_NAME and DP_CHAR_PASS through the operator environment. Keep credentials out of prompts, command arguments and tracked files. Provide an existing character in an open shop that lists a loaf of bread.

```sh
mkdir -p bin
go build -o bin/pawn-mcp ./cmd/pawn-mcp
go build -o bin/dp-shop ./examples/dp-shop
export PAWN_DP_MCP=/absolute/path/to/dp-play-mcp
export DP_HOST=127.0.0.1 DP_PORT=7777
export PAWN_DP_RUN="$(mktemp -d)/run.jsonl"
./bin/dp-shop
```

The example prints structured results. Use `-pause` to wait for a newline after login while a test operator places the mortal. The harness has no admin tool. The model receives numerical shop inputs in the existing shop task. It cannot supply a game command.

Setting PAWN_DP_MCP adds three tools. Each takes an empty JSON object.

* `dp_connect` reserves a new absolute journal path and logs in.
* `dp_shop` reads the shop and attempts at most one purchase. Inspect the returned status and receipt. The example calls twice to demonstrate cached replay.
* `dp_disconnect` closes the player session. Exiting the server also cleans up.

Use one trusted supervisor per process. Keep the journal in a private local directory. It records a synced purchase_pending entry before a buy can leave the harness. After a crash or an ambiguous receipt, check the actual character before authorizing another run. A new path is a new authorization. The journal prevents reuse of the same path across restarts. It cannot provide atomicity with the game or protect against another controller using a different path.

The existing six fixture tools and their SQLite history remain separate. This experiment covers one shopping task only. It does not navigate to the shop, earn coins or run in the background.
