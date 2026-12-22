# pawn-menu

Prints the commands a Dark Pawns character could try at each step of a
recording. It reads `dp-play-mcp` snapshots as JSON Lines on stdin and writes
one JSON menu per row. It opens no sockets and sends no commands.

```sh
go run ./cmd/pawn-menu < game.jsonl
```

Each option has the exact `command`, a `description`, and the `source` that
justifies it, such as `exit east` or `door north closed`. `reasons` lists what
was left out because the evidence was missing or unsafe. Room numbers and item
numbers never appear.

An offered command can still be refused. The game does not send item types, so
`drink sword` is offered like `drink flask`, and carried items are named by a
guess from their displayed name. The first malformed row stops the run with
exit code 1.

Recordings can contain private data and must stay outside the repository.
