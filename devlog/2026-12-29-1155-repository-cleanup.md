# Clean Up the Repository After Any Verified Merge

For #5088, the owner decided on 2026-12-29 that the new `retarget_pr`
action and its first use ship in one PR. A contract with no consumer would
have added a write permission that nothing exercised.

Repository cleanup starts from a verified merge, not from a landing. Any
merge into the project's base branch counts, by hand or by a lander, so
cleanup works while the owner still merges.

- **Policy.** Chose an operator file read by the digest that the consent and
  every grant already carry, over a stored table or a file in the
  repository. The digest binds it without a migration, and text that a PR
  can change must not decide which branches or issues the daemon writes.
- **Records.** Chose files under `automation/cleanup/` as a cache over a new
  table. Effects and receipts already prove what was sent. Losing a record
  causes a fresh evaluation, never a second write.
- **Branch removal.** Chose the existing delete that is conditional on the
  merged head over GitHub's plain ref delete, which would remove a branch
  that moved after the last read.
- **Tracker text.** The pinned projection from #5080 writes it. The daemon
  proves merges, closures, and stacks itself, because the projection trusts
  the facts it receives.
- **Closing evidence.** A closing issue counts when a merged PR in its
  repository or a person with write access completed it. For other
  completions an advisor can only skip or hold, so its answer never causes
  a write.

Four races remain. GitHub has no conditional update for an issue body or a
PR's base, so an edit between the last read and the write can be lost. A PR
opened on the merged branch in that same gap isn't seen before the removal.
A stack whose parent merges during a pass, and whose PR never mentions its
unit, can show as startable until the next pass retargets that PR.
Revisit when GitHub offers a conditional update for either.

## Refutation

- **Confirmed.** The write path read the store inside the dispatch fence,
  which already holds the store's lock, so the first real write never
  finished. The writer now carries everything it needs and reads no store
  until its request is underway.
- **Confirmed.** GitHub links a closing PR only when it targets the default
  branch. A child on any other branch therefore looked like a unit with no
  PR, and the tracker could show it as startable. When GitHub links no PR,
  the daemon now reads the open PRs that mention the unit, and it holds the
  tracker until they and any pending retarget are settled on the base. The
  test fixture had linked the child either way and hid the defect.
- **Confirmed.** Two earlier versions of that check were wrong. Holding for
  every PR on the merged branch never ended when the branch stays, as
  `release/1` does. Counting mentions beside a linked PR left the unit out
  of the text and still finished the tracker. A linked PR now settles the
  question, and any doubt after the parent merged holds the whole tracker.
- **Confirmed.** A parent that merged into another branch counted as merged
  into the base. Its merge commit must now be on the base branch.
- **Confirmed.** When two merges arrived in one pass, the first one's tracker
  edit could go out before the second one's retarget. Every merge now
  finishes its children and branch before any tracker is edited.
- **Confirmed.** GitHub answers 301 for a renamed branch, which failed every
  pass. The old name now counts as absent.
- **Confirmed.** Merging a long-lived branch, such as `release/1`, moved
  every open PR based on it to `main`, although the branch stays. Children
  now move only when the merged branch is free to go.
- **Confirmed.** The tracker scan required numbers to rise with creation
  time. A transferred issue keeps its old date and gets a new number, so one
  such tracker stopped every refresh. The scan now refuses only repeats.
- **Confirmed.** A child branch that already has another open PR to the same
  base can't be retargeted, and the refused write would have stayed
  uncertain. The daemon leaves that child alone and says why.
- **Confirmed.** A tracker closed during a scan of more than 100 moves later
  trackers up a page, and one could be missed. A scan with several pages
  now runs twice and must match.
- **Disproved.** A check that fails just before a write could spend the
  retry budget on nothing. It does count as an attempt, as for every other
  effect. The same facts were read moments earlier, so this needs a
  repeated failure in that gap, and it stops visibly. #5119 covers
  work left behind.
- **Disproved.** A PR on the default branch that only mentions a unit could
  be its child. GitHub links a PR there when it would close the unit, so a
  bare mention is a reference, and counting it would hide startable work.
- **Accepted.** When a merge closes several issues, skipping one skips each
  tracker that lists it, along with that tracker's lines for the others.
  One tracker gets one edit from one set of facts. The question put to the
  advisor now says so.
- **Accepted.** A write that GitHub refuses stays uncertain and uses one of
  its grant's concurrent slots until it is settled. The contract asks for an
  observed result or signed evidence, and an error reply is neither.
- **Accepted.** A merge whose fork was deleted can't be verified, so its
  cleanup waits visibly.
- **Unconfirmed.** What GitHub returns for a closing issue in a repository
  the App can't read. An unreadable reference stops that merge's evidence
  with a notice and causes no write.
