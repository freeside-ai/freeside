# Sweep Ward Host Scratch Under the State Directory at Start

Unit #4483 (Tier A destructive path), discovered during the refute-first review
of #3415.

## Decision

Chose a dedicated daemon-owned scratch parent, `<state dir>/ward-scratch`,
swept once at Claude-driver start by `ward.PrepareScratchParent`, over sweeping
`os.TempDir()` or leaving crash leftovers behind.

Ward stages large host directories (full seed checkouts and writer build-cache
copies up to the 8 GiB archive cap) and credential-bearing stages (setup tokens
and credential proof archives) under temporary directories. A normal handoff
removes its scratch on return, but a daemon crash mid-handoff leaves it on
disk. Sweeping `os.TempDir()` is unsafe because the OS temp directory is shared
with unrelated host processes and with stopped-daemon operator commands; placing
daemon ward scratch under `<state dir>/ward-scratch` isolates the sweep to one
daemon-owned directory under the daemon lock.

## Empty-Means-Temp-Dir Default

Chose to default an empty `ScratchParent` on `ward.Config` and
`ward.LineupProbe` to `filepath.Clean(os.TempDir())` (matching `ExportRoot`)
rather than requiring every caller to pass a scratch parent.

- `daemoncompose` computes and sweeps `<state dir>/ward-scratch` once from
  `ClaudeDriverConfig.StateDir` in `ComposeClaudeWorkflow` and hands that
  single value to `ward.Config`, `ward.NewProjectImageRoom` (workflow and image
  upkeep), the Claude and Codex model discoverers, the daemon's setup-token
  readers (`ward.ReadSetupTokenIn`), and its credential-integrity observers
  (`ward.ObserveSetupTokenIntegrityIn`).
- `ward.New`, `LineupProbe.validate`, `ward.NewProjectImageRoom`,
  `ward.ReadSetupTokenIn`, and `ward.ObserveSetupTokenIntegrityIn` reject any
  non-empty `ScratchParent` that is not a clean absolute non-root path
  (`NewProjectImageRoom` also requires a non-empty parent).
- Existing unit tests and stopped-daemon commands that construct default configs
  or call `ward.ReadSetupToken` / `ward.ObserveSetupTokenIntegrity` continue
  using `os.TempDir()` without churn.

Rejected making `Config.ScratchParent` mandatory because it would force over a
hundred test fixtures and standalone helper calls to wire a scratch parent they
already clean up via `t.TempDir()` or `defer os.RemoveAll`.

## Operator-Command Exclusion

Chose to leave stopped-daemon operator commands (`freesided auth add`,
`probe-lineup`, `prelaunch`, `preflight`) on `os.TempDir()` rather than routing
them into `<state dir>/ward-scratch`. Those commands run while the daemon is
stopped and hold the daemon lock, so the daemon's start sweep never runs for
them unless the daemon is started later. Moving operator-command scratch under a
swept parent is deferred to #4553. The start-up host check
(`ward.CheckCanonicalSeedWorkspaceClean`, called from
`daemoncompose/host_checks.go`) also keeps the OS temp directory, because its
scratch is an empty Git directory it removes on return. The composition layer's
own `freesided-*` scratch is left to #4584.

Follow-up: #4553
Follow-up: #4584

## Fail Policy and Confinement

Chose a split fail policy in `ward.PrepareScratchParent`:

- **Fail startup on an invalid parent:** empty, relative, unclean, root (`/`),
  uncreatable, symlinked, non-directory, or unreadable parent returns an error
  and stops `ComposeClaudeWorkflow` before any ward component that writes
  scratch is composed.
- **Warn and continue on per-entry failures:** entries are inspected and removed
  through `os.OpenRoot(parent)`. Only direct children named `freeside-*` that
  are real directories or regular files are removed. Symlinks and other entry
  types are kept and logged at warn without following links out of the parent.
  When directory removal fails (for example, a read-only Go module cache copy),
  the sweep walks the entry via `root.FS()`, chmods directories to `0o700`
  through `root.Chmod`, and retries `root.RemoveAll` once. Any remaining
  per-entry errors are joined and logged at warn without blocking daemon start.

Chose `os.OpenRoot` with `root.Lstat`, `root.Chmod`, and `root.RemoveAll` over
plain `os.RemoveAll` so symlinked children or nested symlinks cannot escape
`<state dir>/ward-scratch`.

Revisit when operator commands share a scratch sweep or when a daemon runs more
than one concurrent ward host under one state directory.

## Refute-First Findings

- A `freeside-*` symlinked entry is kept and its target is left untouched,
  confirmed safe by
  `TestPrepareScratchParentKeepsSymlinkedEntryAndLeavesTargetUntouched`.
- A symlinked parent fails start-up, confirmed safe by
  `TestPrepareScratchParentRefusesSymlinkOrRelativeParent`.
- An entry swapped for a symlink between `Lstat` and `RemoveAll` is disproved
  by a check: `os.Root.RemoveAll` removed only the link and left the target's
  contents untouched.
- A nested symlink inside a leftover is disproved by a check: the chmod walk
  left the target's mode unchanged and removal left its contents untouched.
- A parent swapped for a symlink between `Lstat` and `OpenRoot` is allowed by
  the threat model, because the state directory is trusted daemon state.
- Two daemons sharing one state directory is allowed as an existing operator
  assumption that the `ward-exports` sweep shares.
