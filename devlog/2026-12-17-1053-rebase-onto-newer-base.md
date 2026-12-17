# Rebase onto a Newer Target Commit

Issue #4807. A merge of an unchanged rebase onto a newer commit of the target
branch now completes its unit. This note builds on
`2026-10-21-2027-rebased-merge-completion.md`, which limited the proof to the
reviewed base. Its other decisions stand.

## What Changed

The old rule assumed a lander rebases onto the base the review used. It
doesn't when another pull request lands first (#4794). The target's own merge
then sits under the rebased commits, `range-diff` from the reviewed base lists
it as an extra commit, and the proof refuses a head nobody changed.

## Decisions

- **Take the landing base from the target branch, never from the head.** The
  daemon fetches the bound target branch itself and walks its first-parent
  line back to the reviewed base. The landing base is the first commit on the
  head's own first-parent line that is on that line. Rejected:
  - *The head's parent, or a count of commits back from it.* Anyone who can
    push chooses both, so an unreviewed commit could pass as base.
  - *`git merge-base` with today's target tip.* After the merge, the answer
    is the head itself, so a pull request's own commits would count as target
    progress.
  - *General reachability from the target tip.* The second parent of a target
    merge is reachable, yet the target branch never held it as its tip.
- **A head on the target's own first-parent line is compared on the reviewed
  base only.** The plan said to reject it. Rejecting would take away a proof
  that already holds today: a target fast-forwarded to a head rebased onto the
  reviewed base. No newer base can be told apart from the pull request's own
  commits there, so a fast-forward over a newer base is refused and reviewed.
- **The reviewed base must be on the target's first-parent line too.** The
  first version checked that only when it found a newer base. An independent
  review (GPT-6.3 Astra) built a target that took the reviewed base in
  through a merge's second parent, and an unchanged rebase onto that base was
  still proven. The check now runs first, so it also covers the proof on the
  reviewed base.
- **Check every commit's tree, not only the last.** Each rebased commit must
  equal a clean merge of its reviewed pair onto the landing base. `range-diff`
  shows a binary change only as "Binary files differ", and the per-path
  comparison skips a path whose starting contents differ, which a newer base
  makes ordinary. So an edit to such a file, undone by a later commit, passed
  every older check. The same hole existed on the reviewed base, so the check
  applies there too.
- **Compare message bytes and refuse a merge commit in the reviewed range.**
  `range-diff` normalizes messages and skips merges, so neither was compared
  one to one. Both rules also apply on the reviewed base. A reviewed range
  with a merge commit used to be provable; now it gets a review.
- **Compare mode changes, not modes.** The per-path check compared the mode a
  commit leaves. When the target alone had made a file executable, an
  unchanged rebase looked altered and was refused, as the second review round
  showed. Each pair must now make the same mode change from its own parent,
  and the tree checks still decide the mode that results.
- **Record the landing base and tree beside the reviewed pair.** The reviewed
  tree keeps its meaning, so verdicts stored before this change read as they
  did, and the new pair never stands in for the base the review covered.
- **The latest review must still be clean on read.** The read compared only
  the review's base and head. A later review of the same pair that raised
  findings would have left the proof standing.

## What the Refutation Pass Tried

Each of these is refused by a test that builds the history with real Git: a
base the target never held, a target merge's side parent, a target line that
doesn't reach the reviewed base, two merge bases, a conflict with the newer
base, a commit added after the target took the reviewed head itself, extra,
dropped, reordered, squashed, and reworded commits, and text, binary, and mode
edits that a later commit restores. The same review found the added commit: it
raised an error instead of a refusal, which would have stalled the cycle.
Without the fetched target ref there is no verdict. Removing any one of the
anchor, single-fork, merge, message, per-commit tree, or final tree checks
makes a test fail.

One limit remains, and it fails closed: two commits in one pull request whose
binary changes to the same path look alike to `range-diff` can be paired out of
order, and the head is then reviewed.

Revisit when a lander in use fast-forwards the target over a newer base, or
when a target branch's first-parent line stops being the line of its past
tips, as when it is merged into a topic branch and reset to it.
