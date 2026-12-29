# Bind Guidance to an Independent Release

For #5078, the operator pins the tested v1 manifest with only guidance
digests removed. A compatible merge can change text. A new vector also
changes the integration pin, because this reader cannot establish new
expected results without an independently approved evaluator. The
reviewer judges wording within that fixed set of operations. Fetched
programs never run.

Keep policy and receipts in protected, content-addressed files. Select
the observation by policy and committed snapshot. This lets SQLite choose
the release atomically without duplicating the guidance or adding a
migration. A failed insert leaves unreachable evidence. A repeated
verification of the same release can renew its lifetime without changing
an occurrence. A refusal must survive transport loss, so it has its own
observation rather than relying on the last successful receipt.

The gate checks both the current release and the occurrence's release.
Recovery requires a signed decision naming the observed state. Retaining
the forward boundary prevents a rollback from authorizing a branch rewrite.
The role stays paused through independent reactivation.

## Refutations

- **Self-consistent substitution** failed the local integration check after
  the evaluator and its manifest digest both changed. Direct snapshot
  insertion also failed with an internally valid digest.
- **Interrupted publication and late responses** left the committed pin
  selected. The second refresh could not replace the winning observation.
- **Old permission after refusal** failed before an attempt could spend a
  grant. A network failure could not clear the incompatible observation.
- **Replayed recovery** failed because the decision names the prior
  observation. The rollback test also checks the pause and history boundary.
- **Confirmed during review.** A held old pin could outlive a refusal,
  and an expired one had no renewal path. Check each pin's hold and let
  the operator renew only the exact old release under current authority.
  The fake-clock case also showed why a fresh receipt needs a live grant.
- **Confirmed during review.** A removed checkout could still publish,
  a body reset looked like an incompatible release, and an unchanged
  channel could undo recovery. Recheck the served checkout at publication,
  distinguish network errors from truncated data, and renew the recovery
  pin while waiting for the next forward merge.
- **Confirmed on recheck.** A failed write could leave a rejected pin
  live. Persist a pending observation before fetching so even an interrupted
  refusal blocks use. An unchanged rejected tip needs its history checked
  independently of export compatibility after rollback. The effective
  review must cover the merged head, even when an earlier review requested
  changes on a superseded revision.
- **Confirmed on recovery paths.** A successor cannot clear an interrupted
  check of an old pin. Restore the exact prior observation on publication
  and require exact revalidation for a pending pin. Bind a recovery
  signature to the database epoch so a restored checkpoint cannot replay it.
- **Confirmed on rollback refusal and reactivation.** The selected pin,
  the requested rollback target, and the retained forward boundary can
  differ. Multiple pins can also share a commit. A check of one can
  invalidate evidence used by another. Reserve the whole source before
  reading. On interruption or refusal, change its generation so older
  pins require exact renewal even after a compatible update. Ordinary
  successful updates and completed transport failures retain it. Even
  a historical check can discover a publisher identity change, so its
  refusal holds the current release until the channel verifies again.
