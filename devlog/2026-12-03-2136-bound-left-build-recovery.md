# Bound a Left Build's Recovery, Not the Start

## Bottom Line

Chose one two-minute bound per recovery of a left image build, inside
`projectimage.recoverBuild` and started once the recovery holds the builder
VM's turn, over a deadline on the start's context, because
`DaemonReservation.Release` reads a done caller context as a proof cut short
and files no `daemon_memory_held` item (#4016). A recovery the bound ends
proves nothing, so its reservation stays held with an item and the start
goes on serving; a later recovery tries again.

## The Incident

During the #3208 proof, prod was killed mid-build. Its replacement ran
`RecoverLeftBuilds` before serving, and a `container delete --force` of the
build's labeled container ran about six minutes before it exited; prod
served 8m33s after the crash. Every runtime command in the recovery (the
builder's inspection and stop, the listing and inspection of every
container, each delete) ran under the start's context with no deadline, so
a runtime that never answered would have kept the daemon down for good.

## Choices

- **A bound inside the recovery over a deadline on the start's context.**
  A start-level deadline would make the caller's context done, and
  `Release` would then file no item, hiding why the reservation is held.
  The bound is local to `recoverBuild`, so every caller (the start,
  upkeep's `RecoverLeftBuilds`, `RunBuild`, the lane's
  `proveLaneBuildGone`, and `RecoverLeftBuild` behind
  `freesided release-daemon-memory`) gets it and still passes its own live
  context to `Release`.
- **One bound per recovery over one per command,** so a start waits a fixed
  time per left build however many containers it left.
- **End the command and retry later over leaving it running in the
  background or moving recovery off the start path.** A background delete
  would need its own lifetime and a way to tell a later recovery it still
  runs; moving recovery would let upkeep build beside a build not yet
  proved gone. The existing retry points (the next upkeep pass, `RunBuild`,
  the operator command, the next start) already handle a failed proof.
- **Two minutes** matches ward's default teardown bound
  (`ward.Config.TeardownTimeout`). `procbound` allows a killed command ten
  more seconds to exit.
- **No setting for the bound.** Nothing yet shows a host that needs another
  value.
- **Left alone:** the unbounded wait for the builder's turn (#3210), which a
  start logs, and the builder's own cleanup after a build (#1806).

## Refute-First Findings

Each claim was traced against the change; none was confirmed.

- **A command the bound ended is read as a container's absence.**
  Disproved. Once the bound's context is done, `recoverBuild` joins the
  bound's cause into its error whatever the commands returned, so an
  inspection a killed command answered "not found" (`containerInspectionAbsent`),
  a delete's "not found" (`containerDeletionAbsent`, also refused directly
  while the bound is done), or a relist cut short never proves absence.
  The fresh-context review asked for a test of a killed inspection that
  answers "not found"; it showed the listing went on to inspect the next
  container, so `labeledReports` now stops at a done context rather than
  relying on `os/exec` refusing to start a command.
- **A recovery that proved its build gone is reported unproven.** Allowed:
  if the bound runs out after the last relist returned, the recovery fails.
  The cost is a held reservation and an item until the next recovery.
- **The bound makes recovery delete a container without the reservation's
  label.** Disproved. Deletes still name only the ids `labeledContainers`
  matched on `ward.ReservationLabel`; the bound only stops the loop early.
  The regression test asserts no other container is deleted.
- **The bound reaches `Release` as a done context and hides the item.**
  Disproved. The bounded context never leaves `recoverBuild`; each caller
  passes its own context to `Release`. The start-level test asserts one
  open item carrying the proof.
- **A bound that ends `container builder stop` leaves the builder's turn
  held.** Disproved. The turn's release runs after the stop on every path
  and takes no context (`acquireHostLease` unlocks with `flock`).
- **A caller reads the bound's error as `ErrProjectImageBuilderBusy`.**
  Disproved. The bound's cause is a new error that wraps nothing; the
  recovery's error wraps `ErrContainerAbsenceUnproven` only.

## Revisit When

Revisit when Apple container's behavior on a killed `delete --force` is
known. If the runtime abandons the delete, one that needs more than two
minutes never finishes under the daemon's retries, and the operator must
remove the container by hand before `freesided release-daemon-memory`
releases the reservation.
