# The Continuation Gates Join the Tier A List

#4972 lists two files that decide whether a remediation continuation may
publish. The AGENTS.md Tier A Paths list named their `publication_successor.go`
counterparts but not them. Both are Tier A, checked against the code at
`e3800c1de`. No gate's behavior changes.

## Decision

- **`daemon/internal/store/publication_continuation.go` is Tier A:**
  `AuthenticatePublicationContinuation` refuses a continuation unless an
  operator's Approve on the resolved review dispute matches the run, prior
  review, finished source task, and adjudication it names.
  - `authenticateContinuationReevaluation`, which it calls, binds the trust
    re-evaluation behind that dispute.
  - `validateContinuationSuccessor` is the check that the listed
    `internal/store/publication_successor.go` calls for a successor of
    remediation origin, so a listed gate already depended on this file.
- **`daemon/internal/domain/publication_continuation.go` is Tier A:**
  `DecodePublicationContinuationIntent` decides which stored intent reaches
  that check.
  - It refuses bytes that aren't the canonical encoding, and
    `PublicationContinuationIntent.Validate` refuses an unknown version, a
    successor of any origin but remediation, or an invalid digest.
  - `PublicationReevaluationCompletion.Validate`, which the store check also
    calls, is in the same file.

Chose "Approvals, decision binding, and trust records" over "Publication
decisions in the engine": the files are in `store` and `domain`, they bind an
operator's Approve, and the `publication_successor.go` pair they complete is
listed there.

## Left Off the List

`daemon/internal/engine/publication_continuation.go`, which queues and
rebuilds continuations through the store check, stays off. #2836 already
covers it, along with other files whose tier is still open, and this unit
doesn't need to wait for those.

Revisit when either check moves to another file: the tier follows the file
that holds the gate.
