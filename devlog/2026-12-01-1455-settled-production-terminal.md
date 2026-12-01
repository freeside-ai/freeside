# A Production Terminal Settles Once It Is Proven (#388)

Chose marking a production terminal's inbox row `settled` once it agrees with
the stage driver over re-collecting it from the driver on every reconcile
pass, because the driver's state for a finished invocation can disappear (a
pruned or reset state directory). Before this change, that absence made
`collectTerminal` fail with `ErrUnknownInvocation`, the error stopped the
reconcile loop, and a run whose outcome was already durable became a daemon
that would not stay up.

Source: issue #388's contract and implementation plan.

## Decision

- **The mark lives on the row's own `status` column.** `inbox.status` already
  exists, is always `pending` today, and has no CHECK, so no migration is
  needed. Inbox rows now hold `pending` or `settled`; outbox statuses are
  unchanged.
- **Settling is bound to the exact payload.** `SettleInbox` updates only the
  pending row with the same key, kind, and payload bytes. A row that differs,
  or is missing, is refused with `ErrImmutableConflict`, so only the row that
  was proven gets settled.
- **A collected terminal settles as it is written.** `recordProductionTerminal`
  builds the row from the same pass's driver collection, so it agrees with
  the driver by construction. It passes an explicit `collected` flag; every
  other writer records the row pending.
- **A pending row is authenticated once.** `acceptProductionAttempt` still
  decodes and validates every row and still asks the publication lane's own
  durable proof first. A pending row is then authenticated against the
  driver and settled in its own internal write. A disagreement returns before
  the settle, so it keeps failing closed on every pass.
- **A settled row skips the driver.** It is not collected again, so the
  liveness observation and usage readings `collectTerminal` repeats are
  skipped for it. Both describe a finished invocation already observed once.

## Rejected

- **Settling on `completion == nil`:** the plan proposed it, but the
  publication lane's `recordCompletedTerminal` also passes a nil completion
  when its task has no re-evaluation. That row comes from the publication
  task, not the driver, so settling it on insert would skip driver
  authentication. The explicit `collected` flag replaced it.
- **An in-memory settled set:** it doesn't survive a restart, so the first
  pass after a restart over a lost driver state would fail again.
- **Treating `ErrUnknownInvocation` as success for any recorded row:** it
  trusts a row never proven against the driver, which the contract rules
  out: a fabricated or corrupted row could then suppress collection.

## Trust

The settled bit grants no authority. A recorded terminal has already crossed
acceptance, `requireProductionAdmissionRecord` re-applies no current policy,
and the threat model trusts the daemon's own database. The mark only records
that a check already passed, so `outbox.go` and `SettleInbox` stay off the
Tier A path list; `production_workflow.go`, which decides when a row may be
settled, is already on it.

## Refute-First Findings

One fresh-context reviewer tried to prove the change wrong and found no
blocker. Its findings, each settled:

- **Settle-on-insert on `completion == nil`:** confirmed by the author before
  review, against the plan. Fixed with the `collected` flag (Rejected,
  above). The reviewer then traced every `collected = true` caller to
  `settleProductionAttempt`'s collection and found no other path.
- **Another inbox reader depending on `pending`:** disproved by trace. The
  one reader that checks for `pending` reads `agent_completion` rows, which
  nothing settles. The other readers of terminal rows check kind and payload
  only.
- **A daemon already stuck before this change stays stuck:** allowed. Its row
  is still pending, so if the driver's state was already gone, the first pass
  still fails authentication. Recovering it would mean trusting an unproven
  row, which the contract rules out.
- **A settled row skips `requireProductionAdmissionRecord`:** allowed. That
  check reads a row that never changes, and the settled row passed it before
  it was settled.
- **An older binary rejects `settled` in `RecordInbox`:** allowed. Only a
  manual downgrade reaches it; `undo_update` restores the pre-update
  database.

Revisit when the stage driver gains a way to prune a finished invocation's
intent on purpose, or when another writer records `production_stage_terminal`
rows: a new writer must choose `collected` deliberately.
