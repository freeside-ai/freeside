# Credential Admission Comment Audit

## Bottom Line

The audit of the Tier A group "Credential injection, admission, and runner
capabilities" (#4068) gave each of the 883 comment blocks in its 37 files
one outcome. Most rules were already held by a test (511 blocks); 221
blocks needed a new test; 12 blocks state a false claim, filed as 9 issues;
59 claims are dropped with a reason; 80 blocks only restate their code.
No comment was deleted, no identifier renamed, and no production file
changed. #4075 can delete these comments once this lands.

## Counts

Blocks are `ast.CommentGroup`s in the listed non-test files, excluding tool
directives and the `admissionauth/doc.go` package doc, which is the file's
only comment. Anchors are at `0a1922699`. The plan counted 884 at
`67c188cd2`; `domain/agent_selection.go` changed in between.

| Outcome | Blocks |
|---|---|
| Existing test | 511 |
| New test | 221 |
| False claim filed | 12 |
| Dropped with a reason | 59 |
| Moved to a name or to doc.go | 0 |
| Restates its code (count only) | 80 |

New tests: 200 test functions in 96 new `_test.go` files, each run against
a mutation of the rule it names and failing on an assertion there; every
mutation was reverted and the revert checked with `git diff --quiet`. No
new test carries a comment or a lint suppression. False claims: #4213,
#4214, #4215, #4216, #4217, #4218, #4219, #4220, #4222.

## Decisions

- **One row per block, partial rows name the rest.** A block often states
  several clauses. Its row takes the outcome of the strongest clause held
  (a filed false claim over a new test over an existing one) and names the
  other clauses' evidence or drop reason in the same row.
- **A surviving mutation is never an "existing test".** Where the first
  pass found a cited test that a mutation of the rule didn't fail, the row
  was reworked: a new test, a false claim, or a drop that says why no
  reachable state tells the mutant apart. Such rows went to follow-up
  sessions; most became new tests, many in `internal/integration`, because the
  engine and store fixtures can't build an alternate-agent retry, a hand-back
  remediation, or a revision campaign carried to a reattempt.
- **Forged-row and equivalent-mutant drops.** The threat model trusts the
  daemon's own database. A re-check that only a forged row could trip, such
  as the same-tip check in `handoffConflictTipAdmission`
  (`engine/admission.go:1772`), the run-account check for an uncordoned
  launch (`admissionauth/authority.go:254`), and the check-failure base
  exception (`engine/admission.go:1712`), is dropped with the writer path
  that already refuses the state. Each such re-check stays in the code; only
  its comment loses a test.
- **No doc.go moves.** No claim in these files is a fact about an outside
  system that a test can't hold. The cordon and ward capability definitions
  in `domain/capability.go` describe what those packages' conformance suites
  prove, so they were dropped here as belonging to those suites.
- **Ordering, timing, and stack-depth claims are dropped.** Examples: a
  configuration digest read once per backend lifetime, an `admittedAt` read
  after triage, and non-recursive reads that keep corrupt rows from
  exhausting the stack.

## Findings Beyond the Comments

- **A supersede check skips later offers.** `AdmissionOffers.validate`
  doesn't compare the backup-encryption waiver, so only the first offer's
  waiver is refused (#4220). The waiver is inert in `AdmittedUnder` (#4217),
  so nothing is admitted on one today.
- **An unbound conformance row is refused under another error** than
  `ErrBackendNotConformant`'s doc names, which may change how the engine
  classifies the hold (#4219).
- **An unclaimed check.** Removing the check that the stage inputs' digests
  match the admission's (`domain/execution.go:813`) leaves every test
  green. No comment states that rule, so it is out of this audit's scope;
  #4223 tracks a test for it.
- **An existing test misses its race.**
  `TestProductionQuarantineReleaseConvergesOnADecision` stores the decision
  before the release reads the notice, so it never reaches the lost-write
  race its name describes; a new test covers that path.

## Method

Six delegated sessions audited disjoint file sets in their own worktrees,
each adding tests only in files named for its own source files so the
merges couldn't collide. Three follow-up sessions finished the rows whose
mutations had survived. The lead merged their commits, linked false claims
to filed issues, and checked coverage with a script: every listed block has
exactly one row or is in a restating list. A fresh session corrected
citations a second script flagged as not pointing at an assertion at this
head. A fresh-context review then found 22 rows with an unaudited clause and
5 restating blocks that state a rule; two more sessions gave each an
outcome, which moved 5 blocks out of the restating count.

## Review

- **Refute-first.** The change adds only `_test.go` files: no production
  line, comment, or lint setting changes, so no gate can loosen. The risk is
  a wrong row, not a wrong gate, and the review targeted rows.
- **Fresh-context review.** The reviewer re-ran 16 mutations (all held),
  confirmed 15 citations, and read every drop and restating block. Its
  findings (unaudited clauses, rule-stating blocks counted as restating, a
  drop at `engine/cordoned_check_admission.go:385` needing a reachability
  argument, and #4222's wording) were fixed before the PR opened.
- **A drop reversed.** The import profile comparison
  (`admissionauth/authority.go`, profile repository ID) was first dropped as
  equivalent; a mutation proved it reachable, and it now has a test.
- **Two weaker proofs.** The no-quota-window case of `movedPastMark` fails
  by a nil-pointer panic rather than an assertion, and the final-parent test
  for `engine/production_attempt.go` fails only when both of its equivalent
  checks are disabled. Both still fail under the mutation.
