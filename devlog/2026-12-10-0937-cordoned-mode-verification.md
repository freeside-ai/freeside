# Verify A Moved Project's Cordoned-Mode Candidates As Checks

Chose to verify every command of a cordoned-mode candidate in a project
moved to cordoned mode as a check launch, with no ward room, over keeping
the ward room for `project_image` commands, because the plan's two execution
modes put every agent role and every verification check under the mode, with
no mixing (`devlog/2026-12-09-0934-cordon-every-role.md`, #4421). The agent
implemented the issue's contract and plan; the owner wrote both.

## The Scope Rule

The verification decides once, before it binds an image, whether the
candidate verifies as checks only. That holds for a project with no project
image, as before, and for a project with an image whose settings moved it
to cordoned mode (`ProjectAuthority.MovedToCordoned`, set in production by
#4423) when the task's mode resolves to `cordoned`. Every place that skipped
the ward for a project with no image now takes the same skip: no image
binding, repair binding, or rebuild, no verification memory reservation, no
build cache, and no image room. A project not yet moved keeps the old routes
in either mode, so this unit changes nothing in production until #4423.

In a moved project's ward mode, a cordoned writer's candidate goes to the
slot executor for `macos_host` commands and the ward room for the rest, as a
warded candidate does; the old self-check case for a cordoned writer is a
cordoned-mode rule.

## The Recipe Read On The Host

Chose to read the recipe with git on the daemon's host at the bound image's
`CommitSHA` and compare it with the image's `RecipeDigest`, over reading it
inside an image room, since cordoned mode has no image room to read it in.
The read is trusted for the same reason the no-image read is: the image
record's commit and recipe digest come from the builder's trusted request
(`internal/projectimage/builder.go`), and the base fetch keeps full history,
so the host read at that commit returns the bytes the ward read before. A
commit the checkout lacks is retried and a recipe that is missing or has
another digest fails closed; neither falls back to the ward.

## The Mode Is Read At Verification Time

Chose to resolve the task's mode when the verification runs, with the same
read admission uses, over recording the mode the writers were admitted in.
A task's mode only tightens (a later ward setting, or any earlier ward
admission, makes it ward), so the mode read here is never looser than the
admitted one. If a later unit lets a task's mode loosen after admission,
this choice must be revisited.

## Consequences Accepted

- **Uncordoned checks run every command.** In cordoned mode an uncordoned
  writer's candidate runs its `project_image` commands as uncordoned checks
  too, on a named host. A command that needs the image's toolchain fails
  there and blocks publication, which the contract accepts.
- **A hand-back head verifies as checks.** An adopted hand-back head loses
  its clean-room check in cordoned mode. This is the plan's default, which
  the owner can still change; the project's CI and the owner's review are
  the independent check.
- **Image repair loses its image proof.** In cordoned mode the daemon's
  image-repair task skips image binding like any other candidate, so its
  verification no longer proves the repaired image serves the base. Image
  upkeep, which the mode doesn't touch, still builds and proves images.
- **A recipe change on the base blocks re-entry.** The recipe stays the one
  at the admitted image's commit for the whole run. When the base changes
  `.freeside/verify.json` after admission, a re-entry or handoff check that
  merges onto the new base finds the candidate's copy differs and stops on
  `recipe_divergence`, where ward mode would bind an image that serves the
  new base. A project with no image behaves the same way at its recipe
  binding. It fails closed; follow-up: #4491.
- **The image's commit must be fetchable.** The host read needs the image's
  commit in the checkout. An image built from a commit a force-push removed
  from the branch holds the verification on retry, where the ward never
  needed that commit.
- **A `history` command is refused.** A check can't give git history, so a
  recipe command that asks for it is refused as in a project with no image;
  the refusal names the two ways out, dropping `history` or putting the task
  in ward mode.

## Test Placement

Chose to put the end-to-end tests in `daemon/internal/integration/`, beside
the no-image precedent, over a new engine test file, because the engine
package has no harness that drives a whole verification through import,
review, publication, and re-entry. The route table's rows stay in the engine
package's `TestSelectVerificationRoute`.

## Refute-First Findings

A fresh-context reviewer tried to prove the change wrong before commit.

- **Confirmed and fixed:** the `history` refusal named a cordoned check for
  an uncordoned writer's check and said every command runs as a check when
  the slot setting sends `macos_host` commands to slots; its remedy gave a
  `freesided task-execution-mode` command without the flags it requires.
- **Allowed by decision:** the recipe change on the base and the fetchable
  image commit, both recorded under Consequences Accepted.
- **Disproved by trace:** a mode looser than admission (`readTaskMode`
  forces ward after any ward admission), a verification path that skips the
  mode read (handoff and remediation reach `verifyAndCheckpoint` or
  `verifyReentry`), a check place left open when a task tightens to ward
  between passes (`releaseEndedCordonedChecks` frees it), and the ward's
  absence proof at release reading an image room (it asks the ward about a
  container, as the no-image path already does).

Revisit when a task's mode can loosen after admission, or when cordoned mode
gains a room that can read the recipe and give git history.
