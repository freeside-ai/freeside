# The Cordon Recovers Its Approved Codex Build From Homebrew's Download Cache

Work unit: #4831. Tier A: the change decides which bytes may become the
retained Codex executable that cordoned Codex reviews and the usage
reader start, and it reads files a cordoned run can write.

## Decision

When the daemon host's cordon has no retained copy of its approved Codex
build, the configured path is gone, and `PATH` finds another version,
the cordon's full conformance pass looks in the run account's default
Homebrew download cache (`~/Library/Caches/Homebrew/downloads`) for a
`*--codex-package-*.tar.gz` file. It reads each candidate archive whole,
stages only `bin/codex`, and commits it to the retained path
`state/cordon-tools/<digest>/codex` with mode 0500 only when its SHA-256
equals the pinned digest. The pin, the configured path, and the saved
settings stay as they were. Nothing from the archive runs, and no
installer runs.

The approved digest is the only authority. The cache is a place to look,
not a source of trust: a cordoned run uses the daemon's account and can
write that directory, so every byte read there is untrusted until the
digest matches. A wrong build, a forged archive, or a planted link can
only make recovery fail, which leaves the cordon unproved as before.

Chose the download cache because it is where the approved bytes really
were on the host that hit this (Mance, 2026-12-16): `brew upgrade` had
replaced the Caskroom install and the `PATH` binary with 0.178.0, and
the 0.177.4 package was still in the cache. Rejected options:

- **Fetching the package again from GitHub releases or Homebrew.** It
  needs network egress from the daemon's trusted side and a source
  allowlist; the issue rules network and peer retrieval out.
- **Asking Homebrew (`brew fetch`, `brew --cache`).** It runs Homebrew's
  Ruby and whatever taps and environment the run account has; the issue
  forbids running installers, and a cordoned run can change that
  environment.
- **Accepting the new version.** That is a pin change, which only the
  owner's `refresh-cordon` makes (#4731), and standing upgrade approval
  is #4833.
- **Honoring `HOMEBREW_CACHE` or other cache settings.** The issue makes
  a custom cache configuration a non-goal, and following it would let
  the run account's environment pick the directory the daemon reads.

## What The Archive Must Pass

Recovery opens the home, `Library`, `Caches`, `Homebrew`, and
`downloads` each with `O_NOFOLLOW`, so a planted link at any level
fails. It lists at most 10,000 entries and tries the 8 newest names that
carry the package marker and suffix, skipping `.incomplete` downloads;
when it fails, the error says how many older packages went untried.
The names are never trusted for a version: only the digest decides.
Each archive is opened with `O_NOFOLLOW|O_NONBLOCK`, must be a regular
file no larger than 1 GiB, and must read back exactly its size.

The whole archive is checked before anything is committed: at most 4,096
entries and 4 GiB expanded; each name clean and relative, with no `..`,
backslash, or NUL; no duplicates; only directories and regular files (a
link, hard link, or device fails the archive even when it isn't
`bin/codex`); at least the two zero blocks of the end-of-archive marker
after the last entry's data; and nothing but zero padding from there
through the gzip trailer, whose checksum the reader verifies. A
recovery pass gives up after five minutes. The real 0.177.4 package has
50 entries and expands to 440 MB.

The executable is written through the same atomic staging file the
`PATH` recovery uses, in the protected state directory, and committed
by rename. A refused archive leaves no file and never replaces an
already retained build.

## Only The Full Pass Recovers

The pin check before each launch and the probe before a job still
refuse without touching the cache. Decompressing a 440 MB archive on
the launch path would delay every start behind a failed pin, and a
launch has nothing to gain from it: the cordon is already unproved and
holds that work until a pass succeeds. Only `Full` passes
`recoverCodex` through `preconditions` and `pinRefusal`.

Every full pass may recover, including the daemon's startup pass and
the repair pass `PreJob` runs when the last local pass never finished
(a desktop withheld, a record failure, a cancel). Both are the full
pass the plan names, not a launch check or a pre-job probe, and in both
the alternative to recovering is a failed pass that refuses the work
anyway. The cost is bounded by the five-minute limit; one real package
took 2.4 s.

## Retrying And Resuming

