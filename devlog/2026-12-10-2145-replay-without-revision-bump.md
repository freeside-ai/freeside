# Skip Store Revision Bumps on No-Op Engine Replays

## Bottom Line

`submitProductionRunTx` and `reattemptProductionRunTx` now report whether they
wrote to SQLite, and their `Store.Write` boundaries (`submitProductionRun` and
`ReattemptProductionRun`) return `errReplay` when a validated replay wrote
nothing (#4554). Returning `errReplay` rolls back the write transaction without
incrementing `server_state.revision` or closing `Store.RevisionChanged()`, then
maps back to success with the validated result. The audited Tier B reconcilers
called from `Engine.Reconcile` (`operator_feedback.go`, `specification.go`,
`specification_discussion.go`, `publication_continuation.go`, and
`held_work_notice.go`) use the same `errReplay` pattern for no-op replays.

## Explicit Write Tracking Over Three Alternatives

Chose an explicit `wrote` result paired with the engine's existing `errReplay`
sentinel (the pattern `task_completion.go`, `task_stop_items.go`, and
`closure_settlement.go` already use) over three alternatives:

- **Global SQLite `total_changes()` detection in `Store.Write`:** rejected
  because SQLite counts idempotent `UPDATE` and `ON CONFLICT DO UPDATE`
  statements as changes even when no logical state moved, and because
  suppressing commits globally inside `store` would hide intentional revision
  bumps behind a database-driver heuristic.
- **A read-only precheck that skips `submitProductionRun` or
  `ReattemptProductionRun`:** rejected because skipping the replay path would
  stop re-checking stored runs, invocations, resolved policies, and markers
  against their submissions on every pass, and would bypass the durable
  transition hooks around `submitProductionRun` in
  `startApprovedImplementation`.
- **A blind `errReplay` whenever the run already exists:** rejected because the
  replay path still carries repair writes (approving an initial attempt whose
  `ApprovedSpecDigest` was unset, superseding open earlier-attempt failure
  cards, and inserting a missing publication reservation), and rolling back
  blindly on `!runCreated` would silently discard them.

## Write Accounting Invariant

Every write inside `submitProductionRunTx` must set `wrote`:

- `authenticateProductionAttempt` writes only when `specificationGrant != nil`
  and the attempt row's `ApprovedSpecDigest` was empty before
  `tx.ApproveProductionAttempt`.
- `supersedeEarlierAttemptFailures` writes only when it concludes at least one
  open execution-failure card, counted directly.
- `runCreated` covers creating the run and task assignment, resolved policy,
  agent invocation, ownership marker, work-unit declaration, submission
  milestone, and task start or readmission.
- `publish.ClaimInvocation` writes only when `publish.classifyInvocation` sees
  the free state, which is `tx.GetOutbox` returning `store.ErrNotFound` for the
  reservation key. Checking that key before claiming tracks reservation
  insertion without widening the `internal/publish` API.

`reattemptProductionRunTx` reports `created || resumed || submitWrote`. Callers
that already run inside a larger transaction (`rerunProductionAttempt` in
`daemon_rerun.go` and `parkProductionAttempt` in `quota_park.go`) discard the
boolean and never return `errReplay`.

Any future write added to the `!runCreated` branch of `submitProductionRunTx`
or the replay path of `reattemptProductionRunTx` must set `wrote`; otherwise
`errReplay` will roll that write back without an error.

## Refute-First Record

Each claim below tried to show that `errReplay` rolls back a real write.

- **Approval write on replay:** disproved by trace. `ApproveProductionAttempt`
  updates the row only when `ApprovedSpecDigest` is empty, the exact
  condition the pre-read checks; the first approval commits with the new run.
- **Superseded earlier-attempt card:** disproved by
  `TestSteadyStateWritingReplayCommitsAndBumpsRevision`, which supersedes a
  late card on replay and sees the revision rise by one.
- **Missing publication reservation:** disproved by trace. The pre-read uses
  the key `classifyInvocation` reads, and `ClaimInvocation` inserts only on
  its not-found state. Nothing deletes outbox rows, so this case arises only
  on legacy data, and it has no dedicated test.
- **New attempt, resumed run, task start or readmission:** disproved by
  trace. `PutProductionAttempt` sets `created`, a resume creates the run, and
  every run-creation write sits behind `runCreated`.
- **Skipped closed-workflow check:** disproved by trace. The rollback skips
  `Store.Write`'s closed-workflow membership check, which reads only closures
  recorded in the transaction, and a replay records none.
- **Tier B reconcilers:** disproved by trace. Each returns `errReplay` only
  after its outbox entry, item, or run already existed. Their earlier
  artifact and invocation writes are immutable inserts that commit together
  with that entry, so nothing new is written.
- **Future writes on these paths are rolled back silently:** allowed by
  decision. The hand-set `wrote` flag is the chosen design, and the store-wide
  alternative is the rejected `total_changes()` option above.

## Classification

Tier A by path (`daemon/internal/engine/production_workflow.go` and
`daemon/internal/engine/production_attempt.go`). All validation gates,
cancellation fences, and repair writes remain intact; only no-op commits on
validated replays roll back instead of advancing `server_state.revision`.

Revisit when the replay path stops performing repair writes, or when the store
offers a write-tracking contract that distinguishes logical state changes from
idempotent SQL writes.
