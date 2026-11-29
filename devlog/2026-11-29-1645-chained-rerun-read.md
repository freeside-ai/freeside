# A Run Stays Readable While a Chained Rerun Waits (#3866)

Chose to accept an answered card over an unfinished rerun only on the two
checks the finished state already makes, over accepting any answered card,
because the read then refuses everything it will refuse once that rerun
finishes.

Source: issue #3866's contract and implementation plan, deferred from #3494
(`devlog/2026-11-29-1435-early-rerun-decision.md`). Tier A: the walk in
`signet/publication_reevaluation.go` decides whether a blocked run's
conclusion is final.

## Finding

A rerun that blocks again opens a card before it writes its completion
record. The owner can decide the next rerun on that card at once, which
resolves it. The resolution walk counted the unfinished rerun as live only
while its card was open, so the decision made the run unreadable until the
rerun finished. The lane was right to wait (#3494); only the read was wrong.

## Decision

- **An answered card keeps the rerun live on two checks.** One accepted
  `rerun_trust_evaluation` command must have resolved the card, and that
  command's stored intent must authenticate. The walk makes the same two
  calls on the same card once the completion record exists.
- **The walk stops at the answered card.** The lane starts the next rerun
  only after the earlier one has finished its row, and a blocked rerun writes
  its completion record before that, so no record of the next one can exist
  in a database whose lane has the wait from #3494.
- **`AuthenticatedRunConclusion` is pending and not final.** Retry admission
  still refuses the run as a parent, with "still live" instead of an
  integrity error. A stopped or abandoned run still settles on the client
  reads, as it did over an open card.

## Rejected

- **Accepting any card that isn't open.** It would read a card answered with
  Stop, or one whose rerun intent was quarantined, as a live rerun.
- **Reading past the answered card.** There is nothing to read there, and an
  unauthenticated step would widen what the walk accepts.
- **Accepting a Stop decision in the same gap.** The contract leaves it out.
  A card answered with Stop while its rerun is unfinished still fails the
  read until that rerun finishes.
- **Moving the completion record into the write that opens the card.** A
  database that already holds an answered card over an unfinished rerun would
  still need the read fix.

## Refute-First Record

Each check was mutated alone and the tests run against it.

- **Disproved: the tests pass without the fix.** Restoring the open-only
  status check fails `TestRerunOfAnUnfinishedRerunWaits` at the read right
  after the second decision.
- **Disproved: a decision other than a rerun reads as live.** Accepting a
  resolved card without a rerun command fails the Stop case of
  `TestAnsweredCardOfAnUnfinishedRerunNeedsItsRerun`, and no other case.
- **Disproved: an unauthenticated intent reads as live.** Skipping the intent
  check fails that test's quarantined-intent case, and no other case.
- **Disproved: a completed run can conclude over this state.** The completed
  conclusion refuses a live reevaluation, so a completion milestone over an
  answered card with no completion record stays an integrity error.
- **Disproved: another read rejects the state.** The observation pass in
  `signet/sync.go` already counts a card resolved by a rerun, whatever the
  earlier rerun's progress. The detail, the listing, and the projection
  health check are all read in the test.

One fresh-context reviewer read the commit to refute it, ran the same
mutations, and found no blocker. Its findings:

- **Declined: a missing intent row isn't an integrity error.** Deleting it
  fails the read with the store's not-found error. No path reaches it: one
  transaction writes the answer and its intent, and no production code
  deletes outbox rows. The finished state returns the same error.
- **Allowed: a lane from before #3494's wait may have started the next
  rerun.** The walk then reports the run live without reading that rerun's
  records, where it used to fail the read. The result grants nothing: it
  isn't final, and a completed run still fails over it.
- **Confirmed and fixed here: "never final" was too broad.** It holds for the
  authenticated conclusion, not for the settled one.
