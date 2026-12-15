#!/bin/sh
# Run from the repository root after building bin/pawn.
set -eu
command -v jq >/dev/null || { echo 'Install jq to run this example.' >&2; exit 1; }
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
export PAWN_DB="$dir/shop.db"
run=$(bin/pawn assign --json <<'JSON'
{"request_id":"start","character_id":"scout","objective":"buy bread","max_decisions":3}
JSON
)
echo "$run" | jq .
echo "$run" | jq -e '.status == "blocked" and .commands == 0' >/dev/null
echo "$run" | jq '{request_id:"supply",run_id,expected_revision:.revision,gold:5}' |
  bin/pawn intervene --json >"$dir/done"
jq . "$dir/done"
jq -e '.status == "succeeded" and .commands == 1' "$dir/done" >/dev/null
echo "$run" | jq '{run_id}' | bin/pawn review --json
