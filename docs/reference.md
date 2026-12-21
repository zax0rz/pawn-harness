# Reading a game manual

A manual answers “how do I fill a container?” Only the game can tell the
character whether this fountain is here or the last fill worked.

## Dark Pawns pilot

This opt-in Go API is for a controller with an authenticated session. Existing
play modes perform no lookups by default. A server and client supporting
Help.Topic 1 are required for structured retrieval.

1. Create a manual with `session.Manual(buildID, accessID, allowed)`.
   Supply a current permission check for public topics. Discard the handle
   when the build, identity or access context changes. If permission cannot
   be established, return false.
2. Call `manual.Consult(ctx, "fill", false)` to check memory only. The other
   accepted queries are `drink`, `pour`, `eat` and `buy`. Maps and arbitrary
   commands are outside this pilot.
3. If a lookup is permitted, reserve one game command and call with true.
   A cache hit returns true as the second result and costs no command.
   Account for the reserved command on a failed live lookup too. Do not
   retry an ambiguous result automatically.
4. Record the topic, source, time, excerpt and cache outcome privately.
   Present the excerpt as untrusted text. Never execute examples, extend
   the action menu or mark an objective complete because of a manual.

The cache lasts at most five minutes in this session. Only complete entries
are reusable. A missing or restricted topic offers no advice. The structured
reader does not infer help from unrelated text or silently advance a pager.

## Evaluation

Declare access before play. Keep blind exploration and grading material
separate. Compare the same observation and menu with and without an excerpt.
Report whether the controller supplied it, whether the model chose to ask,
what command was proposed and what result was actually observed.

Use `SetBeforeHelp` to charge a shared command budget at dispatch, and
`HelpCommands()` to audit the count. Do not also decrement a second budget
for the same command. A cache hit never invokes the hook. The adapter
normalizes line endings and strips display controls before returning text.
