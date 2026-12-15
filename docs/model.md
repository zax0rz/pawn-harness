# Run a local model through MCP

This example connects a real text model to a synthetic bakery. The model proposes an action. The Go service owns the balance, price, decision budget, authorization and outcome. It accepts a local chat-completions endpoint provided by the operator. No weights, credentials or private game transcripts ship in this project.

## 1. Start an inference server

Use a trusted local service that accepts a non-streaming POST to `http://127.0.0.1:PORT/v1/chat/completions` with `model`, `messages`, `temperature: 0`, and `max_tokens: 352`. It must echo the configured `model`, set `choices[0].finish_reason` to `stop`, and return up to 4,096 bytes of assistant text in `choices[0].message.content`. Use a distinct model ID for each checkpoint. The ID is an operator label. Keep hashes of the actual files for research.

For an existing PEFT adapter, the optional Python example uses a locally cached Qwen2.5-1.5B-Instruct base. The example was exercised with Python 3.12, PyTorch 2.10.0, Transformers 5.27.1 and PEFT 0.22.0. From a compatible environment, run

```sh
HF_HUB_OFFLINE=1 python examples/local_model.py \
  --adapter /absolute/path/to/adapter --model-id my-pawn --port 48123
```

The adapter directory must include adapter_config.json and adapter_model.safetensors. Use compatible weights you have permission to run. The example loads local files only. It uses CUDA if available, otherwise CPU. The service is single-user, binds to IPv4 loopback and has no authentication. Stop it with Ctrl-C when finished. Anyone with access to that local port could submit work.

## 2. Run the supervisor

From another terminal in the repository root, select the exact configured ID and endpoint.

```sh
export PAWN_MODEL_URL=http://127.0.0.1:48123/v1/chat/completions
export PAWN_MODEL_ID=my-pawn
go build -o bin/pawn-mcp ./cmd/pawn-mcp
go run ./examples/mcp-shop -gold 5 > shop.jsonl
tail -1 shop.jsonl | jq '.result | {run, events: [.events[] | {type, actor, data}]}'
```

The example launches the built server over stdio with the official Go MCP SDK. It uses a disposable store, ignoring any existing PAWN_DB. Each output line is a tool response. A successful program exit means the protocol exchange finished. Check the final run status to see whether the model bought bread.

1. Discover capabilities and assign `buy bread` with `policy` set to `model`. A missing balance should hold the run before inference.
2. Observe, then supply the balance using the current revision. The supervisor supplies no action.
3. Inspect events and review. The offered keys are `inventory`, `buy_bread`, `look` and `wait`. Only a valid purchase proposal can spend money. The harness checks affordability. A nonpurchase leaves the fixture without a purchase.
4. Repeat with `-gold 0` or `-gold 2` to test insufficient funds or exact price. Each invocation starts a fresh run.

For a persistent session, configure the same environment on your MCP server and call the tools directly. The CLI also accepts `"policy":"model"` on assign. Omitting the policy keeps the scripted fixture. Treat model responses and trace data as untrusted text. Do not post private traces.

## Trace and retry semantics

A model run stores the configured model ID at assignment. Retain the same ID and configure the endpoint in each process that will intervene. The fixture guard handles the first decision without a model call. An intervention with known gold allows one generation. A committed `model.attempt` event identifies the model, hash of the rendered messages, raw response, parsed choice and any inference error. A proposal is distinct from a command. Count `command.sent` events to determine whether a purchase actually occurred.

Inference runs outside the SQLite write transaction. A second client racing the first may also perform inference. The revision and retry checks prevent a second committed purchase. The trace is a log of committed transitions. Abandoned or losing calls can still consume inference time without appearing in that trace. Use a single supervisor per run for measurement and retain provider request counts separately. Replaying a committed request returns the original result.

The database schema upgrades on open to add policy and model identity. Existing runs retain the fixture policy. Back up an existing store before upgrading and avoid running different binary versions against it.
