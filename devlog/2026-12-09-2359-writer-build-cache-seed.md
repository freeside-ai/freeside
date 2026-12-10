# Start Warded Writers From a Copy of the Trusted Build Cache

Warded implementation and remediation writers now start with a private copy of
the nearest ancestor build cache for their base and project image (#3415). The
store's directory is never mounted into any container, nothing the writer writes
flows back, and the cache volume dies with the run.

## Chose a Copy Into a Per-Run Volume Over a Host Bind

Apple `container` admits only named volumes in the writer's launch spec, and
ward's allowlist (`validateAgentSpec`, `verifyAgentAllowlist`) refuses every
host bind. Even if a bind were allowed, mounting the build-cache store directly
would let an untrusted writer read or overwrite trusted archives.

Before creating any runtime object, the ward unpacks the chosen archive into a
private host scratch directory, then runs a credential-free, network-free
seeder container (`gocache-seed`) that copies the unpacked tree onto a per-run
16 GiB volume (`gocache`), relaxes directory and file permissions so the
non-root writer UID can write new build entries, and syncs. The host scratch
directory is deleted as soon as the seeder finishes (or on handoff teardown if
an earlier step fails). Only the writer mounts `gocache` read-write at
`/var/lib/freeside/build-cache`, with `GOCACHE` and `GOLANGCI_LINT_CACHE`
pointing inside it. The exporter mounts only the workspace volume, so nothing
in the cache reaches the export.

Rejected:

- **Sharing one cache volume across writers.** A writer could poison a later
  writer's build outputs.
- **Host bind mount into the writer.** Violates the ward's no-host-bind
  boundary and exposes host filesystem paths inside the VM.

## Chose Cold Start on Unpack Refusal and Handoff Failure on Runtime Fault

An unpack failure (`buildcache.ErrCacheRefused`, missing archive, or unpack
timeout) clears the cache source before any cache volume or seeder exists and
lets the writer start cold with no cache mount or cache environment entries.
The cache is a speed optimization, not a correctness requirement, so a corrupt
or pruned archive must not block work.

By contrast, once the host copy has unpacked cleanly, a failure creating the
cache volume or running the seeder container is a container runtime fault
(identical to a workspace seeding failure) and fails the handoff rather than
silently hiding a broken runtime.

## Chose to Reuse `workspace_seeding` Over a New `domain.WardCheck`

Cache seeding failures report under the existing `workspace_seeding` check
(`CheckWorkspaceSeeding`). Adding a new `domain.WardCheck` enum value would
widen a contract type and its persistence/API surfaces for an internal staging
step that operators handle identically to workspace seeding failures.

## Chose to Leave Specification Invocations Cold

Specification stages run through the same ward handoff path, but they do not
compile or test the repository. Skipping the chooser when
`StageID == domain.SpecificationStageID(RunID)` saves unpacking and copying a
gigabyte-scale cache for invocations that never read it.

## Recovery and Allowlist Enforcement

`HandoffSpec.BuildCache` is `json:"-"` so it stays out of the journal spec
digest. Because a crashed run's cache may be pruned or its seed checkout
deleted before restart recovery, `Recover` marks the `featureBuildCache` roles
(`gocache-seed`, `gocache`) attempted alongside `featureAuthStoreLease` so
stale recovery and rig cleanup always reap them by name. Both
`validateAgentSpec` and `verifyAgentAllowlist` refuse the cache mount and both
cache environment variables whenever the run did not seed a cache, preventing a
cold writer from mounting a stale volume by name. Recovery of a running
handoff rebuilds its spec without asking the chooser, since `Recover` reaps
the cache roles either way; a seeding-phase intent resumed after a restart is
a fresh start and does choose.

## Refute-First Findings

A fresh-context review tried to prove the change wrong before commit.

- **Disproved by check:** a path from the writer's cache to the store, another
  run, or the export. The seeder receives only the private unpacked copy, the
  exporter mounts only the workspace, the volume name is per run, and
  `ownedFingerprint` fails closed on another run's ownership label.
- **Disproved by check:** an allowlist gap. Both allowlists refuse the cache
  mount and its environment on a cold run, and a nested or parent mount on a
  seeded one; the mutation cases exercise each refusal.
- **Confirmed, fixed:** recovery of a running handoff ran the chooser against
  a seed checkout that may be gone. It now rebuilds the spec without one.
- **Confirmed, fixed:** the handoff tests tolerated a pre-created unpack
  directory, which the real store refuses, and didn't check the host copy is
  removed after a refusal.
- **Allowed by this decision:** a stored cache too large to copy within the
  seed timeout fails every writer for its image as `workspace_seeding` until
  retention drops it, rather than going cold. The copy runs under the same
  timeout as the workspace seed, and the measurement in #4484 decides whether
  a size cap is needed.
- **Confirmed, deferred to #4483:** a daemon crash mid-handoff leaves the host
  copy in the OS temp directory, as it leaves every other ward host staging
  directory; nothing sweeps them at start.

## Revisit When

The measurement in #4484 shows the seed costs more start time than the warm
build saves, writer caches exceed the 16 GiB volume cap, Apple `container` supports
copy-on-write volume clones from a read-only template volume (which would
eliminate the per-run unpack and `container copy` cost), or cordoned writers
need the same warm-start optimization on host processes.
