# Authority-Only Onboarding for No-Image Projects

Chose to split authority from mechanical inputs for `freesided onboard -no-image`
(issue #4615, plan revision 164) instead of continuing to bind the approval
digest to the reviewed commit and `.freeside/verify.json` digest.

## Why Split Authority From Mechanics

Since #4612, cordoned verification reads `.freeside/verify.json` from the
daemon-observed default-branch commit rather than from a project's pinned
`recipe_binding` or `approved_recipe` digest. Keeping commit SHA and recipe
digest inside the no-image onboarding approval digest (`freeside.onboard-approval-no-image/v1`)
refused moved tips and forced a manual `-approve` on every re-review without
protecting anything.

Chose a new digest version, `freeside.onboard-approval-no-image/v2`, over
mutating `v1` in place so any unapplied `v1` digest from an earlier review is
rejected and the operator reruns the review. The `v2` digest binds only
authority fields: the trust profile digest (which already binds the workflow
audit evidence, `allow_*` privileges, `issue_comment` and `issues` workflows,
PR execution mode, commit plan, message ruleset, review config, automation
change policy, protected paths, and external reviewers), the installation
review, and a `ProjectReview` (`project_id`, `repository`, `repository_id`,
`base_ref`, and sorted `allowed_paths`). Mechanical inputs (the live tip commit
and `.freeside/verify.json`) are excluded, so a review audits the base ref's
live tip, an approval succeeds across tip and recipe movement while authority is
unchanged, and a re-review carries forward with `carried: true` when the
installation is trusted, the profile digest matches the active profile, and
stored `repository` and `allowed_paths` match and a `recipe_binding` is stored.

## Scope: No-Image Projects Only

Chose to limit this split to `-no-image` onboarding and leave image-project
onboarding (`freeside.onboard-approval/v2`, flags, tests, and goldens)
unchanged. Plan revision 163 retired project images, and tracker #4634's
Ward-retirement units will delete the image onboarding path outright; modifying
it here would add churn to code scheduled for removal.

## Settings Written on Approval

Chose to have no-image approval write the project's unset settings
(`repository`, `allowed_paths`, `approved_recipe`, `recipe_binding`, and
`enabled`) through the same validated write path as `freesided settings set`,
with the operator's account as `set_by`, rather than requiring four separate
manual `settings set` commands after onboarding.

- `repository`, `allowed_paths`, `approved_recipe`, and `recipe_binding` are
  written in the same `Store.Write` transaction as the inactive trust profile,
  only for sections not already set, so a set section is never overwritten and
  a second approval or rerun adds no revisions.
- The recipe is read from GitHub at the audited commit with the onboarding
  read-only token (never a local checkout) and parsed with `verify.ParseRecipe`
  only when `recipe_binding` is unset, refusing before any write (including
  early installation promotion) if the recipe is missing, unreadable,
  unparseable, or disagrees with a stored `approved_recipe`. When
  `recipe_binding` is already stored, onboarding never reads the tip recipe
  and writes an unset `approved_recipe` from the stored binding's digest
  inside the write transaction.
- `simulator` and `desktop_control` are never read or written by onboarding;
  turning either uncordoned setting on remains an explicit `freesided settings set`.
- Once stored, `allowed_paths` can still be changed later through
  `freesided settings set` without a new onboarding approval, and a subsequent
  review carries forward against the stored value (matching existing settings
  authority).

## Write `enabled` Last

Chose to write `{"enabled":true}` in a separate `Store.Write` only after trust
profile activation succeeds, and only when `enabled` is unset, rather than in
the same transaction as the inactive trust profile. #4613's live pass on an
executing `prod` polls stored settings once a minute and starts serving any
newly enabled no-image project (`devlog/2026-12-11-0944-hot-apply-no-image-projects.md`).
Writing `enabled` before activation could cause `prod` to serve a project whose
installation is not yet promoted or whose trust profile is not yet active, or
leave the project enabled after a failed approval. If that final write fails,
the command reports that the profile is active and `enabled` is still unset.

## No `**` Default for `-allowed-path`

Chose to give `-allowed-path` no default and require it whenever the project
has no stored `allowed_paths`, rather than defaulting to `["**"]`. The settings
gate (`daemoncompose.CheckProjectSettingsSection` and
`engine.ExplicitAllowedPaths`) refuses match-everything patterns, so a `**`
default could never pass `CheckProjectSettings` or admission. Repeatable
`-allowed-path` (for example, `src/**`) keeps the explicit declared-path rule
intact and defaults to the stored value on later runs.

## Refute-First Findings

Two fresh-context reviews tried to get an authority change past a carried
review or a moved-tip approval and found no path. They confirmed these
defects, handled as follows:

1. **Stored `recipe_binding` consistency (`checkNoImageSettings`).** Refuses
   reviews, carry-forward, and approvals before writing anything when a stored
   `recipe_binding` names another repository or repository ID
   (`store.ErrProjectRepositoryMismatch`) or when stored `recipe_binding` and
   `approved_recipe` digests disagree (`domain.ErrRecipeBindingInvalid`),
   matching `daemoncompose.CheckProjectSettings`.
2. **Short-form expired-intent recovery (`withIntentRecovery` and
   `replaceIntentCommand`).** When the original arguments omitted
   `-repository-id`, the printed `-replace-intent` recovery command now
   includes `-repository-id <id>` from the resolved config so rerunning it
   gets past the repository-ID check; commands that already pass
   `-repository-id` stay unchanged.
3. **Unset `approved_recipe` with a stored `recipe_binding`
   (`prepareNoImageRecipe` and `writeNoImageSettings`).** Departs from step 5
   of the implementation plan to match the issue contract: when
   `recipe_binding` is already stored, onboarding never reads the tip recipe
   and writes an unset `approved_recipe` from the stored binding's digest
   inside the write transaction.
4. **Reviewed-audit matching on authority mismatch (`authorityChangedError`).**
   Walks recorded workflow audits newest first, recomputes the no-image
   approval digest for each against the current installation and project, and
   reports field diffs against the first audit matching the submitted digest,
   falling back to the reason-only message when no recorded audit matches.
5. **Stored `slot_verification` (`checkNoImageSettings`).** Refused up front,
   like `execution_mode: ward`. The recipe source check already refused it
   when writing `recipe_binding`, but by then a pending installation could
   have been promoted.

Two reported behaviors are allowed:

- **A carried review completes while `approved_recipe` or `enabled` is
  unset.** The contract carries on authority and the sections it names, and a
  carry writes no settings. Approving the printed digest writes what's
  missing; the README says so.
- **The `-project` default can name a second project for a repository already
  bound to another project ID.** The review prints the project ID the
  approval binds, so the operator sees it before approving.

## Revisit When

Revisit if `recipe_binding` and `approved_recipe` are retired once Ward and
image-project verification are deleted under tracker #4634, or if `allowed_paths`
moves from project settings to a trust-profile-bound authority check.
