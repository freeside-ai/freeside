# A Card Write That Loses to a Workflow Closure Records Nothing

Abandoning a task while the engine wrote one of its quarantine cards put
`prod` in a durable stop (#4755, found live in #4617). The engine checked
`RequireRunWorkflowOpen` in a read, then wrote the card in a separate write.
When the abandon committed between the two, the store refused the card with
`ErrTaskWorkflowClosed`, and the engine treated that refusal as a failed pass.
Now the engine paths listed below, each of which checks closure in one
transaction and writes a task-owned card in another, treat the write's own
refusal exactly like the check before it: no card, no error. Card writes that
have no closure check at all are a separate defect, tracked in #4757.

## Choices

- **The store's refusal is the authoritative closure check.** Chose matching
  `store.ErrTaskWorkflowClosed` from the write over holding a lock across
  the read and the write, or moving the read into the write. The store
  already refuses the card inside the write transaction that would commit
  it, so its answer can't be stale; the earlier read stays only as the fast
  path that skips building the card. The match is `errors.Is`, so it also
  covers `store.ErrTaskDeleted`, which wraps the closure error: a deleted
  task needs no card either.
- **Only the closure sentinel is matched.** Chose not to widen the match to
  `workflowAdvancementFenced` (which also accepts a cancellation fence) or to
  any other error. A card bound to the wrong run still fails with its own
  error (`ErrParentKeyMismatch`, a stale write), and a test shows a different
  write error still fails the quarantine pass.
- **Dispatch matches at the call site, not in the helper.** In
  `dispatchIntents`, a closure refusal of a delivery-refusal or specification
  failure write moves on to the next intent, as `acceptCompletedInvocations`
  already does for its accept writes. The refused write rolls back whole, so
  the intent stays pending, and `retireClosedWorkflowIntents` retires it on
  the pass that sees the closure. The helpers keep returning the error, so
  any other caller still sees it.

## Paths Fixed

- `recordProductionQuarantine`'s create write, `refreshProductionQuarantine`,
  and `releaseProductionQuarantine` (`production_workflow.go`). These cover
  every quarantine caller without caller edits.
- The iterations-exhausted card in `reconcileSpecificationGates` and
  `recordSpecificationRevisionFailure` (`specification.go`), whose closure
  check is the gate's separate read.
- The `recordSpecificationFailure`, `recordSpecificationFailureWithCause`, and
  three `recordProductionDeliveryRefusal` calls in `dispatchIntents`
  (`invocation.go`).

## Paths That Can't Race

Each was read at `9d822cdbb` and left unchanged.

- **Publication workflow cards** (`production_publication.go`,
  `production_reentry.go`, `production_review_gate.go`,
  `review_diminishing.go`): `advanceTask` absorbs the closure error through
  `workflowAdvancementFenced`. No wrapper between those writes and
  `reconcileTask` flattens the error chain (no `%v` wrap, no
  `errors.New(err.Error())`).
- **`ensureItem`** (`fake_workflow.go`): its caller `reconcileRuns` matches
  the closure error.
- **`reconcileHeldWorkNotices` and `recordAttempt`**: the check and the write
  share one write transaction, so no closure can commit between them.
- **`recordProductionTerminalWithCompletion` and
  `supersedeEarlierAttemptFailures`**: their callers match the closure error.
- **`RetireClosedTaskWorkflowItems`**: it writes Expired cards, which the
  store's closure refusal skips.

## Refute Pass

A refute-first reviewer and a fresh-context reviewer each tried to break
the change.

- **A matched refusal comes from another episode: disproved by a trace.**
  Every patched write targets a run-subject card, so the store resolves the
  refusal to that run's own episode. The membership check that can refuse
  for any closure runs only when a transaction creates a run or records a
  start, and no patched transaction does either.
- **A swallowed dispatch refusal strands its intent: disproved by a
  trace.** The refused write rolls back, so the intent stays pending. The
  next `Reconcile` runs `reconcileWorkflowClosures` before dispatch, and
  `retireClosedWorkflowIntents` retires it. `dispatchIntent` also retires a
  closed intent itself.
- **A lost release leaves an Open quarantine card: allowed.** The card
  stays Open only until `RetireClosedTaskWorkflowItems` expires it on the
  next pass. The release test asserts the Open state directly, because
  cleanup is off in that test.
- **A caller acts on a nil from `recordSpecificationRevisionFailure`:
  disproved by a trace.** `reconcileSpecificationGates` skips closed runs at
  the top of its loop, and the operator-feedback callers only count a
  `false` result.
- **A publication card write flattens the error chain: disproved by a
  check.** No engine production code wraps an error with `%v` or `%s` or
  rebuilds it with `errors.New(err.Error())`.
- **Operator-feedback failure cards have no closure handling: confirmed,
  pre-existing, deferred to #4757.** `recordOperatorFeedbackFailure` writes
  an Open card with no closure check, and its callers don't match the
  refusal. A reproduction returned the closure error, and it recurs on
  every pass, because the command's source card is already concluded and
  cleanup never retires it. `enqueuePublicationContinuation` has the same
  shape by trace. These sit outside this unit's paths.
- **Another episode's closure rolls back a retry's terminal: allowed.**
  `supersedeEarlierAttemptFailures` can touch an earlier attempt's card in a
  closed parent episode, so the current run's terminal write is refused and
  its caller skips it. This predates the change and heals on the next pass,
  once cleanup expires the earlier card.
- **The dispatch and specification sites have no test: allowed by the
  plan.** Those writes have no seam between the check and the write. Each
  gets the same one-line match the quarantine test covers.

Revisit when the store's closure refusal in `PutAttentionItem` changes, or
when `retireClosedWorkflowIntents` stops running on every pass that sees a
closure.
