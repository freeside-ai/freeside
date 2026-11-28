# Sweep Leftover Image Scratch at Startup (#2387)

Work unit: #2387. Mandatory note: Tier A
(`internal/daemoncompose/image_scratch_sweep.go` deletes directories under
`seed_root`).

A crashed daemon can leave per-pass scratch directories under
`<seed-root>/project-image-rebuild` (`freeside-project-image-*`) and
`<seed-root>/image-upkeep` (`image-upkeep-*`). Because the seed root is a git
checkout, leftover files inside either directory make the checkout dirty and
cause the next start's `seed_root` check to refuse execution until a person
deletes them by hand. `daemoncompose.SweepImageScratch` now removes those
leftovers at startup.

## Decision

- **Three call sites instead of one in composition.** Chose to call the sweep
  at three points: before `checkHost` in the installed daemon's
  stored-settings `Start`, before `deputySelfCheck` in `freesided deputy`, and
  after `recoverDaemonReservations` in `ComposeClaudeWorkflow`. Rejected
  calling it only during driver composition. Both `checkHost` and
  `deputySelfCheck` run `ward.CheckCanonicalSeedWorkspaceClean` before any
  composition starts, so a sweep placed only in composition would never run
  after a real crash leak. The installed daemon and deputy call sites run only
  after taking the App authority writer lock, so a declined gate removes
  nothing; the composition call covers flag-composed `prod` and rig starts
  after recovery has stopped any builder an earlier process left.
- **Prefix, real-directory, and seed-root confinement as the whole removal
  rule.** Chose to confine every stat, list, and delete to `seedRoot` through
  one `os.OpenRoot`, inspect both the scratch root and each prefixed child
  with `Lstat` so symlinks are never followed, and remove only real
  directories matching each root's exported prefix constant. Rejected removing
  the parent scratch roots themselves or sweeping arbitrary untracked files.
  Keeping the parent roots and leaving unrelated entries and non-directories
  intact keeps the destructive surface narrow and avoids touching anything
  outside the two per-pass scratch prefixes.
- **`freeside-agent-base-*` stays out of this unit.** Per the owner's decision
  on 2026-11-28, `BuildAgentBase` (added after the plan) leaves
  `freeside-agent-base-*` scratch in the same rebuild root, and sweeping it
  stays out of this unit so this change remains scoped to the two planned
  prefixes. Follow-up: #3794.
- **Log and continue on a failed removal.** Chose to return failed
  inspections, listings, and removals joined with each entry's path for the
  caller to log at warn, while continuing through the remaining entries and
  letting startup proceed (removed directories are logged at info and kept
  non-directories at warn inside the sweep). Rejected failing startup directly
  in the sweep. In the installed start and the deputy, the `seed_root` check
  that comes later still refuses a checkout that git reports dirty, exactly as
  it did before this change, keeping its structured remediation intact; after
  the composition site in a flag-composed start, nothing checks `seed_root`
  afterward, so an unremovable leftover stays in place.
- **One composing daemon per seed root, with no new seed-root lock.** Assumed
  only one daemon composes a driver on a seed root at a time, enforced by the
  rig lease for rig and deputy runs and by the App authority lock for one App
  state directory. Rejected adding a separate seed-root lock to guard two
  daemons sharing one seed root without sharing that lock. In particular, the
  composition call can run in a flag-composed start before anything checks
  that this process owns the seed root's rig lease, so a flag-composed start
  pointed at a seed root another daemon is using would remove that daemon's
  live scratch; that is the same unsupported setup the contract's non-goals
  name.

## Refute-First Findings

Each claim tried to prove that the sweep deletes something it must not.

- **A live pass or build loses its scratch.** Disproved for the supported
  starts. `prod`'s gated order returns the App authority lock before the
  sweep and clears the driver when it declines; the deputy holds the rig
  lease and that lock; and a closing daemon releases the lock only after its
  session closer and workers finish (`internal/daemonshell/shell.go`,
  `Close`). A pause and an authority retry restart the process instead of
  composing in place. Allowed by decision for a flag-composed start on a seed
  root another daemon uses (the last decision above).
- **A symlink carries a delete outside the scratch roots.** Disproved by
  tests and mutations: a symlinked root, pointing inside or outside the seed
  root, and a prefixed symlink are kept. Removing either real-directory check
  fails a test, and so does replacing the child's `Lstat` with `Stat`.
- **Something swaps a scratch root between the `Lstat` and the open.**
  Declined as unreachable: agents don't write the seed root, and the cordon's
  rules deny it. `os.Root` still keeps every delete inside the seed root.
- **A pass or build runs before the composition call.** Disproved by trace:
  `newProjectImageRebuild` only creates its root, and upkeep and the
  publication lane are composed from what `composeClaudeDriver` returns.
- **An orphaned `git` or `container build` from the crashed process is still
  writing.** Allowed: its daemon is gone, so its output is unused. If it makes
  `RemoveAll` fail, the `seed_root` check refuses that start and the next one
  clears it.
- **A repository tracks a directory under a swept name.** Allowed: the seed
  checkout loses it, the `seed_root` check then refuses the checkout, and git
  restores it.

A fresh-context review of the whole diff found nothing blocking. Its findings:

- **No test pins the three call positions.** Kept: the deputy's `deputyHost`
  has no seam around its authority checks, and the contract's test list covers
  the sweep. The review's overlay, which replaced all three calls with a nil
  error, passed the suite, so the positions rest on reading.
- **A seed root that doesn't exist yet logged a warning.** Fixed: a
  flag-composed start can sweep before the stage driver creates its seed root,
  so a missing one is nothing to sweep.
- **The text overstated the `seed_root` check.** Fixed: it refuses only what
  git reports dirty, and an earlier failing host check returns first.
- **The files that define the names aren't all on the Tier A list.** Declined:
  a changed name moves the creating code and the sweep together, and the
  sweep's own file holds every rule that limits a delete.

## Revisit When

- Two composing daemons are allowed to share one seed root without sharing the
  rig lease or App authority lock, so a starting daemon could otherwise sweep
  live scratch belonging to the other.
- Project-image rebuild or image-upkeep scratch roots move to per-project
  paths instead of sharing the two fixed directories directly under
  `seed_root`.
