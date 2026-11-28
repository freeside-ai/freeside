# Readiness Holds One Project, Keyed to Its Live Settings

Unit #3212 narrows a broken project's readiness hold from the whole daemon
to that project's own work. The owner handed the unit over with an
implementation plan; the issue body carries the acceptance criteria, and
this note keeps the choices that rejected a reasonable option. Tier A: it
changes admission and the operating gate's input.

## The Card Goes Advisory

- **Chose an Advisory `project_not_ready` card plus a per-launch hold over
  a project-scoped Blocking item.** The operating gate's blocking rule is
  typed and instance-wide, so every open Blocking `system_health` item
  holds every project. A Blocking item that held only its project would
  need a new domain field, which makes the unit a contract change reaching
  `api/` and `app/`. The execution pause already holds launches under an
  advisory card through a per-invocation row (`blocking_system_health`,
  cleared on start), so readiness reuses that row and adds no hold reason.
- **The hold is the gate's, at every admission write.** Dispatch runs the
  readiness gate for a new unattended attempt before admission is derived,
  so a not-ready project pays for no base fetch or image selection and
  never reaches admission's own policy checks, whose refusals still end
  the pass for every project (#3658). `recordAttempt` runs it again in the
  admitting transaction, for a fresh admission and on replay, and
  re-admission runs it before deriving and in its superseding write. A
  discussion reply on a not-ready project's card waits the same way.
- **An older Blocking card is refiled.** Posture is fixed when a card is
  filed, so the doctor concludes an open item filed with another posture
  and files it again. The card keeps its priority and interruption class,
  so it notifies as before; posture is read only to label it and to
  classify it in `freesided inspect health`.

## GitHub Reads Move to a Loop per Project

- **Chose one loop per project over the inline retry.** The startup doctor
  pass observed GitHub before the daemon served, and the health refresh
  before each dispatch pass retried a check that had not passed inline. A
  slow or hung read then delayed the start, every dispatch pass, and every
  other project. Each project's loop observes once at start, then each
  minute while its record is missing or holds a GitHub-side check that did
  not pass, and once per doctor interval regardless. Its reads take no
  lock; only its commit takes the doctor's convergence lock.
- **A failed observation is retried on the next tick.** The loop records
  when it last observed only after a commit succeeds, so a store error in
  a read or a failed card write is retried within a minute rather than a
  doctor interval later (Refute-First Findings).
- **Chose a supervised goroutine over a `daemonshell` component.** Like the
  upkeep trigger, the loop logs a failed observation and runs until the
  daemon stops; it never returns an error a component exit would report.

## The Key Goes Live

- **A store-composed daemon keys each project's record by the composed
  instance revision and the project's current settings revision**, read
  through the project authority source (#3209) in each observation,
  refresh, and gate call. A settings repair is evaluated without a restart,
  which matters because a restart stops every project. File and flag
  compositions keep a nil key. The agent image stays the composed one,
  since admission reads it from the composition too and `agent_image`
  still applies at the next start.
- **A refresh with no record writes nothing.** Chose skipping over
  recording a store-local refresh under a new key. With no observation
  every GitHub-side check reads `unavailable`, so the refresh would file a
  card naming three failures at every start and every settings edit before
  the loop had looked. The gate already refuses a project with no record as
  not yet evaluated, and the loop observes it on its first tick.

## Revisiting Two Notes

- **`2026-11-16-0950-project-readiness-record.md`** kept an earlier pass
  through a GitHub outage because "the card holds the whole daemon". The
  rule stays, but its reason narrows: a lost pass now holds one project.
  Its "one daemon serves one project" assumption for concluding cards is
  replaced by a list of the evaluated projects. Its "No lock or transaction
  waits on GitHub" now holds without the startup and dispatch-path
  observations, and its revisit condition (the key changing inside a
  process) is met here.
- **`2026-11-25-2320-per-project-gates.md`** said readiness and the
  writer-image check read the start's recipe until a restart. Both now
  read the project's current record, so after an `approved_recipe` edit
  `writer_image` fails while the base tip's image was built from the old
  recipe, and the project's launches hold at dispatch rather than starting
  and blocking at publication. The `settings` command's `takes_effect`
  text still says readiness follows at the next start; `cmd/freesided/`
  is outside this unit's scope, so #3767 updates it.

## Refute-First Findings

Mutation checks and one fresh-context review of the branch, before push:

- **Disproved by a check:** that the gate could be skipped on a path the
  tests miss. Removing the dispatch gate fails both projects' cases of the
  same-pass test (nothing starts, or admission's repository refusal ends
  the pass); removing the admitting-transaction gate fails the replay
  case; running the projects' loops in turn, or holding the convergence
  lock across a read, fails the stalled-read test.
- **Confirmed, fixed:** the loop marked an observation done before its
  reads and commit, so a failed commit, or a record written whose card
  write failed, waited a doctor interval for the next try.
- **Declined: an older Blocking card could outlive the upgrade while the
  project's settings are refused.** Settings refused at start compose no
  driver, so no gate or card is in play; settings refused after the first
  observation find the card already refiled. The gate refuses such a
  project either way.
- **Declined: `writer_image` reads the composed agent image.** Admission
  reads the same image, so the record and admission agree.
- **Allowed: a held replay keeps its dispatch reservation.** Every replay
  hold at that point does, the old Blocking card's included. While a
  daemon serves one project no other project shares its pool; #3213,
  which serves several, revisits it.
- **Allowed: `blocking_system_health`'s description names a blocking
  item.** The execution pause already records the reason under an advisory
  card, and the text lives in `domain/`, outside this unit.

Revisit when the operating gate gains a project-scoped posture, or when
#3213 serves several projects from one daemon and they share a usage pool.
