# Targeted Local Runs of Script Test Suites

The owner authorized updating the local Definition of Done for `scripts/`
(#5009) so a narrow `scripts/` change can run all fast checks plus only the
affected regression suites locally via
`bash scripts/check.sh scripts -- <suite>...`, while CI (`scripts-ci.yml`)
continues to run every suite across its three shards on every pull request.

## Why

Running `bash scripts/check.sh scripts` locally executes all 55
`scripts/test-*.sh` regression suites serially (over six minutes locally,
frequently hitting a 10-minute foreground limit), even when a change touches
one script. `daemon/` (`daemon test -- ./internal/<pkg>/...`) and `app/`
(`render-surfaces.sh` plus targeted suites) already supported targeted local
runs, while `scripts/` had no way to run all fast checks alongside selected
suites.

## Decisions

- **Chose explicit suite names (`scripts [step...] -- <suite>...`) over an
  automatic `--changed <base>` git-diff resolver.** Explicit suite names stay
  deterministic and avoid silently missing transitive sourced helpers or
  repo-wide scanners when a script edit affects more than its namesake suite.
  CI remains the backstop that runs every suite on every pull request.
- **Kept all non-suite fast checks on by default.** `scripts -- <suite>...`
  runs all 10 `scripts` steps (`syntax`, `shellcheck`, `suites`, `vocabulary`,
  `tier-a-paths`, `skill-mirrors`, `credential-literals`, `recipe-selectors`,
  `test-guards`, and `trackercollect`) with only `suites` filtered, so fast
  whole-repo checks still catch regressions locally before push.
- **Required a full local `bash scripts/check.sh scripts` run for
  `scripts/check.sh` and shared helpers.** Narrow targeting applies only to
  changes whose affected suites can be named directly; changes to the check
  runner itself or shared helpers that span suites still run the full local
  suite before push.
- **Refused combining `--` with `SCRIPTS_SUITE_SHARD` and printed normalized
  suite names in `PASS:`.** Targeted runs and CI shards are mutually exclusive
  selection modes, and printing `-- <suite>...` in `PASS:` ensures a targeted
  pass never reads as a full suite run.

## Accepted Risks

- **Manual suite naming can miss an affected suite before push.** A developer
  or agent can forget a secondary suite that exercises a changed script. CI
  (`scripts-ci.yml`) catches that on the pull request before merge.

Revisit when manual suite naming frequently misses affected suites before CI,
or if local full-suite runtime drops enough that targeting is unnecessary.
