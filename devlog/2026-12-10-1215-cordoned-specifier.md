# Run A Moved Project's Specifier Under The Cordon

Chose to admit a moved project's cordoned-mode specifier to
`cordoned_host_process` on the daemon's host, proved by its own
`specification` adapter row, over keeping it on the ward, because the
owner's 2026-12-09 decisions put every agent role under the task's mode
(`devlog/2026-12-09-0934-cordon-every-role.md`, decisions 4 and 6), and
the warded specifier caused #3475's five ward-handoff Retries. The owner
wrote the contract (#4419) and its plan; the agent implemented them. No
project changes class until #4423 moves one, so the only live change at
merge is the second proof the start runs.

## The Daemon-Host Pin Lives In Two Places

Chose to pin the specification launch in both admission and the store,
over admission alone. Admission offers only the daemon's cordon, and the
store refuses an offer set that names another host and filters placement
to the daemon's host. Placement is the store's job and runs in the
admitting transaction, so a later change to how admission builds offers
can't move a specifier to a named host without the store refusing it.
The specifier also never sets the task's worktree host: if it did, the
daemon's host would become every cordoned-mode task's worktree host and
pull its writers there, which defeats the least-loaded placement.

A specifier that can't be placed waits under the cordon's existing holds
(`cordoned_launch_cap` for a full count, `backend_not_conformant` when the
daemon's host has no cordon), never falling back to the ward or another
host. Placing it on other hosts is #4395.

## A Separate Proof Per Launch

Chose a separate `specification` row, proved by the specifier's
subscription with the output schema, over letting the writer's
`implementation` row cover the specifier. The two launches differ in the
one thing the specifier's output depends on: `--json-schema` and the
reply the engine decodes with `specify.DecodeTranscript`. The proof asks
for both nonces in the structured output's `reply`, and the row proves
`structured_output` only when the decoded reply carries both. The judge
decodes the reply the way the engine reads a real specification, falling
back to the result text as the engine does, so the row proves what
production reads rather than the schema flag alone.

Each launch's proof keeps its own unfinished flag and recovery record,
keyed by launch, so a failed or interrupted specification proof records
its own failed row and holds only cordoned specifier admissions. A
recovery record written before records named a launch reads as the
writer's, which is the only launch earlier builds proved. Rejected: one
flag and one record for both proofs, which would let a specification
failure hold every cordoned writer.

## A Writable Checkout

Chose to give the cordoned specifier the writer's launch kind and a
writable checkout, as the ward does, over a new read-only launch kind.
The specifier's output crosses only as the transcript's structured reply,
through the specification finding profile that drops the repository
channel, so a write to its checkout reaches nothing. A read-only kind
would touch `internal/cordon/` and the host launcher for no gain this
revision.

## Refute-First Findings

A fresh-context reviewer tried to break the change before commit.

- **A second proof beside an unreleased run: confirmed, fixed.** With two
  proofs in one pass, a writer proof whose run its host didn't release
  left that host open to the specification proof in the same pass. A
  failed release now marks the host as unreleased, as recovery does, and
  a test holds it.
- **A reply in plain result text proves `structured_output`: allowed.**
  The judge decodes the reply as the engine does, including its fallback
  to the result text, so the row proves what a real specification run
  would be read as.
- **Disproved by reading and tests:** a specifier reaching a named host,
  an uncordoned class, or the ward in a moved project's cordoned mode
  (admission skips named offers and the store filters placement); a
  re-admission moving it; one launch's proof holding the other's
  admissions (rows, flags, and recovery records are keyed by launch, and
  admission reads the launch's own row); and the token reaching the
  launch other than on its descriptor.

## Revisit When

- #4395 places newly cordoned roles on named hosts: the store pin and the
  worktree-host skip are the two places to change.
- A second harness gets a cordoned specifier launch, which needs its own
  `specification` row.
