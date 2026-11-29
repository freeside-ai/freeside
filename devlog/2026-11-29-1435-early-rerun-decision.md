# A Rerun Decided Before Its Task Finishes Waits (#3494)

Chose to let the publication lane leave a genuine rerun decision queued until
the task that opened its card has finished, over refusing or delaying the
decision, because the gap between the card and the finished row is the
daemon's own write order and the owner's answer inside it is valid.

Source: issue #3494's contract and implementation plan. Tier A: it changes
when a returned authority intent is accepted
(`production_publication.go`, `production_publication_task.go`).

## Finding

A blocked task opens its card in one write and marks its row finished in a
later one. `reconstructProductionReevaluationTask` read an unfinished row as
a forged intent, so a decision in the gap stopped the publication lane. The
profile-encoding-bump corpus test answers the card as soon as it opens, so on
a loaded machine it hit the gap and hung until its bound.

The same check was too weak one step later. A rerun that blocks again opens a
card of its own, and a rerun decided on that card was checked only against
the original task's row, which finished long before. The second rerun could
start while the first was unfinished.

## Decision

- **The lane waits.** Reconstruction returns
  `errReevaluationPredecessorPending`, and a caller that reads pending rows
  skips the row, counts its run as pending, and reads it again next pass.
- **The predecessor is the task row, and the earlier rerun's intent row when
  that rerun opened the card.** Earlier links need no check: each rerun could
  only start after the one before it finished.
- **The finished check is last.** Run first, it would turn a forged or
  mismatched intent over an unfinished row into an endless wait instead of a
  lane stop.
- **The error wraps `ErrParentKeyMismatch`, and only a reevaluation row may
  wait on it.** A publication continuation reconstructs the reevaluation it
  names, and its own row carries the wrapped error. It keeps failing closed
  without naming the new error, as does any later caller.
- **A quarantined predecessor is a mismatch.** It never finishes, so a wait
  on it would never end.

## Rejected

- **Refusing the decision in `signet` while the row is pending.** The card
  offers the action, so the owner would be refused for a state they can't see
  and can't clear.
- **One transaction for the card, milestone, terminal record, and finished
  row.** It removes the gap only for tasks that haven't opened a card yet. A
  database that already holds a card over an unfinished row still needs the
  wait.
- **Finishing the row before opening the card.** A crash between the two
  would leave a finished task with no card, and nothing to reopen it.
- **Raising the test's bound.** The lane had stopped, so no bound was long
  enough.

## Refute-First Record

Each production check was mutated alone and the engine and integration tests
run against it. Removing the wait in any of the three callers, reporting a
waiting row as unread, moving the finished check first, and dropping the
earlier rerun's row, the quarantine check, the finished check, or the wrap
all fail a test.

- **Disproved: a forged intent can wait for ever.** The wait is reached only
  after every other check passes. Forged and mismatched intents over a pending
  row are tested as plain mismatches.
- **Disproved: the earlier rerun's row can be missing for a genuine card.**
  No production code deletes outbox rows, and only a started rerun opens such
  a card. A missing row stays an error.
- **Disproved: waiting can deadlock two reruns.** A rerun waits only on rows
  older than its own card, and a run's rows were all read before any of them
  starts.
- **Allowed: counting a waiting run as pending is redundant today.** Removing
  that line fails no test, because the unfinished predecessor's row is in the
  same list and counts the run itself. It stays so the end-of-task proof
  doesn't depend on that coincidence.
- **Allowed: a rerun over an intent quarantined long ago now stops the lane.**
  The contract asks for it. Only past migrations quarantined outbox rows, and
  no current code does.

One fresh-context reviewer read the commit to refute it. It found no way past
an authority check and no regression. Its findings:

- **Confirmed and deferred: run reads fail while a chained rerun waits.** The
  resolution walk in `signet` accepts an unfinished earlier rerun only while
  its card is open, and the second decision closes it. It clears when the
  earlier rerun finishes and predates this unit, and the fix is in `signet`,
  outside this unit's paths. Follow-up: #3866.
- **Confirmed and deferred: a permanent base-fetch refusal after a restart
  still stops the lane.** The predecessor's recovery runs after the fetch, and
  the hold for a refused fetch rejects an answered card. It predates this
  unit, reaches any answered card and not only a rerun, and fixing it reorders
  a Tier A recovery. Follow-up: #3867.
- **Declined: a missing earlier intent isn't a parent-key mismatch.** The
  contract keeps a missing row an error, and every caller stops on it.
