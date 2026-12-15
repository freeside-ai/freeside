# Re-Verify a Failed Candidate Under the Same Trust Profile

Issue #4769. Revises owner decision (1) of
`2026-07-18-1710-trust-authorization-contract.md`.

## Decision

Chose to let an owner-requested re-verify record a new verdict for a
candidate whose verification failed, under an unchanged trust profile, over
keeping one authorization row per (repo, head, trust profile). The owner
decided this on 2026-12-15 when asked during planning: "Ok, relax."

The rule that replaces the old key:

- **At most one passing authorization per (repo, head, trust profile).** A
  partial unique index on the authorizations table enforces it, and the store
  refuses before the index is reached.
- **A second row only from a re-evaluation, and only after failures.** The
  store accepts another row for an existing binding only when its invocation
  is a re-evaluation verification invocation (`<verification>/reevaluation/<command>`)
  and no earlier row for that binding authorizes publication. Any other
  second attempt still fails loudly, which keeps the 2026-07-18 note's reason
  for the key: distinct attempts never coexist silently.
- **Never automatic.** Only an accepted owner command creates a re-evaluation
  invocation. The daemon doesn't retry failed verification on its own.
- **Each attempt keeps its own record.** A re-verify writes its own
  checkpoint key, verification invocation, verdict, and blocked card. The
  failed verdict is never reused or overwritten.

## Why

A flaky test or host load can fail verification of a sound candidate. Rerun
already ran verification again on its own invocation, but command acceptance
refused it whenever the candidate had any authorization under the latest
profile, so with an unchanged profile it always returned 400. The only way
out was to stop the task and resubmit, repeating specification and
implementation. The unique key was the only thing forcing that refusal.

## Rejected Options

- **A new action or API field for re-verify.** It would need an API change,
  and every card authentication check pins the publish-blocked card's
  three-action set (rerun, inspect, stop). Reusing `rerun_trust_evaluation`
  and labelling it "Verify Again" on a verification-failed card needs neither.
- **Hiding Rerun where it can't succeed.** A card raised after the
  candidate's authorization already allowed publication (for example, the
  target base advanced) still offers Rerun, and with an unchanged profile the
  daemon refuses it with a plain reason instead of a digest. Hiding it would
  need a live availability flag in the API, which #4769 leaves out.
- **Generated columns for the new key.** Plan-time choice was SQLite virtual
  columns read from the body. Restore copies tables with `SELECT *`, which
  returns generated columns and can't insert them, so the migration stores
  `invocation_id` and `authorizes_publication` as plain columns written by the
  one write path and checked against the body on every read. This table is a
  Tier A trust record, so the cross-check is allowed.

## Accepted Risk

A re-verify can pass a flaky test that would fail again. That is the owner's
choice, made per command; the timeline keeps both verdicts.

A candidate that passed verification but whose findings fail the profile
also authorizes nothing, so Rerun under the same profile is now accepted for
it too. The daemon verifies again, gets the same findings, and blocks again.
That costs a verification run and grants nothing, because the store still
allows only one passing row. Narrowing acceptance to failed verification
would add a second condition that the store's rule would have to match.

## Revisit When

- A second automatic path wants to write a re-evaluation verdict.
- Owners ask to re-verify a candidate that already passed.
