# Contributing to Pawn Harness

Start with a small, repeatable case. A pawn taking the wrong exit, retrying after a lost receipt, or stopping when it should ask for help is a useful contribution. You don't need a model subscription or access to a real game server to work on the core harness.

## Run the checks

Use Go 1.25 or newer. Install `jq` if you're running the [shop walkthrough](README.md#try-it-in-a-minute).

```sh
go mod verify
test -z "$(gofmt -l .)"
go build ./...
go vet ./...
go test -race ./...
```

These are the checks in [CI](.github/workflows/test.yml). The integration suite includes a real stdio MCP process talking to the same local store as the CLI. Use a fresh temporary database or journal for a repro. Keep model calls and live game credentials out of tests; use a fixture, stub, or disposable loopback game as appropriate.

## Where to make a change

- **CLI/MCP or session behavior:** Keep the transports in agreement. For mutations, check the retry or stale-revision case as well as the happy path. For a worker change, check what happens during a pause, cancellation, or restart.
- **Policies, prompts, or memory:** Keep the policy's proposal distinct from what the harness and supervisor did. Compare the same initial observations, choices, and budgets. Say what help each run got, keep the failure cases, and report how many runs you actually tried.
- **Game adapters:** Keep game-specific logic out of the shared harness. Give the policy only information available to the player. Test the actual observed result, not just a proposed action or a successful tool response. If a command's outcome is uncertain, observe before retrying.

See the [research contract](docs/design.md#research-contract), [wire protocol](docs/protocol.md), and [session contract](docs/sessions.md) for more detail.

## Open an issue or pull request

For a bug, include the revision, what you ran, what you expected, and a minimal sanitized trace of what happened. For a behavior change, include the same repro, the exact test commands and results, and anything you couldn't verify. Keep the PR focused. A small docs fix doesn't need an experiment report.

If a reviewer needs to see a cross-process sequence or a policy comparison, follow the [PR evidence guide](docs/pr-artifacts.md). Put the result and the test commands directly in the PR body even if you also attach a report.

**Use public-safe fixtures in public.** Don't post credentials, private game logs, player details, hidden game state, held-back evaluation cases, local paths, or raw model traffic. Check screenshots and embedded files too. When replacing private evidence with a synthetic fixture, label it as such.
