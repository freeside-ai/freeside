# Lift a Prior Build's Drain Before the Start Proof

A new build now lifts the previous build's update drain immediately before
its start's ward proof, instead of after composition (#3999). Chose this over
exempting the proof from the drain because the proof launches credentialed
containers, and the undo gate (`store.CheckUpdateUndo`) is safe only while
nothing launches before the new build's lifted row is recorded. The installer
also stops reporting success for an executing deployment unless the new
daemon executes too.

Why the old order failed:

- **Every drained update of an executing `prod` came up without execution.**
  `Start` composed the driver before it lifted the drain. Stock `prod` proves
  ward at every start, and that proof runs as daemon-owned work, which
  `BeginUnlessDraining` refuses while any drain is in force. Composition
  failed with `run ward conformance: an update drain is in force`, the
  driverless retry started the daemon and lifted the drain, and the installer
  saw a reachable daemon with a lifted drain and reported success. The #3208
  proof hit it on `7ba4e3958d8892e4c9abb75dea6563b5c63a6ddb`.

Rejected:

- **Exempting the start proof from the drain.** It would launch before the
  lifted row exists, so an undo could restore the old build after the new
  one had launched credentialed work, which is what the drain-log gate
  exists to rule out.
- **Deferring the proof to the conformance follower after startup.** The
  start's proof is also what decides whether the daemon composes a driver
  at all; moving it would change what a served daemon promises at start.
- **Lifting before all of composition.** It would lift before checks that
  can still fail without launching anything (settings, agent selection,
  review configuration), giving up rollback for failures that today restore
  the old build. Lifting at the proof gives up rollback only from the first
  launch on.

What this gives up:

- **One rollback case narrows.** A new daemon that begins its proof and then
  dies, or hits a hard error before it serves, has already lifted the drain,
  so the installer keeps the new build where it used to restore the old one.
  A composition failure after the proof ends as before, since the driverless
  start lifted the drain anyway.
- **The start proof now counts against the installer's reopen bound.** A
  proof longer than `FREESIDE_MAC_REOPEN_TIMEOUT` (300 seconds by default)
  makes the update read as failed, with the new build kept and started
  again. Nobody has measured the proof on the installed host.
- **A drain the starting build requested still refuses the proof**, as
  before, until `freesided drain -cancel`.

Refute-first findings (one fresh-context review of the change):

- **Confirmed, fixed:** a first install that drained an executing daemon
  running elsewhere took no checkpoint and skipped the execution check;
  that path now checks too.
- **Confirmed, allowed:** the wiring from `Start` through
  `ComposeClaudeWorkflow` to the proof has no Go test, since a real Claude
  composition can't reach the proof under test and no seam observes it.
  The regression test covers `liftThenProve` and the daemon-owned proof
  pass; the owner's first stock update covers the wiring.
- **Confirmed, pre-existing and out of scope:** a non-stock start with a
  configured cordon and no `-run-conformance` runs the cordon's pass during
  composition, before `Start`'s lift. Stock `prod` always proves ward
  first, so its lift precedes the cordon pass.
- **Disproved:** that anything launches before the lift on a stock start
  (only recovery, file reads, and GitHub reads run before the proof); that
  the installer can see a lifted drain while the proof still runs (the
  control routes register only after `Start` composes and lifts); and that
  reading the old daemon's execution status could migrate the database
  (with no daemon it opens the store with `store.OpenExisting`).

Revisit when the start proof regularly approaches the installer's reopen
bound, or when the undo gate stops depending on the lifted row preceding
every launch.
