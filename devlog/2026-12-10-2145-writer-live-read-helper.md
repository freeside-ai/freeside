# Run the Writer's Live Transcript Read From a Read-Only Mount

Unit #4414, Tier A change to the live writer transcript boundary.

## Decision

Chose to run the writer's live transcript read from a static helper binary
on a fresh per-run read-only mount (`/freeside-live-read/freeside-export
live-read`) instead of running `sh`, `tail`, and `head` from the writer
container's root filesystem or trying to prove that root preparation cannot
modify those programs.

During handoff preparation, Ward creates a 32 MB per-run `live-read` volume,
runs a network-disabled `live-read-seed` container from the pinned exporter
image to copy `/usr/local/bin/freeside-export` onto it with owner `0:0`, mode
`0555`, and a `cmp -s` verification, and mounts that volume read-only directly
under `/` in the writer container. Mounting directly under `/` prevents root
from renaming a parent directory to swap the mount point, and the writer has
no `CAP_SYS_ADMIN` to unmount or remount it read-write. `ReadLiveTranscript`
execs `/freeside-live-read/freeside-export live-read` directly with no shell,
and `internal/liveread` opens the transcript with `openat2` and
`RESOLVE_NO_SYMLINKS | RESOLVE_NO_MAGICLINKS` plus `O_NONBLOCK`, checks
`fstat` for a regular file, and copies up to `limit` bytes from `offset` with
`pread`.

## Rejected Option: Proving Preparation Cannot Mutate Programs

Rejected trying to prove that pre-drop preparation cannot replace in-container
tools or link a parent of `/var/lib/freeside-launch`. Although the preparation
scripts in `daemon/internal/projectimage/` (`context.go`, `go_toolchain.go`,
`swift_toolchain.go`) are daemon-fixed and require manifests to match the
image's baked copies, they still invoke toolchains as root inside a workspace
the run can change. In particular, the Swift preparation runs
`swift package dump-package` and `swift package resolve`, which evaluate
`Package.swift` and run git inside a `.build` directory that the script does
not refuse. Changing the read removes that trust assumption instead of
defending it.

## Operator Re-Pin Cost

There is no fallback to the old in-container shell read. An exporter image
built before #4414 rejects `live-read` as an unexpected positional argument,
so the pull fails closed: a warded writer's live view logs a warning and
shows nothing until the operator rebuilds the exporter image and re-pins
`images.exporter`. Writer launches, execution, and handoff outcomes are
unaffected.

## Accepted Residual: Ptrace Window Before `PR_SET_DUMPABLE`

`liveread.Read` calls `prctl(PR_SET_DUMPABLE, 0)` before opening the
transcript. That blocks ptrace attachment by a process without `CAP_SYS_PTRACE`
in the target's user namespace, which includes root in the writer container as
long as the writer is not granted `CAP_SYS_PTRACE`; a tracer that holds
`CAP_SYS_PTRACE` can still attach. A window remains from process exec until
`liveread.Read` calls `prctl` (after Go runtime startup and argument parsing),
during which a root process in the writer container could attach to the reader.
Even if it did, it gains no capability or host access beyond what root in the
writer container already holds, and every byte returned by `ExecRead` still
passes the daemon's credential scan before leaving the daemon. This residual is
accepted rather than adding a heavier mechanism around it.

## Assumptions and Follow-Up

- The guest kernel must support `openat2` (Linux 5.6 or later) and must refuse
  raw block-device writes to the read-only reader volume; `TestLiveTranscriptReadExec`
  probes both on the reference runtime.
- `ReadLiveCodexReview` keeps its existing read in this unit; bringing the
  routed reviewer's live view under the same condition is tracked in #4434.

## Refute-First Findings

A fresh-context review tried to prove the change wrong.

- **Confirmed and fixed:** the mount immutability probe ran through
  `container exec`, which tests an exec'd process, not root descended from
  the writer's main process, where preparation runs. The probe now runs as
  a container's main command.
- **Confirmed and fixed:** this note overstated what `PR_SET_DUMPABLE`
  blocks; the residual above now states its limits.
- **Allowed:** the seeder's exit status is checked only on a runtime that
  starts containers attached. The production `CLIRuntime` does, and a
  failed seed leaves no reader, so the live read fails closed.
- **Allowed:** no per-run check confirms the runtime facts the read relies
  on (no `CAP_SYS_ADMIN`, a read-only attach, `openat2` allowed, the mount
  executable). The live test probes them on the reference runtime.
- **Disproved:** the stall test's raised sleep isn't a real-clock wait; it
  runs inside a `synctest` bubble.

Revisit when the runtime offers a host-side or out-of-container read of the
writer's transcript without execing inside the writer VM, or when #4434 shares
this reader across reviewer containers.
