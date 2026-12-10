# Prove Each Cordoned Launch in the Adapter's Conformance Record

Chose to give the adapter conformance record a runner class and a launch, and
to prove the Claude writer launch under the cordon as its own row, over
letting a warded proof cover a cordoned launch. A warded proof shows the
launch through the ward handoff; a cordoned launch takes other arguments,
another credential path, and another export, so a warded pass says nothing
about it (#4417, tracker #3462). This is the first unit toward
`devlog/2026-12-09-0934-cordon-every-role.md`, where every role runs under
the cordon; the specifier and review launches follow in #4419, #4420, and
#4422.

## The Record's Shape

- **One row per build, class, and launch.** A row is either a warded row that
  names no launch, as every row was before, or a `cordoned_host_process` row
  that names one launch stage. Chose a launch on the cordoned row over one
  cordoned row per build because the cordoned launches differ by stage and
  arrive in separate units; a row that named none would let the first proved
  launch cover the rest.
- **A stored row reads as warded.** The migration adds two columns whose
  defaults are the ward class and no launch. No stored row can read as
  covering a cordoned launch.
- **Each class reads only its own rows.** Admission asks the store for the
  newest row of the launch's proof class and launch. Chose a keyed read over
  "newest row for the build" so that a failed cordoned proof never holds
  warded work, and a newer warded pass never hides a failed cordoned one.
- **Uncordoned launches read the cordoned row.** The three uncordoned classes
  run the same launch path as the cordoned class with a wider rule file, so
  they map to the cordoned proof class. Chose that over a row per uncordoned
  class: the adapter's behavior doesn't depend on the rule file, and a proof
  per class would need a Simulator or desktop host at every start.
- **A cordoned launch doesn't require `route_store_contract`.** That
  capability is about the ward's store volumes, which a cordoned launch
  doesn't mount, so no cordoned proof can show it. The requirement is dropped
  when coverage is checked under the cordoned class, and the cordoned row
  never claims it. `LaunchSpec` and its digest are unchanged. Plan §5.4 says
  the record "proves the store contract too"; that sentence describes the
  warded row and was not edited here.
- **A missing row refuses under `agent_launch_coverage` for every class.** A
  warded launch with no row used to refuse under `agent_resolution`. One
  check now names every "this build isn't proved for this launch" refusal,
  and a later passing proof lifts it without a restart.

## The Proof

- **It runs the real cordoned path on one host.** The proof builds the
  launch with the provider's cordoned launch arguments, starts it through a
  host's cordon launcher, exports the run, and judges the export with the
  judge the warded proof uses. It takes no ward backend and no project
  image. It tries the daemon's own host first and then each named host in id
  order, and stops at the first that launches. Chose one host over a row per
  host: the row is about the adapter build, and each host's cordon has its
  own backend proof.
- **It holds no place on the host.** The proof is not an admitted run, so
  nothing places it: the host's cordoned count and the pressure hold don't
  apply to it.
  Chose that over reserving a place, which needs a store change outside this
  contract. The cost is one launch of at most three minutes beyond the count,
  at start and on a held retry.
- **A proof no host launched records nothing.** A host that refuses the
  launch, or that can't be asked whether the launch began, leaves the newest
  row as it was, and the proof is retried. Chose that over a failed row
  because a sleeping named host would otherwise revoke a standing pass and
  hold every cordoned writer on the hosts that work.
- **A host that can't be asked doesn't stop the proof.** Each host gets its
  own run id. When a launch fails and the host can't say whether it began,
  the proof keeps that run's recovery record and moves to the next host.
  The refute-first pass found the earlier shape, one run id for every host,
  stopped at the first unreachable host and never reached a working one.
- **It requires a completed session.** The warded judge grants
  `route_store_contract` only to a session that ended in success, and every
  warded launch needs that capability. A cordoned row can't claim it, so the
  cordoned judge refuses a session that errored or never finished outright.
- **Retries ride the adapter proof's schedule.** A proof that ran out its
  budget, launched nowhere, or left a run it couldn't release is retried
  after 5, 10, and 20 minutes, and a conformance pass that proves an image
  proves the launch again while its newest row isn't a full pass. Chose
  "only while held" for the pass over proving every pass: the cordoned proof
  doesn't depend on the image a pass proves, and each run spends the owner's
  subscription.
- **It settles apart from the image's pass.** The follower runs the held
  cordoned proof after an image's adapter proof and reads the two results
  separately: either one that settles rechecks the writer roles, either one
  that didn't finish schedules the retry, and a retry reruns the image's
  adapter proof only when that proof was the one left unfinished. Chose that
  over joining the two errors, which the pre-push review showed would let a
  cordoned retry hold warded writers and a cordoned failure fail an image's
  pass.
- **Recovery never revokes a later pass.** The daemon writes a recovery
  record before each launch. The next proof records a failure for a run a
  stopped daemon left, marks the record so the failure is written once, then
  ends and releases the run. The refute-first pass found that an unmarked
  record whose host stayed unreachable would write a new failure at every
  start, after a pass on another host.

## Refute-First Findings

- **Confirmed and fixed:** an unreachable first host blocked the proof on
  every other host; a kept recovery record re-revoked a later pass; a pass
  short of the writer's tools counted as standing, so a scheduled pass never
  proved it again.
- **Disproved by a check:** two proofs racing on one recovery directory. The
  follower runs every proof, retry, and scheduled pass under one lock, and
  the start proof runs before the follower exists.
- **Disproved by a check:** the recovery's delete reaching outside the
  daemon's directories. A record is acted on only when its seed is a direct
  child of the seed root with the proof's prefix and its run id is the one
  its invocation id derives.
- **Allowed by decision:** a stray or undecodable file in the recovery
  directory fails the proof loudly, as the warded proof's recovery does.
- **Allowed by decision:** a run stranded on a host the daemon no longer
  composes stays there; the daemon logs it and drops the record, because it
  has no way to reach that host.
- **Allowed by decision:** a pass that proves no image, because every
  re-proof failed, runs no cordoned proof either, as it runs no warded
  adapter proof. A held cordoned launch then waits for the next pass.

## Pre-Push Review Findings

Gemini 4 Neon reviewed the committed range in a fresh context.

- **Confirmed and fixed:** the cordoned judge ignored whether the session
  completed, so a session that errored after writing its files could pass.
- **Confirmed and fixed:** the cordoned proof's error was joined into the
  image's pass. A cordoned proof that had to be retried skipped the recheck
  that lifts a warded hold, and one the daemon couldn't run failed the
  image's pass and ended the warded retries.
- **Confirmed and fixed:** a start canceled during the proof read as a
  retry, so the start went on instead of stopping.
- **Confirmed and fixed:** a run stranded on a host that stopped answering
  was released only by the next proof, which never ran while another host's
  pass stood. Every pass and retry now runs the recovery, held or not.

A second round on the fixed revision found four more.

- **Confirmed and fixed:** a start whose proof no host could launch was
  never retried while an earlier start's pass stood, because the retry ran
  only a held proof. The proof now remembers that it didn't finish.
- **Confirmed and fixed:** the recovery's seed check compared the seed's
  parent lexically, so a record naming `<seed root>/link/../<seed>` passed
  it and the delete followed the link. The seed must now equal the absolute
  seed root joined with its own base name. This corrects the refute-first
  entry above, whose check missed the case; reaching it still takes a write
  to the daemon's state directory.
- **Confirmed and fixed:** a start without `-run-conformance` skipped the
  recovery, so an interrupted run stayed on its host. Every start that
  composes a cordon now recovers, as the warded proof's recovery does.
- **Confirmed and fixed:** a retry waiting on both proofs dropped the
  cordoned one when its image lost its published proof.
- **Allowed by decision:** a named host's tunnel starts with the daemon, so
  a daemon with only named hosts may miss the start proof and prove at the
  first retry, five minutes in. Chose that over a start that waits on a
  host that may be asleep.

A third round, after the rebase onto the execution-mode change (#4448),
found three.

- **Confirmed and fixed:** with two subscriptions, a first one that failed
  the proof was dropped when the second couldn't launch on any host, so an
  earlier pass stood over a failure the daemon had seen. The failure is now
  recorded before the retry is scheduled, as it already was when the second
  subscription ran out its budget.
- **Confirmed and fixed:** a start without `-run-conformance` wired no held
  proof into the conformance passes, so they proved images and the warded
  launch but never the cordoned one, and never retried a recovery whose
  host was unreachable at start. The passes now run it under either
  setting; only the start's own proof follows the flag.
- **Declined:** a failed warded proof holds cordoned writers too, through
  the writer-role gate. That gate's check is outside this unit (the issue's
  non-goals), it holds more work rather than less, and the cordoned row
  still decides a cordoned launch once the gate opens.

A fourth round found no blocker, which ended pre-push review.

- **Fixed:** a named host that never answered got a new recovery record
  and seed directory at every attempt, each dialed again by every later
  recovery. The proof now skips a host that still holds an earlier proof's
  unreleased run, so such a host keeps one record until it answers.

## Host Stand-In

The owner accepted fake-launcher and fixture tests as the stand-in for a
real cordoned proof on 2026-12-09, because the session's host has no
`container` CLI and no installed `prod`. The first real proof runs at the
next `prod` update. If the real CLI's export doesn't satisfy the judge, every
cordoned writer holds under `agent_launch_coverage` after that update, and
setting the project's `execution_mode` to `ward` is the way back.

Revisit when #4419, #4420, or #4422 need a second cordoned launch proved at
start: the start then runs one launch per stage, and holding a place or
sharing one run across launches becomes worth its cost.
