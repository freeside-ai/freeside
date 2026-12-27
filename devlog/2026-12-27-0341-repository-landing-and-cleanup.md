# One Repository Writer for Each Delegated Role

[Revision 153](../docs/history/decisions.md#revision-153-freeside-builds-no-lander)
withdrew the [original queue](2026-11-28-2155-landing-queue.md) because
one operator's daemon had no authority over everyone's PRs. The
[withdrawal](2026-12-10-1030-withdraw-landing-queue.md) left manual batch
starts as a reason to reconsider. [#5099](https://github.com/freeside-ai/freeside/issues/5099)
reports that repeated starts now cost the operator attention. The old
approval-to-merge times cannot measure that cost.

[ADR 0005](../docs/decisions/0005-repository-landing-and-cleanup.md) proposes
one designated installation per duty. A lock can serialize two queues
while still letting the later approval land first. Giving every installation
the role would also let a restored copy act on stale consent. Require the
repository and operator to agree on a single live holder and retire its
authority before transferring the role.

Separate cleanup because a project that merges by hand still needs shared
tracker updates. A local recomputation leaves those trackers stale. Keep
approval and release independent because a writer that could approve a
repair or activate its own replacement could remove its own limits.
The current skill remains sole lander pending a plan revision and handover.

Revisit if the trial cannot safely reduce manual interventions per presented
PR, including exceptions, or if a project needs shared operator authority
or cannot reliably distinguish the current writer from a former one.