A pass that fails on the Codex pin schedules another full pass of the
daemon host's cordon, backing off from 5 minutes and doubling to a
1-hour cap with the follower's existing `followerBackoff`, counted over
consecutive Codex pin failures. At most one retry is pending, a retry
whose pass is skipped re-arms at the same interval, any other outcome
of a pass resets the count, and a
failure on a different check schedules nothing. Other hosts' proofs are
untouched. The retries start with the driver's lifetime and stop when
the driver closes, so they never outlive the session or run after a
shutdown.

When a pass succeeds after a pin failure, the daemon logs the recovery
and calls the conformance follower, which re-proves held cordoned
adapter proofs and retries an adapter or image proof whose retries had
run out. Admission already re-checks the adapter proof on each pass
(`TestCordonedWriterAdmissionReChecksTheAdapterProofUntilItPasses`), so
queued work resumes from the cleared condition without a settings edit
or a restart. Pauses, stops, and drains are untouched: the retry only
reruns a proof, and admission still honors them.

While no source works, the host keeps its one `proof_not_current`
notice, whose local text now names the configured path, `PATH`, and the
cache package as ways to restore the approved build, alongside
`refresh-cordon` for accepting a new one.

## Evidence

On a copy of Mance's state (2026-12-16), with the real archives:

- Cached package
  `codex-package-aarch64-apple-darwin.tar.gz`, SHA-256
  `3bde8796924a26ba7a424aca76c739634bad495517d605b712dbf0a1c565c32c`,
  matching the 0.177.4 cask.
- `PATH` binary: the real 0.178.0, SHA-256
  `0c74a23811249746933bfb63fa345d14486cd88f199701b600ea503466e27532`
  (its package
  `a039520624ee9051173c11d88c46a3623d8820e17315176586573b2d3b651f8a`).
- The launch pin check refused without reading the cache (331 ms).
- The full pass restored
  `6d04966587a2a8e4673cb93d1e2ea42c750b272b30abfa03c69e70a32012dd53`,
  the digest recorded in `devlog/2026-12-16-0930-codex-usage-reader.md`,
  as the only entry in its directory with mode 0500, in 2.4 s. `Pins()`
  still reported the configured source.

## Refute-First Findings

A fresh-context refute pass found no way past the archive gate or the
digest, and no lock-order cycle between the host pass lock, the retry
lock, and the follower's pass lock. Its non-blocking findings, all
confirmed in the code:

- **A stale retry cleared the pending flag.** A retry woken after a
  newer epoch still cleared it, so a later failure could start a second
  retry chain and double the full passes. A stale retry now leaves the
  flag alone.
- **A skipped pass ended the retries.** When a desktop-control run held
  the desktop, or the pass failed to record, the retry recorded no
  outcome and nothing re-armed it while the pin stayed missing. A retry
  that leaves the pin failed in the same epoch now schedules the next
  one; the retry test covers a skipped pass.
- **Shutdown could outlast its deadline.** The proofs closed before the
  follower and waited without a deadline on a recovery hook queued
  behind the follower's pass. The follower now closes first, and the
  proofs' close honors its context.
- **The end-marker check counted the last entry's zero data.** Go's tar
  reader stops at one zero block, and the count included a trailing
  run of zero file bytes, so a package with one end block passed. The
  check now measures from the end of the last entry's data; a test
  covers that package, and the real 0.177.4 package still validates.

The pre-push fresh-context review found no blocker. Its non-blocking
findings: the `PreJob` repair pass and the startup pass can read the
cache (kept, as above); only the 8 newest packages are tried, so a pin
older than eight cached releases is never found (the error now counts
the untried packages, and the names stay untrusted rather than parsed
for a version); and a pin failure found at launch or by the pre-job
probe starts no retry. That last one needs the retained copy in the
protected state directory to change, which a cordoned run can't do;
the scheduled doctor pass still covers it.

Declined: the backoff also counts Codex failures from scheduled passes,
which only reaches the one-hour cap sooner. The reviewer could not
check the real package's layout; the Mance replay above did (50
entries, no links, no global header problem).

Revisit when Homebrew changes its download cache layout or the Codex
cask changes its package name or executable path, or when #4833 adds a
standing upgrade approval.
