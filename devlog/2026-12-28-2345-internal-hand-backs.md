# Bind One Repair to a Confirmed Hand-Back

For [#5091](https://github.com/freeside-ai/freeside/issues/5091), the
approval occurrence owns the decision, even on an unchanged head. A
public comment can disappear, and admitting an App's own comment would
let the publisher supply its own review finding. Version 10 therefore
links a separate internal origin to the decision through three receipts
and the observed label pair. Historical reads follow those links.
Consumption and new writes also check current authority.

The repository ID and PR identify one writer across projects. Reserving
only after the swap would let a push observation start ordinary re-entry.
Reserving only after a removal would let the fixer take over during the
request. The reservation covers both gaps. A release requires a separately
authorized ref change and a fresh signed observation. The PR branch grant
cannot write the transfer ref.

## Refutation

- **Confirmed.** A second push proven absent could erase the first
  confirmed push. Restore the prior matching attempt. A lost swap reply
  could also leave a hold after confirmation. Retire the recovery notice
  on that exact decision's proof and let the same removal resume.
- **Confirmed.** A replacement label could disappear during removal.
  Check the original event before sending and the entire intervening
  history afterward. A race leaves the attempt uncertain for reconciliation.
  Recheck the approver's permission before the report and swap.
- **Confirmed.** A shared generation can advance while a repair is
  released. Distinguish the previous ref generation from the current
  assignment. After an interrupted write, the remote can still show
  the last confirmed ref (including absence) or the pending ref.
  Record the observed predecessor before replacing the intent.
  Require an explicit account inventory so a distinct collaborator
  can still approve and a shared account needs proof. Its post-label
  read identifies the approved head. A later authorized push has its
  own head and proof. The restoration can list approval before
  rework removal. Accept that order only with the same actor and
  pairing window, retaining the fixer's reversal check.
- **Confirmed.** A transient review failure can move a clean retry
  beyond the round reserved for repair. Escalate that mismatch to a
  person instead of silently extending the original authorization.
- **Confirmed.** A tip conflict can put an unpublished successor between
  the original hand-back and the final ready item. Follow that chain
  when clearing rework. A competing return to the agent or a pending
  removal could also outlive a transfer. Check reservations at command
  and successor creation and check outstanding work before release. A
  check of the label timeline before every external removal protects a
  replacement even on the first sweep. Retire obsolete reservations
  when the card closes. Internal removals use the delegated label
  independently of the optional external setting.
- **Confirmed.** Pause and resume advance the control revision without
  changing the holder. Revalidate current authority and the live fence
  for new actions while retaining receipts from earlier revisions of
  that holder. Otherwise a pause between the report and the swap could
  prevent recovery forever.
- **Confirmed.** The reservation can disappear between observation and
  intake, so only the observed label can qualify an external route.
  Pin the addition's event ID before the merge-base read, since the
  owner can replace the label even in the same second. A consumed
  decision remains spent even when an explicit transfer follows a
  completed escalation.
- **Confirmed.** A stale ref can survive a fixer push and disappear
  from the inventory of valid releases. Require the signed live head
  on both reads, including after deletion. Verification of a returned
  head must postdate both events in the swap, since a previous run
  could have verified the same commit.
- **Confirmed.** A conflict that ends in a dispute still belongs to the
  original repair. Follow its unpublished predecessors for transfer as
  well as cleanup. If a collaborator already removed the original label,
  retire the obligation without sending a delete. An unsettled attempt
  still blocks release. Pin the external label at intake because the
  project can change or disable it while the agent works. Older records
  have no such pin and require manual cleanup.
- **Confirmed.** GitHub's `Labelable` interface has no `id` field. Select
  it through the pull request fragment on both label mutations.
- **Confirmed.** Checking for a newer approval only at dispatch lets
  the old decision reserve the PR and block its replacement. Check
  withdrawals and superseding approvals before taking the reservation.
  A standalone return can prove a new head without changing the task's
  binding. Keep the foreign-head refusal and raise a visible hold.
- **Confirmed.** A fresh approval can arrive before a hand-back
  decision. Retire the superseded push reservation only after its
  receipt and all other attempts have settled. For an unbound PR a
  collaborator may approve a later push as a new occurrence. That
  approval cannot replace a published task's head binding. A quiet
  rebase can leave the published card on its original commit. Check
  the immutable rebase proof when linking that card to the approved
  head, including after the next review replaces the earlier one.
  At external intake, recheck the same event after the merge-base read
  and the previous cleanup record and project label at seal. Reserve removal against
  current readiness in the same transaction. A temporary approval
  conflict must leave removal pending.
- **Confirmed.** A withdrawn later approval remains in the ledger. It
  blocks landing on the old approval but cannot permanently block
  cleanup. Check the exact rework event and live absence of approval
  before clearing it. A GitHub label delete has no event precondition.
  Recheck external history after sending and on recovery. Keep an
  ambiguous removal reserved instead of recording success.
- **Confirmed.** A fixer can see the transfer ref and push before the
  daemon receives the ref write's reply. Persist the attempted target
  and generation before sending. Renew from that target only with a
  signed read of the exact ref and proof of the successor. A settled
  fixer can already have cleared rework when that reply is lost.
  Verify the pending ref and relinquishment before taking it back.
  Check shared-account verification against the latest confirmed
  hand-back even when that cycle involved no standalone transfer.
- **Confirmed.** An unbound PR has no ready card to retire the report
  when a person repairs it. Verify the retired rework event, live
  head, and a new permitted approval before replacing the reservation.
  A task, pending transfer, or unsettled write blocks this path.
  Ignore unrelated labels after that approval. A rejected initial
  transfer must not strand a report. Commit the park, drain check,
  and intent together after admission and before writing the ref.
- **Confirmed.** A superseded push or a removal the collaborator
  already performed can block the next transfer indefinitely. Keep
  their histories, count uncertain sends until reconciled, and retire
  unsent or proven-absent work at the decision or end of the repair.
- **Confirmed.** Waiting for a remote ref response under the control
  lock blocks emergency pause and revocation. Hold the lock only
  through request start. Keep the occurrence reserved through reply
  and verify the current revision again on the independent read.
  Check the current admitted snapshot and revocations on both reads.
  The occurrence identifies the repair, but its historical build
  cannot authorize a new transfer.
- **Disproved by checks.** A partial report, a wrong writer, an
  unverified successor, and an absent ref without relinquishment all
  failed admission. The pinned standalone parser accepted a 60-second
  pair in either order and rejected 61 and 120 seconds. An unchanged
  repair after clean review stopped for a person.
