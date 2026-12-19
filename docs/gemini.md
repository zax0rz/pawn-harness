# Gemini Decision 2

The optional `gemini` policy sends one text observation and one four-way choice to Google's [Decisions API](https://aistudio.google.com/docs/decisions-api). The Go SDK handles the request. The existing `fixture` and `model` policies remain scripted and loopback-only respectively.

## Try the synthetic shop

Set `PAWN_GEMINI_API_KEY` in the operator environment using a secret manager. Keep the key out of command arguments, JSON, prompts, transcripts and source control. Setting this variable allows trusted clients of the process to request remote inference, which can incur charges. Standard Google environment keys alone do not enable this policy.

```sh
mkdir -p bin
go build -o bin/pawn-mcp ./cmd/pawn-mcp
go run ./examples/mcp-shop -policy gemini -gold 5
```

The example starts a fresh local database and prints JSON. Use `-gold 0` for a separate affordability test. A run with unknown gold holds before any model request. Supplying zero is a known observation and can trigger a request. The guard blocks unaffordable proposals independently of confidence.

For the CLI or an MCP supervisor, send this object to `assign` and use the [normal intervention protocol](protocol.md).

```json
{"request_id":"start-01","character_id":"scout","objective":"buy bread","policy":"gemini"}
```

The policy and model ID are pinned to the run. Set the key in each process that will resume it. Removing the key disables new Gemini decisions. Check `supported_policies` for availability. The `model_policy` field describes the separate local endpoint.

## Local game bridge

To use Gemini for the purchase step of the [Dark Pawns demo](darkpawns.md), also set `PAWN_DP_PROVIDER=gemini` in the operator environment. The default bridge uses the local model. The game and MCP transports remain local. The cloud request includes a synthetic bakery description, step number, gold, loaf count, price, objective and four fixed choices. Character identifiers, room text, credentials for the game, transcripts and other equipment stay out of that request.

To use Gemini (or `jev`/`openai`) for opt-in autonomous `dp_find_bread` exploration, also set `PAWN_DP_ALLOW_REMOTE=1` as documented in [docs/darkpawns.md](darkpawns.md). Standalone `dp_shop` with `PAWN_DP_PROVIDER=gemini` does not require `PAWN_DP_ALLOW_REMOTE=1`.

## Reading results

The provider scores inventory, buy_bread, look and wait. Only buy_bread can lead to a purchase. Inspect the actual command and receipt. A choice alone never proves a purchase. Successful responses include `choice_evidence` in fixture model attempts or bridge shop results with confidence, probabilities by action, input tokens (−1 if unavailable) and elapsed milliseconds. The raw field records the chosen key. The prompt digest covers the model, observation, instructions and criteria.

Google sorts option IDs before evaluating them. Reordering a JSON map therefore does not test menu sensitivity. Record this as a separate choice task from free-form local generation. Confidence is diagnostic and has no spending authority.

Use one supervisor per run. Replaying a committed intervention returns the saved result, but competing requests may both reach Google before the database commits. There is no account-wide spending cap. Use provider-side quotas and usage reports for billing.
