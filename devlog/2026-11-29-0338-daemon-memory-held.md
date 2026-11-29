# Alert on Kept Daemon Memory and Release It by Proof

Work unit: #3227 (Tier A by category: destructive cleanup). A build
reservation's proof stops the builder VM and force-deletes every container
with the reservation's label, and this unit lets the operator run it while
the daemon works. It builds on
`devlog/2026-11-15-1428-daemon-reservation-order.md`.

## Decisions

- **File the alert in `DaemonReservation.Release`.** Chose the one function
  every keeping and releasing path already calls over a filing at each site,
  because a new site then can't forget it. The release write concludes the
  item, so an open item always names a reservation that is still held.
- **One item per keep, not per id.** An item counts for a reservation only
  when it was created at or after the reservation's `reserved_at`. The fixed
  `image-registry-<port>` id therefore alerts again after it is released and
  reserved again, and an acknowledged item still stops a second one.
- **No force flag.** Chose re-proving only over an operator override such as
  `release-verification-memory -command-gone`. Every daemon kind has a proof
  the daemon can run again, and a release without proof would overcommit the
  budget.
- **The command takes left reservations plus every open registry.** Chose a
  second listing (`ListReleasable`) over the plan's `ListLeft`. A registry
  outlives the build that reserved it, so the process that built it keeps
  its id in the `held` set, and `ListLeft` would hide it from the command
  for the daemon's whole life. Builds reserve and start a registry only
  while they hold the build gate, so the command proves and releases one
  while it holds that gate exclusively. Every other kind keeps the
  `ListLeft` filter.
- **A proof that ran to completion alerts, even after a cancellation.**
  `Release` files nothing when its context is canceled, because that proof
  may have been cut short. Reserved work (`daemonWorkRunner.reserved`) runs
  its proof uncanceled, so it hands `Release` the uncanceled context.
  Otherwise a task Stop during a judgment credential read would keep memory
  with no alert while the daemon runs on. `RunBuild` (#3839) does the same:
  the builder proves its containers gone uncanceled, and an operator who
  interrupts `freesided onboard` cancels only that request.

## Adjustments For Current Code

The plan was written against `c370f2555`. Two later changes moved what it
relied on:

- **The build gate counts slots.** It now admits several builds, so one free
  slot no longer means no build runs. The re-proof takes every slot at once,
  refuses as busy when any is held or waited for, and fails closed on a nil
  rebuild.
- **The builder VM has a host-wide turn.** Stopping it waits for a build in
  another process. The command's build re-proof reports busy instead of
  waiting. It neither releases nor alerts on that outcome, since nothing was
  proved. A registry's proof never stops the builder, so it needs only the
  gate.

Revisit when a daemon build can start a registry without holding the build
gate, or when a daemon kind is added whose proof the daemon can't run again.

## Refute-First Findings

An author's refutation pass, a mutation run over each gate, and three
fresh-context reviews tried to prove the change wrong before push. The last
review, on the final code, found nothing.

**Confirmed, fixed:**

- The exclusive gate ran its function when no rebuild was composed.
- `internal/engine/daemon_memory.go` decides which ids reach `RecoverBuild`
  and was missing from the Tier A list.
- The command couldn't reach a registry this process had reserved.
- An explicitly empty `-reservation` released everything, as if the flag
  were absent.
- The README said a held builder turn made a registry's re-proof busy.
- Work canceled while the daemon ran on kept memory with no alert.

**Confirmed, allowed:**

- A build whose registry deletion fails keeps the registry's reservation
  without an item. The build itself fails visibly, the kept path is not one
  the contract lists, and the command can now release it.
- An upkeep build or a sweep canceled by shutdown files nothing even if its
  proof had already failed. The next start proves it.
- `RecoverLeftBuild` passing the builder-turn callback has no test. Its
  effect shows only inside `internal/projectimage`, outside this unit; the
  busy outcome that callback produces is tested.

**Declined:** a store error partway through drops the report of rows already
released (a rerun shows the state, and no reservation is lost); a repeated
keep commits an empty revision (the rate is one per sweep); a corrupt
attention row can fail a release (a bad row fails loudly, as it does for
`verification_memory_held`); and the alert's command omits `-db` (the same as
that precedent).

**Disproved by a check:**

- A live build, probe, or proof pass is listed: `reserve` marks its id held
  before the grant commits, and the listing reads rows before `held`.
- A registry starts between the proof and the release: every daemon call that
  reserves one runs inside a build that holds the gate.
- A run's or a lane build's reservation reaches `RecoverBuild`: the kind and
  `ListLeft` are checked again under the exclusive gate.
- The item blocks admission: nothing reads an advisory health item as a
  block.
- A rebuild composed only for recovery makes another component think builds
  are composed: it is passed only to the release hook.
- Mutating the gate checks (exclusive hold, kind, held set, registry gate,
  running registry, unknown id, alert deduplication, reuse, conclusion)
  fails a test in each case. Dropping the waiter check survives because a
  waiter exists only while a slot is held.
