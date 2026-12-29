# Witness Approval Before Selecting a Pull Request

[Issue #5090](https://github.com/freeside-ai/freeside/issues/5090) needs
one decision for all publishers. GitHub records who added a label and
when. An ordinary push can change the approved head before the first
poll. Even observing the same head twice can miss a push away and back.

Keep the raw event immutable. Require a separate event-time witness
signed by both authorities already pinned for the installation, plus
a live inventory that accounts for every subsequent ref version.
A restoration also binds the verified run to the exact label event.
The authorities must actually witness the event. A signature made
over a reconstruction cannot supply that observation. No service or
transfer is authorized by this change.

Keep selection in private observation progress. An occurrence identifies
one grant, so its uniqueness alone cannot prevent a different PR from
winning concurrently. A repository serial and the scan revision change
in the same transaction as the choice. The serial survives release and
makes an old scan stale even if it finds an empty slot again. Restart
requires a fresh scan and admission. The private occurrence payload
carries the approved head and witness digest separately, preserving the
existing work-unit proof over the ready publication and original changes.

## Refutations

- A later signed poll alone cannot start a selection. The authority
  fixture withholds the event signatures and checks that evaluation
  never starts. Supplying the head through ordinary occurrence creation
  also fails against the original empty observation.
- Forged ready advice cannot repair a missing push, a mismatched actor,
  a short review hash, or a restoration for a different head. The
  eligibility tests exercise these independently of the evaluator.
- Competing scans, including a project alias, must leave one occurrence
  after reopen. The store test checks the losing transaction rolls back
  and that no effect was reserved. The controller fixture checks usage
  and dispatch separately.
- Review identified four additional cases. Resume now holds a conflicting
  or incomplete owner order, checks the original pin across a guidance
  refresh, and verifies each successor tree and its check proofs using
  the merge-credit gates. A restoration also requires the same ref version
  at verification and grant, so equal endpoints cannot hide a ref swap.
- Closing and reopening a PR after a same-head hand-back must not
  restart the old grant. Check started episodes across aliases before
  selecting a new occurrence. Show the blocking reason before lower
  priority exclusions, even when inspection reaches its display limit.
- A distinct human may approve again after hand-back. Require the
  extra proof for a fixer or indistinguishable account, and reject a
  grant at or before the hand-back regardless of attribution.
- A launched work unit no longer has a prerequisite watch. Refresh
  stale external closures at selection and check them again in the
  transaction. Inspection reads control and selection together and
  discards advice from an earlier generation or control revision.
- The issue reader lacks private ref and Actions access. Give the
  landing reader its own cache with only metadata, pull request,
  contents, and Actions reads. The mint fixture rejects a write grant.
  Match hand-back labels without regard to case in history and on the PR.
- A bot review can precede its completion report. Bind completion to
  the configured marker, bot ID, and full head. Recheck the candidate
  after the repository rescan, with approver permission read last.

Revisit the evidence protocol before accepting any live witness source
or delegating landing. Both duties remain disabled by default.
- Reopening can create multiple runs of the same workflow on one
  head. Require the witnessed job to belong to the latest run number.
  Ignore quoted completion lines and reject lookalike markers.
- Admit the scan before creating its landing reader. Recheck the
  repository, owner, App, and installation before cache lookup, and
  verify the bot before minting. A different installation cannot read
  on behalf of the designated one.
- In default order, exclude a PR whose signed inventory reports unmet
  prerequisites. Otherwise it can block its own later-approved prerequisite.
  An explicit order remains binding.
- A retargeted child can keep its head. A workflow run against the
  former parent remains historical evidence only. Require the current
  repository and base branch for the qualifying run.
