# `pawn-replay-combat`

`cmd/pawn-replay-combat` is a standalone, offline CLI that replays
player-visible `dp-play-mcp` stdout structured snapshots or `mudclient`
trajectory JSONL through `internal/darkpawns/combat/replay` and prints a
safe operator summary, diagnostics, and last state.

It opens no sockets, spawns no subprocesses, reads no secrets or credentials,
and never outputs raw game transcripts, private communications, raw commands,
world identifiers (`Room.Info.num`, exit destinations, `Room.Entities.num`,
item `vnum`, floor items), character/player names, or session aliases.

## Supported Inputs

- **`dp-play-mcp` stdout JSON-RPC 2.0 stream** (`-format auto` or
  `-format mcp-stdout`): extracts `result.structuredContent` from snapshot tool
  calls (`connect`, `observe`, `send_command`, `wait`) and safely skips &
  counts non-snapshot protocol messages (`initialize`, `tools/list`,
  `resources/*`, `prompts/*`, `disconnect`, notifications) and error frames
  without echoing raw payloads.
- **Unwrapped MCP `CallToolResult` objects** (`-format auto`): extracts
  `structuredContent`.
- **Direct structured snapshots / `TrajectoryRecord` JSONL** (`-format auto` or
  `-format jsonl`): decodes newline-delimited `ObserveResult`,
  `CommandResult`, or `TrajectoryRecord` (`state_after`) objects, a single
  JSON object, or a JSON array of objects via `replay.DecodeWireSnapshot`.

## Usage

```sh
# Audit a trajectory JSONL file from disk (text summary)
go run ./cmd/pawn-replay-combat -safe-targets rat,wolf trajectory.jsonl

# Audit a dp-play-mcp stdout capture from stdin (JSON output + sanitized steps)
go run ./cmd/pawn-replay-combat -safe-targets rat -format mcp-stdout -output json -steps < dp-stdout.ndjson

# Offline what-if guard evaluation (never dispatches any command)
go run ./cmd/pawn-replay-combat -safe-targets rat -policy safe -input trajectory.jsonl
```

### Exit Codes

- `0`: Input decoded and replayed cleanly (report written to stdout; check
  report `phase`, `halt_reason`, `rejected_observations`, and `diagnostics`).
- `1`: Input read/decode error, oversized/empty input, or zero snapshots found.
- `2`: Invalid CLI flags or invalid `combat.Config` bounds/allow-list.

## Limitations

- Strictly offline replay using `internal/darkpawns/combat` and
  `internal/darkpawns/combat/replay`; does not connect to any server or
  dispatch commands.
- In default `-policy observe` mode, `combat.Observe` evaluates observed
  snapshots without synthesizing pilot proposals. Pilot-requested flee
  counters (`FleeAttempts`, `FailedFlees`, `Escapes`) only advance when
  `combat.Guard` approves `ActionFlee` (e.g., under `-policy safe`), whereas
  automatic server escapes (`ServerEscapes`) are attributed directly from
  refreshed observation evidence.
- Documented Dark Pawns wire/reducer schema gaps (negative HP on downed/dead
  states, death-to-menu suppressing `Char.Progression`, async `gmcpVitals()`
  skew, failed flee leaving room/entities stale, omitted `health_bucket==0`,
  `Room.Entities` not re-emitted mid-fight) are preserved fail-closed and
  surfaced in `diagnostics.schema_gaps` and `last_state.last_observed`.
- Input is bounded to 32 MiB and 100,000 JSON records.

## Checks

```sh
go vet ./cmd/pawn-replay-combat/...
go test -race ./cmd/pawn-replay-combat/...
```

### Experience and completion

The progress report grades the recorded status and progression stream,
independently of any simulated choices. It measures net XP including losses.
A verified level transition requires fresh, consistent observations. A gain
during combat does not prove a kill. Check the public score counters separately.
Use one character per input and unique session aliases across reconnects.
Raw captures can contain private data and must stay outside the repository.

`-min-movement` (default 20) sets the movement points a character needs before
the guard approves a new fight, so it can still flee. Below it the replay reports `recover` instead of `idle`.
Zero disables the check.

Use `-rest-near rat,clerk -safe-targets rat` to allow recovery beside an idle
clerk without permitting attacks against the clerk. The recovery list replaces
the default list. Supply every tolerated keyword, including numbered mobs'
base keywords. Use only in an offline scenario whose bystanders you know.
