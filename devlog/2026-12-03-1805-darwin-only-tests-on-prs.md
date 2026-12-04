# Run Every Darwin-Only Test on macOS PRs

The macOS PR job now runs every top-level test in a test file that builds on
darwin and not on linux, on top of `DARWIN_SELECTION`'s declared entries,
and `macos-main` runs every shard even after one fails. The owner chose
this on 2026-12-03 (#3824), accepting a slower PR macOS job, and asked to
revisit it if CI gets too slow again.

Why the 2026-10-24 selection fell short:

- **Darwin-only failures reached main twice in a month.** #3995 broke the
  cordon tests' daemon stand-in (fixed by #4020), and #3505 broke
  `TestAuthAddAdoptsTheStoreEnrollCodexEnrolled` with a `/var` path against
  its `/private/var` form (#3822). Neither test was in the selection. That
  meets the revisit trigger of
  `2026-10-24-1255-macos-darwin-selection.md`.
- **Local runs can't stand in for the cordon tests.** `check.sh` runs
  macOS tests under `sandbox-exec`, which refuses the nested sandbox the
  cordon tests start, so they skip locally. The PR job is the first place
  they run before a merge.

What changed:

- **The darwin-only set is derived, not listed.**
  `scripts/daemon-test-shards.py` reads each daemon package's test files,
  evaluates the file name's GOOS suffix and the `//go:build` line for
  darwin and for linux, and adds every top-level test of a darwin-only file.
  On 2026-12-03 that adds 100 tests in 6 packages, 76 of them in
  `internal/cordon`. A new darwin-only test file now runs on PRs without an
  entry, which removes the "nothing enforces it" gap the earlier note
  accepted for that kind of test. Tests that differ on macOS without a
  build tag (filesystem and network behaviour) still need an entry; the
  two `cmd/freesided` tests behind #3822 and #3870, which broke on the
  `/var` link, get one now.
- **`macos-main` keeps going after a failed shard.** Each shard step after
  the first runs when the compile step passed and the run wasn't
  cancelled, so one main run names every failing shard.

Rejected:

- **A symlinked `TMPDIR` in `check.sh`.** The issue's option 4 would give
  the local test run a temporary directory behind a link, so a `/var`-style
  path comparison fails locally. A link deep in the path is a state no real
  Mac has: `operations.Setup` resolves only a first-component link such as
  `/var` and refuses any later one, so
  `TestSetupCreatesOnePrivateIdempotentLayout` failed under it. A faithful
  version needs the slot's temporary directory under `/tmp` (itself a link
  to `/private/tmp`), which moves `check.sh`'s scratch and its removal into
  a shared directory. That is a larger change with a cleanup surface, left
  for #4021.
- **Returning the full rest shard to PRs.** It still repeats Linux for
  most of its 6 to 7 minutes; the derived set covers the code that is
  actually darwin-only.
- **Opening an issue for a failed macOS run on main.** The owner didn't
  choose it; GitHub's failure notice to the pusher stays the signal.

This revises `2026-10-24-1255-macos-darwin-selection.md`. Its structure
stands: PRs run the darwin shard alone, and `macos-main` runs the full rest,
`freesided`, and integration shards after the merge.

Revisit when the PR macOS job becomes the slowest required job again, or
when a darwin-only failure outside the derived set and the declared entries
reaches main more than once a month.
