# Skip a Publication Rebuild While the Builder Turn Is Held

Unit #3660, from the "Who Waits for the Turn" section of
`devlog/2026-11-25-2316-per-repository-loops.md`.

## Decision

Chose a non-waiting probe of the builder turn at the start of a
publication rebuild over letting the lane find the turn held inside the
builder. Under an image build limit above one, a lane pass used to take a
gate slot, reserve its verification, boot a recipe-read VM, and read the
admitted agent base before the builder's turn lease told it to give up.
The turn is a flock lease that waiters poll with no queue order, so while
upkeep holds and waits on the turn, most lane passes miss it and each miss
threw away a VM. Now the lane asks `projectimage.BuilderTurnHeld` first and,
when the turn is held, leaves the task queued with the same retryable
`ErrProjectImageBuilderBusy` a full gate returns. The pass then touches no
reservation, room, or builder.

## Why the Give-Up in `build` Stays

The probe answers for an instant. A build can take the turn just after the
probe finds it free, so the lane still gives up through `laneTurnBusy` when
the builder finds the lease held. The probe removes the common waste; the
give-up stays the backstop and keeps the lane from ever waiting on another
build.

## Why It Runs at Every Limit

At limit one the full gate already refuses a lane pass while a daemon build
runs, so the probe there can only catch a turn holder outside this daemon's
gate, such as another process building on the same host, which the lane
would give up on in `build` anyway. One path at every limit is simpler than
a limit check, and it costs one flock attempt.

## The Probe's Own Race

The probe takes the lease with `LOCK_EX|LOCK_NB` and drops it at once.
Anything that gives up on a held turn and tries the lease in that instant
loses one pass: a lane build, another lane's probe (two lanes can probe at
once above limit one), or a lane's proof that an earlier pass's build is
gone, which stays owed until a later pass proves it. Upkeep and recovery
waiters poll again 25 ms later. Rejected a shared-lock scheme to avoid
that: it would change how every holder takes the lease for a retry that
costs nothing durable.

## Assumptions

- The composed builder leaves `registryLockDir` unset, so the probe's
  zero `appleBackend` and the builder resolve the same lease file under
  the user cache directory. If `projectimage.New` starts setting it, the
  probe must come from the `Builder` instead.
- A probe error, such as an unresolvable cache directory, is a retryable
  rebuild error without the busy builder in it, so the run takes the
  publication-environment hold, as the same lease failure inside `build`
  did before. Only a held turn takes the image-upkeep hold.

## Refute-First Findings

- **Confirmed and fixed:** the new struct field broke gofumpt alignment.
- **Allowed by decision:** probes colliding with each other or with a
  lane's proof of an earlier build cost one pass each (The Probe's Own
  Race).
- **Confirmed, not a regression:** a probe error takes the
  publication-environment hold, not the image-upkeep hold (Assumptions).
- **Disproved by check:** the probe leaving the lease held. Both paths in
  `hostLeaseHeld` close the descriptor and the free path unlocks first;
  `TestBuilderTurnProbeAnswersWithoutHoldingTheTurn` takes the turn without
  waiting after a probe.

Revisit when the builder turn stops being an flock lease or gains queue
order, which would make the lane able to wait its turn instead of probing.
