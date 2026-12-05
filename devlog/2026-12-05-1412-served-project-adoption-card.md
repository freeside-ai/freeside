# File Image Adoption Cards Under the Served Project

## Bottom Line

Chose to add each served project to its repository's adoption-card
projects, after the label-intake and manual-submission projects, over
leaving the list to those two sources, because a daemon composed from
stored settings has neither and so could never raise the card that lets
the owner adopt a changed recipe (#4063). The owner still adopts every
recipe change; this only gives the card a project to be filed under.

## Evidence

In the #3475 run, the installed `prod` at `67c188cd2e71` held every
writer attempt: image upkeep had refused each `main` tip since
`78ba59f53` with `recipe_changed`, and each refusal logged that no
configured project of the repository takes the adoption card. `prod`
after `freesided onboard` has one served project, no intake initiators,
and no `manual_submission_config`, so `repositoryLoops` left `Projects`
empty and `ImageUpkeep.adoptionProject` found nothing.

## Decisions

- **Served projects go last.** Intake projects, then manual projects by
  ProjectID, then served projects in serving order, each once. Where an
  intake or manual project is registered on the repository, the card goes
  where it went before.
- **No left-out filter in `repositoryLoops`.** `startup.go` replaces
  `cfg.Claude` with the started wiring's served list, already narrowed to
  the projects the start kept, before `servedLoops` reads it, and a
  stored start's left-out projects never enter `Served`. A filter would
  check a state that can't reach this code.
- **Stale-card withdrawal now covers the served project.**
  `withdrawAdoptions` reads the same list, so cards filed under the served
  project are withdrawn when the repository moves past them. That is the
  intended pairing: a card is withdrawn by the upkeep that files it.
- **Build caches take the same list.** `composeBuildCaches` already added
  the first served project to the projects whose approved recipe a cache
  may use; its append is now a no-op and stays, out of this unit's scope.
  A second served project on the same repository now also lends its
  approved recipe there. The fresh-context review raised this; it was
  allowed because that project's candidates already verify under that
  recipe on the repository's images, and `BuildCacheUpkeep.recipe`
  re-checks each project's authority and repository binding on every read.

## Refute-First Record

- Left-out project takes a card: disproved by trace (`startup.go`
  narrowing before `servedLoops`; `startServedProjects` errors when every
  project is refused, so `without` never keeps a full list here).
- `cardProject`, `ImageRepairProject`, or the registry-set policy change:
  disproved; they read `Project` or `Manual`, not the new entries.
- Withdrawal reaches another repository's card: disproved; a served
  project's cards come only from its own repository's upkeep.
- Build-cache approval widens for a second served project on one
  repository: confirmed, allowed by the decision above.

Revisit when `adoptionProject` changes how it picks a project, or when a
start can serve a project it left out.

Follow-up: #4064 (the exit-run preparation gap that missed this).
