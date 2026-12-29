# Land Verified Heads From a Separate Read

For #5094, the daemon merges the head it verified and learns the result only
by reading GitHub again. The landing role stays off by default.

- **Chose a separate read over GitHub's reply** as the only proof of a merge.
  A reply can be lost, and a success reply doesn't say which parents or tree
  GitHub used, or who else merged first. The read must match the holder's bot,
  head, base, ordered parents, and tree, so a lost reply and a normal one take
  the same path.
- **Chose to hold an unknown outcome over retrying it.** A second request
  could merge a head that changed state in between. A request counts as not
  merged only when nothing was sent, GitHub refused it and a fresh read
  agrees, or someone else merged. Anything else waits for signed evidence.
- **Chose to keep confirming while paused or revoked.** Stopping the reads
  would leave `drain` stuck on a merge that already happened, and the owner
  couldn't transfer the role. With a merge pending, a paused scan still
  reads the repository and records what it saw, because the proof needs that
  coverage. It selects, pushes, and sends nothing.
- **Chose to send the title explicitly** and also require the `PR_TITLE` and
  `BLANK` defaults. GitHub doesn't say whether an empty message is honored
  under another default, so the settings guarantee the body and the request
  pins the title that was checked.
- **Chose a hold over a hand-back for a missing guarantee.** A loose rule or
  setting is the owner's to fix and says nothing about the PR. A hand-back
  would consume a valid approval and change labels.
- **Chose to retire a closed PR's unsent work.** An attempt known not to have
  landed on a PR that then closed kept every later selection out. A
  conclusion record tied to the occurrence frees the slot. This also covers
  an unsent branch update, which had the same defect before this change.
- **Kept the existing credit rules** for heads the daemon updated. A
  person's merge after the daemon recorded a merge attempt earns no work-unit
  credit, even if that attempt was never sent. A squash or rebase earns none
  either. Loosening those checks would let an unproven merge complete a unit.

The race between the last read and GitHub's write remains. The expected head
SHA closes only the head. The signed target restriction, strict rules without
bypass, and accepted race cover the rest, so the merge holds without them.

## Refutation

- **Confirmed.** Only a denial released a closed PR whose credit failed. A
  later build with new verification requirements, or a deleted labeler
  account, failed differently and kept the slot forever with nothing to sign.
  Share the completion reader's list of refusals and release on each.
- **Confirmed.** A restarted controller's refusal first came from its test
  fixture, not from the unknown outcome. The tests now require that reason.
- **Confirmed.** A project pass that saw a person's merge before the landing
  scan recorded it cancelled a task whose merge then earned credit. Teardown
  now waits while the selected approval's updated head is merged, the role is
  running, and the scan hasn't concluded. A pause, revocation, scan gap, or
  update with an unknown outcome ends the wait without credit, because the
  scan can't grant credit then either.
- **Allowed.** Two edges of that wait remain. A person who merges a pushed
  head before any scan confirms the push gets no wait, as before. A disabled
  project with a running role waits until the role is paused or revoked.
- **Allowed.** A gap elsewhere in the repository delays confirming a merge.
  It fails safe, and signed evidence through `drain` settles the attempt.
- **Disproved.** A redirect, transport retry, second controller, restart, or
  generic dispatch could send twice. The request can't be replayed, and the
  saved attempt refuses another until a receipt exists.
- **Disproved.** A success reply or another actor's merge could be claimed.
  Only the matching read produces a landing receipt.

Revisit when GitHub offers a merge call that also pins the base ref, or when
a repository needs a merge queue.
