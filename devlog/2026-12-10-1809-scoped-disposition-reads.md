# Read External Finding Dispositions by Run or Key

## Bottom Line

`ListExternalFindingDispositions(runID)` and
`GetExternalFindingDisposition(findingID, round)` now select only the
rows their caller asks for (`WHERE run_id = ?`, and the primary key),
instead of loading and validating the whole `external_finding_dispositions`
table and filtering afterward (#1817). Every row a read selects still
decodes, still matches its `finding_id`, `run_id`, and `round` columns, and
still runs `validateExternalFindingDispositionBinding`. A corrupt row now
fails only the reads of its own run or its own key.

## Scoped Reads Over a Sweep-Wide Read

Chose to scope the two existing reads over adding a sweep-wide read for the
external review replier or batching its per-run reads. The whole-table load
was the root cause, and it reached past the replier: one bad row failed
every disposition write (`PutExternalFindingDisposition` checks for an
existing row through the get), per-finding acceptance, remediation, effect
proposals, run outcomes, and the stored-row walk for every key. Scoping the
reads fixes each of those without changing a signature or a caller, and the
replier now raises one `external_review_reply_unreadable` notice, on the bad
row's run, while every other run's replies proceed.

Fail-closed behavior holds for every row a caller reads. No caller needs a
row from another run or key to decide anything: each passes the run or key
it acts on, so a bad row outside that selection was never evidence for the
caller's decision, only a reason to refuse it.

## Column Comparisons Removed and Kept

Applied the Tier B ratchet (AGENTS.md, Assurance Tiers) to the read: the
`disposition`, `reason`, `remediation_invocation_id`, and `created_at`
column comparisons are gone, and the read no longer selects those columns.
No Tier A gate relies on them; Tier A callers decide on the decoded body.
The `finding_id`, `run_id`, and `round` comparisons stay, because the new
queries select on those columns and the insert trigger
`external_finding_disposition_requires_admitted_cycle` gates on them, so a
body that disagrees with them would be read under a key the trigger never
admitted.

## Classification

The unit is Tier A because it changes the fixture of the replier's
unreadable-notice test in `daemon/internal/publish/`, a Tier A path, and
that test checks the replier's refusal to send. The fixture now rewrites the
body's `run_id` instead of the `reason` column, since the `reason`
comparison is gone; every assertion stays.

`daemon/internal/store/external_finding_disposition.go` stays off the Tier A
list. Commit `4f49677f3` (#4242) treated it as a review-family Tier B read
whose Tier A callers decide on the decoded body, and that still holds: the
binding re-gate runs on every row read, unchanged.

Revisit when a caller needs a decision that spans runs, such as a sweep
that must refuse while any run's dispositions are unreadable.
