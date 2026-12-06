# Test Suite Reduction and Active CI Growth Guards

## Bottom Line

On 2026-12-06, the owner decided to run the ~51% fast test-suite purge first
(tracker #4252), amend the comment-to-test rule so removed comments stop
generating non-gate tests, flip test add-vs-remove friction in project docs,
and add active CI guards that fail pull requests on growth in five patterns
(#4241). This note amends `devlog/2026-12-04-0839-no-code-comments.md`
(comment-content routing) and `devlog/2026-11-16-2122-test-writing-rules.md`
(non-gate test removal ceremony and mechanical checks).

## Owner Decisions

- **Run the ~51% fast purge first.** On tracker #4252, the owner decided to
  run the ~51% fast purge first, amend the comment-to-test drain before
  further drains add non-gate tests, put mechanical CI guards in place to
  prevent regrowth, and follow with a Phase 2 structural reduction pass (60%
  to 67% target).
- **Amend comment-to-test routing.** Chose to route removed comment content
  nowhere by default (delete it), or into a clarifying name, or into `doc.go`,
  and to a new test only for a rule a Tier A gate enforces, over the earlier
  default of writing a test named for every rule
  (`devlog/2026-12-04-0839-no-code-comments.md`), before further comment
  drains add non-gate tests.
- **Flip add-vs-remove friction.** Chose to drop the `superseded by` and
  `accepted:` removal ceremony for non-gate tests
  (`devlog/2026-11-16-2122-test-writing-rules.md`) and instead require every
  new non-gate test to justify a realistic production failure mode that no
  existing test catches. Adding, removing, or changing a Tier A gate test
  stays Tier A work with a stated reason.
- **Use active CI guards over advisory checks.** Chose a failing check
  (`scripts/check.sh scripts test-guards`, wired into `pull-request.yml`'s
  `required` gate) over advisory warnings or review-only rules.

## Baseline Measurements

Tracker #4252 measured the test suite at `95ab085e2`:

- Total: ~666,400 test LOC across 2,092 files (~13,500 top-level tests, 3,574
  `t.Run` subtests, and 2,864 screenshot digests across 17 family JSON files).
- Breakdown: `daemon/` 571.3k LOC (1,852 files), `app/Tests/` 69.9k LOC (191
  files), and `scripts/` 25.2k LOC (49 files).
- Fast purge target: ~51% (~339k LOC).

Guard counts measured at `09696f79505fce2da24c11059576a6456a47d941` and
recorded in `scripts/test-guards-baseline.json`:

| Guard | Raw Count | Guarded Baseline (After Tier A Exemption) |
| --- | --- | --- |
| `claims_clauses_files` (`*_claims_test.go`, `*clauses*_test.go`) | 125 files | 125 files |
| `store_raw_mutation_tests` (`daemon/internal/store/*_test.go` matching `\bUPDATE\s+\w+\s+SET\b` or `\bDELETE\s+FROM\b`) | 166 files (161 single-line) | 130 files |
| `store_row_inconsistent` (non-test `daemon/internal/store/*.go` uses of `errRowInconsistent`) | 67 files, 353 uses | 40 files, 159 uses |
| `prompt_prose_tests` (Go `Test*Prompt*` / `Test*Instruction*` files with >=3 `strings.Contains(` calls) | 20 of 55 files (306 calls) | 20 files (306 calls) |
| `screenshot_digests` (keys across `ScreenshotDigests*.json`) | 2,864 entries | 2,864 entries |

## Rejected Options

- **Failing on stale baseline entries.** Chose passing with a stale notice on
  deleted files or lower counts over failing when the tree drops below the
  baseline. Failing on stale entries would force every parallel purge unit on
  tracker #4252 to edit `scripts/test-guards-baseline.json` and conflict with
  every other unit. Instead, #4251 tightens the baseline in one pass with
  `python3 scripts/check-test-guards.py --update` after the purge units land.
- **Advisory-only guards.** Chose blocking `required` checks over advisory
  warnings or review-only rules because growth continued under review-only
  rules: `errRowInconsistent` grew from 206 uses in 45 production files
  (2026-11-07, when the Tier B tamper ratchet landed) to 355 uses in 67 files,
  and 126 `*_claims_test.go` / `*clauses*_test.go` files (14.2k LOC) were
  added since 2026-11-25.
- **Adding `test-guards` to `.freeside/verify.json` in this unit.** Recipe
  changes require explicit owner recipe approval, so adopting `test-guards` in
  daemon verification is tracked in #4253.

Revisit when the tracker #4252 purge completes and #4251 tightens the
baseline, or when any guard's baseline reaches zero and can simplify to a
stateless ban.
