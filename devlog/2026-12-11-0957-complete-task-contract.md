# Complete Task Contract

Issue #4599, a `kind:contract` unit, Tier A because it rebuilds a table.
Agent decisions inside the plan the owner handed over. The acceptance policy
that serves the command is #4601, and the app's presentation of it is #4602.

## Decision

Chose to rebuild `task_lifecycle_facts` with an open `kind` check, and to
record an operator's completion there as a new `operator_completed` fact,
over storing operator completions in a second fact table.

- **One fact list keeps one reader.** `TaskWIP`, `DisplayLifecycle`, the
  task history, and the closure foreign key from `task_workflow_closures`
  all read one ordered list per task. A second table would make every reader
  merge two ordinal sequences, and the closure key could name a row in only
  one of them.
- **The `kind` check now rejects only the empty string.** The domain's
  `valid()` predicate is the single registration point for kinds (the enum
  convention), and the store re-gates every fact on read. The old `IN` list
  repeated the enum in SQL and forced a rebuild for each new kind; an open
  check means the next kind is an add-only change.
- **The rebuild uses a hold table under `PRAGMA defer_foreign_keys`,** as
  `0160_enrollment_generation_optional_digest.sql` does, because
  `task_workflow_closures` references the table. The migration test proves
  facts and closures survive and the foreign key still refuses a closure of
  a missing start.
- **An operator completion grants nothing on its own.** It carries no
  binding unit, so it never writes a `work_unit_completions` row, and the
  store refuses to read one unless an earlier `started` fact with the
  matching source ID, run, and campaign, and a `task_complete_commands` row
  for that start, back it.

## Compatibility Level

Raised `x-compatibility-level` from 4 to 5 and kept the floor at 0. The new
`CommandResultRecord` arm is breaking under oasdiff, so the level rises. The
floor stays because no daemon sends the arm until #4601 serves the command,
and an older app never submits `complete_task`; an older app reading a newer
daemon meets the new lifecycle and fact values as the generated `unknown`
cases it already tolerates.

## Unserved Until #4601

The daemon accepts `complete_task` in the schema but answers 400
`unknown_command_kind`, the answer a daemon gives any kind it doesn't serve.
Chose that over a 501 or a feature flag because clients already handle it,
and #4601 replaces the empty dispatch case with the acceptance policy
without changing the wire shape.

## Rejected Options

- **A second table for operator completions.** Rejected for the reasons
  above: two ordinal sequences per task and a closure key that could reach
  only one.
- **Extending the `IN` list in the rebuild.** Would keep the SQL copy of the
  enum and need another rebuild for the next kind.
- **Raising the compatibility floor.** Would refuse older apps that never
  send the new command and already decode unknown enum values.

Revisit when a fact kind needs a column the current table lacks.

## Refute-First Findings

A fresh-context reviewer tried to prove the change wrong before commit and
confirmed no blocker.

- **Confirmed, fixed: the mock spent a revision on a refused completion.**
  The mock bumped its revision before building the cancellation target, which
  can refuse a foreign run; it now bumps after.
- **Allowed by decision: the store doesn't refuse an unbacked
  `operator_completed` fact at write.** Nothing in this unit writes one, and
  the read refuses it. #4601 writes the fact and its command row in one
  accepting transaction, and must also hold the command to the current start
  and one row per start.
- **Allowed by decision: the read refusal is a plain error, not
  `ErrRowInconsistent`.** Lifecycle facts are Tier B, and the test-growth
  guard keeps new non-Tier-A reads on plain validation.
- **Disproved by checks: the rebuild loses rows, indexes, or closures.** The
  migration test keeps facts and closures, and the recreated table has the
  baseline's keys and no index or trigger to lose.
