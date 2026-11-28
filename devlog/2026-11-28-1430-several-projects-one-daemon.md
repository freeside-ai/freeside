# One Daemon Serves Several Projects

Unit #3213 lifts the one-project refusal. The owner handed the unit over
with an implementation plan; the issue body carries the acceptance
criteria, and this note keeps the choices that rejected a reasonable
option. Tier A: it changes admission inputs, credential-bearing
composition, and when an attempt's reservation is released.

## A Project That Can't Run Stops Only Itself

- **Chose to leave a failing project out over refusing the start.** A
  second project's bad settings, image, base, or repository binding would
  otherwise stop the first one's work. The driver is off only when no
  enabled project can run or the instance itself can't.
- **The `project_left_out` card is advisory and holds nothing.** A hold
  comes from the readiness gate: no evaluator serves a left-out project, so
  the gate refuses its new work. A card is concluded only by a start that
  learned the answer; a start that is driverless for another reason leaves
  it, so a pause doesn't hide an unfixed project.
- **Two projects on one repository under different names or branches: the
  second in project ID order is left out.** A repository has one pointer,
  one tip watch, and one base-read loop, and they follow one branch.
- **A project with no image stays left out until #3627.** #3621 composes a
  no-image project on one static image, which would run every image project
  beside it on the agent base. So such a composition still serves one
  project, and the installed daemon never builds one.
- **Chose one readiness and image evaluator per project over one per
  daemon keyed by the first.** A shared value was the defect this unit
  removes; a repository-keyed memo of base inputs replaced the per-commit
  one, because a commit ID no longer says which repository it came from.

## Resume Alone Does Not Serve a Fixed Project

- **`execution resume` doesn't restart a daemon that executes.** The plan
  and issue text said a fix and `execution resume` serves a left-out
  project. The code restarts only a daemon without execution, so the card
  and the README say pause first. Chose to document that over making resume
  restart an executing daemon, which would end the work it is waiting on.

## A Held Attempt's Reservation

- **Chose to release the reservation only when the driver reports no record
  of the invocation.** Releasing on any error would let a pool run past its
  limit when the driver is only unreachable. Keeping it always let one
  project's held attempt starve every other project at a limit of one.
- **Chose to ask readiness of the stored admission before its policy
  re-gate.** A refused re-gate ends the pass for every project, so a
  project that isn't ready would hold the others on its own stale policy.
  The un-regated record can only refuse; a start reads the re-gated one.
- **Chose to take the reservation again before the start.** A replay whose
  reservation was released otherwise started with the slot counted free
  until the start was recorded.

## What Stays Instance-Wide

- **Review approval.** Every stored trust profile must approve the review
  configuration, including an unserved repository's, or every project's
  unattended attempts hold. The unit doesn't change
  `store.RequireReviewConfigurationApproved`; the onboarding procedure says
  to approve it for every repository first.
- **The seed root.** One for the instance, one directory per run, nothing
  keyed by project: the run ID derives from the invocation, which already
  tells two projects' runs apart.
- **The instance settings.** A settings row the store can't decode still
  fails the whole start, since the store refuses it before any project is
  read. Leaving out only that project would need a change in
  `internal/store`, outside this unit's paths.
- **Scheduled conformance.** It holds one latest image, so a second
  project's restored proof with no selection is retired and proved again
  when it is next selected. Accepted: it costs one proof.

## Findings From the Refute-First Pass

Confirmed and fixed:

- A project left out by its settings, and bound to no repository, joined
  the one served repository's image upkeep, so it received repair tasks,
  base bumps, and adoption cards.
- A stale admission of a project that isn't ready ended the pass for every
  project and kept its reservation.
- A released attempt's replay started without its reservation, so a crash
  after the start, or another lane's admission, could pass the pool limit.
- A repository renamed after its image was admitted failed the whole start.
  Its projects are now left out, whether or not the start needs its image.
- One repository's trust profile under another repository ID failed the
  whole start. It now holds only that project.

Confirmed and left for its own issue:

- `readmitStaleAdmission` reports a configuration mismatch for an invocation
  the driver knows, and `refuseStart` then releases that invocation's
  reservation. It predates this unit and isn't a readiness hold (#3801).

Allowed by an explicit decision:

- **Work a left-out or disabled project had already started is still
  recovered, verified, and published.** Disabling isn't revoking: each of
  those steps re-checks its own authority, and stopping them would strand a
  finished change. Only new work is refused. Revisit when an operator needs
  a switch that stops a project's started work too.
- **A failed conformance pass on the first served project's image stops
  every project.** Proving the next project's image instead was tried and
  rejected. The error doesn't say whether the image or the runner failed, so
  the start would swallow instance faults, such as a revocation it couldn't
  record. It would also keep an earlier proof of the failed image published
  and let model discovery hand a token to that image. Isolating it is #3802.
- **Some faults still stop every project:** conflicting build registry sets
  on one repository, no served repository with a matching trust profile,
  and an unapproved review configuration. They are instance-wide rules the
  unit's non-goals keep.
- **An `agent_base` setting that names a left-out project's repository
  raises an advisory fault in every served repository's upkeep.** No base is
  built and nothing halts.
- **A changed error text replaces a left-out card at the next start.** The
  card states the current cause, and only a start writes it.
- **The second project on a repository stays left out even when the first is
  left out later in the start.** The issue names the second in project ID
  order, and the fix its card names, one branch per repository, is the same.
- **A manual-submission project that isn't enabled and has no binding still
  joins the only served repository's loops.** The issue keeps that rule, and
  one enabled project behaves so already.
- **Retaking a released reservation commits a revision on each pass that
  then refuses the start.** Clients refresh and see no change; no pass
  wakes on it.
- **A policy refusal of a ready project's attempt still ends the pass.**
  Holding one invocation instead is #3658.

Disproved by tracing every caller: a new admission, start, or submission
for a left-out or disabled project; one project's authority answering for
another at admission, import, verification, publication, or a control
route; a readiness hold releasing a running invocation; base inputs, image
selection, the start's proof, or a pointer seed crossing repositories; a
base bump reaching a repository the setting doesn't name; and an unbound
project joining one of several repositories.
