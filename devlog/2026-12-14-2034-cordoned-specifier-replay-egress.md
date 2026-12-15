# A Recorded Specification Admission's Egress Is Checked Against Its Runner Class

A cordoned specifier is admitted with `host_open` (#4508), but the pass that
replays its recorded admission still required `provider_only`, so every
cordoned specification was quarantined one pass after admission and never
started (#4752, found live in #4617). The specification discussion had the
same check and failed the whole pass. Both replay checks now share one rule in
`daemon/internal/engine/specification_egress.go`: a `cordoned_host_process`
admission must carry `host_open`, a class that doesn't run under a cordon (the
ward) must carry `provider_only`, and every other class is refused.

## Choices

- **Keyed on runner class, not a wider allow-list.** Chose "the egress this
  class is admitted under" over relaxing the check to "`provider_only` or
  `host_open`", because the wider list would let a ward specifier's recorded
  admission start with host-open egress if one were ever recorded. The domain
  refuses that pairing today (`validateEgressClass`), but the replay check is
  the gate that decides which egress a specifier starts under, so it states
  the pairing itself rather than leaning on a rule written for another
  purpose. Among the pairings the domain accepts, the new rule admits the
  old ones plus exactly one, `cordoned_host_process` with `host_open`.
- **Uncordoned classes stay refused.** A specifier never runs on an
  uncordoned class, so the rule refuses them outright. A recorded
  uncordoned specification admission isn't reachable today: the store pins
  every specification offer to the daemon's host, and the domain refuses an
  uncordoned class there. The test covers the reachable mismatch, a ward
  admission with an egress other than `provider_only`.
- **In the engine, not a domain helper.** The rule is private to the engine's
  replay path. A domain helper would change a shared package and need its own
  `kind:contract` unit for a rule with one caller.
- **Tier A.** The rule decides which egress a recorded admission may start
  under, which is runner capability and egress, so the file joins the Tier A
  list.
- **The discussion keeps its hard refusal.** A refused discussion admission
  still fails the pass with `ErrCapabilityRefused` rather than being
  quarantined; changing that is outside this fix.

## Why Tests Missed It

The cordoned specifier tests ran without a start-authority check, so the
first start wasn't deferred and the replay never ran. `prod` composes that
check. The new tests set one, and hold the daemon's database lock as `prod`
does, since replaying a marker already reserved for dispatch requires it.

## Refute Pass

- **No pairing passes that shouldn't: disproved by a check.** The rule's two
  accepted pairings are a subset of both `validateEgressClass` and the stage
  driver's `egressFitsClass`; an unknown backend string still needs
  `provider_only`. Mutating the rule to always accept fails the ward test;
  restoring the old rule fails both cordoned tests.
- **Readmission bypasses the rule: allowed.** A stale recorded admission can
  be replaced in the same pass by a fresh one that this rule never reads.
  The fresh one's egress comes from the same class choice at admission, so
  nothing passes today, and the gap predates this change.
- **The real cordon driver isn't exercised: allowed.** The engine tests use
  the fake driver. The live check is #4607's resubmitted proof on `prod`.

## Split Out

Closing a workflow leaves a never-launched daemon-host cordoned attempt with
an open admission and no outcome, holding one of the daemon host's cordoned
places. That cleanup path is separate from this replay check, so it went to
its own issue. Follow-up: #4753.

Revisit when a specifier can run on a class other than the ward or the daemon
host's cordon.
