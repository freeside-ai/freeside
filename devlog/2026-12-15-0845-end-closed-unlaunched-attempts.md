# A Closed Workflow's Unlaunched Attempt Ends on Every Host

Closing a workflow ended an attempt that never launched only when it ran off
the daemon's host or needed the Simulator, so an unlaunched attempt on the
daemon's host kept its usage-pool slot and its cordoned place forever (#4753,
found live on `prod` when `task-3TB4OBXFRKP7IWDV7I5DBN65BQ` was abandoned and
its leaked admission filled pool `identity:claude-ig`). The closure path now
ends such an attempt on any host, and a sweep in the engine's pass ends one
whose intent closure already retired. Both record the canceled outcome
"Stopped before it launched.", which every slot and place count reads as
terminal. The decisions live in `daemon/internal/engine/closed_workflow_launch.go`.

## Choices

- **The daemon's host isn't excluded.** The exclusion was the scope of the
  two earlier fixes (Simulator in `0694547d1`, named hosts in `a5d9a4157`),
  not a rule. Nothing depends on it: the only production driver that answers
  `exec.ErrUnknownInvocation` is `stage.Driver`, and it answers so only when
  no intent file exists for the invocation's provider run. It writes that
  file before it launches, on every host, and never deletes one; a
  quarantined intent stays in place and answers running. So "unknown" means
  the driver never began a launch. The fake driver a test or scenario daemon
  composes (`fake.StageDriver`, alone or under `scenarioStageDriver`) answers
  unknown for any invocation it holds no session for; it records the session
  when `Start` runs and, with a directory, persists and restores it, so it
  keeps the same meaning.
- **The sweep runs only in the pass.** Only the pass calls `Start`, and it
  holds the reconcile lock while it does, so inside the pass no start is in
  flight when the sweep asks the driver. The off-pass caller would race a
  start, so it neither ends an unstarted launch on the closure path nor runs
  the sweep.
- **The sweep reads one store query.** Chose one read that lists dispatched
  admissions with nothing recorded after admission (export, outcome, export
  rejection, or import start) and no `invocation_started` milestone, over
  walking every closure's runs and their attempts. The query scans the
  admissions on every pass that has a closure, with an index lookup per
  exclusion, which is cheap at today's scale. What it returns, and so the
  driver calls and writes that follow, tracks attempts left open by the
  store's record, not history; in steady state it returns none.
- **A started milestone keeps an attempt out without asking the driver.**
  The engine writes `invocation_started` in the same write that marks the
  intent dispatched after `Start` returns, so an attempt with it began a
  launch. Without that filter the sweep asked the driver about every
  launched attempt of a closed workflow on every pass, which
  `TestClosedRunReplyLandsBeforeSettling` caught as extra driver calls on an
  idle pass. Leaving an attempt out is the safe direction: at worst it keeps
  its slot, as before this change.
- **Every gate is re-checked in the write.** The write re-reads the
  admission and requires the same admission ID, a closed workflow, and the
  attempt still in the query's result, so a start, record, or readmission
  that lands between the driver's answer and the write wins.
- **A deleted task's admissions are left alone.** `RequireRunWorkflowOpen`
  answers a deleted task first, and the sweep skips it; that cleanup is out
  of scope.

## Refute-First Record

- **Ending a launched attempt:** disproved by a trace. `stage.Driver.Inspect`
  reaches `exec.ErrUnknownInvocation` only through `loadIntentRegatedForRunID`
  finding no intent file (`daemon/internal/exec/stage/state.go`), and
  `saveIntent` writes it before launch. No other composed `StageDriver`
  produces the answer except the fake one above, which keeps the same
  meaning.
- **A start racing the sweep:** disproved by a trace. `Reconcile` holds
  `reconcileMu` for the whole pass, and `startRecorded` is reached only from
  the pass's dispatch.
- **Extra driver calls on idle passes:** confirmed by
  `TestClosedRunReplyLandsBeforeSettling`, fixed by the started-milestone
  filter above.

Revisit when a `StageDriver` that can forget an invocation it launched, or a
second caller of `Start` outside the pass, is composed into the daemon, or
when the admissions scan shows up in a pass's cost.
