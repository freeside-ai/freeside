# An Answer During a Hold's Card Write Waits (#3888)

Chose to read the card again after a hold's stale update and apply the
existing gate to it, over reading and writing the card in one transaction or
making stale writes retryable, because the answered card already has a correct
outcome and only this one write can meet it.

Source: issue #3888's contract and implementation plan. Follows
`2026-11-29-1658-held-decided-block.md`, whose review found the race. Tier A:
it changes where the `heldCardWaits` gate runs (`production_publication.go`).

## Decision

- **A stale update runs the same gate on the card read again.** A concluded
  definitive block makes the hold wait, as it would have if the answer had
  come before the first read. A card the gate refuses returns
  `ErrParentKeyMismatch` joined with the stale write. A card that is still
  open returns the stale write alone.
- **The error match, the second read, and the gate are one function.**
  `heldCardAfterFailedUpdate` takes the read as an argument and returns only an
  error, nil meaning wait. The plan proposed a function given the card already
  read, with the match in the caller. The write path takes a concrete service,
  so no integration test can make the write fail in another way, and the match
  would have gone untested.
- **`store.ErrStaleWrite` stays a state contradiction.** Only a hold's update
  of an existing card reads again.

## Rejected

- **Reading and writing the card in one transaction.** The run's hold is
  recorded and the card is built from several reads between the two steps.
  Moving all of it into one write transaction changes every hold to fix one
  outcome of one race.
- **Making the stale write retryable.** The next pass would wait, so the result
  looks the same, but the rule would also hide a stale write over a card that
  is open or isn't the task's.
- **Waiting on any stale write.** A hold card answered, or a card with another
  identity, has no recovery to wait for.

## Refute-First Record

Each production branch was mutated alone and the hold tests of the engine and
integration packages run against it. Dropping the whole branch, the wait, the
mismatch return, the mismatch's own error, the open-card return, the read
failure, or the retry window; waiting on an unreadable card; matching every
write error; counting the wait as a new block; and deciding on the first read
again all fail a test.

- **Checked: the answer reaches the store while the lane holds the hook.**
  The test submits it there, and without the fix its pass returns
  `ErrStaleWrite`. The plan had read this and not run it.
- **Disproved: the race reports another error.** An accepted answer raises
  `item_version` by at least one, and the hold writes the version after the
  one it read. `ValidateAttentionItemTransition` compares the version before
  the status, so the write is stale and not an immutable conflict.
- **Disproved: the card can reopen after the second read.** A concluded status
  has no successor (`itemStatusSuccessors`).
- **Disproved: the wait skips a write the hold owes.** It returns at the same
  point as the wait on the first read, after the run's hold is recorded.

One fresh-context reviewer read the commit to refute it and found no blocker.
It answered inside the hook with a rerun and with Stop, after a stop at the
card and after one at the terminal, over each of the three refusals. Every
case waited and then finished. Its one finding:

- **Allowed: a failed second read costs one lane error.** The joined stale
  write keeps it from being retried, as the stale write alone did before. The
  answer, the hold, and the rows stay, and the next pass waits. Returning the
  read failure alone would hide that the write was stale.
