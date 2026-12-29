# 0005: Delegate Repository Landing and Cleanup Separately

- Status: Proposed for [#5076](https://github.com/freeside-ai/freeside/issues/5076)
- Date: 2026-12-27
- History: [revision 142](../history/decisions.md#revision-142-landing-queue)
  and [revision 153](../history/decisions.md#revision-153-freeside-builds-no-lander)
- Source notes: [original queue](../../devlog/2026-11-28-2155-landing-queue.md),
  [withdrawal](../../devlog/2026-12-10-1030-withdraw-landing-queue.md),
  and [reconsideration](../../devlog/2026-12-27-0341-repository-landing-and-cleanup.md)

**One installation may land for the whole repository. A separate grant
allows one installation to clean up verified merges.** Both start off.
Freeside would designate the same installation for both, with independent
switches and handovers. Neither grant confers approval.

This decision grants nothing. [Plan §5.19](../plan.md#landing-queue-withdrawn)
and the [Landing Record](../../AGENTS.md#landing-record) remain in force.
`land-approved-prs` stays the sole lander until a separate material plan
change and explicit handover. No deployment or project fence changes here.

## Context

[#2079](https://github.com/freeside-ai/freeside/issues/2079) and revision 142
put ordering, clean rebases, and cleanup in one deferred queue. It would
hand back all repairs and replace tracker edits with a local recomputation.
Revision 153 withdrew it. A personal daemon had no mandate to order other
operators' PRs, merge as their lander, or direct their rework.

A shared lock still lets the wrong PR go first. If A was approved before B,
but one queue sees only B, that queue can acquire the lock and merge B.
Splitting by author or by publisher preserves the same error. There must be
one decision about the next PR across the whole repository, including PRs
opened outside Freeside.

The [original measurements](../../devlog/2026-11-28-2155-landing-queue.md#owner-directions)
showed a median of 0.5 hours and a 90th percentile of 1.9 hours from approval
to merge. They say nothing about how often someone had to start a batch.
[#5099](https://github.com/freeside-ai/freeside/issues/5099) reports repeated
manual starts. That warrants revisiting the single-operator assumption.
[#5075](https://github.com/freeside-ai/freeside/issues/5075) defines the
intervention measure. Neither a baseline nor a trial result follows from
the wait times.

## Decision

### Designate One Writer per Role

The repository owner or authorized administrator records the sole holder
of each role through a protected repository decision. The operator accepts
that exact designation in trusted configuration outside the workspace.
Either side can refuse or revoke it. Neither alone can enable it. This
delegates two specific duties without enrolling a team or sharing accounts.

Bind both records to the numeric repository and owner account IDs, role,
operator, Freeside installation identity, generation, and numeric GitHub
App, bot account, and App installation IDs. Use the designated operator's
[own App and machine key](../github-app-postures.md). A name, checkout,
installed App, or restored database proves no right to act. Require a
live match against the current designation and independently held proof of
the active machine's identity and generation. If copies cannot be told
apart, stop both. A restore needs a new admission.

**Transfer one role at a time**, including a switch from or back to the
standalone skill. For example, to move cleanup first, disable the landing
skill's cleanup step while preserving its merge duty. If the two cannot
be switched independently, hold the transfer.

1. Stop new intake and retries for that role. Drain the old writer, including
   outstanding calls. Reconcile the forge and host results with the record
   of attempted effects. Keep unknown outcomes on hold.
2. Disable the old dispatch path and prove it cannot write again. Retire
   its role credentials, including outstanding tokens and mint access where
   necessary. For a standalone batch, confirm it has stopped and disable
   further starts. Record the cutoff, last confirmed effects, and remaining
   approvals, hand-backs, and cleanup obligations.
3. Have both authorities confirm the successor under a fresh generation.
   Reconcile from the cutoff before resuming. Never replay a completed
   effect. Reversal follows the same procedure.

Revocation stops dispatch immediately, including queued retries. Isolate a
disconnected holder at the credential and repository boundaries and account
for calls already sent. Until exclusion and outcomes are proven, keep the
role stopped. No stale lock, lease expiry, or elapsed time elects a successor.

### Follow the Approval Through Integration

Take one PR at a time in repository approval order, subject to explicit
owner ordering. Re-read the remaining candidates after each merge. Hold
stacks off the default branch and respect recorded outstanding prerequisites.
Keep the existing human action. A collaborator with at least write permission
adds `approved`. Require evidence of the latest grant, its actor and permission,
repository, PR, base, exact head at that event, and current work-unit binding
where one exists. Recheck permission, label, and binding before acting.
A label seen today and commit timestamps cannot order a push against the
label event. If the approved head is unknown, stop for fresh approval.

Only a recorded continuation from that head may preserve the decision.
Prove the link at each step, including the old and new heads, target tip,
and complete tree changes. A clean rebase must preserve the approved change.
A landed rename with one possible replacement can also dictate a repair.
Two defensible choices require judgment, even for one line. Hand that PR
back. An unrelated push breaks the chain. A range diff alone proves neither
tree equivalence nor authorship.

Require fresh verification and required CI on the resulting head against
the current tip. Independently review new work in fresh context under
[§7](../plan.md#7-review-policy), including any repair. Preserve the trusted
base, review and remediation bounds, and unresolved-thread gate. Record
successors separately from the original binding. Credit completion only
for the verified successor that actually merged.

**A hand-back voids approval**, even on the same head. Record the reason
once, remove `approved`, and apply `needs-rework`. Block landing through
partial updates. A durable internal record tied to the authorized writer,
generation, PR, and head can trigger local rework under the proposal. It
does not turn the App's own comment into an external finding. Keep the
[own-bot filter](../../daemon/internal/daemoncompose/external_review.go).
Another installation treats the report as external unless its own policy
already admits the source and action. External adoption still requires
the label and an admitted account's comment on that head under §7. Verify
and review the adopted head in full before acting. Clearing the hand-back
when ready restores no approval.

**Today agents may never add `approved`.** Under the proposed exception,
only a standalone fixer session explicitly directed by the owner to
re-approve may use the owner's authorized GitHub identity to restore the
label on the handed-back heads it repaired and verified in that run.
A changed head, a different session, a request to fix alone, or the
hand-back itself gives no such permission. The lander can never approve.
Neither owner credentials nor the private instruction enter Freeside.

Label writes take no expected SHA. Keep the hand-back blocked until the
fixer can prove that the head it verified was the head at the new label
event. Require independently verifiable evidence tying the run, PR, verified
SHA, and label event together. The lander must check that evidence before
accepting the restoration. If B replaces verified A during labeling, or the
ordering is uncertain, invalidate the attempt and hold for the owner. Never
infer the verified SHA from the event alone.

GitHub identifies the acting account but cannot attest who directed it.
A shared account can therefore make unauthorized automation look like a
human decision. Require the same head evidence for any indistinguishable
restoration. Accept the remaining attribution risk explicitly or keep
landing off where attribution is insufficient.

### Authorize Each Effect

At dispatch and every retry, check the repository designation and operator
consent for that role, generation, admitted build and sources, current
target, and applicable
[CI and App policy](../plan.md#55-the-ci-trust-boundary). Require a verified,
short-lived installation token for just that repository with metadata read
and the permissions needed for that operation. Only the trusted dispatcher
holds write credentials. No workspace, model, or skill receives them.

| Effect | Authority and GitHub App permissions | When to Stop |
| --- | --- | --- |
| Inspect candidates and merges | Respective role with pull requests and contents read, issues read for issues, metadata for collaborator permission, and administration read where needed for branch protection | Hold incomplete history, identity, rules, review, or merge evidence. |
| Read CI or retry a job | Landing with Actions read for runs and jobs. Checks read or commit statuses read only for separately supported sources. Rerun needs its own Actions write grant. | Require at least one passing required check and every required result from its trusted producer on this head. Unknown producers stay pending. Under §7 only a job never assigned a runner gets a rerun, at most twice per head. |
| Update a PR ref | Landing with contents write, conditional on the expected old head. A workflow push also needs workflows write under §5.5. | Refuse a lost lease, unsupported fork, or excluded path. Workflow files below require owner handling even under advisory publication. |
| [Merge](https://docs.github.com/en/rest/pulls/pulls#merge-a-pull-request) | Landing with contents write, expected head SHA, merge commit, and server-enforced branch requirements | Hold a changed head, stale base, missing strict up-to-date enforcement, unresolved thread, or refused merge. Never bypass protection. |
| Report a hand-back or change [PR labels](https://docs.github.com/en/rest/issues/labels#add-labels-to-an-issue) | Landing for the report and withdrawal, authorized rework for clearing `needs-rework` when ready. Use pull requests write for PR comments and labels. | Reconcile partial writes. Neither role may add approval. |
| Reconcile shared state | Cleanup with issues read to confirm closure, issues write for open tracker edits, pull requests write to retarget an open child PR because removing the branch under it can close it, contents write for conditional removal of the unchanged merged branch | Verify the merge, exact refs, and closing relations first. Preserve moved or reused refs, closed trackers, changed child bases, and concurrent edits. |
| Maintain a checkout or local refs | Separate opt-in on each registered host for that repository and operation. No GitHub write permission. | Recheck identity, ownership, merged head, and inactivity locally. Preserve dirty, active, or changed work. Keep offline obligations visible and revalidate on reconnect. |

**Cleanup can run alone.** A manual merge or another project's lander can
supply the verified merge. Reconcile once per repository, PR, merge commit,
and obligation, regardless of who merged. Apply the project's rules. Here
[Merge Cleanup](../../AGENTS.md#merge-cleanup) refreshes every open containing
tracker and reports newly unblocked work without starting it. A local
recomputation cannot update those trackers. Cleanup grants no right to
order PRs, push repairs, or merge.

**The last read and GitHub's write are separate.** The expected SHA guards
the head. The merge endpoint accepts no expected base. A collaborator can
retarget the same head from `main` to another branch after the last read.
Require server enforcement that the writer can merge only into the intended
target, with strict up-to-date rules there. Protection on `main` alone is
insufficient. Hold for an owner merge if the target cannot be guaranteed.

Those checks still cannot bind the label, actor's permission, local
revocation, or rules themselves to the merge atomically. Recheck immediately
before sending. Record and reconcile
the actual outcome, including a late revocation or lost response, before
any retry. If the repository cannot accept this race or enforce the required
conditions, leave the operation to the owner. Show the operator the blocked
effect, evidence, and safe manual next step. Drain the affected writer before
manual intervention, then reconcile. Never widen a token to get past a hold.

### Keep Guidance, Policy, and Release Independent

Configure an optional trusted source separately for each project and each
of `land-approved-prs` and `merge-cleanup`. Admit only the specified export,
publisher, version policy, and verified digest. Pin its bytes and revision
for the run. A compatible update can reach the next run. Revocation blocks
further effects even for a pinned run. Missing or incompatible required
guidance holds that role. An unconfigured source contributes no instructions.
Keep safe mode and explicit read-only inputs under
[§5.8](../plan.md#58-control-plane-trust). Never trust an installed directory
or a candidate's copy. Maintainers can influence choices within the grant.
They cannot set policy, decide what passes verification, or admit a release.

**Exclude changes to the controls the writer relies on.** Trusted configuration
outside the candidate records the exact paths and patterns for each project.
For Freeside include the following, checking additions, deletions, aliases,
and both sides of renames across the proposed change and its integration.

- Exclude all automation, instruction, recipe, prompts and policy, egress
  and trust, materiality, and Git metadata patterns in the
  [import policy](../../daemon/internal/importer/policy.go), including project
  additions. This covers `.github/workflows/**`, `.github/actions/**`,
  `**/action.yml`, `**/action.yaml`, `**/AGENTS.md` (including the root
  Landing Record), vendor instructions, `**/.gitmodules`, and
  `**/.gitattributes`. Freeze the full list independently.
  `PublishBlockingPatterns` drops paths under advisory policy.
- Include `.freeside/verify.json`, `prompts/**`, `policy/**`, `docs/plan.md`,
  `docs/decisions/**`, `docs/agent-workflow.md`, `docs/coordination.md`,
  `docs/tracker-format.md`, `docs/tier-a-paths.md`, `skills/**`, and
  `.githooks/**`. Cover CI and release entrypoints and their trusted inputs,
  including `scripts/**`, `app/scripts/**`, `mise.toml`, and `mise.lock`.
- Enumerate the role records, protected grants, exclusion list itself,
  trust roots, source pins, verification policy, and build signing,
  admission, and release authority, including controls outside the tree.
  Hold any unclassified control or incomplete inventory.

Drain the affected writer before a recorded owner merge of excluded paths.
Require an independent decision for any grant, trust root, or release
authority change, including out-of-tree edits. Ordinary executor code
outside those exclusions may land under the **previously admitted build**
and its existing gates with approval. Merging never activates that code.
An independent release authority must verify and admit the new build before
it can act. No candidate can authorize its own execution or expand its grant.

On suspected compromise, stop dispatch, revoke the source or build and
affected credentials independently, and reconcile effects since the last
trusted point. Independently authorize a known-good prior guidance version
or a recovery build from trusted prior code. Respect
[§10](../plan.md#10-operations-and-onboarding). Only a failed checkpointed
update still under drain can restore the prior bundle and database. After
drain lift, ship a newer compatible recovery build and preserve current
state, including revocations. Reconfirm authority before resuming.

## Consequences and Reconsideration

| Case | Who May Proceed |
| --- | --- |
| An owner merges by hand with only cleanup enabled | Cleanup verifies the merge and refreshes open trackers. An offline host waits. No lander starts. |
| A former holder disconnects or its backup starts elsewhere | Neither copy nor a successor may act on uncertain authority. The administrator must prove exclusion and reconcile the cutoff. |
| A PR carries approval but the head at labeling is unknown | The lander holds it for a new collaborator decision. |
| A merged rename dictates one repair, or two APIs could replace the old one | The lander may integrate the unique rename after verification and independent review. Two choices go back for judgment and fresh approval. |
| Another operator sees the lander's comment | Without prior admission it is a report only. Even an admitted hand-back never directs a fixer to approve. |
| A source is revoked while a retry waits | The dispatcher stops the retry. Only independent readmission and reconciliation can resume work. |
| A PR changes the writer's own grant | The writer stops. The owner drains it and records the merge. The new authority still needs independent approval. |

Count every exception and manual intervention, including holds, hand-backs,
re-approvals, owner merges, recovery, and outstanding cleanup. Revisit if
the trial fails to reduce interventions per presented PR safely, if approval
or identity evidence proves unreliable, or if the repository needs multiple
operators to share authority. An unauthorized or duplicate merge, lost work,
skipped gate, or silent cleanup failure warrants stopping the affected role.
