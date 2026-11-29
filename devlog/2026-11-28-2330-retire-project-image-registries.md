# Retire Retained Project-Image Registries

Work unit: #1452 (`kind:contract`, Tier A destructive cleanup). This note
extends the #352 retention model
(`devlog/2026-07-27-1030-reusable-project-image-builder.md`) with a proven
retirement path for loopback `registry:2` containers.

## Decision: Per-Port Build Record Checked Against Listed Databases

Chose a per-port build record (`<port>.builds.json` beside `<port>.lock` in
the user cache directory) checked by an explicit operator command
(`freesided project-image-registry retire -port PORT`) over three rejected
options:

- **Checking the local Apple `container` image store.** Rejected because
  #2309 recorded on 2026-10-25 (Apple `container` 1.1.0) that the local
  store drops seeded digests between runs and `container create` then goes
  back to the registry. A seeded digest is not durable without its registry,
  so retirement never relies on local-store presence.
- **Checking only the operator's own database.** Rejected because several
  Freeside instances on one host share loopback ports by reusing the
  retained container on that port, and each database only knows its own
  rows. Reading a single database could delete a registry another instance
  still needs.
- **Recording builder databases in container labels.** Rejected because
  container labels are fixed at container creation and cannot be updated
  when a second instance reuses the registry later.

## Owner Decisions (2026-11-26)

- **Coverage:** A build that starts a loopback registry writes its canonical
  database path and the registry's `ai.freeside.project-image.owner` label
  to `<port>.builds.json`; a later reuse build appends its database path
  only when a matching record already exists, while a reuse on a registry
  with no matching record writes nothing and an older binary never writes
  the file. Retirement refuses while any listed database still exists and
  relies on the port. Registries with no matching build record, including
  all registries started before this change, are refused and remain
  hand-cleared with `container delete`; a reuse build never creates a record
  retroactively.
- **What keeps a registry:** Any recorded `project_images` row on
  `127.0.0.1:PORT`, or any current stored image setting naming that port.
- **Contract fold:** The new store registry-prefix reads land in this unit
  with their first consumer (`docs/coordination.md`, Unit Sizing) because
  the reads and the retirement gate are verified in one run and no open
  issue starts after #1452.

## Adjustments For Current Code

Two additions landed on `main` after the original plan was written, both
widening retention so retirement keeps every registry still needed:

- **Agent-base builds and admissions.** `Builder.BuildAgentBase` publishes
  directly to loopback registries without going through `Builder.Build`. It
  now invokes the same build-record hook under the port lease after the
  published allowlist check and before `PinBase` and disarming cleanup and
  discard, and retirement checks `admitted_agent_bases` rows on the port via
  `ReadTx.AdmittedAgentBaseRefsOnRegistry`. Without this, an agent base
  built on a port started by another instance would be unprotected.
- **Instance `images.agent_base` setting.** `InstanceImageSettings` now
  carries optional `AgentBase` (`images.agent_base`, distinct from the
  `agent_base` repository section). Retirement checks `images.agent_base`
  alongside `images.exporter`, `images.review`, and every project's
  `agent_image` (enabled or not).

## Departures From The Plan

- **Listed symlinks are refused.** `projectimage.New` requires `DatabasePath`
  to exist as a regular file and resolves it with `filepath.Abs` and
  `filepath.EvalSymlinks`, so recorded paths are canonical. Retirement
  inspects each listed path with `os.Lstat` and refuses any symlink (live or
  dangling) rather than following it or counting a dangling symlink as gone.
- **Settings match any loopback alias of the port.** Builds write
  `project_images` and `admitted_agent_bases` rows with `127.0.0.1:PORT`
  because loopback publication constructs the registry name from the port
  and `ValidateRegistry` refuses a loopback `-registry`, so the store reads
  stay exact. Stored settings are operator-written and `domain.ImageRef`
  accepts other loopback hosts, so retirement also keeps the registry when a
  setting names `localhost` (any case), any `127.0.0.0/8` address, or
  `[::1]` on the same port.
- **Agent-base builds record before `PinBase`.** `Builder.BuildAgentBase`
  runs the build-record hook after the published allowlist check and before
  `PinBase`, so a hook failure leaves no local base tag behind for a
  discarded publication. A `PinBase` failure after the hook only leaves a
  conservative database entry.

## Limits

- **Older binaries are not tracked.** A Freeside binary from before this
  change reuses a retained registry without listing its database in
  `<port>.builds.json`. Retire a port only when no older binary has built on
  it since the registry started.
