# Handoff, Verification, and Decoding Comment Audit

## Bottom Line

The audit for #4072 gave each of the 1,029 comment blocks in the 79 Tier A
files of the import and handoff, verification and export, strict JSON, and
batch-read groups one outcome. Most rules were already held by a test (744
blocks). 96 blocks needed one of 80 new test functions or 20 new table
cases. 9 comments are false and are filed, 2 package docs moved to new
`doc.go` files, 47 blocks are dropped with a reason, and 131 only restate
their code. No production code changed. Once this lands, #4076 can delete
these comments.

## Counts

Blocks are `ast.CommentGroup`s in the listed non-test files, excluding tool
directives and a `doc.go` package doc, counted by a session lister that
copies the survivor rule from `daemon/internal/gocomment`. Anchors are at
`1dc347dc4`, which changes none of the listed files from the plan's
grounding revision `67c188cd2`. The count matches the plan's 1,029. The
23 importer files give none, since #4061 already deleted their comments.

| Outcome | Blocks |
|---|---|
| Existing test (a few cite the compiler) | 744 |
| New test | 96 |
| Moved to doc.go | 2 |
| False claim filed | 9 |
| Dropped with a reason | 47 |
| Restates its code (count only) | 131 |

By package: `exec/stage` 403, `verify` 265, `export` 150, `store` 108,
`domain` 31, `gitrun` 25, and 47 across the seven small packages.

False claims: #4129 (four `pipeline.go` comments that put the outcome
before the rejection detail, which the code writes first), #4130, #4131,
#4132, and #4133 (two `verify/gitrunner.go` comments about checkout-time
protection that materialization never uses). A `procbound` fact that only
a package doc could hold is #4134, because `procbound.go` is outside this
unit.

## Decisions

- **The audit ran as eight package units.** Each ran in its own worktree
  from the same base and returned a rows file and one commit per package.
  The lead integrated the commits, then moved each unit's test citations
  to the integrated head with a line-diff remap. Tests appended to a
  shared test file move later citations, and a citation read at the
  unit's own head is wrong after integration. A session script checks that
  every cited line is an assertion at the final head and that every block
  has exactly one row.
- **Both package docs moved whole.** `strictjson` and `cmd/freeside-export`
  kept their package docs in `strictjson.go` and `main.go`, which the strip
  tool would remove. Each moved unchanged into a new `doc.go`.
  `freeside-comment-proof` shows the two source files changed only in
  comments.
- **Duplicate guards are dropped, not tested.** A mutation that survives
  because a later check refuses the same input means the guard is
  unreachable. Examples: `store/entities.go:879` (refused again at `:911`
  and `:993`), `export/ignore.go:165`, `stage/cordon.go:232`, and
  `verify/applicability.go:157`. A test there would pin a sentinel, not a
  rule.
- **Timing, memory, and race claims are dropped,** as in the pilot:
  `gitrun/objects.go:298` and `:319`, `verify/materialize.go:313`,
  `verify/verify.go:275` and `:312`, `stage/state.go:861`, and the
  memory half of `stage/pipeline.go:627`.
- **Rules owned elsewhere are dropped here.** A block that states a ward,
  authority-package, or caller rule (`stage/driver.go:48` and `:99`,
  `store/handoff_journal.go:497` and `:521`, `stage/pipeline.go:2049`) is
  dropped with the owner named, since the test belongs with the code that
  enforces it.
- **One tested gate has no production caller.** `store.DegradedWaiverGate`
  now has tests for each re-read, but `EvaluateReadiness` passes a nil
  gate (`engine/production_publication.go`), so production never runs it.
  The tests pin what its comment claims; whether the gate should be wired
  in or removed is outside this audit.

## Review

Refute-first: `freeside-comment-proof 1dc347dc4 HEAD` on
`strictjson/strictjson.go` and `cmd/freeside-export/main.go` passes them
as comment-only and reports the two new `doc.go` files as added, so the
unit stays Tier A. Each new test's mutation is the refuting check for its
row: the test failed under it, and each mutation was reverted and checked
with `git diff --quiet`.

One fresh-context reviewer, asked to refute rows, re-ran 12 mutations, read
every new-test, drop, and false-claim row, and sampled 63 existing-test and
20 restates rows. It confirmed all 9 false claims and found these problems,
all fixed:

- **A recipe-gate gap.** `verify/recipe.go:417`'s test covered five
  shells. Cutting ash, csh, ksh, mksh, rbash, tcsh, and yash from the
  switch passed the package. Each now has a table case, and that mutation
  fails all seven.
- **Two Tier A drops that a test could hold.** `store/entities.go:948`
  (each prior revision has one fewer comment) now has a chain test. The
  fix confirmed that `:879` is a duplicate guard (see Decisions).
- **A drop that wasn't needed.** `stage/pipeline.go:2686` (recovery ended
  by shutdown records canceled) was dropped as having no seam. A ward
  stub that cancels the context gives one, and a test now pins it.
- **Branches left out.** The cleared-posture case of
  `store/entities.go:1642`, the grant re-read of `store/readiness.go:330`,
  and the store half of `stage/driver.go:228` now have tests.
- **Rows that overstated.** `stage/cordon.go:176` now says it pins the
  detached launch, not the clone-before-check order. Two citations were
  corrected: `stage/pipeline.go:2570` had swapped labels, and
  `gitrun/objects.go:54` cited a helper.
- **An issue for a missing package doc.** `procbound/killgroup_other.go:5`
  was dropped as a follow-up with no issue. It is now #4134.

## Cost

The eight units, the review, and the gap fixes ran over about two hours of
wall time. The measures comment on #4031 records the session time. The 80
new test functions come to about 19 per 1,000 removable comment lines,
below the importer's 27 but not by much. Most were in the stage driver and
cordon paths, where many branches had only a comment describing them.
