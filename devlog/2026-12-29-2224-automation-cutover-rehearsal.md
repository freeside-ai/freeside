# Rehearse the Cutover Against Pinned Skills

For #5095, two offline tests rehearse handing landing and merge cleanup to
the daemon and back. Both duties stay with the standalone skills. The
implementer made these choices from the issue's contract, which the owner set.

- **Chose to run the real skill scripts over copying them.** A copy could
  agree with Freeside while the installed scripts did something else. The test
  reads one pinned free-skills commit out of a local clone, so the result
  names exactly what ran.
- **Chose an opt-in skill rehearsal over a CI one,** because CI has no clone
  of the other repository, and fetching one would tie every PR to its
  availability. The cost is that it can go stale unnoticed. #5097 therefore
  reruns it on the prepared build and records the commit.
- **Chose separate sources for the authority's answer and the forge's facts.**
  A single helper that supplied both would let a missing check pass. The
  fixture's authority signs what it's told, and the daemon reads labels, heads,
  and merges from the fixture forge.
- **Chose to keep the fixer sessions as PR evidence over a committed test.**
  They depend on a model, so they'd make a poor gate.

## Accepted Differences

Both sides stay as they are. The runbook lists the full set
(`docs/production-walkthrough.md`, Where The Skills And Freeside Differ).

- **Permission to re-approve.** The installed fixer takes the owner's own
  request to fix hand-backs as permission unless they opt out. Freeside also
  requires evidence of an explicit direction, as plan §5.20 says. The stricter
  side decides what lands, so the gap can delay a PR but can't land one.
- **Label swap.** GitHub offers no label edit tied to a head. The fixer undoes
  a swap when the head moved, which leaves `approved` on the wrong head for a
  moment. Freeside refuses a restoration without proof of order.
- **Stacked children.** The standalone refresh never lists one as startable.
  Freeside lists it after it has retargeted the child, which the script
  doesn't do. The comparison of tracker text uses `starts-after` units only.

## Findings

- **Confirmed.** All three fixer sessions reported that the Landing Record
  forbids agents from adding `approved`, and two added it anyway because the
  owner's request asked for it. The runbook makes this an owner decision for
  #5096.
- **Confirmed.** The digest `read-prod.py` reports covers the unsigned daemon,
  and the consent pins the signed file. Copying one into the other would hold
  admission. The runbook says which to use.
- **Confirmed.** Production has no authority service, approval witness, or
  enabled host maintenance, and `main` has no rule that limits the App to one
  base. The runbook lists these as blockers.
- **Confirmed.** An independent review found that the test of a withdrawn
  approval passed for the wrong reason. The fixture calls the landing step
  directly, so a missing piece of evidence refused the PR before anything read
  its label. The tests now ask the production selection gate, require it to
  accept each live approval first, and withdraw a restored approval during the
  merge while its evidence is still valid. A second round found the same flaw
  in the fix: the fixture forge named a fixed labeler, so the gate refused the
  wrong person. It now reads the labeler from the PR's history.
- **Confirmed.** The same review found that the readiness comparison skipped
  itself on a supported Mac unless `DAEMON_TEST_SANDBOX=0` was set. It now
  skips only where the evaluator can't run.
- **Confirmed.** Later rounds found that the runbook's prose didn't follow the
  order the rehearsal runs. It expected admission before an assignment is
  published, allowed no denials though `retry_ci` is always denied, paused
  only the failing duty, and read the status scripts after the transfer. The
  daemon would have refused each step, some of them after the assignment had
  changed. It also didn't say that `prod` must be executing, or how to back
  out of a switch that fails its last check. The steps now follow
  `checkInstall` and `AutomationHandover.Transfer`. A scratch test ran the
  backed-out switch: the kept duty resumed, and a later switch was refused
  only without the handover in between.
- **Disproved.** Breaking a guard by hand could go unnoticed. Removing the
  drain check, the retained role's pause, the shared generation check, the
  single-writer check, or any part of the restoration evidence failed a test.
- **Allowed.** Removing one of five other guards changed no result, because a
  second production layer still refused: transferring a running role,
  resending after a lost reply, a paused role sending, the repair slot check
  on an event, and readiness after a push.

Revisit when the assignment format changes, when the pinned skills change
their stop codes or fixer rule, or when the owner changes who may re-approve.
