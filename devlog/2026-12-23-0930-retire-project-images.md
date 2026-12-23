# Retire Project Images Before the Ward

#4628 deletes `projectimage`, `buildcache`, `buildproxy`, their two commands,
and the daemon's image upkeep. Plan revision 163 had already decided that
Freeside has no project images. This note records what happens to projects,
work, and records that still name one.

## Image-Bound Work Is Refused, Not Verified

Chose to refuse verification of work bound to a project image over checking it
some other way.

- **Running it as cordoned checks was rejected.** The approval behind an
  image-bound run covers the recipe baked into that image. A check reads the
  default branch's recipe. Switching silently would verify the candidate
  against something its approval never named.
- **Holding it was rejected.** Nothing will ever clear the hold, because the
  ward is gone. A failed verification that names the image and the fix ends
  the work and tells the operator what to do.

A run whose project already moved, with its task in cordoned mode, isn't
refused: #4423 settled that such work verifies as checks.

**Re-entry may still reuse a verdict that passed.** Reuse runs nothing. The
earlier verification must have passed clean at the same head, base, and
recipe, and a rebuilt image must still resolve from its stored record. This
now also covers old image-repair runs, which used to verify again.

## Old Records Stay Readable

Stored rebuild records still authenticate a checkpoint that names a rebuilt
image, and recipes approved through image-policy cards still count for the
evidence that cites them. Dropping either would make finished work
unreadable, and `prod` refuses to compose execution over evidence it can't
read. #4633 removes the tables and types once nothing needs them.

A leftover image-policy card can be declined but not approved. Approving one
would widen the approved recipe set for an image nobody will build.

## Image Projects Are Left Out, Not Converted

A project whose settings name an image is left out at start, with a card that
gives the two commands to run. Converting it automatically was rejected: the
image's approval digest covered the image request, and a no-image approval
covers the live tip's authority, so the owner has to approve again.
`freesided onboard -no-image` still refuses a project that names an image, so
clearing `agent_image` is its own step.

`onboard` now requires `-no-image` instead of making it the default. An old
command line that meant to build an image then fails by name instead of
quietly doing something else.

## Leftover Reservations Are Proved, Never Forced

An older daemon that died in a build may leave an `image_build` or
`image_registry` memory reservation. The old recovery stopped the host's
builder VM and deleted containers. Chose to only list containers and release
the reservation once none can hold its memory, because the daemon no longer
starts a builder and one still running now belongs to someone else. The cost
is that the operator stops a leftover registry or builder by hand.

For the same reason nothing deletes old build caches, image scratch, build
logs, or registries. A registry may still serve an image the settings pin.

## Stored Settings Keep Their Checks

`build`, `image_builds`, and `agent_base` are read by nothing, but a stored
value still loads through the same checks, and a proxy address with
credentials is still refused. Dropping the check would let a credential into
an append-only revision. Refusals name the key and no longer print the value.

## What Is Broken Until #4632

The agent image build scripts, `scripts/build-project-image.sh`,
`scripts/runtime-diff.sh`, `scripts/exit-root.sh`, and
`scripts/prod-onboard.sh` call code or flags that are gone, so exit runs
pause. `settings import` writes the file's image, so a root prepared from a
settings file holds a project that is left out. The accepted assumption is
that no installed daemon needs an image project: `prod` serves none.

`engine.ErrRunBaseLeftBranch` stays although nothing in production raises it,
because the dispatch still reads it.

## Refutation Checks

- Disproved by tracing each caller and by a fresh-context reviewer: some path
  still verifies image-bound work. First cycle, re-entry, and handoff all
  refuse before they take a reservation or a room.
- Disproved the same way: dropping image selection lets an image-policy card
  widen the approved recipes, a stored proxy with credentials load, or a
  leftover schedule run.
- Allowed: a leftover verification reservation stays held while any builder
  runs, even someone else's. That keeps memory reserved too long, never too
  short, and the card now says to look for a builder.
- Allowed: an image-repair task an older daemon left becomes ordinary work
  once its project moves to cordoned mode. Its special admission granted it
  only a waived image check, and its pull request still needs a person.

Revisit when a runner needs a container image per project again: the refusal,
the left-out rule, and the `-no-image` requirement all assume none does.
