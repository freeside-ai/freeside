### Source devlog entry

devlog/2026-11-11-1630-settled-run-outcomes.md

### Objective

Let an abandoned run settle `abandoned` when one of its stage attempts was reported unknown or lost after its workflow episode closed. Today such a run reads `pending` forever: its last invocation observation still says `running` or `pending`, and nothing records a newer one.

`collectClosedRun` (`daemon/internal/engine/task_abandonment.go`) skips an attempt whose `collectWorkflowTerminal` returns `exec.ErrUnknownInvocation` or `ErrInvocationLost` ("absence is neither successful cancellation nor completion"). It writes no observation, so the settlement's in-flight wait from #3043 (`domain.SettleRunConclusion`, `attemptInFlight`) keeps waiting.

### Non-goals

- Changing what abandonment does to a provider execution, or certifying quiescence.
- Changing the milestone conclusion (`domain.ConcludeRun`) or any Tier A gate.
- Review invocations, which #3043 already excludes from the wait.

### Affected interfaces/contracts

None expected. A new observed status or record shape would make this a contract unit; prefer recording the existing `gone` status, if its meaning fits.

### Acceptance

- [ ] An abandoned run whose stage attempt the provider reports unknown or lost after closure concludes `abandoned`, final, in `inspect task`, the follow snapshot, and the run API, without waiting for an observation that never comes.
- [ ] A stage attempt still running after closure keeps the run pending, as now.
- [ ] Tests cover both cases.

### Scope / declared paths

`daemon/` only: `daemon/internal/engine/task_abandonment.go` (or the store record it writes) and its tests; `daemon/internal/domain/observation.go` only if the wait's rule must change.

### Dependencies

starts-after: #3043

