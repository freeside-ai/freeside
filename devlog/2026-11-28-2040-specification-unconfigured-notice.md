# An Engine Without the Specification Workflow Raises a Notice, Not a Hold

#1646 replaces the quiet skip in `dispatchPendingInvocations` when
`e.specification == nil` with one `execution_failure` attention item on the
waiting run. The item explains why a specification intent, or a
specification-discussion intent that a daemon with agent execution already
queued, waits. A daemon configured with `WithSpecification` supersedes it when
it takes up the waiting work.

## Chose an Attention Notice Over a New Hold Reason

Chose the engine's existing per-run quarantine notice over a new
`RunHoldReason` because no existing hold reason fits and a new one requires a
contract change for a demo-only lane. The owner accepted this on 2026-11-26.

- **No existing `RunHoldReason` fits.** `attended_mode_active` would be false
  because specification runs in attended mode. `admission_policy_refused` would
  need a new `AdmissionCheck`, which is also a contract change.
- **A new hold reason is wide contract work.** Adding one touches the domain
  enum, the API schema, and the app for a state only `-driver fake` reaches.
- **The quarantine notice already exists.** `recordProductionQuarantine` and
  `releaseProductionQuarantine` already converge on one open
  `execution_failure` item per run and supersede it once the condition clears,
  with no contract or schema change.

Only the `-driver fake` demo lane (`daemoncompose.ComposeFakeWorkflow`) builds
an engine without `WithSpecification` today. Both the Claude and scenario
compositions always wire it, and a driverless daemon builds no engine at all
and shows `execution_not_configured` in its inbox.

## Tier A Scope and Fixed-Text Matching

This unit is Tier A by path because it adds one branch to
`productionQuarantineNoticeFor` in
`daemon/internal/engine/production_workflow.go`. Chose to match the fixed
reason string (`reason == specificationUnconfiguredReason`) over accepting any
non-empty reason (`reason != ""`). The notice carries no per-invocation
details, so fixed-text matching keeps `releaseProductionQuarantine` from
superseding an unrelated item placed under the same prefix.

## Stopped Tasks Get No Notice

A stopped task gets no unconfigured notice, and an open notice is retired by
supersession when a dispatch pass reaches the still-pending intent. The
cancellation fence keeps a stopped task's intent from ever dispatching on a
daemon with agent execution, so a notice saying the work starts by itself
would be false. Because a fake daemon cannot prove Stop and records
`failed_to_stop` without closing the workflow, leaving the notice active
would also open another card after every Stop. Review found this edge case
and narrowed the issue's "any pending intent" acceptance accordingly.

## Accepted Tradeoffs

- **Stale notice when dispatch does not reach the intent.** Chose not to raise
  or retire the unconfigured notice inside the `held` branch of
  `dispatchPendingInvocations`, which already records the operating gate's
  typed hold on each pending run. The same temporary staleness follows from
  any configured pass that stops before reaching the entry (such as a
  pass-ending admission hold or startup discovery holding dispatch). A later
  configured pass that reaches the still-pending entry retires the notice. The
  staleness is permanent when another path ends the intent first: the
  collector accepts a specification-discussion reply, the collector records a
  specification failure, or a confirmed Stop's `retireStoppedInvocations` runs
  before dispatch (a confirmed Stop does not close the workflow). That
  permanent case needs a database that moves from a real daemon to a fake one
  and back, with an attempt recorded and its intent still pending. Accepted
  here because closing it means releasing the notice at the collector and Stop
  sites, outside this unit's paths. Follow-up: #3823.
- **Replaceable under `--replace`.** Because the notice is an
  `execution_failure` item, `freesided submit` treats the waiting task as
  replaceable with `--replace`, as it does for every quarantine notice.

## Refuted or Declined Claims

- **Release concludes the wrong item: disproved.** The release matches the
  exact prefix and the fixed text, and no reader mistakes the item for a
  retryable failure card: the prefix is outside
  `HasExecutionFailureItemPrefix`.
- **An engine without the workflow dereferences it: disproved.** Neither
  loader reads `e.specification`, and the discussion lane's later use sits
  below the new `continue`.
- **A marker that stops authenticating strands an open notice: declined.**
  The run then also carries the marker-quarantine item, and damaging a
  stored marker fails the outbox digest check first, so no reachable
  trigger was shown.

Revisit when a composition other than the fake lane can run without the
workflow, or a hold reason that fits lands.
