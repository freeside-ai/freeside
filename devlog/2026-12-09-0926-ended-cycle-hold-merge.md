# Conclude an Ended Publication Cycle's Blocked Card When Its Pull Request Merges

## Bottom Line

Chose to have the active-resource reconciler conclude a publication
successor's blocked card (`resolved_by_daemon`, naming the pull request and
merge commit) once that cycle's task is dispatched, its work unit has no
recorded completion, and the bound pull request has merged (#4355). This
revises "A Held Run Stays Held After Its Pull Request Merges or Closes" in
`devlog/2026-10-02-1307-hold-pr-context-producer.md` for that case only.
Every other hold keeps the 2026-10-02 rule.

## Which Assumption Failed

The 2026-10-02 decision left a hold open after a merge because "the engine
re-evaluates the hold on its own schedule." That holds while the hold's
publication task is still queued. It fails once a successor cycle stops:
`stopReentryCycle` raises the card, clears the run hold, and marks the
cycle's task dispatched, so the engine never reads the card again. If the
owner then merges the pull request at the head the cycle stopped on, the
work unit's bound head is still the last published one, so completion is
foreclosed and `RetireCompletedTaskItems` never retires the card either.
#4018's stop card stayed first in the inbox for five days after its merge,
and its stale recipe later stopped `prod` (#4353).

## Rejected Options

- **Conclude every held card on merge.** A hold whose task is still queued
  (a first publication's hold, or a durable hold such as a revoked recipe) is
  still the engine's. Concluding it from the reconciler would race the
  engine's own conclusion of the same item.
- **Conclude on close without a merge.** The card's Stop action is the
  owner's handle on a run whose work didn't land. Concluding it would leave
  that run with no card to stop it from.
- **Record completion at the merged head.** Completion and foreclosure rules
  bind a work unit to the head it published. Moving that binding to whatever
  head merged would weaken the completion gate to close one card.

## Revisit When

Revisit if `stopReentryCycle` stops marking its task dispatched, a queued
successor hold starts doing so, or completion recording changes so a
re-entry's merged head becomes the bound head. Each changes which component
owns the card.
