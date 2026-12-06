# Allow In-Place Held Pull-Request Bindings Under `check_failure`

## Bottom Line

Chose to allow in-place `HeldItemPRBinding` validation under a
`check_failure` successor in `validateReenteredItemPRBinding`
(`daemon/internal/store/ready_resource.go`) over skipping the pull-request
binding when the engine stops a `check_failure` cycle (#4108). Keeping
`HeldItemPRBinding` on the stop card lets `ActiveResourceReconciler` keep
polling the pull request and recording `PullMergeFact` until it merges
(while work-unit completion or foreclosure is evaluated on the superseded
predecessor ready item), and keeps in-place `ReadyItemPRBinding` refused
with `domain.ErrParentKeyMismatch`.

## Why the Store Gate Changed

`stopReentryCycle` (`daemon/internal/engine/production_reentry.go`) writes
an open `publish_blocked` item naming the cycle's pull request and records
a `HeldItemPRBinding` for it. When a `check_failure` cycle stops before
publishing a fix (at a blocked in-place handoff, an undeliverable
remediation input, or an exhausted review-round limit), no publication
intent exists in the outbox, so `validateItemPRBindingAgainst` routes the
binding to `validateReenteredItemPRBinding`.

Previously, `validateReenteredItemPRBinding` called
`reentryPredecessorBinding` unconditionally, which refuses every
`check_failure` successor with `domain.ErrParentKeyMismatch` so a
`check_failure` cycle can never re-earn readiness in place without
publishing a fix. That refusal also rejected `HeldItemPRBinding`, leaving
the pending publication task unfinished and failing every later reconcile
pass.

Branching on `!ready && authority.ReworksCheckFailure()` in
`validateReenteredItemPRBinding` delegates in-place held bindings to
`checkFailurePredecessorBinding`, which re-proves on write and every read:

- The sealed `check_failure` successor and its predecessor ready item
  (non-open, no readiness invalidation, code-class `RequiredCheck` failure
  on the cycle's head).
- The predecessor's `ReadyItemPRBinding`, non-foreign head check, open
  pull-request merge fact, prior `ReviewRecord`, and `RequiredCheckFailure`
  record.
- Exact match of `RunID`, `Repo`, `RepositoryID`, `PRNumber`, `BaseRef`,
  `ProducingInvocationID`, `PublicationIdentity`, and `HeadSHA` against
  the binding and the held item.

`reentryPredecessorBinding` stays unchanged, so in-place
`ReadyItemPRBinding` (`ready == true`) under `check_failure` still fails
with `domain.ErrParentKeyMismatch`.

## Rejected: Skip `HeldItemPRBinding` in the Engine

Skipping `recordHeldItemPRBinding` in `stopReentryCycle` for
`check_failure` cycles would avoid the store refusal, but
`ActiveResourceReconciler` (`daemon/internal/daemoncompose/active_resource.go`)
returns early with `bindingAbsent` when `GetHeldItemPRBinding` returns
`ErrNotFound`. Without the held binding, the stop card would stop polling
the pull request and stop recording `PullMergeFact` when a person fixes
and merges the pull request by hand.

## Refute-First Check

A fresh-context review of the change found no defect in the `ready == true`
refusal or coordinate validation, and raised two points:

- **Forcing an in-place `ReadyItemPRBinding` under `check_failure`:**
  Disproved by check. `validateReadyItemPRBinding` sets `ready == true`,
  bypassing the `!ready` branch and hitting `reentryPredecessorBinding`'s
  refusal (`TestCheckFailureInPlaceHeldBindingRoundTripsAndRejectsForgeries`
  and `TestCheckFailureAuthorityNeverBindsAnInPlaceReentry`).
- **Forging pull-request, head, or authority coordinates on a held
  binding:** Disproved by check. Mutating `RepositoryID`, `BaseRef`,
  `ProducingInvocationID`, `PublicationIdentity`, `HeadSHA`, `PRNumber`,
  `Repo`, or `PublicationInvocationID` each fails with
  `domain.ErrParentKeyMismatch`
  (`TestCheckFailureInPlaceHeldBindingRoundTripsAndRejectsForgeries`).
- **Binding a non-`publish_blocked` item through `RecordHeldItemPRBinding`:**
  Disproved by check. `validateHeldItemPRBinding` passes
  `domain.AttentionPublishBlocked` to `validateItemPRBindingAgainst`,
  rejecting any other item type with `errRowInconsistent`.
- **Recoverable pre-remediation hold superseded by a later remediation
  publication under the same `PublicationInvocationID`:** Confirmed as a
  shared defect across remediating re-entry cycles (`check_failure`,
  `hand_back`, and `external_review`): `reenteredInPlace` sees the later
  outbox intent, routes the superseded pre-remediation held binding
  through the post-publication check, and fails `ListAttentionItems`,
  `ActiveResourceReconciler`, and `VerifyStoredRows` with
  `errRowInconsistent`. Allowed by explicit scope decision (named as a
  non-goal in #4108). Follow-up: #4264.
- **Accuracy of `ActiveResourceReconciler` description on stop cards:**
  Confirmed and fixed in this note: `loadCompletionRecoveryState` returns
  empty state for `S.BlockedItemID()`, so the stop card polls and records
  `PullMergeFact` until merged while completion or foreclosure is
  evaluated on the superseded predecessor ready item.

Revisit when #4264 changes how `reenteredInPlace` classifies prior holds
across remediating re-entry cycles, or if `check_failure` cycles stop
binding pull-request stop cards through `HeldItemPRBinding`.
