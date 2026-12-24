# Pre-PR Operator-Feedback Publication and Read-Time Re-Authentication

Unattended runs that block on an `agent_question` before any pull request
exists now verify and publish through the first-publication path after the
owner answers with `answer_and_retry` (#5005). Because this changes Tier A
publication and producer-authentication boundaries in
`daemon/internal/engine/`, this note records the design and the refute-first
check.

## Decisions

- **Chose first-publication task identity (`Successor == nil`) with read-time
  re-authentication over synthesizing a pre-PR `PublicationSuccessor`.** A
  `PublicationSuccessor` models an update to an already-published pull request
  (`PredecessorItemID`, `PriorReviewInvocationID`, and a successor branch
  target). Before any pull request exists there is no predecessor item or
  review record; synthesizing a dummy successor would weaken every downstream
  invariant that relies on `Successor != nil` meaning a published parent
  exists. Reusing `production-publication/<runID>` with `Successor == nil` and
  `ProducingInvocationID == feedbackID` keeps every existing first-publication
  gate (import validation, verification, independent review, trust-profile,
  and handoff) intact while preserving replay idempotency and
  `ErrImmutableTransition` conflict protection on the single first-publication
  outbox key.
- **Chose an explicit read-time re-gate (`authenticatePrePublicationFeedbackProducer`)
  inside `authenticateTaskSuccessor` over trusting `validateWithPublication`
  alone.** Allowing `HasOperatorFeedbackInvocationPrefix` in
  `validateWithPublication` when `Successor == nil` would let a post-PR
  (`return_to_agent`) or remediation-descended feedback invocation masquerade
  without a successor on any read path that only checked task shape. Running
  `authenticatePrePublicationFeedbackProducer` inside
  `authenticateTaskSuccessor`, `RecordProductionExecutionExport` (both on
  pre-PR export and remediation superseding), `hasQueuedCompletion`, and
  `loadRemediationSourceTree` walks the full `inv-operator-feedback-` chain,
  authenticates every link's transition, verifies empty `BaseSHA` and
  `HeadSHA` and `Publication` equality, requires the chain root to be
  `productionInvocationID(runID)`, and confirms `FeedbackPublicationParent`
  returns `found == false`.
- **Removed the `if operatorFeedback` shortcut in `settleProductionAttempt`
  instead of keeping a special case for unattended feedback terminals.** Now
  that unattended pre-PR feedback exports atomically enqueue
  `production-publication/<runID>`, an unattended completed feedback attempt
  without an atomic publication task fails closed with `ErrParentKeyMismatch`,
  matching initial and remediation production attempts. Attended-mode feedback
  still settles under `case domain.ModeAttendedDev:` and still records
  export-only in `RecordExecutionExport`.
- **Registered `internal/engine/publication_successor.go` in
  `docs/tier-a-paths.md`.** It prepares and authenticates publication
  successors and pre-PR feedback producers, which is a Tier A publication
  decision boundary that the list previously omitted.
- **Extended `loadRemediationSourceTree` in
  `daemon/internal/engine/production_remediation_source.go` for remediation
  of pre-PR feedback candidates.** Remediation loads the prior verification
  checkpoint, whose authorization invocation ID is `verify-<feedbackID>`
  rather than `verify-production-<runID>`. Accepting that verification ID
  only when `task.Successor == nil`, `continuationVerification == ""`,
  `authenticatePrePublicationFeedbackProducer` passes, and the producer's
  recorded export matches `request.BaseSHA` and `request.HeadSHA` allows
  review-driven remediation (including round 2 or later after a failed round-1
  review) without weakening checkpoint authentication.

## Refute-First Check

Fresh-context read-only review against the pre-commit diff surfaced three
confirmed blocking findings, all fixed before the first commit:

- **Confirmed and fixed (read-time completion paths):**
  `productionPublicationCompletion` (non-reentry path), `authenticatesTerminal`,
  and the `task.ProducingInvocationID == invocationID` arm of
  `hasQueuedCompletion` did not call `authenticateTaskSuccessor`, letting a
  `Successor == nil` feedback task with a tampered `Publication` or
  masquerading producer pass read-time completion checks. Added unconditional
  `authenticateTaskSuccessor` calls on all three paths.
- **Confirmed and fixed (remediation-descended feedback chain root):**
  `authenticatePrePublicationFeedbackProducer` and
  `RecordProductionExecutionExport` relied on `FeedbackPublicationParent`
  returning `found == false`, which stops at any non-feedback source such as
  a remediation invocation (`inv-remediate-<round>-<runID>`), including
  post-PR remediations. Updated `authenticatePrePublicationFeedbackProducer`
  to walk the full `inv-operator-feedback-` chain, authenticate every link,
  and require its root to equal `productionInvocationID(runID)`, and called
  it in `RecordProductionExecutionExport` when `!publishedParent`.
- **Confirmed and fixed (round 2+ remediation after transient review
  failure):** `loadRemediationSourceTree` initially restricted pre-PR
  feedback source checkpoints to `round == 1`, which would reject a first
  remediation started at round 2 after a failed round-1 review. Removed the
  `round == 1` restriction while keeping all authentication and SHA checks.

A second fresh-context review round on the revised diff found no confirmed
blockers and raised two claims that were declined as unreachable under
Freeside's trusted-database threat model:

- **Declined (reevaluation / continuation decoders omitting
  `authenticateTaskSuccessor`):** `reconstructProductionReevaluationTask`,
  `offerPublicationContinuation`, and `enqueuePublicationContinuation` never
  called `authenticateTaskSuccessor` even for `Successor != nil`, and the
  claimed failure requires direct tampering with the daemon's own `outbox`
  table (`RecordProductionExecutionExport` authenticates every pre-PR
  feedback producer before enqueuing `production-publication/<runID>`, and
  `loadBinding` re-gates before any publication executes).
- **Declined (`ActionReturnToAgent` decoders omitting
  `authenticateTaskSuccessor`):** `authenticateOperatorFeedbackTransition`
  and `authenticateOperatorFeedbackInput` likewise never called
  `authenticateTaskSuccessor` for `Successor != nil`, and the claimed failure
  requires a tampered `outbox` row in the trusted database.

## Revisit

Revisit when pre-PR operator-feedback attempts gain failure-retry eligibility
(`OperatorFeedbackRetryParent` currently remains scoped to published parents)
or if first-publication task identity changes from `production-publication/<runID>`.
