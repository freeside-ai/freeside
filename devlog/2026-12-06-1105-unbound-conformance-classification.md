# Unbound Conformance Refusal Classification

## Bottom Line

Chose to keep `RequireHostVerificationConformant` returning unwrapped
`domain.ErrConformanceConfigurationUnbound` for migrated unbound pass rows,
rather than wrapping `store.ErrBackendNotConformant`, and pinned the
`!record.ConfigurationBound()` gate in a store test (#4219). Adding a gate
test for `daemon/internal/store/conformance.go` is Tier A work (`AGENTS.md`,
Assurance Tiers).

## Context and Classification Confirmation

The Tier A credential-admission comment audit (#4068,
`devlog/2026-12-06-0123-credential-admission-comment-audit.md`) flagged a
stale comment on `store.ErrBackendNotConformant` at
`daemon/internal/store/conformance.go:13` (at `0a1922699`) that claimed
`ErrBackendNotConformant` covered records predating configuration binding,
while `requireConformantDeclaration` actually returned
`domain.ErrConformanceConfigurationUnbound`.

Reconciliation against `09696f79505fce2da24c11059576a6456a47d941` confirmed:

- **Stale comment already removed:** Commit `31d7b21d7` (#4075) drained the
  comments in `daemon/internal/store/conformance.go`, and no remaining
  comment or doc makes that claim.
- **Every production classifier treats both sentinels identically:**
  - `daemon/internal/engine/hold_classification.go:108-115` maps both
    `store.ErrBackendNotConformant` and
    `domain.ErrConformanceConfigurationUnbound` to
    `domain.HoldBackendNotConformant` with `holdActionPassMutablePolicy`
    (pinned in `daemon/internal/engine/testdata/hold_classification.golden`
    and `daemon/internal/engine/invocation_test.go`).
  - `daemon/internal/engine/host_verification_admission.go:118-127` and
    `daemon/internal/engine/production_verification.go:222-248` wrap any
    non-retryable `RequireHostVerificationConformant` refusal uniformly in
    `HostVerificationRefusal` and `hostVerificationUnavailable` without
    branching on `store.ErrBackendNotConformant`.
  - `daemon/internal/engine/uncordoned_admission.go:151-156`
    (`refusedForHost`) and `daemon/internal/store/cordoned_launch_cap.go:332-337`
    (`ConformanceRefusal`) check both sentinels alongside
    `domain.ErrAdmissionConfigurationMismatch` and
    `domain.ErrAdmissionExceedsConformance`.
- **Untested gate closed:** Because #4068 filed #4219 instead of testing
  around the false claim, no test previously exercised
  `!record.ConfigurationBound()` at
  `daemon/internal/store/conformance.go:317-321` against a migrated unbound
  pass row (`domain.UnboundBackendConfigurationDigest`).

## Decision and Rejected Option

Chose to keep `domain.ErrConformanceConfigurationUnbound` unwrapped in
`requireConformantDeclaration` over wrapping `store.ErrBackendNotConformant`
because:

- Sibling conformance refusal sentinels
  (`domain.ErrAdmissionConfigurationMismatch` and
  `domain.ErrAdmissionExceedsConformance`) are also returned unwrapped;
  wrapping only `ErrConformanceConfigurationUnbound` would make the
  conformance sentinel contract inconsistent without changing any production
  classification or hold behavior.
- No production code needs to change; only the missing Tier A gate test in
  `daemon/internal/store/conformance_internal_test.go` is needed.
- Placed the test in `daemon/internal/store/conformance_internal_test.go`
  rather than `daemon/internal/store/conformance_rules_internal_test.go` (as
  named in #4219's pre-#4260 plan) because `4d0a51993` (#4260) added the
  `store_raw_mutation_tests` guard in `scripts/check-test-guards.py`, which
  allows raw `UPDATE` setup only in `_test.go` files whose production
  sibling is on the Tier A list (`daemon/internal/store/conformance.go`).

## Verification and Review

- **Refute-first mutation check:** Temporarily disabling
  `if !record.ConfigurationBound()` at
  `daemon/internal/store/conformance.go:317-321` caused
  `TestRequireHostVerificationConformantRefusesMigratedUnboundPass` to fail
  on both subcases: the bound caller digest fell through to
  `domain.ErrAdmissionConfigurationMismatch`, and the unbound caller digest
  (`domain.UnboundBackendConfigurationDigest`) admitted with `nil` and
  failed `ConformanceRefusal(nil)`. Reverting the mutation restored a clean
  diff on `daemon/internal/store/conformance.go` and a passing test.
- **Existing classification tests:** `TestHoldClassificationGolden`,
  `TestMutableAdmissionPolicyRefusalIsAHold`, and
  `TestHostVerificationAdmission` pass with no production edits.
- **Fresh-context review:** Independent read-only review over the revised
  diff reported no findings.

## Revisit When

Revisit this choice if a new caller checks only
`store.ErrBackendNotConformant` instead of `store.ConformanceRefusal` or the
full conformance sentinel set, or if `requireConformantDeclaration` stops
handling migrated `domain.UnboundBackendConfigurationDigest` rows.
