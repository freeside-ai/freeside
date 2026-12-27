# Plan Landing and Cleanup as Separate Automations

[Revision 182](../docs/plan.md#520-automations) adopts
[ADR 0005](../docs/decisions/0005-repository-landing-and-cleanup.md)
for [#5076](https://github.com/freeside-ai/freeside/issues/5076).
The [withdrawal](2026-12-10-1030-withdraw-landing-queue.md) assumed the
standalone lander cost little enough attention to keep outside Freeside.
[Repeated batch starts](https://github.com/freeside-ai/freeside/issues/5099)
changed that premise. Approval-to-merge time measures delay. It cannot tell
us how often the operator had to intervene or whether delegation will help.

A personal daemon still has no inherent authority over other publishers.
A lock between queues can serialize merges while letting the later approval
go first. One repository designation and matching operator consent give a
single installation the whole ordering decision. Separating cleanup lets
a project retain manual merges and still maintain shared trackers. A local
projection alone leaves other operators reading stale trackers.

Keep the human decision tied to the exact change and its bounded integration.
Keep release admission separate so a writer cannot activate its replacement.
The plan changes neither the live duties nor their holders.

Revisit if comparable windows fail to show fewer interventions per presented
PR safely, if approval or machine identity cannot be established reliably,
or if a project needs shared operator authority. The
[baseline](https://github.com/freeside-ai/freeside/issues/5075) is separate.
