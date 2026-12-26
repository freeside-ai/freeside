# Scoping Script Suites on Pull Requests

A pull request no longer always runs every `scripts/test-*.sh` suite (#5051).
When a `select_suites` entry in `.github/workflows/pull-request.yml` covers
every changed `scripts` path, CI runs only the mapped suites. Otherwise it
runs all of them and `trackercollect`, as every push to `main` that triggers
`scripts-ci.yml` does.

This revises `devlog/2026-12-23-2248-targeted-script-suites.md` (#5009). That
note narrowed local runs only, and relied on CI running every suite on every
pull request to catch a suite the author missed.

## Why

One edited skill or isolated script waited for all 51 suites. The slowest
shard took 255 s on `main` run 51645627506.

## Decisions

- **Two checks replace the old backstop.** `scripts/check-recipe-selectors.py`
  runs on every pull request, narrowed ones included, and refuses a map that
  no longer matches the tree. The full run on `main` catches what that check
  can't see, except after a merge that changes only workflow files other than
  `scripts-ci.yml`, which doesn't trigger it.
- **Chose a map that fails open over a list of files that force a full run.**
  A new script, a shared helper, or the runner itself gets the full run
  because nobody mapped it. A forgotten entry costs time, not coverage.
- **Chose an explicit, checked map over working out the suites in `select`.**
  Deriving them needs a checkout, and `select` stays API-only. The check does
  the derivation instead: it fails when a suite names a path whose entry
  omits that suite.
- **Mapped a script only when no other script or hook names it.** A change to
  a shared script can break something its own suite never exercises.
- **Put `test-mktemp-templates.sh` in every narrowed run,** because it scans
  every tracked file except Markdown.

## Accepted Risks

- **A suite can read a mapped file without naming it,** for example by
  building the path from parts, or by running another script that reads a
  mapped directory. The map check misses both, so the failure
  shows up in the next full run: the merge's own run on `main`, or for a
  workflow-only merge, the next one that triggers `scripts-ci.yml`. No suite
  outside the workflow entry reads a workflow file today. The two suites that
  test the map build file names from stems on purpose: they never read those
  files, and naming them would add both suites to every entry.
- **The map check can fail an unrelated pull request** whose suite starts
  naming a mapped script. The fix is to edit the entry, which changes
  `pull-request.yml` and so triggers a full run.

Revisit if `main` fails a suite that a narrowed pull request skipped, or if
`recipe-selectors` stops running on every pull request.
