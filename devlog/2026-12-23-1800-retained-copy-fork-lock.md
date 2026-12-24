# Block Forks While Copying a Retained CLI, on Linux Only

Work unit: #4955. Mandatory note: `daemon/internal/cordon/` is Tier A.

`retain` copies a vendor's CLI through a write descriptor. A process forked
during the copy inherits that descriptor until it execs, and Linux refuses to
start the copy until then with "text file busy". `retain` now holds
`syscall.ForkLock` for reading from before it creates the file until after it
closes it, but only on Linux.

## Decision: Linux Only

Chose a Linux-only lock over locking on every platform, which
`writePrivateBinary` in `daemon/internal/claudeinference/driver.go` does
(`2026-10-20-1025-claude-copy-fork-guard.md`).

- **macOS doesn't have the failure.** During planning, macOS 27.2.1 on arm64
  started both a script and a Go binary while a write descriptor was open.
  This is one measurement, not documented behavior.
- **On macOS the lock would cost the daemon.** It would stop every process
  start for the whole copy, and a waiting fork also blocks new pipes and
  sockets there. Planning measured 15 to 35 seconds to copy and hash a 340 MB
  CLI on a 12-core Mac at a load average near 58.
- **Linux runs `retain` only in tests today.** The daemon starts retained
  copies through `sandbox-exec`, which only macOS has.

## Rejected: Lock Briefly After Closing the File

Taking and releasing the lock once after the close would wait out any fork in
progress without blocking forks during the copy. It leaves a small gap on
Linux. Go starts children with `CLONE_VFORK`, so the parent resumes and
releases the lock when the child gives up the shared memory during exec. The
kernel closes the child's close-on-exec descriptors after that point.

## Evidence

On Linux amd64 with Go 1.27.5, before the fix, the regression test failed with
"text file busy" on its ninth copy. A temporary probe of 20 rounds of 100
copies beside 16 forking goroutines failed in every round: 134 of the 2,000
copies didn't start. This proves the race in `retain`. The CI failure that
prompted #4955 logged only exit status 126, so its cause is still inferred.

With the fix, a temporary probe ran the regression test and
`TestRetainedBuildReportsItsVersionFromTheKeptCopy` 20 times each beside 16
forking goroutines on the same kind of machine, and every run passed.

## Refute-First Findings

- **Disproved, a path unlocks before the file closes:** the unlock is deferred
  before `out.Abort()`, so it runs after it. `Commit` closes the file before it
  returns, and `Abort` closes it on every other path, including a failed copy,
  digest check, or chmod.
- **Disproved, something under the lock takes it again:** a second read lock
  would hang once a fork was waiting. In Go 1.27.5's Unix sources only forks,
  pipes, sockets, and descriptor duplication take the lock. The locked region
  creates, writes, syncs, renames, and removes files and does none of those.
- **Disproved, a caller already holds the lock:** `writePrivateBinary` calls
  nothing in the cordon while it holds it, and `writeCommitPlanShim` only
  writes its own file.
- **Disproved, a copy starts under the lock:** `retain` starts no process, and
  its callers run the signature check and `Version` after it returns.
- **Allowed, a fork that doesn't take the lock isn't covered:** that means a
  fork from cgo or another non-Go thread.

Revisit when the cordon runs CLIs on Linux, a macOS version refuses to start a
file that is open for writing, or a Go upgrade changes which calls take the
fork lock.
