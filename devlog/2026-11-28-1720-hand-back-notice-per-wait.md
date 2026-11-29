# Raise a Hand-Back Notice per Wait and on Relabeled Adopted Heads

Issue #3387. Tier B: the notice is advisory, displays untrusted commenter
logins only, and grants nothing. Revises two decisions recorded in
`2026-11-18-1147-hand-back-comment-item.md` (#3192).

Under #3192, two hand-back waits stayed silent even though the pull request
carried the hand-back label and no cycle could start until an admitted
account commented: putting the label back on a head an earlier hand-back
cycle adopted without pushing, and taking the label off and putting it back
on the same head after the daemon resolved the first notice. Planning
decided both waits raise `hand_back_comment_missing`, since each stalls a
pull request until a person looks and the lander normally comments when it
labels.

## Decision

- **One open notice per wait, not one per ready item and head in any
  status.** Chose one open notice per wait (raising a repeat notice under
  `<base>-N`, starting at `-2`, after the daemon resolves the earlier one)
  over #3192's one notice per ready item and head in any status because a
  second hand-back of the same head without a new comment otherwise stalled
  silently once the first notice resolved. Keeping the base ID for the first
  notice preserves existing notice IDs, and matching both the base ID and
  its `-N` repeats keeps an open repeat notice from being resolved and
  re-raised on later passes.
- **Read acknowledgement from stored commands, not item status.** Chose
  checking `ListCommandsForItem` for `ActionAcknowledge` over #3192's
  any-status existence check because #3192's stated reason for checking
  every status (keeping an acknowledged notice from coming back) did not
  hold as written: acknowledging a `system_health` item records a command
  and leaves the item open (`docs/plan.md` §4: "Acknowledge means seen,
  never resolved"), and the daemon later resolves an acknowledged notice
  just like an unacknowledged one. Status cannot distinguish them; the
  stored commands on prior notices for that ready item and head can.
- **A hand-back cycle on a head suppresses the notice only until the run is
  ready again.** Chose suppressing on an adopted head only while the run's
  current cycle is still running or no ready item exists from the last
  hand-back cycle on that head or a later one, and counting only unanswered
  admitted comments, over #3192's permanent suppression on any sealed
  hand-back authority or any admitted comment on that head because a no-push
  cycle can make the run ready again on the head it adopted. Once Freeside
  records removing its own label (`store.HandBackReadyBinding` and
  `publish.HandBackLabelRemovalKey`), a later label on that head with only
  already-answered comments is a new wait that needs a new comment from an
  admitted account. While the cycle still runs or ends on a person's item
  such as a failed verification's `publish_blocked` item, the run is not
  ready again and the classifier stays quiet. Chose checking that a ready
  item exists from that cycle or a later one over requiring the chain's last
  ready item to exist or stay open because a person can dismiss the card or
  a later cycle can supersede it and end on a person's item while the pull
  request stays open, and the lander can still hand it back. Accepted
  consequence: any way the card concludes before the remover records taking
  the label off (dismiss, stop, the pull request closed and reopened, or
  retargeted and back) raises the notice, because `store.HandBackReadyBinding`
  and the remover work only on an open ready item and that label stays on
  until a person acts (same as a pushed head under #3192).

Revisit when repeat hand-backs on a single head without comments become
common enough that operators need a per-head mute separate from
acknowledging an open notice.
