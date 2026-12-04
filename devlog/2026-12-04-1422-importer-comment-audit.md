# Importer Comment Audit

## Bottom Line

The pilot audit of `daemon/internal/importer/` (#4028) gave each of its 312
comment blocks one disposition. Most rules a comment stated were already
held by a test (192 blocks), 39 blocks needed one of 37 new tests, 3 comments
were false and are filed, and 59 blocks only restated their code. The
mutation check is what made the result trustworthy: several first-draft tests
passed against the broken rule they were meant to pin, and the fix in each
case was a sharper test, not a weaker claim. A drain unit (#4029) can delete
the importer's comments once this lands, with doc.go carrying the two facts
no test can hold.

## Counts

Blocks are `ast.CommentGroup`s in the non-test files, excluding tool
directives and the doc.go package doc. Anchors are at `a26233e00`.

| Outcome | Blocks |
|---|---|
| Existing test (8 of them the compiler or the `exhaustive` linter) | 192 |
| New test | 39 |
| Moved to doc.go | 2 |
| False claim filed | 3 |
| Dropped with a reason | 17 |
| Restates its code (count only) | 59 |

New tests: 37, each run against a mutation of the production rule it names
and failing there; every mutation was reverted and the restore checked with
`git diff --quiet`. No test carries a comment. False claims: #4051, #4052,
#4053. A fourth finding, scans whose results are discarded, is #4054.

## Decisions

- **Citations are read at the PR head.** Block anchors are at the base, but
  a test citation names the assertion line in the head's test file. Tests
  were appended at file ends, yet new imports still shifted early lines, and
  the first table mixed revisions; a script now checks that every cited line
  is an assertion at head.
- **Memory and complexity claims are dropped, not tested.** Five blocks
  (`derive.go:276`, `evidence.go:527`, `collision.go:64`, `ignored.go:161`,
  `secrets.go:93`) state a bound on time or allocation. An allocation or
  timing test is unreliable under `t.Parallel` and on a shared test slot, so
  each is dropped with that reason; `secrets.go:53` (scan a shared digest
  once) is cost-only for the same reason. A benchmark-style check could take
  them later.
- **Layered clauses are pinned by behavior.** `isOperationalCheckError`
  (`plan_check.go:468`) lists five error classes. Through `CheckCommitPlan`,
  removing the options, base, or context clause alone changes nothing:
  `validate` returns invalid options first, a missing base also wraps
  `ErrGitPlumbing`, and a canceled context surfaces as a git error. The test
  pins the observable claim for four inputs; the git-error clause is the one
  a single mutation can reach. The same layering made the first
  `blobs.go:253` mutation survive; the `blobs.go:141` guard behind it is
  unreachable and is dropped.
- **The doc.go paragraph holds only facts from outside the package:** CI's
  implicit token authority on automation-control paths, and composition
  validating the allowlist before a writer starts. The Layout list is
  unchanged and `internal/doclayout` passes.

## Review

Refute-first: `freeside-comment-proof a26233e00 HEAD` passes `finding.go` and
`options.go` (comment-only) and reports `doc.go` as changed, as expected for
an edited package doc, so the unit stays Tier A. Each new test's mutation is
the refuting check for its row.

One fresh-context reviewer, asked to refute rows, found no blocker and five
row errors, all confirmed and fixed:

- `ignored.go:292`'s test pinned only the ancestor half of the rule; a case
  with an ancestor rule outside the rule set now pins membership, and each
  half's mutation fails it.
- `plan_check.go:468`'s test covered only a missing base; it now covers
  invalid options, a canceled context, and a non-repository.
- `blobs.go:141` was marked new test on a shared mutation; it is dropped as
  unreachable.
- `blobs.go:121`'s drop reason was wrong: positive caps don't bound sizes, so
  an addition-form total check could wrap. A unit test now pins the
  subtraction form.
- `gitrunner.go:87`'s drop reason ("needs OS inspection") was weak; a test
  now records each git PID and checks none exists when `Import` returns.

The reviewer also argued `commit_plan.go:140` is a false claim. Disproved by
reading: the code does scan every token, as the comment says; the scans just
have no effect. It stays dropped, and #4054 asks whether they should exist.

## Cost

Most of the time went to writing and proving the 37 tests: over 45 mutation
runs, several of which survived and led to sharper tests or a dropped row. The
measures comment on #4031 records the session time. The importer is one of
the denser Tier A packages, so other drains should expect fewer new tests per
block.
