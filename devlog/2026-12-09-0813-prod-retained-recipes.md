# The Installed Daemon Keeps the Recipes a Project Replaced

A project's stored settings gain an optional `retained_recipes` section: a
list of sha256 digests the project approved before. The store and `prod`'s
start approve each one beside `approved_recipe`. Contract: #4353, found by
#3475's exit run. It is the installed daemon's counterpart of the deputy's
`retained_recipes` key (`2026-11-21-0939-deputy-retained-recipes.md`).

## The Failure

`prod` approves exactly each stored project's `approved_recipe` plus the
image-policy adoption digests. `ListAttentionItems` re-gates the evidence of
every card, open or not, so after the owner moved `freeside`'s recipe during
re-onboarding, one card from before the change failed the start's doctor
pass, and `prod` served without execution. `renew-codex` and `abandon` failed
on the same read. The onboarding walk told the operator to move the replaced
recipe into `retained_recipes`, which only the deputy had.

## Chose an Explicit List Over a Set Derived From History

The settings table keeps every revision, so the store could approve every
recipe a project ever named. That set only grows: the operator could never
withdraw approval from a recipe, and the re-gate on read would weaken with
each re-onboarding. An explicit list keeps the operator naming what stays
approved, and clearing it or dropping a digest stops approving that recipe
(on a running `prod`, at its next start).

## Chose Evidence-Only Approval, Unlike the Deputy

The deputy passes one set to its store and its engine, so a retained recipe
there still verifies work bound to it. `prod` has no such shared set: its
engine verifies and publishes under the operator's `-approved-recipe` flags,
the run's own project's `approved_recipe`, and the repository's adoptions
(`production_publication.go`, `recipes`). The contract asks the publication
lane to compare against `approved_recipe` alone, so this unit leaves the
engine alone. A retained digest reaches the store's per-transaction set and
the start's fixed set (`storedSwitches`, which feeds the store, local backup
health, and the control routes), and nothing else. New work can't bind it:
the writer-image check (`claude_image_selection.go`), the recipe-binding
check (`settings_gate.go` and `claude_driver.go`), the publication lane, and
build-cache upkeep read the `approved_recipe` field alone. A task bound to an
image under a replaced recipe still blocks at publication, as it did before
this unit. Revisit if an owner needs such a task to publish.

## Chose to Tolerate an Overlap With `approved_recipe`

The deputy refuses a retained recipe equal to `approved_recipe`. Stored
project sections are written one at a time, so an operator who retains the
current digest and then sets the new one passes through an overlap, and so
does one who later moves the recipe back. Refusing it in `Validate` would
leave the project out of the run in between. The overlap approves nothing
`approved_recipe` doesn't already approve, so it is allowed.

## Refute-First

- **Claim: a retained digest lets new work bind an old recipe.** Disproved
  by tracing every `ApprovedRecipe` reader: the writer-image, recipe-binding,
  publication, and build-cache checks read the `approved_recipe` field alone.
- **Claim: a `prod` path opens the store with a fixed set and bypasses the
  stored sections.** Disproved for reads: every transaction's evidence gate
  ends in `recipeBase`, which reads `storedProjectRecipes` and so sees the
  section at once. The start's fixed set, which the store and local backup
  health hold for the daemon's life, comes from `storedSwitches`, which now
  adds the retained digests.
- **Claim: retained digests reach the engine, so bound work verifies.**
  Confirmed by the fresh-context review against an earlier draft of the
  docs, and the docs were corrected: `storedSwitches` never reaches the
  engine's set.
- **Claim: clearing the section stops approval at once on a running `prod`.**
  Confirmed by the same review: the start's fixed set keeps a dropped digest
  until the next start. Kept the start-time addition, since local backup
  health reads only that set, and `set` reports the delay as its
  `takes_effect`.
- **Claim: an older build can't read a store holding the section.**
  Confirmed and allowed: an older build refuses the unknown section in any
  revision, set or cleared, as with every section added after it. Undoing a
  failed update is unaffected, because `undo-update` restores the database
  from before the update. The README says so.

Revisit when a task bound to a replaced recipe needs to publish, or when
stored settings gain a way to retire a section.
