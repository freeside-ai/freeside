# Budget Janitor Mint Strikes and Quiesce Before an Update

Work unit: #5027 (tracker #5032). Scope: `daemon/`, the wording of
`docs/plan.md` Sections 5.2 and 10, and one path in `docs/tier-a-paths.md`.

This implements the janitor part of the owner's 2026-12-24 decisions
([handover updates and janitor reuse](2026-12-24-0108-handover-updates-and-janitor-reuse.md)).
It replaces the one-row hold of
[#1997](2026-10-13-1015-janitor-token-holds.md) and
[#2004](2026-10-14-1254-durable-mint-holds.md) with three strikes per
installation. Their write-before-mint rule and 69-minute deadline stay.

## Decisions

- **Chose a primary key of installation and request time over a counter.**
  Each strike has its own deadline, and a revoke must end only the strike of
  the token it revoked. A counter can't do either. The table holds no cap of
  its own, because `undo-update` must be able to restore every row it finds.
- **Chose one transaction for counting and recording.** The 2026-10-14 note
  allowed two janitors on one database to both mint. They now can't exceed
  three unexpired strikes between them.
- **Chose to absorb the first update's kill over asking for a clean stop.**
  The installed build still has launchd's old zero exit timeout and doesn't
  know how to quiesce, so it dies holding a row. The migration copies that row
  as one strike, and the new build mints at once. A clean stop would need
  installer work outside this unit, and could never help the build already
  installed.
- **Chose to put strikes back into the old table on undo.** The old build
  knows one row per installation, so it gets the latest deadline. It then
  holds for up to 69 minutes after a rollback, which is that build's own rule.
  Dropping strikes to avoid that would hide tokens that may be live.
- **Chose `credential_lease` for the drain blocker over a new kind.** Clients
  already decode it, so nothing in the API or the app changes.
- **Chose to start the quiesce from a readiness read.** The janitor should
  keep covering until everything else has ended, and the readiness report is
  the one place that knows. The daemon starts it only under a drain with no
  other blocker, so an execution pause's wait is unchanged.
- **Chose to end quiesced coverage after 60 seconds.** Otherwise a drain that
  nobody finishes would let the last pass authorize mints for good.

## Rules for a 401

GitHub answers 401 for a token it no longer accepts. The contract didn't
settle these two cases:

- **A listing refused with 401 on a reused token mints again in the same
  pass.** GitHub can end a token before its stated expiry. Failing the pass
  would withdraw coverage for a fault that a fresh token fixes. The old
  token's strike goes only if its revoke is proven. Any other listing failure
  still fails the pass and gives the token up.
- **A revoke refused with 401 drops the token from memory and keeps its
  strike.** The usual cause is an earlier revoke whose answer was lost.
  Retrying can never succeed, so keeping the token would block an update
  drain for up to 69 minutes. A 401 isn't the 204 that proves a revoke, so
  the strike runs to its deadline.

## Consequences the Owner Accepted

A running daemon holds one strike per installation for the token it reuses.
Every hard kill leaves that strike, so three hard kills in 69 minutes hold the
mint. Before, only a kill inside a pass left a hold.

## Closed Revisit Condition

[The execution-readiness note](2026-12-24-0800-prove-execution-readiness-before-lifting-update-drain.md)
asked to revisit when a migration changes `publish_installation_mint_holds` in
a way that needs an explicit downgrade. This is that migration. `undo-update`
now reads either table from either database and writes the shape of the one it
restores. It still refuses a table with columns the target lacks.

## Refute-First Findings

Independent reviewers, one after the other, and the author tried to break the
change.

- **Confirmed, fixed: expired coverage could end a filing for good.** A
  follow-up filing or issue comment whose create response was lost lists the
  forge to settle itself, and gives up as ambiguous after three failed tries.
  Once quiesced coverage ended, three refused token requests used up those
  tries though GitHub was never asked. A refusal for missing janitor coverage no
  longer counts as a try, so the work waits until coverage returns. The first
  fix matched only the inactive-janitor error. The second reviewer showed that a
  refusal can carry an earlier pass's failure instead, so the exemption now
  covers every refusal for missing coverage. The author's follow-up sweep of
  `internal/publish/` found one more: a review reply with a lost response ended
  as ambiguous after a single unreadable listing. It now waits too. The other
  forge writers there already retried. The third reviewer showed that a refusal
  carrying a 404 from an earlier pass was read as "the repository is gone", which
  also hid the missing coverage. Missing coverage is now checked first.
- **Confirmed, fixed: a dead token could block a drain without end.** Only
  passes dropped tokens past their deadline, and a quiesced janitor runs none.
  Quiesce now drops them too.
- **Confirmed, fixed: onboarding could fail after it had succeeded.** The loop
  returned the error of its last revoke. It's now a warning on stderr, and the
  strike stays. A store failure still fails the command.
- **Confirmed, fixed: quiesced coverage could outlive a Mac's sleep.** Its end
  compared Go's monotonic clock, which stops while a Mac sleeps. The janitor's
  own deadlines now compare the wall clock.
- **Confirmed, fixed: a hold could name too early an end.** `undo-update` can
  leave more than three strikes, and the oldest one's end doesn't free a mint
  then. The hold now names the time fewer than three remain.
- **Declined: coverage can end between a mint's two coverage checks.** That
  mint reads as an untrusted grant. The checks are adjacent reads of memory, and
  the worst case is one review reply that asks for a check by hand.
- **Disproved: a strike goes while its token may be live.** Only a 4xx mint
  refusal, an unsent request, a 204 revoke, or the deadline releases one.
- **Disproved: readiness reads ready while a pass runs or can start.** Ready
  needs the quiesced mark, no pass in flight, and no held token, and a pass
  rechecks the mark after it takes its turn. Requesting, canceling, and
  requesting again can only give a late "not ready".
- **Disproved: a rejected grant gets reused.** Its token has no verified
  expiry, so it never counts as reusable.
- **Disproved: close can pass 50 seconds.** Close cancels the pass, so only
  the request in flight (30 seconds at most) and one shared 10-second revoke
  remain.

## Revisit When

- A janitor token gets any permission beyond `metadata: read`.
- Three strikes hold a mint in ordinary running, with no broken network or
  repeated kills behind it.
- GitHub documents what a revoke of an already revoked token returns.
