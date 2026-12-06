# Ward Comment Audit, Second Half

## Bottom Line

The audit of the second half of `daemon/internal/ward/` (#4066, the 35
files from `handoff_roles.go` through `writer_outcome.go`) gave each of
its 839 comment blocks one disposition. 512 blocks were already held by
a test, 185 needed one of 169 new tests, 17 facts about systems outside
the package moved to doc.go, 14 claims are false and filed, and 20 are
dropped with a reason; 91 only restated their code. No false claim hides
a security defect: each is a stale version, a missed second user, or a
rule worded wider than the code. The drain unit (#4075) can delete these
files' comments once this lands.

## Counts

Blocks are `ast.CommentGroup`s in the 35 non-test files, excluding tool
directives and the doc.go package doc. Anchors are at `26808534e`.

| Outcome | Blocks |
|---|---|
| Existing test | 512 |
| New test | 185 |
| Moved to doc.go | 17 |
| False claim filed | 14 |
| Dropped with a reason | 20 |
| Restates its code (count only) | 91 |

New tests: 169, in 25 `<source_stem>_claims_test.go` files. Each failed
under a mutation of the production rule it names; every mutation was
reverted and the restore checked with `git diff --quiet`. No test carries
a comment. False claims: #4154, #4155, #4156, #4157, #4161, #4162, #4163,
#4165, #4166, #4167, #4169, #4170, #4171, and #4172. Another finding, an
assertion in `handoff_test.go` that can never fire because it looks for a
call name the fake runtime never records, is #4164, and #4173 keeps four rules that need a seam
before they can be tested.

## Decisions

- **New tests go in new files.** Each group put its tests in
  `<source_stem>_claims_test.go` rather than the existing test files, so
  existing citations keep their lines while groups ran in parallel, and
  the files merge without conflicts. Helpers carry the stem as a prefix.
- **Facts about outside systems moved; the comment text they replace was
  deleted.** One new doc.go paragraph holds Apple container 1.1.0's
  reporting, sizing, export, and copy behaviour, Unix job control, Linux
  sticky-directory semantics, Claude Code's initialize answer, and the
  project image's Go launcher; four more blocks repeated paragraphs doc.go
  already had. Sentences were deleted from 13 blocks; four blocks
  (`runtime.go:316`, `runtime_cli.go:417`, `spec.go:1147`,
  `writer_outcome.go:128`) stay whole, because cutting the fact out would
  leave the rest unreadable, and #4075 drains them.
  `freeside-comment-proof` shows the eight other files changed only in
  comments; `internal/doclayout` passes.
- **Memory, capacity, and wait-delay claims are dropped, not tested.**
  `seed.go:628` and `:1072` bound heap use; `input.go:30` and `:111` size
  volumes the fake runtime doesn't enforce; `verification_room.go:390` and
  `:439` need a descendant outliving the fixed 10-second
  `procbound.DefaultWaitDelay`, and `:284` a real process group, with no
  seam to shorten either.
- **A dropped rule that #4075 would lose gets an issue.** `seed.go:546`
  (a key duplicated in `publish`, unexported on both sides),
  `seed.go:1029` (comparison before versus after absence, which the fake
  can't tell apart), and `verification_room.go:390` and `:439` state rules
  a later reader needs, so #4173 keeps them until a seam exists.
  `lineup_probe.go:576` (a Close error on a read-only file) and
  `verification_ownership.go:65` (a caller's context obligation) name
  their missing seam. The rest are history or code-organization notes
  with no behaviour.
- **Redundant guards are pinned by behaviour.** Some mutations survived
  because a later check already refuses the input: `prompt.go`'s symlink
  check sits behind the 0400 mode check, `verification_room.go:545`'s
  regular-file check behind the read and identity checks, and
  `read_hold.go`'s `Validate` behind later spec validation. Each row cites
  the check that holds the claim rather than a test that can't fail.
- **The work ran as seven group audits.** At 839 blocks, 2.7 times the
  importer pilot, one context could not hold the blocks and the test
  reading. Each group ran in its own worktree under
  `~/.t3/worktrees/freeside/`, at most two at once. The first two groups
  used the harness's worktree isolation, which put them under the
  primary checkout and stopped the landing engine (`dirty-tree`); later
  groups used plain `git worktree add` outside it.
- **Citations are checked by script.** A script confirmed each cited test
  line is an assertion at the head. It caught table-case lines, function
  headers, closing braces, and paths mangled by a group's own format, all
  fixed.

## Review

Refute-first: `freeside-comment-proof` passes the eight non-doc files
the doc.go commit touches (comment-only) and reports `doc.go` as changed,
as expected for an edited package doc, so the unit stays Tier A. Each new
test's mutation is the refuting check for its row, and a script checked
that each cited test line is an assertion at the head.

A fresh-context review, asked to refute rows, found no blocker. It sampled
24 new tests (running five mutations of its own, all caught), 30
citations, all 21 dropped rows, and every block anchor against the
table. Its findings:

- `verification_room.go:498` was dropped as a memory bound, but the
  comment claims 129 bytes for a 4 KiB constant. Now a false claim, #4172.
- `review_credential.go:41` was counted as a restate, but it states that
  the snapshot is re-read on every call. A new test changes the snapshot
  between two reads; memoizing the first read fails it.
- Four dropped rows state rules that #4075 would lose. They're kept in
  #4173 (above).
- `recover.go:80` cited the AuthStore assertion; it now cites the
  Workspace one.
- Two files counted restates without listing their lines; the table
  now lists them.
- The doc.go paragraph dropped the deleted XPC comment's rule that no
  limit on the CLI child is presented as bounding the export writer; the
  paragraph now states it.

Two nits were declined. `lineup_probe_claims_test.go`'s probe test skips
without `jq` or `mkfifo`, which Linux CI and macOS hosts both have. The
copy-argument refusal test checks only that the refusal names the
argument kind; the claim is that values never reach the error, which it
holds.

## Cost

The session ran about three and a half hours. Most of it went to the 168 tests and
their mutation runs, and the groups ran two at a time. The measures
comment on #4031 records the per-outcome counts. Ward is denser in
runtime behaviour than the importer or the publication decisions: 22% of
blocks needed a new test, against 12% for the importer.
