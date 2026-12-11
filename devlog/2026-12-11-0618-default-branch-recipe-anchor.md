# Anchor Cordoned Verification Recipes to the Default Branch (Plan Revision 160)

Issue #4612 (absorbing #3825). Owner decision of 2026-12-10.

## Decision

Chose to anchor cordoned verification recipes to the project's default branch, reading `.freeside/verify.json` from the daemon-observed default-branch commit that anchors each cycle (the cycle base, or the audited default-branch tip for a handoff merge check), over requiring a separate per-digest approval in `approved_recipe` or `recipe_binding` for every cordoned recipe edit.

- **Default-branch merge is the approval for cordoned checks.** A cordoned check already runs the repository's own test and build commands from the default branch on a host; requiring a second out-of-band digest approval whenever `.freeside/verify.json` changes on the default branch added manual churn without narrowing what a merged commit can run. Reading the recipe from a commit the daemon itself fetched from the repository's default branch keeps feature-branch edits out of verification while letting merged recipe updates take effect immediately.
- **Record observed default-branch recipes once so store gates stay fail-closed.** When cordoned verification reads a readable `.freeside/verify.json` from a daemon-observed default-branch commit, the daemon records `(repository, branch, recipe digest, first commit, observed time)` once, keeping the first commit if the same digest appears again. A record counts while a stored project (enabled or disabled) or a flag-composed daemon's served project names that repository and branch. The store's check-proof and evidence-artifact gates accept the union of those recorded digests across those projects (as they accept any stored project's `approved_recipe`), while the engine accepts a recorded digest only for a cordoned cycle of that repository and branch (never for ward-mode verification). Re-gating fails closed once no stored or flag-served project names that repository and branch.
- **Keep the hand-back GitHub merge base as the cycle base.** Re-entry on a handed-back pull request continues to anchor on the merge base GitHub reports, which the daemon proves is on the repository's default branch by fetching from the default branch before reading its recipe or instructions. When the default branch has moved on to a commit with a new recipe, the handoff check verifies the prospective merge against the current audited tip under that tip's own default-branch recipe, without firing `recipe_divergence` or `recipe_revoked`. On a re-entry cycle's in-place handoff (including hand-backs), the daemon then publishes (moves the pull request to ready). On a first publication, the publish gate (`daemon/internal/publish/handoff_check.go`) still requires the merge proof's recipe digest to match the run's verification recipe, so the run ends in a rerunnable base-advanced block without publishing; relaxing that first-publication gate is deferred to #4659.
- **Lift the sole-served-project rule for no-image projects (#3825).** Because cordoned recipe resolution and image selection are per project and per repository, a stored composition now serves multiple no-image projects alongside image projects. It refuses only serving the same repository both with and without an image at the same time.
- **Relax the automatic move to cordoned mode.** Moving a project with a project image to cordoned mode still requires a parseable default-branch tip recipe with no `history` command, but no longer waits for the tip's recipe digest to equal `approved_recipe`.

## Edge Cases

1. **No readable recipe on the default branch.** When `.freeside/verify.json` at the cycle base (or handoff tip) is absent, not a regular file, or over the size limit (`verify.ErrRecipeUnreadable`), cordoned verification stops cleanly without retrying, running checks, or publishing, and reports the exact commit and that the default branch has no readable recipe there. A candidate that adds `.freeside/verify.json` on a feature branch never runs its own recipe. An unparseable `.freeside/verify.json` on the default branch instead fails verification with a parse refusal in `verificationRooms`, running no checks and publishing nothing.
2. **Feature-branch edits to `.freeside/verify.json` or repository instructions.** Verification still reads the recipe from the default-branch cycle base, review still loads repository instructions from the default-branch base, and the candidate's edits to those control paths are flagged as findings.
3. **Private repository without branch protection (accepted residual).** A person with push access to the default branch can change `.freeside/verify.json` without a pull request review. Under Freeside's personal-leverage model, writers never hold push authority to the default branch, and any person who can push directly to the default branch already holds the repository's merge authority. The owner accepted this residual on 2026-12-10.

## What Stays Under Explicit Approval

- **Ward mode verification.** Clean-room verification in a project image and the macOS slot executor keeps explicit recipe approval (`approved_recipe` and approved image-policy adoptions), project-image baking, and pinned-digest checks unchanged.
- **Image policy and authority changes.** Registry allowlists, Swift manifest adoptions, workflow trust profiles, allowed paths, and repository bindings stay under their existing explicit approval gates.

## Rejected Options

- **Keep per-digest `approved_recipe` / `recipe_binding` pinning for cordoned verification.** Required manual re-approval or an adoption card on every `.freeside/verify.json` change on the default branch even though cordoned checks already execute code from that branch on a host.
- **Re-anchor hand-back cycles to the current default-branch tip instead of GitHub's merge base.** Would add a new stored anchor to the publication successor record and change hand-back diff semantics when the daemon's default-branch fetch plus the tip-anchored handoff check already guard against side-branch bases and stale tips.
- **Bypass the store's check-proof and artifact recipe gates for cordoned runs.** Would weaken the store's fail-closed reconstruction boundary; recording daemon-observed default-branch recipes, scoping store acceptance to branches named by stored or flag-served projects, and scoping engine acceptance to cordoned cycles of that repository and branch keeps every gate active.

## Upgrade Note

Checkpoints written before this change carry the `recipe_binding` or project-image recipe digest, while after this change checkpoint loading (`loadCheckpoint`, `loadReentryCheckpoint`) and remediation-source loading (`loadRemediationSourceTree`) compare stored checkpoints against the cycle base's default-branch recipe digest and fail with `ErrParentKeyMismatch` when they differ. Cordoned tasks of no-image or moved projects that are in flight when the daemon updates to this change may end with a parent-key mismatch, so drain or let them finish before updating.

## Refute-First Findings

A fresh-context reviewer tried to prove the change wrong before commit.

- **Confirmed, fixed: ward-mode tasks accepted recorded digests.** The engine's recipe set included every recorded default-branch digest, so a ward task whose image recipe matched one kept publishing after `approved_recipe` dropped it. The engine now admits recorded digests only for a cordoned cycle, and a test holds the ward task as `recipe_revoked`.
- **Confirmed, fixed: one bad project row failed every recipe gate.** Reading the served branches failed on a project whose `repository` section didn't decode. It now skips that row, as the stored-project recipe read already does.
- **Confirmed, fixed: the docs said "served" where the code means "stored".** A record counts while any stored project, enabled or not, or a flag-composed daemon's served project names its repository and branch, and the store gates take the union across projects.
- **Confirmed, fixed: recovering a blocked handoff re-read git.** It now takes the recipe digest from the stored handoff checkpoint, so a tip the checkout can't fetch no longer retries forever.
- **Allowed by decision: in-flight cordoned tasks across the update.** Their checkpoints carry the old pinned digest and fail with a parent-key mismatch; the upgrade note above asks the operator to drain them first.
- **Allowed by decision, deferred to #4659: a first publication whose base moves to a new recipe.** It stops at the publish gate in a rerunnable base-advanced block instead of publishing.
- **Disproved by check: a recipe read from a base not on the default branch.** Re-entry refuses such a base before verifying, and a test asserts the refusal, the hold, and that only the default-branch recipe is recorded.

## Revisit When

- Freeside serves repositories shared by multiple maintainers where an untrusted committer can push to the default branch without the owner's review (invalidating the edge case 3 assumption).
- A hand-back workflow requires loading the recipe and reviewer instructions from the current default-branch tip rather than the pull request's merge base.
- Cordoned verification adds isolation guarantees stronger than running the default branch's own test commands on the host.
