# Publish Comment Audit

## Bottom Line

The audit of `daemon/internal/publish/` and `publishtest/` (#4070) gave each
of its 1302 comment blocks one disposition. Most rules a comment stated were
already held by a test (913 blocks), 222 blocks needed one of 182 new
tests, 10 rows name comments that are false and are filed in six issues,
and 113 blocks only restated their code. Every new test was run against
a mutation of the rule it pins and failed there. The drain unit (#4076)
can delete the package's comments once this lands: the GitHub and git
facts of six blocks sit in `doc.go`, and one test seam carries its rule
in its name.

## Counts

Blocks are `ast.CommentGroup`s in the non-test files, excluding tool
directives and the `doc.go` package doc. Anchors are at `67c188cd2`, which
is also the PR's base for every audited file.

| Outcome | Blocks |
|---|---|
| Existing test (20 of them the compiler) | 913 |
| New test | 222 |
| Moved to doc.go | 6 |
| Moved to a name | 1 |
| False claim filed | 10 |
| Dropped with a reason | 37 |
| Restates its code (count only) | 113 |

False claims: #4099 (janitor store), #4100 (JWT clock and golden), #4101
(token `Format` rationale), #4102 (identical-racer ref creation), #4109
(`ErrUnauthorizedPublication`'s class), and #4110 (the body budget's
separator count). No test was written around any of them.

## Decisions

- **The audit ran in eight file groups.** Each group ran in its own checkout
  and returned one commit of tests and a row file; the main session
  cherry-picked each commit, placed every `doc.go` fact and rename itself, and
  filed every false claim. Two groups returned blocks unaudited; a second
  pass closed them.
- **Citations are read at the PR head.** Each group cited lines in its own
  checkout, and later groups appended tests to shared files, so a script
  maps every cited line through `git diff -U0` to the head and a second
  script checks that each cited line is an assertion inside the named test or
  a helper it calls.
- **Redundant gates are dropped with their probe recorded.** Several rules
  are enforced twice. `store_decision.go:142` maps an ineffective decision
  to its own error, yet with the mapping removed the store's transition
  check still refuses the decision. `follow_up_filer.go:1472` and
  `issue_comment_dispatcher.go:891` guard an empty project name that
  `DisplayNamesFor` already rejects. Each is dropped as redundant, naming
  the probe, rather than pinned by a test that cannot fail.
- **One new test bites through a second gate.** The test for
  `store_decision.go:209` (a first publication a handoff conflict replaced)
  fails when the replacement check is removed, but the publication is then
  refused by the handoff check instead. The test pins the replacement
  check's own refusal by its message, so the mutation still fails it.
- **Timing and crash-ordering claims are dropped, not tested.** The fsync
  ordering in `keystore.go:797` and `:817`, the process cancellation in
  `gitnet.go:371`, and the mutex wait in `check_rerun.go:133` have no
  deterministic seam; `synctest` does not treat a `sync.Mutex` wait as
  durably blocked.
- **The doc.go paragraph holds only facts about GitHub and git:** the
  create-ref API's need for an existing commit, the `x-access-token` basic
  auth and git config's lowercased names, which token permission covers
  issue comments and review-thread replies, and that GitHub parses Markdown
  inside `<code>`. `freeside-comment-proof` reports only `doc.go` changed
  for the move, and `internal/doclayout` passes. A proposal to move
  `proposal_notices.go:16` there was declined: it describes this package,
  not an outside system, and existing notice tests hold its prefix rule.
- **One rename carries a rule.** `logHostAllowed` became
  `testLogHostAllowed`, because only `export_test.go` sets it.

## Review

Refute-first: each new test's mutation is the refuting check for its row,
and every mutation was reverted and the restore checked with
`git diff --quiet`. `freeside-comment-proof` shows the production diff is
only comment removals, the `doc.go` paragraph, and the one rename.

One fresh-context reviewer re-ran 26 recorded mutations across the groups
(each failed its test), checked every existing-test citation, and read
every false-claim, `doc.go`, rename, and dropped row. It found no blocker
and three minor row errors, all fixed:

- Seven citations named the test that calls a shared helper rather than
  the helper holding the assertion; they now name the helper.
- `required_check.go:369`'s claim text misstated its comment; the drop
  reason was right.
- `proposal_failures.go:10`'s test catches a missing mutex through Go's
  best-effort "concurrent map writes" fault, since `check.sh` runs without
  `-race`. The row keeps the test and states that its evidence is
  probabilistic.

## Cost

The audit ran as eight delegated groups plus a main session that merged
their results, checked citations, and filled the gaps. Merging cost more
than expected: appended tests collided in shared files, five lint findings
and one stray-request ratchet failure appeared only on the combined tree,
and every cherry-pick moved the citations of earlier groups. A drain of a
package this size should give each group disjoint test files where it can.
The measures comment on #4031 records the session time.
