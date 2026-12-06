# Ward Comment Audit

## Bottom Line

The audit of the listed `daemon/internal/ward/` files (#4065) gave each of
their 861 comment blocks one outcome. Most rules a comment stated were
already held by a test (616 blocks); 112 blocks needed one of 88 new tests,
14 facts from outside the package went to doc.go, two comments were false
and are filed, 30 blocks were dropped with a reason, and 87 only restated
their code. The drain unit (#4075) can delete these comments once this
lands.

## Counts

Blocks are `ast.CommentGroup`s in the listed non-test files, excluding tool
directives and the doc.go package doc. Anchors are at `1dc347dc4`. Two files
added since the issue was grounded, `antigravity_held_guest.go` and
`antigravity_model_discovery.go`, hold no blocks.

| Outcome | Blocks |
|---|---|
| Existing test | 616 |
| New test | 112 |
| Moved to doc.go | 14 |
| False claim filed | 2 |
| Dropped with a reason | 30 |
| Restates its code (count only) | 87 |

New tests: 88, each run against a mutation of the production rule it names
and failing there; every mutation was reverted and the restore checked with
`git diff --quiet`. No test carries a comment. False claims:

- #4147: `handoff.go:831` says a failed store write leaves the marker and
  lease for recovery to classify; the deferred close ends the record as
  failed instead.
- #4153: `claude_review.go:272` says a missing `structured_output` leaves
  the result empty; jq writes `null`, which a different collector branch
  classifies.

## Decisions

- **Citations are read at the PR head, by script.** As in the importer pilot,
  anchors are at the base and test citations name an assertion line at head.
  A checker confirms every cited line is an assertion and another that no
  cited line moved when later groups' tests were appended. First drafts
  often cited function declarations, table rows, or comment lines (42 rows
  in one group alone); each was repointed to its assertion.
- **Six groups, one reviewer of every row.** The 861 blocks were split into
  six path groups. This session audited one; five delegates audited the
  others, each in its own isolated checkout, and their commits were
  cherry-picked here. Conflicts came only from tests appended at the same
  file ends, resolved by keeping both. Every row came back to this session
  and passed the checkers before it entered the table.
- **doc.go holds only facts from outside the package**: the vmnet gateway
  the proxy cannot bind, the Claude CLI's model list and `--safe-mode`, the
  Codex sandbox profile merge, the Antigravity CLI's signed-out answers and
  settings path, that neither CLI names its account, the runtime's copy
  errors, and why review sources share one `CodexReviewLifecycle`. The
  Layout list is unchanged and `internal/doclayout` passes. Three rows cite
  sentences doc.go already had.
- **Sizing, timing, and durability claims are dropped, not tested.** A
  constant's sizing rationale, an fsync order, and a stat error that can't
  be induced deterministically have no reliable test; each is dropped with
  that reason, as the pilot did.
- **One new test stays on the real clock.**
  `TestEnrollClaudeSetupTokenWithoutAProbeRunsTheLineupProbe` runs the real
  lineup probe, about two seconds. Moving it into the package's synctest
  bubble hangs it: the probe's proxy listener keeps bubble time from
  advancing, as `claude_auth_enrollment.go:136` warns. Holding the default
  in a bubble would need a substitutable probe, a production change this
  audit doesn't make.

## Review

Refute-first: `freeside-comment-proof 1dc347dc4 HEAD internal/ward/doc.go`
reports `doc.go` as changed, as expected for an edited package doc, so the
unit stays Tier A. Each new test's mutation is the refuting check for its
row.

One fresh-context reviewer, asked to refute rows, checked about 150 deeply
(every new-test, doc.go, dropped, and false-claim row, and a sample of
multi-clause existing-test rows). It found one blocker and six row errors:

- **Blocker:** the synctest move above hung the nil-probe test; reverted.
- `claude_review.go:272` was a false claim marked new test; the test fed a
  result production never produces. The test is removed and #4153 filed.
- doc.go said composition builds one review lifecycle per runtime; it
  builds one per review provider. Corrected.
- `codex_review_source.go:1773` and `export_verify.go:630` were dropped as
  untestable; each now has a test that fails under its mutation.
- `backend.go:212`'s test covered budgets, not collaborators; it now covers
  both, and each half fails under its own mutation.
- `auth_adoption.go:204` was dropped as a duplicate; it is a ward behavior,
  now cited to the test that fails if adoption runs a guest.

It also flagged a chmod subtest without the package's root skip; added.

## Cost

The session ran 2 hours 48 minutes from claim (20:32Z) to PR open
(23:20Z), most of it waiting on the machine's one shared daemon test slot
for mutation runs. The five delegate groups ran in parallel; their token
cost is not measured here. The measures comment on #4031 carries the same
numbers.
