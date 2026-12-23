# Prune the Retired Commands and the Rig Lease

#4630 removes the `freesided` commands, flags, and control routes that only
served the ward, project images, the slot executor, or the rig lease. It
follows `2026-12-11-0129-retire-ward-and-images.md` and
`2026-12-23-1330-run-daemon-without-ward.md`. Tier A by path.

## The Rig Lease Can Go Because the Writer Lock Already Covers It

Chose to delete `daemonlock/rig.go` over keeping a lease nobody takes. The
lease did two jobs. It kept two runs off one Apple container runtime, and no
daemon starts containers now. It also told `prod` that an attended run was
using its App authority, and the App authority writer lock says that better:

- **Every process that opens the authority takes the lock first.** That is an
  executing `prod`, the deputy, `onboard`, `setup`, and a `dev` or `ephemeral`
  daemon started with a driver on its own App directory.
- **The deputy takes it before it asks whether `prod` executes**, and `prod`
  takes it before it composes a driver. Whichever starts second sees the
  first.
- **The kernel drops it when its holder dies.** A stale lease needed `rig
  recover`; a stale lock can't exist.

A lease file an older build left is ignored. An open `rig_lease_present` card
closes at the next start, and closed ones keep their code, because the
availability report still classifies old records by it.

**One script relied on the lease alone.** `move-app-authority-to-prod.sh`
refused while a lease existed, and that was its only check on the source App
directory. The script now also takes the source's writer lock when that file
exists. Dropping the check with nothing in its place was rejected, because a
move could then copy an authority another daemon was changing. So was creating
a missing lock file, because the script changes nothing when it refuses. Only a
source last used by a build older than the lock lacks one.

## What the Refute Pass Found

- **Confirmed and fixed: two identities could share one token.** The default
  macOS filesystem ignores case, so two volume names that differ only in case
  are one host token entry. `auth adopt` now reads that store, so it compares
  names without case, as `auth add` already did, and so do the deputy settings.
- **Disproved: something relied on the lease to guard the authority.** Every
  process that opens it takes the writer lock. Two App state directories that
  share one credentials directory aren't covered, by the lock now or the lease
  before.
- **Disproved: a verification reservation could be left behind.** Only a start
  with no budget skips the release, and a daemon that runs a driver on real
  work always has one.

## What Replaces `preflight`

Chose no replacement for `preflight`, `prelaunch`, and `probe-lineup`. The
daemon's start, its readiness checks, and admission decide the same things
from the settings that run, while these commands predicted them from a second
configuration. Two things only `preflight` gave needed a new home:

- **The review configuration digest.** `check-database
  -require-review-approval` prints it when the approval is missing, with the
  `onboard` step that approves it. Printing it is safe: it is a content hash of
  the configuration, and approving still takes the owner's own command. It is
  printed only for a missing or different approval. A repository ID mismatch or
  a check that couldn't complete prints none, because approving a digest would
  fix neither.
- **The judgment configuration digest.** A start from flags now computes it, as
  a start from stored settings already did, so `-judgment-configuration-digest`
  is gone. The flag proved only that the configuration hadn't changed since
  `preflight`. The pin on the CLI's bytes is still checked.

**The shadow reviewer's digest has no new home.** Nothing runs a shadow
reviewer, so a daemon refused for an unapproved one should drop the flags.

## What Stays

- **`enroll-codex` and `renew-codex`** are the only way to create or renew the
  host Codex login the cordon uses. They no longer start a container to list
  models; the next start lists them.
- **`auth seed-exhausted` and `check-submission`** never used the ward.
- **`auth adopt`** reads a token's digest from the host token store. A token
  found only in a volume is refused with the `auth add` command that stores it,
  since the daemon can't launch on it either.
- **The memory budget flag** stays and is checked. A recorded budget is no
  longer read: no command can change it now, so letting it refuse a start would
  leave no way out. Its table goes in #4633.

A removed command is refused by name, before a flag is parsed or a file
opened. Without that, the word would fall through to the daemon's own flags.

## Accepted Until #4632

`exit-root.sh` and `prod-onboard.sh` call removed commands, and the
walkthrough and exit-run skills describe them. Exit runs were already paused,
and `prod-onboard.sh` couldn't finish since #4628. An installed `macverify`
executor needs the previous build's `macverify remove`; the README says so.

A task's own slot setting can't be cleared any more, so such a task's work is
submitted again as a new one. Keeping a command for it was rejected: the
setting only ever refuses the task's candidate, and #4633 drops it.
