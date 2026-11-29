# A Hold Over a Decided Block Waits (#3867)

Chose to let a publication hold that meets its run's answered block card wait
for the existing recovery, over finishing the task early or moving the
recovery ahead of the fetch, because only the recovery compares the whole
card, and it can't run until the import does.

Source: issue #3867's contract and implementation plan. Follows
`2026-11-29-1435-early-rerun-decision.md`. Tier A: it changes what a stored
card lets the publication lane do (`production_publication.go`).

## Finding

A definitive block's card and its finished row are separate writes. When the
daemon stops between them and the owner answers the card, the next pass reads
the base before it reaches the recovery that would finish the row. A permanent
refusal there (a missing base, a drifted trust profile, refused review
instructions) becomes a hold. The hold required its card to be open, so it
returned `ErrParentKeyMismatch` and stopped every run's publication.

The hold also outlived the recovery in some cases. A milestone clears the
run's hold only when it is newly recorded. A crash after the terminal record,
or a rerun that blocked again, has already recorded both milestones, so a run
that finished kept showing a hold.

## Decision

- **A hold waits on a concluded definitive block.** `heldCardWaits` first
  re-checks the card's project, subject, run, type, and head at any status. It
  then waits only on a decision list and a reason the recovery accepts. The
  two share `definitiveBlockDecisions` and `recoverableBlockReason`, so they
  can't drift apart.
- **Waiting writes no card.** It records the run's hold, sets the retry
  window, and returns no error, so other runs proceed.
- **The recovery clears the hold** in the transaction that finishes the row.
  The plan expected the milestones to do it and asked for this to be stated if
  they didn't.
- **A concluded hold card stays a mismatch.** A hold and a definitive trust
  block share one reason, so the decision list tells them apart.

## Rejected

- **Finishing the task from the hold.** The card can't be compared whole
  without the import, so a card that agrees only in identity would finish a
  task the recovery would refuse.
- **Moving the recovery before the fetch.** It needs the imported candidate.
- **Waiting on any concluded card.** A hold card answered or forged closed has
  no recovery to wait for, so the wait would never end.
- **Reordering the card and finished-row writes.** A database that already
  holds the gap would still stop.

## Refute-First Record

Each production check was mutated alone and the engine and integration tests
run against it. Dropping the wait, the decision check, the reason check, the
open check, or any one of the six identity checks; waiting before the identity
checks; updating a concluded card; counting a wait as a new block; dropping
the retry window; and dropping the hold clear or the finished row all fail a
test. The retry window's mutation survived at first, and a pass inside the
window was added to the tests for it. The extracted predicates agreed with the
code they replaced on 200,000 generated inputs.

- **Disproved: a wait can end without the recovery.** On the forward route,
  every pass that gets past the fetch runs the recovery, which finishes the
  task or returns its mismatch. Re-entry opens no definitive block at this
  identity, and its stop card offers other actions, so it stays a mismatch.
- **Disproved: a continuation can wait.** Its source rerun is authenticated as
  finished and escalated to review, so no definitive card has its identity.
- **Disproved: an unreadable admitted profile can wait.** That hold needs a
  publication intent, and a definitive block opens only without one.
- **Traced, not tested: a refused instruction bundle waits.**
  `composeReviewInstructions` returns `errReviewInstructionsRefused` to the
  same `hold` closure as the tested materialization refusal.
- **Allowed: a later mismatch.** A card that agrees in identity, decisions,
  and reason but differs in claims or evidence now waits until the fetch
  succeeds, and the recovery refuses it then. Nothing is granted meanwhile.

One fresh-context reviewer read both commits to refute them. It found no way
past the gate and no regression, and also ran the stop before the milestone
and a Stop answer end to end. Its findings, both reproduced and both on open
cards, which the contract leaves as they are:

- **Confirmed and deferred: an answer between a hold's card read and its write
  still costs one lane error.** The card advances first, and the hold's write
  is stale. Passes after it wait. It predates this unit. Follow-up: #3888.
- **Confirmed and deferred: the hold outlives an unanswered block too.** After
  a stop past the terminal record, a hold overwrites the open card, the run
  doesn't read while it lasts, and `completeBlockedTask` finishes the row
  without clearing the hold. It predates this unit. Follow-up: #3889.
