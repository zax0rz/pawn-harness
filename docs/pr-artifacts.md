# Evidence a reviewer can replay

Start with the smallest experiment that answers a review question. For example, can a second worker buy the same loaf twice? Run the [synthetic shop walkthrough](worker.md) with a disposable database, run the worker again, and compare the command count and session event cursor. Repeat with zero gold in a new database. Report what happened even when the check fails.

## Choose the format

Use Markdown for a short table or screenshots. Use self-contained HTML for a timeline, a comparison or a small interactive demo. Give each report a readable static summary. Keep graphics inline, avoid remote requests and test at narrow and wide widths. Use native disclosure controls where possible. Escape all data interpolated into markup. Review the rendered result and its source before publication.

For desktop reports, follow the application's design guide. An Observer report uses warm paper, ink, fine rules, a restrained oxblood accent and aligned numbers. Reserve its dark transcript surface for actual game output. Label illustrations and synthetic examples clearly.

Include the question, tested revision, setup, measured outcomes, a negative control, reproduction steps and limitations. Distinguish a scripted fixture from a model decision or a live game. Never present an earlier run as evidence for a new head.

## Publish from a trusted checkout

GitHub's [PR artifacts preview](https://docs.github.com/en/pull-requests/how-tos/review-pull-requests/adding-artifacts-to-a-pull-request) must be available to the publisher. The examples use the official [GitHub CLI extension](https://github.com/github/gh-pr-artifact). Install it with `gh extension install github/gh-pr-artifact` if needed. Check the [current reference](https://docs.github.com/en/pull-requests/reference/pull-request-artifacts) if the preview changes.

Keep generated files outside the checkout. Start with a clean tree at the PR head and capture the full SHA before testing. Set PR_URL to the intended pull request and REPORT to the reviewed HTML file. Run the publishing step only when authorized.

```sh
set -eu
: "${PR_URL:?set the PR URL}" "${REPORT:?set the report path}"
test -z "$(git status --porcelain)"
tested=$(git rev-parse HEAD)
test "$tested" = "$(gh pr view "$PR_URL" --json headRefOid --jq .headRefOid)"
# Run the documented checks here and generate the report for $tested.
# Inspect the report and all assets before continuing.
test -z "$(git status --porcelain)"
test "$tested" = "$(gh pr view "$PR_URL" --json headRefOid --jq .headRefOid)"
gh pr-artifact publish "$PR_URL" "$REPORT" --commit "$tested"
gh pr-artifact list "$PR_URL"
```

For Markdown with an image, reference `./before.png` in the document and publish from the sanitized report directory.

```sh
gh pr-artifact publish "$PR_URL" --name ui-review --body-file review.md \
  --attach ./before.png --commit "$tested"
```

Verify the name, commit association and rendered contents in the Artifacts tab. Use a stable name for updates. After a new push, repeat the checks and publish a fresh version. Keep a concise text fallback and link the artifact from the PR. Never grant a write token to untrusted PR code to automate publishing.
