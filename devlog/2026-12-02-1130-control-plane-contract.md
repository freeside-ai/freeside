# Define the Control Plane, Enrolled Host, and Seat Contract

Issue #265, tracker #266. Implements the domain and store contract that
`devlog/2026-07-23-1932-movable-control-plane.md` (#264) planned for the
movable control plane. Tier split: the records, their store code, and the
add-only migration 0159 are Tier B; the seat gate
(`daemon/internal/domain/control_plane_seat.go`) is Tier A and joins
AGENTS.md's Tier A Paths.

## Decision

The unit adds a stored `ControlPlane {id, mode}` seeded `standalone`, a
stored `EnrolledHost {id, public_key, enrolled_at}`, the unstored
`RemoteHead` exactly as plan §5.10 names it, and one gate,
`ControlPlane.Seat(localHost, observed)`. The gate answers whether this host
holds the seat, at which epoch, and what is durable, the same way in both
modes:

- `standalone` grants from the record alone: epoch 1 (`StandaloneEpoch`, the
  value `publish.InstallationAuthorityStore` already stamps), no active
  host, and every non-negative journal position durable. It refuses a head,
  so a caller can't mistake a standalone plane for a fenced one.
- `portable` grants only against a head the caller just observed, valid,
  naming this control plane, in mode `portable`, and naming this machine's
  enrolled host. The seat carries that head's epoch, host, and frontier.

`Seat` has unexported fields, so only the gate builds one, and the zero
`Seat` has epoch 0 and reports nothing durable. The gate has no caller until
the fencing slice.

## Choices and What They Rejected

- **The plan's `RemoteHead` over the July epoch shape.** The issue's July
  draft had `durable_revision`, `checkpoint_digest`, and `lease_expiry`.
  Chose §5.10's fields (`journal_frontier`, `checkpoint_id` plus
  `blob_closure_digest`) because the plan is the contract, and dropped
  `lease_expiry` because §5.9 says lease expiry is never authority.
- **The gate lands here, making the unit Tier A.** The alternative was to
  leave it to the fencing slice and keep this unit Tier B. Rejected because
  the slices that consume the seat (outbox fencing, the pending-intent
  stamps) need one fixed answer to read instead of each branching on the
  mode.
- **No stored epoch or head.** Storing the last head would give a restored
  or stale host a bit that reads as authority. Authority in `portable` comes
  only from a head observed now, so there is nothing to re-gate on read.
- **A separate enrolled-host record, not `execution_hosts`.** #2162 was once
  to land the enrolled identity, but plan revision 137 says an execution
  host never holds the seat and carries no host key. Which enrolled host a
  machine is stays out of the database, because a takeover restores the
  whole database onto another machine.
- **Every head mode names an active host.** The ceremony creates the
  `activating` head with its initial host (§5.9 step 4), and an abandoned
  head keeps it as evidence, so an empty `active_host_id` is invalid in
  every mode.
- **`journal_frontier` is a non-negative `int64`, `checkpoint_id` a string,
  and the public key an opaque single line.** The journal and enrollment
  slices may tighten each before anything stores a head or checks a key.
- **The migration generates `control_plane_id`** with `randomblob`, so
  `Open` needs no code. The risk that a determinism check compares two
  migrated databases didn't materialize: the store and corpus suites pass.
- **Writes run on `InternalTx`.** No client reads these rows, so they leave
  the server revision alone.
- **The head lives in the gate's file.** `RemoteHead` and its `Validate`
  sit in `control_plane_seat.go`, not beside the Tier B records, because
  the head is untrusted input and its checks (a valid mode, an epoch of at
  least 1, a non-negative frontier) decide what it can grant. The fresh
  review raised this.

## Refute-First Pass

- **A portable seat without a matching head.** Disproved by a check: a
  scratch run of 2,000,000 random combinations of record id and mode, local
  host, and head fields found every grant in `portable` came with a valid
  portable head naming the plane and the local host, every refusal returned
  the zero `Seat`, and changing the head after the call didn't change the
  seat. The domain test table keeps a row per refusal.
- **A non-zero `Seat` from outside the gate.** Disproved by construction:
  its fields are unexported, `encoding/json` leaves them unset, and
  `ActiveHostID` returns a copy.

## Fresh-Context Review

One reviewer tried to break the gate and found no portable grant without a
matching head and no way to build a non-zero `Seat` outside the package.
Its other findings:

- **The head's checks sat in a Tier B file.** Confirmed and fixed by
  moving the head into the gate's file (above).
- **A frontier comment contradicted `Durable(0)`.** Confirmed and fixed:
  position 0 is the checkpoint itself.
- **`Durable` ignores which checkpoint a position follows.** If journal
  positions restart at each checkpoint, a position in a newer, unuploaded
  journal could read as durable against an older head. Not reachable: no
  caller exists and no journal defines positions yet. Left to the journal
  slice (below).
- **Freshness isn't enforced by type.** A caller can pass a head it built
  or cached, or a stale `standalone` record. Not reachable without a
  caller; left to the fencing slice.
- **`SetControlPlaneMode` can move `portable` back to `standalone`.** No
  caller sets the mode yet; the ceremony slice that does should allow that
  move only from an abandoned activation.

## Revisit When

- The journal slice defines positions: if they restart at each checkpoint,
  `Durable` must take the checkpoint as well as the position.
- The fencing slice adds the first caller: it should take the head only
  from the remote store's read, for example through a type only that read
  builds, and read the mode from the store in the same step.
- The ceremony slice writes the mode: it should refuse `portable` to
  `standalone` except after an abandoned activation.
- The fencing slice needs more from the seat than `ActiveEpoch`,
  `ActiveHostID`, and `Durable`.
