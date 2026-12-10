# Scan Only Unreleased Snoozes on Every Sync Read

`ProposalSnoozeReleasePending` and `ReleaseExpiredProposalSnoozes` now
select, in SQL, only each proposal instance's latest snooze row when it is
still unreleased, and validate only those instances. Before, every
`Service.Revision()` call (each long-poll entry and wakeup, per device)
re-validated the whole history of every instance ever snoozed, so a poll's
cost grew with all snoozes ever recorded. With 300 released snoozes on one
card, the pending check fell from about 65.8 ms to about 49 µs. Work unit:
#4459. The change is Tier A by path (`internal/store/effect_proposal.go`).

## Decisions

- **Filter released instances in SQL, over keeping the full scan.** A
  released snooze grants nothing. `ProposalSnoozed` decides from the latest
  row's `until`; `RecordProposalSnooze` refuses only while the latest row is
  unreleased; the release write updates only a row whose `released_at` is
  NULL. So skipping an instance whose latest snooze is released changes no
  release decision. What it gives up is that a corrupt released row no
  longer fails `Revision()` for every client. That row is still caught
  where it matters: `ProposalSnoozed` (command submission and delivery for
  that card) and the stored-row walk (`stored_rows.go`) both run
  `proposalSnoozes` over the instance's whole history. The daemon's
  database is trusted (Assurance Tiers), so the full scan guarded against
  corruption, not tampering, and failing one card's decisions is the
  narrower fail-closed answer.
- **Keep the latest-row subquery, over filtering on `released_at IS NULL`
  alone.** The filter alone would select an older unreleased row behind a
  newer one; `proposalSnoozes` doesn't reject that shape today, so the scan
  could release a stale row. The kept `MAX(rowid)` subquery selects the
  same row `proposalSnoozes` treats as latest.
- **Keep full-history validation for each selected instance, over
  validating only the selected row.** A pending instance's earlier released
  rows still pass through `proposalSnoozes`, so a tampered earlier row still
  fails both scans. `TestProposalSnoozeReadsFollowTheLatestOfTwoSnoozes`
  pins this.
- **Move the future-release check to `ProposalSnoozed`, over dropping it or
  filtering in SQL.** The scans now never see a released latest row, so the
  check (a latest `released_at` after `now` is inconsistent) would have
  silently vanished. `ProposalSnoozed` is the read that decides whether a
  card is snoozed, so a clock stepped back past a recorded release now
  fails that card's commands and deliveries instead of every sync poll. A
  SQL `released_at > ?` filter was rejected because `formatTime` uses
  `time.RFC3339Nano`, which trims trailing zeros, so string order isn't
  time order (`...:00Z` sorts after `...:00.5Z`).
- **No index or migration.** The filter alone removes the per-instance
  re-validation, which was the cost. A partial index stays a separate
  `kind:contract` unit if a later measurement still shows table-scan cost.

## Refute-First Findings

- **"Removing `latest.releasedAt` checks from the scans lets a released row
  release again."** Disproved by trace: the selected row is the latest by
  `rowid` and unreleased in the same transaction, and `proposalSnoozes`
  orders by `rowid`, so its last element is that row with `releasedAt` nil.
  The release `UPDATE` also keeps `released_at IS NULL` and requires one
  changed row.
- **"A corrupt `released_at` value escapes every check."** Allowed by
  decision: a non-NULL corrupt value is skipped by the scans but still
  fails `ProposalSnoozed` and the stored-row walk, per the first decision.
- **"The moved future-release check fails on a consistent database."**
  Confirmed by trace (fresh-context review): `DeliverOwed` captures `now`
  before its read transaction, so a concurrent converge that releases at a
  later `now` makes its `ProposalSnoozed` read fail, aborting that delivery
  pass. The sync reads have the same window. The race predates this change
  in the scan check; moving the check, as #4459's contract requires,
  widens it to delivery. Allowed by the contract: the failure is transient
  and loses no data, and fixing it needs `signet/` changes the contract
  puts out of scope. Follow-up: #4510.
- **"No test isolates the moved check."** Confirmed: the tamper table's
  "future release" case fails earlier, on the version rule. A subtest now
  reads `ProposalSnoozed` before a legitimate release time and fails
  without the check.

Revisit when a new caller relies on the scans to validate released history,
or when snoozes stop being one unreleased row at most per instance.
