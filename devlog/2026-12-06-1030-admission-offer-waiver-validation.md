# Admission Offer Waiver Validation

## Bottom Line

Chose to compare `BackupEncryptionWaiver` by value across every offer in
`AdmissionOffers.validate` (`daemon/internal/store/cordoned_launch_cap.go`)
rather than looping over `offers.Admissions` in each write in
`daemon/internal/store/execution.go`. Mixed-waiver offer sets now fail with
`store.ErrInvalidAdmissionOffers` in both
`WriteTx.RecordExecutionAdmissionReserving` and
`WriteTx.SupersedeUnstartedExecutionAdmission`, while offer sets carrying
identical non-nil waivers (including at distinct pointers) continue to fail
with `domain.ErrBackupEncryptionWaiverUnsupported`. Triggered by #4220
(originating in `devlog/2026-12-06-0123-credential-admission-comment-audit.md`)
and mandatory as Tier A work adding refusal tests for the admission-write
gates in `daemon/internal/store/execution.go`.

## Decisions

- **Chose `AdmissionOffers.validate` over per-write loops in `execution.go`.**
  `AdmissionOffers.validate` is the single structural gate that requires
  every offer in a multi-host set to represent the same admission across
  hosts (`InvocationID`, `RunID`, `StageID`, `AttemptID`, `Backend`,
  `OperatingMode`, and `Base`). Checking `BackupEncryptionWaiver` there
  closes the gap for both admission writes and any future consumer of
  `AdmissionOffers`, and keeps `offers.Admissions[0]` representative of
  every offer's waiver without duplicating loops in `execution.go`.
  No caller switches on `domain.ErrBackupEncryptionWaiverUnsupported` from
  admission writes, so returning `store.ErrInvalidAdmissionOffers` on a
  mixed offer set while keeping `domain.ErrBackupEncryptionWaiverUnsupported`
  for uniform non-nil waivers preserves caller behavior and distinguishes a
  malformed offer set from a retired waiver.
- **Chose value equality (`*a == *b`) over pointer equality.**
  `domain.NewExecutionAdmission` clones `BackupEncryptionWaiver` into a fresh
  pointer per offer, so distinct offers constructed from the same waiver
  always hold distinct pointers. Pointer comparison would misclassify
  uniform non-nil offers as `store.ErrInvalidAdmissionOffers` instead of
  `domain.ErrBackupEncryptionWaiverUnsupported`. Using `*a == *b` after nil
  handling compares all fields of `domain.BackupEncryptionWaiver`
  (`RepositoryID` and `Reason`) and fails to compile if a non-comparable
  field is ever added.

## Refute-First Review

- **Bypass via later offer selected by placement (confirmed before fix,
  disproved after fix).** Before the change, multi-host cordoned offers with
  a nil waiver on `domain.DaemonHostID` (under memory pressure) and a
  non-nil waiver on `"a-studio"` bypassed the `offers.Admissions[0]` check
  and persisted or superseded onto the waiver-bearing `"a-studio"` admission.
  Regression tests in `daemon/internal/store/execution_test.go`,
  `daemon/internal/store/execution_supersede_test.go`, and
  `daemon/internal/store/cordoned_launch_cap_internal_test.go` verify the
  refusal and unchanged store state.
- **Unvalidated `placeAdmission` or sibling offer paths (disproved by
  check).** Audited all callers of `placeAdmission` across `daemon/`: the
  only production callers are `RecordExecutionAdmissionReserving` and
  `SupersedeUnstartedExecutionAdmission`, both of which run
  `offers.validate()` and reject non-nil `offers.Admissions[0].BackupEncryptionWaiver`
  before `placeAdmission` and before replay matching. Sibling
  `CordonedCheckOffers` (`daemon/internal/store/cordoned_check.go`) carries
  no `BackupEncryptionWaiver` field.
- **Other `ExecutionAdmission` fields not compared in `validate` (allowed by
  explicit decision).** Issue #4220 explicitly excludes widening
  `AdmissionOffers.validate` to additional fields or changing
  `placeAdmission`; downstream admission gates (`requireAdmissionGates` and
  `requireNewAdmissionGates`) run on the selected offer rather than
  `offers.Admissions[0]`.
- **Fresh-context review.** A read-only review of the saved diff returned no
  findings.

## Revisit When

- The retired `BackupEncryptionWaiver` field and
  `domain.ErrBackupEncryptionWaiverUnsupported` are removed from
  `domain.ExecutionAdmission` (see #4217).
- A caller needs mixed-waiver offer sets to return
  `domain.ErrBackupEncryptionWaiverUnsupported` instead of
  `store.ErrInvalidAdmissionOffers`.