- **Missing paths count as gone.** A listed database absent from its
  recorded path is treated as removed, except when an interrupted
  `freesided undo-update` left `.update-failed` or `.update-restore` beside
  the path (those files refuse as uncheckable whether or not a file exists
  there). A database on an unmounted volume, or under a missing or moved
  directory, counts as gone too, so operators should mount volumes, restore
  moved directories, and check `-dry-run` first. A database moved to a new
  path, or deleted and later restored from a backup, is uncovered until its
  next successful build on the port. Only instances that built on the port
  are listed, so a database whose settings name an image another instance
  built there is not covered.
- **Concurrent undo.** A missing database is checked without its daemon
  lock, so an `undo-update` that finishes its whole swap between the two
  adjacent file checks of one database makes it read as gone.
- **Concurrent settings writes.** The port lease covers builds against
  retirement, not settings writes, so a settings write between checking a
  listed database and deleting the container is not seen.
- **Lost cache directory reverts to hand-clearing.** If
  `<user cache dir>/freeside/project-image-registry-locks` is cleared,
  existing registries have no build record and retirement refuses them until
  hand-cleared.
- **Trust boundary matches the host cache directory.** The build record is
  mode `0600` in the owner's `0700` cache directory. Any process running as
  the owner that can tamper with it can already run `container delete`
  directly.
- **Stored state only.** References passed only by command-line flags or
  external settings files are outside the proof.
- **Daemon memory reservations.** Retirement does not notify a running
  daemon; the daemon's existing startup sweep or next build on the port
  releases any stale registry memory reservation.

Revisit when Freeside supports pruning `project_images` or
`admitted_agent_bases` rows, or when Apple `container` keeps seeded digest
references durable without a running registry.

## Refute-First Findings

An independent reviewer and three checks tried to prove the change wrong
before commit, and a second reviewer in a fresh context read the commits. The checks were a differential run of the old and new
`findRetainedRegistry` over 60,000 generated container states, which agreed
on every result, error, container command, and memory call; a mutation run
that disabled each retirement gate and build-record rule in turn; and the
pinned linter.

**Confirmed, fixed:**

- An interrupted `undo-update` leaves no file at the database path, so the
  database read as gone. If a daemon then starts, it creates an empty
  database there that references nothing, while the set-aside file may hold
  the only copy of the real data. Retirement now refuses whenever the undo's
  files are beside a listed path, whether or not a file exists there.
- The build record was renamed into place without syncing its directory, so
  a power loss could drop an entry whose image row survived. It now uses
  `internal/atomicfile`.
- `New` guessed a canonical path for a database that didn't exist. It now
  refuses one.
- A setting naming `localhost:PORT` didn't keep the registry.
- A build-record failure in `BuildAgentBase` left the local base tag behind.
- Four gates survived mutation: every listed database is checked, the lease
  is held at deletion, `-dry-run` reaches retirement, and an alias match
  needs a loopback host. Each now has a test.

**Confirmed, allowed by a stated limit:** older binaries that reuse the
registry; a settings write between the check and the deletion; a database on
an unmounted volume, which reads as gone; and an undo that finishes its swap
between the two adjacent file checks of one database.

**Confirmed, deferred:** a build that finds a retained registry but fails its
readiness wait deletes that registry. The bug predates this unit. Follow-up:
#3816.

**Declined:** port or host spellings such as `05216`, `127.1`, or `0.0.0.0`
in a setting. No Freeside command writes them, and nothing shows that Apple
`container` resolves them to the registry. The instance's
`build.base_build_ref` is not a reference either: it names a local tag that a
build inspects by digest and never pulls. A dry run creates lock files it
needs and deletes nothing, which is what it promises. A failure to remove the
record after the container is deleted exits non-zero, but its message names
the deleted container and a rerun finds nothing to retire.

**Disproved by a check:**

- A read-only open misses rows in an uncheckpointed WAL: it saw them with and
  without the shared-memory file, and refused in an unwritable directory.
- A crash between the record write and the image row loses a reference: it
  leaves an extra listed database, or an owner that no longer matches.
- A stale record protects the wrong registry: a starting build replaces it,
  and a mismatched owner is refused.
- A registry replaced between inspection and deletion is deleted: the
  owner-label re-check refuses it.
- `127.0.0.1:521` matches `127.0.0.1:5216`: the reads compare an exact prefix
  ending in a slash.
- `New`'s file requirement breaks a caller: all three open the store first.
