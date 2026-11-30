# A Hold Over an Open Block Waits (#3889)

Chose to let a publication hold leave its run's open definitive block alone,
over letting the hold update it and teaching run reads to accept the result,
because the run's milestone names that card and nothing else records why the
run is blocked.

Source: issue #3889's contract and implementation plan. Follows
`2026-11-29-1658-held-decided-block.md`. Tier A: it changes what a stored card
lets the publication lane do (`production_publication.go`).

## Finding

When the daemon stops between a block's milestone and its finished row, a hold
the next pass reaches used to update the open card with the hold's reason and
decisions. The `publication_blocked` milestone then had no matching card, so
the run failed to read through GetRun and ListRuns for as long as the hold
lasted. `completeBlockedTask` later rewrote the card and finished the row, and
after a stop past the terminal record the finished run kept the hold.

## Decision

- **`heldCardWaits` waits on a definitive block at any status.** The identity
  checks still come first, and the wait still needs a decision list and reason
  the recovery accepts. Any other open card is still updated, and any other
  concluded card is still a mismatch. The wait writes no card, so the card
  keeps its version and decisions and the run reads.
- **`TestHeldCardWaits` changes what it asserts.** Its "open definitive block"
  row expected an update. It's replaced by two rows that expect a wait and one
  that expects an update of an open block with a hold's reason. The test checks
  a Tier A gate.
- **#3888's stale-write guard goes, an owner decision of 2026-11-30.** #3902
  landed first. Its `heldCardAfterFailedUpdate` waits when an answer lands
  between a hold's read of an open definitive block and its update. A hold now
  never writes over a definitive block, so it updates only an open card that
  isn't one. Only the run's lane writes the card, one goroutine per run, and
  an answer changes the card's status, not its decisions or reason. So the
  card read again after a stale update is never a definitive block, and the
  guard's wait can't be reached; a stale update is an error with or without
  it. Removed with it: the `BeforeHeldCardWrite` hook,
  `TestHeldCardAfterFailedUpdate` (superseded by `TestHeldCardWaits`, whose
  open-block rows now wait before any write), and
  `TestAnswerDuringAHoldsCardWriteWaits` (superseded by
  `TestHoldOverAnOpenBlockWaits`, where the hold leaves the open card alone,
  and `TestHoldOverADecidedBlockWaits`, where an answered card waits and
  publishes through its rerun). Removing these Tier A gate tests is the
  owner's call, made after #3906's hand-back.
- **The recovery clears only the task's own hold.** A run has one hold, and
  #3867's finishing write cleared whichever it found. It now clears a hold
  only if it names the task's publication or verification invocation. A hold
  that names no invocation, or other work, stays.
- **An unreadable admitted profile holds over another block.** This is an
  addition to the plan, described next.

## The Plan's Claim That Failed

The plan, like #3867's note, held that every wait ends in the recovery. It
doesn't when a new build can't read the task's admitted profile while the
block waits. That route ends a task in its own trust block before the import.
Over a different block the write is refused, and the error stops the daemon on
every pass. Before this unit, a hold's overwrite of an open card hid that: the
trust block then replaced the hold, and the run stayed unreadable. An open
card with no hold between, and an answered card, already stopped the daemon.

Leaving the wait without this change would have turned a run that finished
badly into a daemon that stops. `endUnreadableAdmittedProfile` now holds when
the stored card is a definitive block other than its own trust block. A task
with no card, a hold's card, or its own trust block still ends as it did.

Chose that hold over finishing the row there, because the card can't be
compared whole without the import, and #3867 rejected finishing on identity
alone. The hold ends only if the profile reads again, and a rerun decided on
the card waits behind the task. How such a task should end is the owner's
decision. Follow-up: #3904.

## Rejected

- **Accepting the overwritten card in `internal/signet`.** The projection
  integrity check is right: a milestone whose card says something else is a
  real disagreement. Relaxing it would hide other ones.
- **Reordering the card, milestone, and finished-row writes.** A database that
  already holds the gap would still reach the hold.
- **Clearing any hold at the recovery's finish.** It can drop the one cause
  shown for other unfinished work on the run.
- **Repairing cards a hold already overwrote.** The plan leaves them: the task
  still ends in `completeBlockedTask` once its refusal clears.

## Refute-First Record

Each production check was mutated alone and the engine and integration tests
run against it. Dropping the wait, its decision check, its reason check, the
open check, or the gate's order; waiting only on open cards or before the
identity checks; updating a concluded card; dropping the retry window; the
unreadable-profile hold and each of its conditions; clearing no hold, any
hold, any named hold, an unnamed hold, or only one of the two invocations; and
dropping the finished row all fail a test. The decision and reason check of
the unreadable-profile hold survived at first, and
`TestUnreadableProfileEndsAHeldTask` was added for it.

- **Confirmed and fixed: a wait can end without the recovery.** See above.
- **Confirmed and deferred: the unreadable-profile route's own finish leaves a
  hold recorded after the terminal record.** It predates this unit. Follow-up:
  #3904.
- **Confirmed and deferred (reviewer): a trust block from the
  unreadable-profile route stops the lane once the profile reads again.** It
  opens before any checkpoint, and the recovery's trust reason needs one that
  authorizes publication. The base stops the same way when nothing is refused
  between. When the base fetch is refused first, the base's hold overwrote the
  card and the next pass published over a recorded block; that path now stops
  too. No wait can avoid it without deciding how such a card ends, so it joins
  the same owner decision. Follow-up: #3904.
- **Declined (reviewer): test the unreadable-profile hold at a second stop
  point.** The route reads neither the milestone nor the terminal record, and
  the reviewer's own variant passed.
- **Disproved: re-entry can wait.** It opens no definitive block at this
  identity, and its stop card offers other actions.
- **Disproved: a continuation can wait.** Its source rerun is authenticated as
  finished and escalated to review, so no definitive card has its identity.
- **Disproved: a hold this task records before the recovery names a third
  invocation.** Holds before it name the publication or the verification
  invocation. The handoff-verification and review holds are recorded only past
  the recovery, so the milestone a later block first records clears them.
- **Allowed: a newly recorded milestone clears any hold.** It did before, and
  the contract scopes only the finishing write.
- **Declined (reviewer): a hold row this build can't decode now fails the
  finishing pass.** Deleting it unread didn't. It needs a rollback, at one
  schema, to a build without the stored reason, and other engine passes
  already fail on such a row. A bad Tier B row fails loudly.

One fresh-context reviewer read both commits to refute them, with scratch
tests on this code and the base's. It found nothing that blocks the change;
the findings marked above are its own.
