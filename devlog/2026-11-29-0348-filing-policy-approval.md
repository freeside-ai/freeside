# A Follow-up Issue Files Without a Card When Its Gate Is Off

Issue #3198. Tier A (the change grants a policy actor the authority to file
untrusted finding text as a GitHub issue, adds a trust profile key the owner
accepts, and adds a store gate the filer reads before creating), so a
mandatory note. It finishes what
`devlog/2026-11-13-1621-issue-comment-policy-approval.md` left for filings.

Chose a filer that records the policy approval after its own audit at the
default-branch tip over an engine that records it when it proposes the
filing. The engine can't take an audit, and an approval recorded before one
would have to be withdrawn to open the card plan §5.17 asks for on drift.

## Decision

- **The unit stays whole (owner, 2026-11-26).** Planning proposed splitting
  the `issues` set from the dispatch that uses it, at about 2,700 authored
  lines. The owner: "Don't split, just keep it as one issue. Update label if
  necessary." #3198, Owner Decisions, holds the record.
- **No key, no approval.** A profile without `allow_issue_workflows` approves
  no autonomous filing, even when the audit finds no `issues` workflow.
  Without an encoding bump, the key is the only thing that tells "reviewed
  and found none" from "never looked". Plan §5.5 said an empty set needs no
  acceptance, so it's reworded. This is a planning default the owner can
  still change.
- **The keys join the profile without an encoding bump.** They're omitted
  when false or empty, so an older profile keeps its digest. Onboarding now
  proposes them, so its review digest changes for every repository, and an
  approval digest printed before this change no longer applies. The pinned
  digest in `TestOnboardApprovalDigestKinds` moved for that reason only.
- **The `issues` set reuses the comment set's shapes.** The entries are
  `IssueCommentWorkflow` and the drift kinds `IssueCommentWorkflowChange`,
  because the two sets record the same facts and only the trigger differs.
  Its refusal has its own error type, so neither refusal can stand for the
  other or for publication drift.
- **The filer records the approval.** A filing with no card, decision, or
  approval, under a run whose pinned policy turns the gate off, is pending.
  The filer audits the default-branch tip outside any write. Accepted: it
  records the approval. Refused: it opens the card and raises the run's one
  `follow_up_filing_autonomy_refused` notice. Audit error: neither, and the
  next pass retries.
- **The audit runs again right before each create.** Drift there ends the
  filing refused: its creation intent is open by then, and a card can't take
  an open intent over. A card-approved filing runs no audit.
- **An audit that can't complete holds no repository slot.** An open intent
  keeps every other filing in its repository waiting, card-approved ones
  included. So a policy-approved filing's audit must also complete before its
  intent opens.
- **A stale pending filing is withdrawn, not refused.** When its finding is
  fixed or its adjudication is superseded, the pending listing skips it: no
  audit, no approval, no card that nobody could approve. It's listed again
  if its source becomes current again.
- **A definite forge refusal takes the card.** A missing repository or a
  missing `issues: write` permission can't clear by retrying, so the filing
  gets its card like any other refusal, and approving it ends in the existing
  notice that names the cause.

## Refute-First Findings

Checked by tracing, by a first review of the delegated implementation, and
by a fresh-context reviewer working from the diff and the intent.

- **Confirmed and fixed:** the filer read the approval before the intent, so
  a filing whose approval stopped reading after its create was sent stopped
  without its `follow_up_filing_unreadable` notice.
- **Confirmed and fixed:** a stale pending filing was audited every pass,
  shown pending, and could get a card nobody could approve.
- **Confirmed and fixed:** when a policy approval landed between discovery
  and a refusal, the card's item and evidence committed without their
  binding. Closure cleanup for every other task then failed on that item.
- **Confirmed and fixed:** a second audit that kept failing held the
  repository's only filing slot, so card-approved filings stopped too.
- **Confirmed and fixed:** a missing App permission on a gate-off filing
  retried forever and blamed the workflow audit.
- **Confirmed and fixed:** a pending filing another pass had filed was left
  out of the daily count, so the cap could be passed by one.
- **Confirmed and fixed:** the stall notice claimed later filings waited
  behind a filing that held no slot, and the refused notice claimed every
  filing of the run had a card.
- **Confirmed and fixed:** any profile read error, a transient one included,
  ended a filing refused.
- **Disproved by trace:** a create without a valid approval through
  discovery, restart, adoption, or intent open (each re-reads
  `ApprovedFollowUpFiling`); an approval beside a card or a decision; an
  older profile whose digest moves; a create sent after drift, retries
  included; an issue ledgered without its notice, a closed workflow included.
- **Allowed by decision:** a run resolved before this change with the gate
  off files without a card once its repository's profile accepts the set, as
  comments did in #3150. An audit that starts failing after the intent
  opens still holds the slot, as any other forge error there does; the stall
  notice names it. The source isn't rechecked between the approval and the
  create, as it isn't after a card's approval. A trust profile that's missing
  or unreadable is a refusal; any other read error retries.
- **Allowed by the contract, and the owner's to veto:** an active workflow
  triggered by `issues` that names a missing local dependency, or that uses
  a local action the closure can't digest (one outside the audited
  directory, or one that isn't composite, such as a JavaScript action),
  fails the whole workflow audit. That repository's publication, onboarding,
  and comment rechecks then fail with it, with the new key on or off. Before
  this change such a workflow passed when no pull request reached it. The
  issue asks for the audit to fail closed here, and an `issue_comment`
  workflow already does the same.

## Revisit When

- The owner changes the default that an empty observed set needs the key.
- A third effect needs a workflow set or a policy approval: the two sets and
  the two approval tables may then earn a shared shape.
