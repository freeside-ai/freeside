# Prioritize Codex and Antigravity on Cordon

The owner chose parallel work on implementation and review for both
providers. Two Claude subscriptions cover separate quota windows but
share one provider's outages. Waiting for Phase 2 for Codex or finishing
all Antigravity work first would prolong that dependency. Each provider
must demonstrate both sides of cross-provider review on real tasks.

Revision 99 deferred Codex execution. Revision 163 prioritized Antigravity
review while retiring Ward. The [credential spike](../docs/spikes/cordoned-credentials.md)
and [native Antigravity port](2026-12-17-1045-antigravity-on-cordon.md)
give both efforts a starting point. The owner accepts a gap in Codex
review if it still needs Ward when Ward goes away. Keeping Ward alive
for continuity would spend effort on a runner neither provider will use.

The Antigravity review proof tests real sign-in and containment. Neither
the ACP relay nor the transcript format needs that sign-in to develop.
The owner moved the proof gate to live writer use and kept the separate
go decision. Priority grants no approval to sign in, spend a subscription,
send private content, or launch an unproved adapter.
