# Adopt the Agent-Setup Work Claim

## Bottom Line

The owner decided on 2026-12-04 that Freeside claims a unit with the
agent-setup `work-claim:v1` comment instead of its own
`freeside-work-claim:v1` comment (#4041), so one claim format serves Freeside
and every other project set up with that skill. The claim now carries a
written UTC expiry, the claimant deletes it on release and when its PR opens,
and the daemon's claim says `**Expires:** none`. Freeside keeps its 48-hour
length, its tie-break, its marker author rule, and its daemon claim's
standing and release. The target is the template in free-skills
`skills/agent-setup/references/project-sections.md` at `99d2662`.

## Decisions

1. **Release and PR handoff follow agent-setup.** Chose deleting the claim
   comment on release, on losing arbitration, and when the PR opens, over
   keeping Freeside's `freeside-work-release:v1` comment and a PR handoff
   that left the claim comment in place. The open PR that closes the issue
   is then the claim. The handoff that kept the comment existed to keep its
   `created_at` and ID as the unit's ordering key. Planning found that only
   `trackercollect`'s `contracts` and `unit` reports print that key, and
   nothing gates on it, since the contract cap gates nothing (#2357). An
   open PR without a claim comment is already ordered by its own
   `created_at` and number, so nothing is lost. The cost is the audit trail:
   a deleted comment leaves no release record on the issue, where the
   release comment did. Adopting the template accepts that.
2. **The daemon claim writes `**Expires:** none`.** Chose stating no expiry
   in the line the shape requires over omitting the line. `none` is valid
   only on a daemon claim, the Freeside App's comment whose `**Claim:**`
   line names a `freeside-task-` task with no branch; on any other claim it
   is a malformed expiry, and a daemon claim with a date is malformed too.
   `trackercollect` reports both and counts neither. The daemon still
   releases by editing the marker out, because the comment also carries the
   specification's rendering and the daemon never deletes a comment it
   posted (`docs/plan.md` §5.11).
3. **The `in-progress` label is not adopted.** Chose an unexpired claim
   comment alone as the occupancy mark over the template's label.
   `devlog/2026-07-14-1619-comment-claim-lease.md` recorded a label state
   machine as an owner non-goal, and nothing here changes that reason.
4. **Old claims keep counting until they lapse.** Chose reading
   `freeside-work-claim:v1` claims, and the release comments that name them,
   beside the new comment until no such claim is live, over a cutover that
   would make a unit claimed before the switch look free. Both formats are
   ordered together by `created_at`, then comment ID. The legacy reader goes
   once 48 hours have passed since this unit merged and a
   `trackercollect contracts` run counts no legacy claim as live; a legacy
   claim that handed off to a PR then reads `active-pr-legacy`, losing only
   its ordering key.

## What This Supersedes

In `devlog/2026-07-14-1619-comment-claim-lease.md`: the visible `Claim:`
line, the lease counted 48 hours from `created_at`, the
`freeside-work-release:v1` release comment, and the PR handoff that kept the
claim comment and its ordering key. That note's choice of an issue comment
over a claim commit or draft PR, its tie-break, and its rejection of a label
state machine stand.

## Rejected Options

- **Keep Freeside's format and let agents read both.** An agent or tool
  that works in Freeside and in other agent-setup projects would keep
  parsing two shapes, which is the cost the owner's decision removes.
- **Omit the expiry line on the daemon claim.** The shape would then have
  an optional line, and a branch claim missing its expiry would look like a
  daemon claim to a reader that keys on the line.
- **Count `none` from any counted author.** A member could then post a
  claim that never expires, which the daemon claim's standing exists only
  for the App.

## Revisit When

The agent-setup template changes its marker version, its `**Claim:**` line,
or its `**Expires:**` format, or makes the claim comment a parser contract
with a shape that differs from this one.
