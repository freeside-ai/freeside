# Publication Comment Audit

## Bottom Line

The audit of the engine's publication decisions and the fenced-code rules
(#4071) gave each of the 903 comment blocks in those 31 files one
disposition. 535 blocks were already held by a test, 159 needed one of 145
new tests, 3 facts about GitHub moved to doc.go, 5 claims are false and
filed, and 31 are dropped with a reason; 170 only restated their code.
Two of the false claims are one real defect: a check_failure cycle that
should stop on a card fails on every pass instead (#4108). The drain unit
(#4076) can delete these files' comments once this lands.

## Counts

Blocks are `ast.CommentGroup`s in the 31 non-test files, excluding tool
directives. Anchors are at `67c188cd2`.

| Outcome | Blocks |
|---|---|
| Existing test (4 of them the compiler) | 535 |
| New test | 159 |
| Moved to doc.go | 3 |
| False claim filed | 5 |
| Dropped with a reason | 31 |
| Restates its code (count only) | 170 |

New tests: 145, each run against a mutation of the production rule it
names and failing there; every mutation was reverted and the restore
checked with `git diff --quiet`. No test carries a comment. False claims:
#4103, #4104, #4105, #4106, and #4108 (which also covers
`check_failure_reentry.go:285`). A sixth finding, a test doc in
`integration/check_failure_test.go` that claims a case the test never
runs, is #4107.

## Decisions

- **Harness-only gates are tested in `internal/integration`.** The issue
  declares new tests only in the five audited packages. 33 tests sit in
  `daemon/internal/integration/<source_stem>_claims_test.go` instead,
  because only `newProductionPublicationHarness` builds the state those
  gates read: a published ready item with its pull-request binding, review
  records, and a required-check failure, or a check_failure or hand_back
  cycle. Dropping those claims as unreachable would have been false, and
  keeping a Tier A gate's test at the gate's layer is the bar. This is the
  PR's one scope departure.
- **Lock and timing claims are dropped, not tested.**
  `production_publication.go:321` and `:375` state lock discipline that
  only a race detector sees, and CI runs no race job;
  `review_workspace_staging.go:164` needs a swap between two syscalls.
- **Claims with no seam are dropped with the seam named.**
  `production_publication.go:2602` and `:2985` (between the ready item and
  its milestone), `check_failure_reentry.go:412` (between prepare and
  persist), and `production_handoff.go:1014` (between the review read and
  the seal) each need a write in a window no harness can reach without
  editing the shared harness.
- **Legacy-state drops were re-checked.** `production_review_gate.go:1836`
  was first dropped as legacy-only; an engine binding with no trust-profile
  pin builds that shape, so it has a test. `production_reentry.go:417`
  stays dropped: no current path seals a ready item whose head doesn't
  descend from its reviewed base.
- **The doc.go facts are GitHub's,** not the daemon's: the 50-character
  label-name limit (`domain`), GFM's closing sequence on an ATX heading
  (`engine`), and that fenced lines render as code without autolinks or
  close keywords (`publicationtext`). `publicationtext` kept its package
  doc in `screen.go`, so it moved unchanged into a new `doc.go`; the
  comment proof shows `screen.go` lost only that comment. The source
  comments stay for #4076.
- **The work ran as six chunk audits and two gap passes.** At 2.9 times
  the pilot, one context could not hold the blocks and the test reading.
  Each chunk ran in its own checkout so one chunk's mutation couldn't fail
  another's tests. The chunk audits left 43 checkable claims dropped as
  uncovered or harness-only. Two gap passes then gave each a test or an
  existing assertion, except one that proved false
  (`check_failure_reentry.go:285`) and three that stay dropped with the
  missing seam named.

## Review

Refute-first: `freeside-comment-proof 67c188cd2 HEAD` passes
`publicationtext/screen.go` (comment-only) and reports the three doc.go
files as changed, as expected for an edited package doc, so the unit stays
Tier A. Each new test's mutation is the refuting check for its row, and a
script checked that each of the 604 cited test lines is an assertion at
the head. It caught wrong lines (a `t.Parallel()`, a closing brace, a
comment) and file names that exist in several packages in every chunk,
all fixed.

A fresh-context review of the branch found no blocker. It raised three
points, all taken. The label limit's row cited a test that holds the
constant, not the value 50, so a new test pins the 50 and 51 byte
boundary. `remediation.go:1666` was dropped for cost; its reason now names
why it is unreachable in a composed daemon: the publication workflow
refuses a nil artifact store (`production_publication.go:465`). And #4108
now names the second path, `check_failure_reentry.go:353`.

## Cost

Most of the time went to writing and proving the 145 tests across eight
delegated passes; the integration harness tests were the slowest. The
measures comment on #4031 records the session time.
