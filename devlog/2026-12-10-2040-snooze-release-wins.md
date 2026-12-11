# Treat a Recorded Snooze Release as Authoritative for Every Reader

`ProposalSnoozed` now returns `(false, nil)` whenever the latest snooze row
has a non-NULL `released_at`, regardless of the caller's `now`, and drops
the `released_at > now` consistency check. Work unit: #4510. The change is
Tier A by path (`daemon/internal/store/effect_proposal.go`).

## Decision

Chose treating a recorded release as ending the snooze at any `now`, over
capturing `now` inside the read transaction or keeping `now.Before(until)`
alone, because the release write is the authoritative end of a snooze and
already bumps the card's version.

- **Revises #4459:** This revises the decision "Move the future-release
  check to `ProposalSnoozed`, over dropping it or filtering in SQL" in
  `devlog/2026-12-10-1223-snooze-scan-filter.md`. What changed is that
  #4459's own refute-first finding showed the moved check fails on a
  consistent database: when a reader (such as `DeliverOwed`,
  `ListAttentionItems`, `GetAttentionItem`, or the sync fact reads) captures
  `now = t0` before a concurrent converge pass releases a snooze at
  `t1 > t0`, `ProposalSnoozed(..., t0)` sees `released_at = t1 > t0` and
  fails with `errRowInconsistent`. A wall-clock step backward past a
  recorded release triggers the same failure until the clock catches up.
- **Rejected: capture `now` inside the read transaction.** `Store.Read`
  opens a deferred SQLite transaction whose snapshot begins at its first
  query, after `now` is captured, and `convergeProposalSnoozes` captures its
  own `now` before its write transaction. The overlapping-read window stays
  open, and a backward clock step still fails reads.
- **Rejected: drop only the future-release check and keep
  `now.Before(until)`.** A reader at `t0 < until` would hide a card the
  store already shows as released at its bumped version.
- **What is given up:** A corrupt future-dated `released_at` is no longer
  caught by `ProposalSnoozed`. Row format, `released_at >= until`, and the
  item-version transition rule remain enforced in `proposalSnoozes`. The
  daemon's database is trusted (Assurance Tiers), and a released snooze
  grants nothing beyond what the card allowed before it was snoozed.
- **Write-side guard:** `RecordProposalSnooze` now also refuses a snooze
  whose `createdAt` is before the latest snooze's `until`, returning
  `ErrImmutableConflict`. Once a released snooze reads as not snoozed at
  any `now`, a backward clock step would otherwise let a re-snooze write a
  row that `proposalSnoozes` rejects on every later read; refusing the
  write makes the failure transient, like the old read refusal.

## Refute-First

- **A released snooze lets a command or delivery through early:**
  disproved by trace. A release is written only by a converge pass whose
  `now` reached `until`, and it bumps the card's version. A submit at an
  earlier `now` must still name the card's current entity version
  (`internal/signet/service.go`), so it acts only on the released card,
  which every reader at `now >= released_at` already saw as not snoozed.
- **A caller relies on `ProposalSnoozed` to reject released history:**
  disproved by trace. The only callers are the signet reads through
  `proposalSnoozed`. The stored-row walk (`internal/store/stored_rows.go`)
  reads `ProposalSnoozeUntil`, which still runs `proposalSnoozes`, and the
  tamper table's "future release" row still fails there on the version
  rule, since a released row needs a second version bump.
- **A corrupt future-dated `released_at` passes this read:** allowed by
  the decision above.
- **A re-snooze during a backward clock step writes a row every later read
  rejects:** confirmed by a reproduction in the fresh-context review; fixed
  by the `RecordProposalSnooze` guard.

Revisit when a release can be written without a converge pass whose `now`
reached `until`, when a release stops bumping the card's version, or when a
caller needs to know whether a card was snoozed at a past time.
