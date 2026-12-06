# Remove the Per-Finding Card's Stored-Batch Union

## Bottom Line

The owner decided on 2026-12-06 (#4128) to remove the stored-batch union
from `routedReviewDisputeBinding` in
`daemon/internal/engine/review_dispute.go` as dead code, rather than keep
it as a named guard. When a per-finding card listed its rows, the union
read the round's stored `FindingAdjudication` and added its entries to the
binding's `FindingIDs`. No reachable state gives it an entry to add.

## Why the Union Adds Nothing

The union's comment, deleted by #4076, said early external dispositions
drop out of `openExternalFindings`, so the stored batch had to put them
back. They don't drop out. `loadExternalCycleFindings`
(`daemon/internal/engine/external_review_cycle.go`) moves an external
finding to `answered` only when its disposition comes from an earlier
round (`disposition.Round < task.Successor.ReviewRound`). The per-finding
card is built only in the external cycle's first round, where
`record.Round == ReviewRound`, and the dispositions it records carry that
same round, so they never meet the `<` test.

The model adjudication's entries come from `record.FindingIDs` plus
`openExternalFindings` at the time it runs, and a revision reuses its
predecessor's entries. Once the adjudication is stored,
`openExternalFindings` returns the open external findings that appear in
its entries. So every entry is already in `record.FindingIDs` or
`openExternalFindings`, and the union's loop finds nothing to add.
`TestPerFindingCardKeepsAnEarlyDispositionedExternalFindingBound` pins
this: it fails when `<` becomes `<=`.

The one other effect of the union was an error: with a listed card and no
stored adjudication for the round, it returned `store.ErrNotFound`. The
only caller that passes a listed set, `awaitPendingFindingDecisions`, runs
only after `executeFindingAdjudication` has the stored adjudication in
hand, so that error had no reachable trigger.

## Evidence Checked

- The engine test suite ran with the old union instrumented to panic if it
  ever added an ID or hit `ErrNotFound`. The suite passed, and coverage
  showed the union's block and loop ran, so it ran with real inputs and
  added nothing.
- Changing `<` to `<=` in `loadExternalCycleFindings` makes
  `TestPerFindingCardKeepsAnEarlyDispositionedExternalFindingBound` fail
  without the union, so the test, not the union, now guards that path.

## Rejected: Keep It as a Named Guard

Keeping the union under a name that states its purpose was the
alternative. It was rejected because it guards a state no caller can
reach. The checks that remain don't cover that state, and this note
doesn't claim they do:

- `gateExecutableReviewDispute` (`daemon/internal/store/review_dispute.go`)
  refuses a binding that omits any of `record.FindingIDs`, and a card with
  fewer rows than `FindingIDs` unless a non-human adjudication for the
  round covers every unlisted ID. It checks only IDs already in
  `FindingIDs`.
- `NewHumanSuccessorFindingAdjudication`
  (`daemon/internal/domain/review_dispute.go`) fails with
  `ErrFindingAdjudicationInconsistent` when the answer's finding batch
  differs from the prior adjudication's.

Neither catches an external finding missing from both `FindingIDs` and the
card's rows. `consumeReviewDisputeDecision` starts the person's answer from
the prior adjudication's entries, so such a finding would keep the model's
route, and the batch digest would still match. The union was the only code
that would have put that row back. What keeps the state unreachable is the
invariant above, pinned by
`TestPerFindingCardKeepsAnEarlyDispositionedExternalFindingBound`; a
fresh-context review found no path that breaks it.

Revisit when `loadExternalCycleFindings` or `openExternalFindings` stops
returning same-round adjudicated external findings, or when a new caller
passes a listed set to `routedReviewDisputeBinding` before the round's
adjudication is stored.
