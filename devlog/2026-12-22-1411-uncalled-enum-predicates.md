# Remove the Uncalled Enum Predicates

For #4286, chose to delete the 28 enum `valid()` methods in
`daemon/internal/domain` that no production code calls over wiring any of
them into a `Validate` or constructor. Tracing each type's values found no
missing refusal, so a wired-in predicate would repeat a check or weaken one.

## Why No Type Needs Its Predicate

**A stricter check already refuses a bad value.** Set membership would add
nothing to these:

- `CommandKind`: the signet handler's switch answers 400 for an unknown
  kind, and the stored receipt decoder refuses one. An empty kind still
  means a decision, which the predicate would have refused.
- `ConnectionMode`: `HostFacts.validate` checks `AllConnectionModes`.
- `ProjectReadinessCheck`: each result must equal the registered check at
  its position, on write and on decode.
- `RetryOutlook`: a stored value must equal the one derived from the
  failure's other facts.
- `ScreeningVerdict`: anything but `passed` is refused; the predicate would
  accept `rejected`.
- `SessionState`: `SessionComparison.Decide` errors on an unknown state.
- `SupersessionKind`: `BlockingSupersession.Validate` dispatches on it and
  refuses the rest.
- `VendorInstructionDelivery`: `ValidateVendorInstructionBinding` accepts
  only listed vendor and delivery pairs.

**The daemon produces the value, and no untrusted input supplies it.** The
other 20 are results of the daemon's own functions or constants it puts in a
response. No request or stored row carries one. `freesided inspect` reads
some of them back over the daemon's control socket, only to print them:
`ClosureHold`, `ClosureItem`, `ClosureReference`,
`CommandRequestRejectionReason`, `DaemonFeature`, `FailureDisposition`,
`InvocationLiveness`, `IssueCommentWorkflowChange`, `LaunchShape`,
`ReviewContentKind`, `ReviewEvidenceAvailability`, `ReviewProgressState`,
`ReviewSourceKind`, `ReviewSubjectKind`, `RunTimeClass`, `TaskLifecycle`,
`TaskRunRole`, `UnattendedAdmission`, `UnattendedStopKind`, and
`WorkflowPolicyOrigin`.

## Why the Test Went Too

`TestUncalledEnumValidPredicates` existed to keep golangci-lint's `unused`
check quiet about predicates #4244 couldn't delete. Its generic helper hid
more than it listed: with a type constraint that includes `valid() bool`,
`unused` reported no string enum's predicate. `SessionState` was uncalled
and absent from the test, and lint named it only once the helper was gone.
A predicate added later without a caller now fails lint.

The convention in `daemon/internal/domain/doc.go` and `AGENTS.md` still asks
for a `valid()` predicate on every enum. Changing it was out of scope, so
these 28 types depart from it.

## Refutation Checks

- Disproved by tracing every field, conversion, and decode of the 28 types,
  and again by a fresh-context reviewer: one of these values can arrive from
  a client request, a stored row, agent output, or a provider response and
  be trusted without a check at least as strict as set membership.
- Disproved by the build, vet, and lint: something still needed a deleted
  method. The domain package has no build-tagged files and looks up no
  method by reflection.

Revisit when one of the 20 daemon-produced types starts being decoded from a
request, a stored row, a provider response, or agent output: that boundary
needs a check, and a predicate is then the ordinary one.
