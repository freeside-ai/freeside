# Measuring Unattended Availability From Retained Records

Freeside now reports how long it could not admit unattended work and how
often an operator had to repair it (#4834): `freesided inspect availability`
and `scripts/check-unattended-recovery.sh`. The report is advisory (Tier C)
and the exercise runs only fixtures. This note records the measurement
choices, what the records cannot show, and the baseline's findings.

## Measure From What the Store Already Keeps

Chose to reconstruct availability from existing records (system-health
items and their conclusions, stop and drain transitions, settings
revisions, run holds, admissions, and task submissions) over adding an
availability ledger first, because the question was what the tested
revision already does, and a new table would start empty. The cost is that
some answers are unknowable, and the report says so on every run rather
than guessing.

- **Global time comes only from blocking health items.** A blocking
  system-health item stops all unattended admission, so its interval is
  global downtime. Advisory host items never add to it: another host may
  have kept working. A blocking item that current policy may supersede,
  such as a waived backup check, is reported apart as conditional time,
  because the records don't say whether the waiver applied at the time.
- **Busy is not lost.** Loss of every eligible host needs every host on a
  current hold to carry a condition that closes every launch; a full or
  memory-pressed pool is saturation, not an outage. Chose to report that
  loss as seen at the hold's last observation, with no duration, because a
  hold keeps its first-observed time while its host conditions change, so
  the wait can include time when the hosts were only busy. An attempt
  already bound to a host may be held on that host alone, so the loss is
  that run's, not the fleet's.
- **A hold on one run isn't global time.** A project that isn't ready holds
  every launch it has, with only an advisory notice, so the daemon can admit
  nothing while no blocking item exists. The report lists those holds by
  reason and denies `uninterrupted_as_recorded`. Chose not to add them to
  unavailable time, because the records don't show whether another project
  could still have been served. The store keeps a hold open after its
  task is stopped, abandoned, or completed, so the report ends the wait
  there; otherwise one stopped task would deny every later window.
- **Planned stops are subtracted, not counted.** Operator stops, execution
  pauses, disabled execution, update drains, start-up checks, and the
  deliberate driverless states are excluded and reported apart, so a pause
  inside an outage shortens it and never doubles it. A pause lasts until an
  operator ends it: `released` means the daemon gave up the App authority,
  and the pause is still in force. Disabled execution counts from the start
  that finds it off, because the daemon keeps running agents until then.
- **A start that died isn't a planned start-up check.** Its card stays open
  until the next start, so excluding it would hide hours of an outage as
  planned time. Its time is reported apart, and it denies
  `uninterrupted_as_recorded`.
- **One incident per continuing cause.** Repeated checks and replacement
  cards for one scope and cause join one incident, by successor link, by
  overlap, or across one start's checks. A start that runs agents closes
  the old card before its checks and raises the new one during them, so a
  card re-raised on each start counts once.
- **Repairs need a link.** A repair is an operator instance-settings
  write, outside the pause and execution sections, made while a global
  incident was open; revisions written at one instant are one action.
  Resume Unattended on an incident's own card, such as a durable stop, is a
  repair too, because admission reopens only when an operator does it.
  Chose that narrow rule over counting every operator action, because
  approvals, planned stops, and pause and resume pairs are not repairs
  of an avoidable fault, and a host asleep for days would otherwise turn
  any unrelated settings change into a repair. The link is by time, so an
  unrelated write during an outage still counts. The rate is per 100
  submissions and `null` with none.
- **Recovery needs evidence of progress.** Chose to require that the
  daemon cleared the incident with no linked repair and no start during
  it, and that a task submitted in the window and never admitted before
  then got its first admission, unattended. A task already running may
  have had nothing held, so it proves nothing. Any start or recorded
  operator action (a resume, a lifted update drain, a settings write, a
  trust-profile activation, a new credential generation) between the
  incident's start and that admission ends the credit, and so does another
  open global incident, because each may be what let the work move. Chose
  to ignore who wrote the record over telling operators from the daemon,
  so the report undercounts rather than credits a repair. A host incident
  never earns it: no record ties a task's progress to that host, and a
  host is often repaired on the host. A daemon conclusion alone is
  `cleared_unverified`: a cleared card does not show that work moved.

## What the Records Cannot Show

These gaps appear in every report's `coverage.gaps`. Closing any of them
needs a new record, which is a contract change of its own, not this unit:

- **Process downtime.** Nothing records when the daemon process was not
  running, so time between a stop and the next start is invisible unless a
  health item spanned it.
- **Who restarted it.** A start-up check closes the previous start's
  failure before success, so a restart and an automatic retry look alike;
  the report calls an incident with a start inside it `restarted`. Only a
  start closes an execution-configuration card, so those always read that
  way. That includes `prod`'s own restart once a missing container CLI returns
  (#4832): its last recheck is kept in memory only. Chose to keep it
  `restarted` over calling it an automatic recovery, because an operator
  may have restarted the daemon during the same wait, and a new start or
  silence about operators proves no recovery. So the report undercounts
  these recoveries.
- **Acknowledgements.** Acknowledging a card ends nothing and records no
  time, so the report can't place one in a window and doesn't count them.
- **Eligible hosts over a whole wait.** A hold keeps only its latest host
  detail, a closed hold span keeps none, and a cleared host condition leaves
  no row, so every wait for a cordoned launch is `unknown_scope`, and only a
  current hold's last observation can show that a run lost every host it
  could use.
- **A start on an earlier admission.** A held attempt that starts again
  under the admission it already had writes no new one, so that recovery
  reads `cleared_unverified`.
- **Other operator actions.** Reinstalling a tool or signing in at a host
  leaves no record, and the report doesn't read every record there is,
  such as Run Doctor or a decision on a task's own card. So an automatic
  recovery means no action the report reads was recorded, not that none
  happened.
- **A stale rig lease.** A production rig lease counts as a deliberate stop.
  The card can't tell a live lease from a stale one that needs `freesided
  rig recover`, so a stale one hides as excluded time.
- **A resume that changed nothing.** An execution resume with no pause in
  force appends no settings revision, so it cannot be counted.

## Baseline Findings

The fixture run on 2026-12-16 (`main` at `fb84effc6` plus this unit) found
one scenario that still needs an operator:

- **An agent CLI that is missing or changed, with no approved bytes left,
  fails the cordon's proof** until the operator runs `freesided settings
  refresh-cordon` or restores the approved build. A vendor that only removes
  its copy leaves the retained approved Claude (#4830) and Codex (#4813)
  builds in place. The fixture checks the builds, not a launch from one.

A first run, at `2d6a635b8`, also found that a host tool restored after a
failed start check stayed refused until the next start. #4832 fixed that
for a missing container CLI, so `restored_tool` now retries unaided. Any
other failed host check, such as a container CLI that isn't executable,
still waits for `freesided execution resume`. The fixture has no real
container system, so it ends refused by the next start check: it shows the
daemon starting again, but neither execution coming back on nor a queued
task being admitted.

A held attempt recovers on its own when its host's condition clears, or
moves to a healthy host, and nothing dispatches under an operator stop
even after the fault clears. The fixture clears the host's condition in
the store, so it doesn't show the daemon noticing the host's return. No
scenario yet runs an unrelated control task beside the faulted one, so the
baseline doesn't show that unaffected work kept moving (Follow-up: #4836).
The table and rerun commands are in `daemon/README.md` (Measure Unattended
Availability).

Revisit when a record of daemon starts and what triggered them exists: it
changes which outcomes the report can prove.
