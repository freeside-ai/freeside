# Stream the Claude Reviewer's Events

## Bottom Line

The Claude reviewer now runs with `--output-format stream-json --verbose`
(#4410), so its events file grows while it runs and #4398's live view
shows it. The command reads the findings from the one terminal `result`
record on the CLI's stdout, and appends the CLI's stderr to the events
file only after that read. The findings bytes, the terminal failure
message, and the usage parse are unchanged. The command is part of the
Claude review and shadow review configuration digests, so both move and
an operator approves them again (`daemon/README.md`, Upgrade past the
Claude reviewer's stream output).

## The Pinned CLI

Proved on `@anthropic-ai/claude-code@2.1.319`, the version
`images/agent-claude/Containerfile` pins, installed with npm on the host
(this host has no Apple `container` CLI, so the image itself didn't run),
signed in with the host's own Claude login rather than a setup token. With
the review's flags and the findings schema against a one-file workspace:

- `-p` refuses `--output-format stream-json` without `--verbose`
  ("When using --print, --output-format=stream-json requires --verbose").
- With `--verbose`, stdout was 13 JSON lines (`system` init, `assistant`,
  `user`, `rate_limit_event`, `system` thinking-token records), ending in
  one `type: result` record whose `structured_output` matched the schema
  and whose `usage` the existing `exec.ExtractClaudeUsage` reads. Stderr
  was empty.

## Stdout Alone, Stderr After

Chose to send stdout and stderr to separate files and read the result
from stdout alone, over keeping them merged as before. Merged, a JSON line
the CLI writes to stderr sits among the stream's records, and a read that
takes the terminal record from many lines can't tell it from stdout. Appending stderr to the
events afterwards keeps its diagnostics in the stored events.

## Exactly One Terminal Record

The `jq` step parses every stdout line strictly and prints
`structured_output` only when exactly one record has `type: result`. A
non-JSON line, a non-object line, no terminal record, or several print
nothing, and collection fails as a missing result does. Taking the last
of several would read a result the CLI never meant as its answer.

## The Re-Approval

Accepted the digest move, as the Codex connector fix did
(`devlog/2026-10-22-1700-review-connector-paths.md`): the command is what
the digest approves, and a changed command should need a person's
approval before an unattended run uses it.

## Exposure the Stream Adds

`--verbose` writes tool calls and their results into the events,
including the files the reviewer reads. Two consequences:

- **Size.** A review that reads large files grows toward the 8 MiB events
  limit (`maxCodexReviewEventsBytes`), past which collection keeps no
  output. The proof's review was 16 KB. The live suite logs the size of a
  real one.
- **The run's credential.** The reviewer can read its setup token, from
  the snapshot file or its environment: under
  `--dangerously-skip-permissions`, `--allowedTools Read Grep Glob` only
  pre-approves those tools, and the CLI still offers Bash (#4420 records
  this). Before, the token reached the events only if the reviewer quoted
  it in its answer; now a tool result that reads it lands in a record.
  This is the reviewer residual #4398 recorded
  (`devlog/2026-12-09-1302-reviewer-live-view.md`, The Residual): the
  live view withholds on a credential-rule match, and the kept copy is
  served unscanned until #4412.

## Refute-First Findings

One fresh-context reviewer tried to prove the change wrong before commit.

- **Confirmed and fixed: two digest goldens went stale.**
  `cutover-review-configuration-digests.golden` (its two Claude shadow
  lines; the fixture's routed reviewer is Codex, whose line holds) and
  `shadow-review-composition-digest.golden` now pin the moved digests.
- **Allowed: verbose output can pass the 8 MiB events limit.** Recorded
  above; collection then fails closed.
- **Allowed, as before: appended stderr still feeds the failure message
  and usage.** A `type: result` line on stderr can replace the terminal
  failure message and add usage, as it could when stderr was merged. The
  result file is protected, which is the authority that matters.
- **Allowed, as before: jq takes the last of duplicate keys, while the Go
  readers skip a line with duplicates.** Only a process writing raw bytes
  to the CLI's stdout could produce one, and `jq -e .structured_output`
  read it the same way.

## Revisit When

- The reviewer's tools are actually limited (#4420), which narrows the
  credential exposure above.
- A normal review's events approach 8 MiB.
