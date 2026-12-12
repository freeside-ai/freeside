# Local Git Mirror for Task Checkouts

Issue #4573, Tier A: it changes the publish transport and deletes directories.
The issue and its plan set the shape; the decisions marked "agent" were made
while implementing it.

## Decision

`Transport` keeps one bare mirror per repository in the state directory,
downloads only new commits into it, and copies each checkout out of it.

- **Chose a tip query on every checkout over trusting the mirror when it holds
  `BaseSHA`.** The handoff check merges onto the branch's current tip from the
  checkout's own copy of the branch, so a checkout from an old mirror would
  block the task as "base advanced". A mirror that isn't compared with GitHub
  would also keep accepting a commit that a rewrite dropped. The query
  downloads no objects.
- **Chose a verified `file://` fetch over hardlinks, alternates, or copied
  packs.** A cordoned writer can run as the daemon's account, so a shared file
  would let it change the mirror and every later checkout. Copied packs would
  hand a checkout objects from other branches and rewritten history. The cost
  is a full local copy for each checkout.
- **Chose replacement over repair.** Any failure to open, update, or copy from
  a mirror leads to one fresh download beside it and a swap. It is the same
  download every checkout made before, so it needs no diagnosis and no list
  of repairable states. The old mirror stays until the new one is complete.

## Agent Decisions

- **Neither fetch writes `FETCH_HEAD`.** Git records the source URL there, so
  the copy would have put the mirror's path inside every checkout, including
  the ones a container or cordoned run gets. Nothing reads that file in a
  checkout.
- **A local mirror failure is always retryable.** The transport reads
  "Permission denied" in git's output as a refused credential, which stops a
  task for good. An unreadable mirror isn't one, so `mirrorFailure` reports an
  unknown refusal. The GitHub fetch keeps its own classification.
- **Each download takes its own token.** A checkout can wait behind another
  download, or rebuild after a failed one, and outlive the two minutes a
  cached token is sure to have left. An expired token reads as a refused
  credential and would stop the task for good.
- **A download that receives nothing for two minutes is dropped.** Downloads
  of one repository now wait for each other, so a hung connection would hold
  up every task that needs new commits, not one. Git's slow-transfer limit is
  set to 1 byte per second, so a slow link still finishes.
- **`git prune` runs before each incremental download.** A canceled fetch is
  killed and leaves its partial pack, and `repack` keeps it, so a slow link
  with a deadline would add one on each retry. Git picks what to delete.

## Accepted Risks

- **A poisoned mirror reaches every later checkout of its repository.** A bad
  download used to spoil one. Git's object checks run on the download and on
  the copy, the stamped repository ID guards against mixing repositories, and
  a cordon denies the state directory.
- **A checkout that can't be written downloads the branch again on each
  attempt.** A failed copy doesn't say which side failed, so a full checkout
  volume also replaces the mirror. That costs what every attempt cost before.

## Review Findings

The refute-first pass mutated guards in `mirror.go`, and two fresh-context
reviewers tried to refute the diff, the second after the first one's fixes.

- **Confirmed and fixed:** the token reused across waits, partial packs piling
  up, and a hung download holding up the repository (see Agent Decisions). The
  mutations showed that nothing tested the stamp check or the second look
  under the download lock, and the second reviewer found the same for the
  copy step's failure class. All three now fail a test when removed.
- **Left untested:** the read and write locks around a swap or repack, the
  mirror's config check, stopping when the checkout is canceled, and
  restoring the old mirror when the second rename fails. The second reviewer
  removed each and the tests still passed.
- **Declined:** a branch deleted between the tip query and the download
  reports a transport failure, not `ErrRemoteMissingBase`. The failure is
  retryable and the next attempt's tip query reports the missing branch.
- **Declined:** a checkout can wait for a repack, or a swap for the copies
  under way, without watching its context. Both waits last as long as local
  git work on one repository.
- **Declined:** a retired mirror that can't be deleted blocks later rebuilds.
  That takes someone changing permissions inside the mirror, and the manual
  reset in `daemon/README.md` covers it.
- **Disproved:** an unsafe deletion path, a deadlock, a stale mirror passing
  the ancestry check, and a way for a run to reach the mirror.

Revisit when two daemons may share a state directory, because the locks work
within one process, or when the local copy's cost shows up in task timings.
