# Remove Redundant Writer-Failure Mark in Ward Handoff

## Decision

Chose to remove the second `MarkWriterFailed` call and `st.writerFailureStatus`
assignment from `Backend.Handoff` (`daemon/internal/ward/handoff.go`), hoist
`!st.preserveForRecovery` onto the entire deferred journal-close guard, and
free the in-process lease slot (`b.freeLeaseSlot(st)`) when
`st.preserveForRecovery` skips `b.teardown`, over keeping the second store
write and patching its error path.

## Why

When a ward writer exits with a nonzero outcome marker, `observeWriterOutcome`
(`daemon/internal/ward/writer_outcome.go`) already records the failure durably
inside `checkProof` before deleting `names.WriterObserver`. On a journal write
failure, `checkProof` leaves `st.preserveForRecovery` and `st.leaveJournalOpen`
true and returns `errors.Join(ErrWriterFailed, err)`; on success, it clears
both flags and sets `st.writerFailureStatus = &status`.

Repeating `b.cfg.Journal.MarkWriterFailed` in `Backend.Handoff` introduced a
second store write after the failure was already durable. If that second write
failed, `Handoff` set `st.preserveForRecovery = true` without setting
`st.leaveJournalOpen = true` and returned an error that dropped
`ErrWriterFailed`. Deferred cleanup then skipped `b.teardown` (leaving
`terr == nil`) while still entering the journal-close block and closing the
record as `HandoffFailed` because `st.writerFailureStatus` was already set.
`Backend.Recover` on a closed `HandoffFailed` record skips teardown, stranding
the workspace volume, network, and any held auth-store lease until expiry.

Hoisting `!st.preserveForRecovery` onto the outer deferred journal-close guard
(`if st.journalOpen && !st.journalRecoverOnly && !st.leaveJournalOpen && !st.preserveForRecovery`)
ensures that skipping teardown can never close a journal record under any
outcome (`HandoffCanceled`, `HandoffCompleted`, `HandoffFailed`, or
`HandoffLoss`) or release the handoff namespace.

Freeing the in-process lease slot (`b.freeLeaseSlot(st)`) when
`st.preserveForRecovery` skips `b.teardown` matches `teardown`'s unconditional
`defer hooks.free(st)` (which already frees the in-process slot even when
teardown fails and leaves the durable lease held). `b.activeLeases` and
`b.activeReads` serialize live in-process `Handoff` calls; the durable lease or
read hold in `b.cfg.AuthStoreLeaser` remains held until `Recover` proves
runtime absence and releases it. Without calling `b.freeLeaseSlot(st)`,
same-process recovery (`daemon/internal/exec/stage/pipeline.go`) releases the
durable lease and closes the journal while `b.activeLeases` (or
`b.activeReads`) keeps the identity unavailable for the rest of the process
lifetime.

## Rejected Alternative

- **Keep the second `MarkWriterFailed` write and patch its error path** (set
  `st.leaveJournalOpen = true` and join `ErrWriterFailed`). Rejected because
  the second write is redundant once `observeWriterOutcome` has already
  journalled the failure, and leaving `st.preserveForRecovery` unchecked on the
  other close branches would keep the deferred-close invariant fragile for any
  future preservation path.

## Refute-First Pass

Before committing, every candidate failure mode was checked against the code
and tests, and verified by an independent fresh-context review (Codex
`gpt-6.2-sol`):

- **`observeWriterOutcome` returns `status != 0, nil` without calling
  `MarkWriterFailed` or setting `st.writerFailureStatus`:** Disproved by trace
  and test. `Backend.Handoff` sets `st.journalOpen = true` on every path where
  `b.cfg.Journal != nil` (`beginReadHeldHandoff`, `beginLeasedHandoff`,
  `Begin`) and never clears it before `observeWriterOutcome`. `runHelperRole`
  always invokes non-nil `checkProof` immediately after `readProof` returns
  `nil`; `checkProof` persists `MarkWriterFailed` whenever
  `b.cfg.Journal != nil` (returning `errors.Join(ErrWriterFailed, err)` on
  failure) and sets `st.writerFailureStatus = &status`. Checked by
  `TestHandoffWriterFailureMarksJournalOnceAndReaps` and
  `TestHandoffJournalledWriterFailureClosesFailed`.
- **Deferred cleanup closes the journal or releases the handoff namespace while
  `st.preserveForRecovery` is true:** Disproved by trace. Adding
  `&& !st.preserveForRecovery` to the outer journal-close `if` gates all four
  close branches (`HandoffCanceled`, `HandoffCompleted`, `HandoffFailed`, and
  `HandoffLoss`) and the nested `b.releaseHandoffNamespace` call. Because the
  remaining preservation paths (`observeWriterOutcome` and
  `captureFailureEvidence`) set both `preserveForRecovery` and
  `leaveJournalOpen`, the `!st.preserveForRecovery` guard itself is verified by
  code inspection rather than isolated by a test;
  `TestHandoffWriterFailureMarkFailureLeavesRecordAndLeaseToRecovery` exercises
  the full end-to-end preservation and recovery path.
- **Same-process recovery after `st.preserveForRecovery` leaves the in-process
  lease slot leaked (confirmed by fresh-context review round 1):** Confirmed
  and fixed. Skipping `b.teardown` skipped `defer hooks.free(st)`, so a
  subsequent `Handoff` for the same auth identity in the same process failed
  after `Recover` released the durable lease. Fixed by calling
  `b.freeLeaseSlot(st)` in the `st.preserveForRecovery` branch of `Handoff`'s
  deferred cleanup, and covered by running a subsequent leased `Handoff` on the
  same `Backend` in
  `TestHandoffWriterFailureMarkFailureLeavesRecordAndLeaseToRecovery`.
- **Removing `st.writerFailureStatus = &status` breaks journalless runs or
  exposes a stale pointer:** Disproved by trace. `observeWriterOutcome` assigns
  `st.writerFailureStatus = &status` outside `if b.cfg.Journal != nil`, and its
  local `status` escapes to the heap and is never mutated after `readProof`
  returns `nil`.
- **`recover.go` still carries a second `MarkWriterFailed` call:** Allowed by
  explicit decision (non-goal in #4147). `finishRecovery` already leaves the
  journal record open when `result == nil`.

## Revisit When

- `st.journalOpen` can diverge from `b.cfg.Journal != nil` at the
  writer-outcome observation step in `Backend.Handoff`.
- `observeWriterOutcome` or `runHelperRole` stops running `checkProof` before
  returning a nonzero status with a nil error.
- An in-process lease slot is ever relied on as the sole guard after `Handoff`
  returns without a durable lease or read hold in `b.cfg.AuthStoreLeaser`.
