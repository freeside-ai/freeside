# Withdraw the Freeside Landing Queue

The owner decided on 2026-12-10 that `freesided` builds no lander, and that
the `land-approved-prs` skill stays this repository's only lander. That
replaces the alternative, filing a Landing Queue v1 tracker. Plan revision 153
withdraws §5.19's deferred Landing Queue design rather than leaving it in
place. Its four open points read as work waiting for a scheduling revision,
and its premise, a sole lander per repository inside one operator's daemon,
is the part that failed.

## Why

- **#3132 doesn't need it.** That tracker's landing gate is "a lander
  hand-back comment starts a cycle". The skill together with #3160 already
  meets it.
- **A second lander beside the skill has no single approval order.**
  - Each lander orders only its own approvals, and whichever one reaches
    `main` first wins.
  - Every fix we drafted patched that split without removing it: dividing
    PRs by who owns them, a filter in the skill, or a lock shared by both
    landers.
- **One lander per repository inside Freeside needs authority across
  operators.** Someone has to decide:
  - whose approvals count;
  - which hand-backs the other operators' daemons trust;
  - whose App merges everyone's PRs.

  Freeside is a personal-leverage tool with one App per operator (plan §1,
  and its GitHub App Agent Identity section), so any such design invents a
  trust model the plan doesn't have.

## Rejected Options

- **A v1 queue for Freeside-published PRs only, alongside the skill.** Two
  council rounds made it safe, but the split approval order remained.
- **The skill skips PRs the queue owns, or both landers share
  `refs/land/lock`.** Each one patches the split rather than removing it.
- **The lander as a repository role, named by the Landing Record.** Trusting
  a lander across operators *is* the multi-user decision, and landing
  shouldn't be how that decision gets made.
- **A separate lander project.** It faces the same authority question, and
  the cost is unjustified while one owner starts the batches.

## Findings for a Later Design

These were verified at `91128574c` during planning.

- **A landing proof must not rewrite a binding's head.**
  `effectiveWorkUnitPRBinding` replaces the head with any accepted proof
  (`daemon/internal/store/publication_successor.go:819-826`). A merged head
  that differs from it then forecloses the unit
  (`daemon/internal/daemoncompose/active_resource.go:218-231`).
- **`PublishBlockingPatterns` depends on the trust stance.** Under the
  advisory stance, workflow paths drop out of it
  (`daemon/internal/importer/policy.go:103-115`). A control-plane exclusion
  therefore needs a list that doesn't depend on the stance.
- **#3160 rework fixes only two cases at the tip:** a merge conflict or a
  failed local verification
  (`daemon/internal/engine/production_handoff.go:89-178`). A PR handed back
  for any other reason comes back ready but unchanged.
- **A bot comment can't start a #3160 hand-back.**
  `daemon/internal/daemoncompose/external_review.go:112` skips the bot's
  comments, so a Freeside-run lander needs a durable trigger of its own.
- **GitHub timelines can't order a push against an approval.** A `committed`
  event carries no push time.
- **`ProveRebase` works against any base.** It refuses a rebase that follows
  an upstream rename
  (`daemon/internal/publish/transport_head.go:229-389`).

## Revisit When

- **Multiple operators:** the owner decides Freeside should serve several
  operators on one repository.
- **Batch bottleneck:** starting landing batches by hand becomes a measured
  bottleneck.
