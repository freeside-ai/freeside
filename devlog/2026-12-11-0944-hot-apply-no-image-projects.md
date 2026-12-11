# Hot-Apply No-Image Projects' `enabled` and `repository` Sections

Issue #4613, implementing its plan comment. Agent decisions within the
issue's scope; the issue's non-goals came from the owner.

## Decision

Chose a once-a-minute live pass that re-runs the start's composition rules
(`loadEnabledProjects`, `bindStartupProject`, `startupRepositoryTip`) for
projects without a project image, over composing those projects only at
start. The pass adds and removes each project's readiness evaluator, tip
watch, cordoned-mode move loop, and onboarding-guard repository, and
converges `project_left_out` cards under the doctor convergence lock.
Image projects keep start-time semantics.

- **Reuse the start's rules rather than a second set.** The pass calls the
  same loaders and binders the start calls, so a project the start would
  leave out gets the same card from the pass. A second rule set would drift.
- **Own cards by kind.** A left-out card records whether its project has a
  project image. The pass decides only cards for projects without one and
  passes the start's image-project cards through unchanged, so a running
  daemon never closes a card it can't resolve without a restart.
- **Treat start-only checks as a refusal.** The agent base image and its
  proof are checked only at start, and only when the start serves a project
  without a project image. A daemon that started with none refuses a newly
  enabled one with a card that names pause and resume, rather than serving
  a project whose runtime nobody checked.
- **Keep the start's image repositories fixed.** A project without a
  project image on a repository a start-served image project uses gets the
  start's recipe-source card, since serving one repository both with and
  without an image is the composition break the start refuses.
- **Grow the onboarding guard only.** The guard adds a repository before
  the pass binds it, failing closed, and keeps it until the next start. A
  shrinking guard would need to know that no task on that repository is
  still in flight, which the pass doesn't track.
- **Keep the last good set on a failed pass.** A pass that fails before it
  decides (a store read, a bind error other than an immutable conflict)
  changes nothing and converges no cards, so a transient fault never drops
  a served project or flaps a card.

## Departures From the Plan

The plan named readiness, tip watches, and the onboarding guard. Serving a
project at runtime also needed three start-fixed sets to become live: the
cordoned-mode move loops (`cordoned_mode_move.go`), and the no-image
repository set that the image selector (`claude_image_selection.go`) and
the image-upkeep tip trigger (`image_upkeep_trigger.go`) read. Readiness
and the move loops now share a keyed loop set (`project_loop_set.go`) whose
`remove` cancels and joins the project's goroutine.

## Accepted Limits

- **Control routes keep the start's repository list.** The operator
  commands' approved-recipe check reads recipes for the repositories served
  at start. Recipes are a non-goal of #4613, and a no-image project's
  cordoned recipe comes from its default branch, not that list.
- **A disabled project's repository stays guarded** against onboarding
  until the next start, and stays in the no-image repository set. The
  set only steers image selection and upkeep away from a repository, and
  no image project can join one while the daemon runs.
- **Onboarding checks the guard once, when it starts.** A project enabled
  on the same repository while that onboarding runs can still be served.
  The documented order (onboard, then enable) never reaches this.
- **A project that gains a project image stays served as it started**
  until the next start, matching `agent_image`'s takes-effect text. The
  switch takes two settings writes; a pass that lands between them leaves
  the project out with a settings card, and it then waits, card closed,
  for the restart the new image needs anyway.

## Rejected Options

- **Restart the driver on each change.** Composing a driver at runtime is a
  non-goal, and a restart drops in-flight work that the live pass leaves
  running.
- **Event-driven wake on `settings set`.** Also a non-goal; a minute's
  delay matches the readiness retry interval and needs no new signal path.

## Refute-First Findings

A fresh-context reviewer tried to prove the change wrong before push.

- **Confirmed, fixed: a project that gained a project image was dropped
  without a card.** The pass skipped it as an image project, so it never
  counted as kept. A served project whose current settings carry an image
  now stays served, and a test holds it.
- **Confirmed, fixed: the no-image-start card said to restart twice.** Its
  fix now says to keep the project enabled; the card's common text already
  names pause and resume.
- **Confirmed, fixed: a base card churned when its error text changed.**
  The card's cause carried the raw tip-read error, which differs between
  reads, so a failing read closed and reopened the card each minute. The
  pass now writes a base card with a stable cause and logs the error, and a
  test holds the card across two failing reads.
- **Allowed: repository sets grow before the bind and never shrink.** See
  Accepted Limits; growing first keeps the guard fail-closed.

Revisit when image projects need live changes: the pass would then need the
start's image checks (preparation, admitted base, conformance) per project.
