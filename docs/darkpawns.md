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

The existing six fixture tools and their SQLite history remain separate. The default shop mode assumes the mortal is already in the shop. Neither mode earns coins or runs in the background.

## Guided food errand

With a fresh run path, set `PAWN_DP_ROUTE` to one through four space-separated directions. The process offers `dp_errand` in place of `dp_shop`. The example uses whichever mode the operator enabled.

```sh
export PAWN_DP_RUN="$(mktemp -d)/run.jsonl"
export PAWN_DP_ROUTE="east north"
./bin/dp-shop
```

This example route starts in Market Square. The operator chooses the route. The harness reads the initial room and equipment, walks the route and verifies each room change. It cannot tell whether a valid move took the intended path. Only the purchase decision goes to the local model. The harness issues `eat bread` after a confirmed purchase and checks the receipt and inventory. Use a hungry test character. There is no independent hunger check.

Inspect the top-level status and the nested movement, shop, eat and equipment evidence. A purchase can succeed even if eating fails. No automatic retry occurs. Success requires matching visible worn equipment and matching carried item names and identifiers before and after the trip. This comparison cannot detect a swap between identical items or changes to hidden properties.

Unset PAWN_DP_ROUTE to return to the single purchase demo. Both modes require a fresh journal for each run.

## Opt-in autonomous bakery exploration

With a fresh run path and `PAWN_DP_ROUTE` unset, set `PAWN_DP_EXPLORE=1` (or build and run `./examples/find-bread`) to enable `dp_find_bread` in place of `dp_shop`.

```sh
go build -o bin/pawn-mcp ./cmd/pawn-mcp
go build -o bin/find-bread ./examples/find-bread
export PAWN_DP_RUN="$(mktemp -d)/run.jsonl"
./bin/find-bread
```

The harness gives the local model (`PAWN_MODEL_URL` + `PAWN_MODEL_ID`) only the mortal-observed room name, visible exit directions, and bounded compact history (no room or destination IDs). It caps navigation at 12 local model calls, prevents repeating traversed edges, auto-inspects `list` on entering a visible bakery, and reuses the single guarded purchase decision and synced journal fence to buy and keep one loaf of bread without eating it.

### Open-actions mode and Memento v1 (offline read-only journal memory)

Set `PAWN_DP_OPEN_ACTIONS=1` in autonomous `dp_find_bread` mode to offer every visible exit (including previously tried exits) in canonical order plus `inspect_shop` (even if already inspected) on every navigation decision without repeated-choice veto, while keeping the 12-call navigation cap, identical recent-history policy, automatic bakery `list`, and single guarded purchase limit.

To supply offline local character memory from a previously completed successful `dp_find_bread` journal (`reserved`, `purchase_pending`, `completed` with balanced bread receipt) without dreaming or new MCP parameters, set the operator-only environment variables:

```sh
export PAWN_DP_OPEN_ACTIONS=1
export PAWN_MEMENTO_WORLD=kir-test-v1
export PAWN_MEMENTO_SOURCE=/absolute/path/to/prior-journal.jsonl
export PAWN_MEMENTO_OWNER=Pippin
export PAWN_MEMENTO_SOURCE_WORLD=kir-test-v1
```

* Leaving `PAWN_MEMENTO_SOURCE` unset keeps memory OFF and never opens any memory file.
* `PAWN_MEMENTO_OWNER` and `PAWN_MEMENTO_SOURCE_WORLD` provide explicit operator consent and attribution for legacy journals lacking owner/world metadata. Cross-character, cross-world, self-referential (`PAWN_DP_RUN`), malformed, truncated, unbalanced, scripted, or conflicting journals fail closed before issuing game commands.
* Only verified observed movement edges and the actual balanced bread receipt are extracted. Relevant past experience for the current room (such as the loop-erased prior successful path suffix from the last matching visit) is presented inside a delimited memory block as fallible prior-run facts, never with room IDs, file paths, credentials, raw text, option re-ordering, or hints outside the memory block. Live observations take precedence when exits or shop stock conflict with stale memory.
* When active, `dp_find_bread` emits sanitized `memory` metadata (`schema_version`, `mode`, `source_digest`, `memory_digest`, and `references`) on the exploration result and per-decision step references without paths, passwords, raw text, or future-event fields.

**Limitations (v1 vertical slice):** Read-only import of a single prior `dp_find_bread` journal only; no dreaming, remote consolidation, automatic journal discovery, multi-journal merging, or interactive forgetting/review workflow. Location lookup uses internal GMCP room numbers (never shown to the model), so renumbered rooms will not match prior experience.
