# Onboard a No-Image Project by Binding Its Reviewed Recipe

Issue #3621. Tier A (recipe approval, stored run settings, trust profile,
runner admission). Builds on `2026-11-26-0454-recipe-binding-no-image.md`
(#3620) and `2026-11-28-1520-specifier-agent-base-setting.md` (#3705).

## Decision

`freesided onboard -no-image -project <id>` reviews a repository and its
recipe, and on approval records the trust profile and the project's
`recipe_binding` section in one write, then activates the profile. It builds
nothing. A driver configuration with a `recipe_binding` composes with the
Claude agent base (`images.agent_base`) as every admission's image, with no
project-image record, pointer, upkeep, or agent-base bump.

## Why a Separate Approval Digest

A no-image review hashes its own shape under its own version,
`freeside.onboard-approval-no-image/v1`. Chose that over adding fields to the
image approval, because an approval is the owner's grant and must never
apply to a different kind of request: the two kinds differ in both version
and shape, so no digest can serve both. The image approval keeps its exact
bytes, pinned by a test against the digest `origin/main` computed.

## Why the Recipe Comes Only From the Commit

`-no-image` requires `-source` and refuses `-recipe`. The plan comment kept
`-recipe`, as image onboarding does; the issue and plan §5.7 say the recipe
is read from the repository at the reviewed commit, and they win. An image
carries its recipe bytes, so a file's recipe is checked against something
later. A binding stores only a commit and a digest, so a file could bind a
recipe the commit doesn't hold, and the moved-tip check would compare the
file with itself.

## Why No Carry-Forward

An image onboarding carries an approval forward when the base moves and
nothing the approval trusts changed. A no-image approval is not carried
forward: it costs one owner command, and the recipe it binds is the only
thing the project's verification will rely on. Rejected carrying it for now;
a moved tip still applies an unexpired approval when the recipe and profile
are unchanged, as for an image.

## Why One Write for the Profile and the Binding

Chose one transaction for recording the inactive profile and the binding over
the plan's two writes. A failure between them would leave a recorded profile
with no binding, or the reverse. Activation stays last, so neither grants
anything until it runs. A rerun whose binding already equals the stored one
appends no revision.

## Why the Refusals Run Before the Review

Onboarding refuses, before it reviews anything, an `agent_image`, a
`repository` section naming another repository or base ref, a `projects` row
naming another repository, and a warded `writer_class`. The store's append
refuses most of these, but only after a pending installation may have been
promoted, and it doesn't refuse a mismatched `repository` section. The
base-ref refusal keeps an approval from binding a commit of a branch the
project doesn't run on. It and the warded `writer_class` refusal goes beyond
the plan: an approval that could only fail at the settings write should
never reach the owner. The command runs the same check before it requests an
installation, so no account is asked to grant the App anything for a project
that can't be onboarded.

## Why the Agent Base Is the Image, and the Static Image Is Shared

The specifier is warded and needs an image, but a project with none has
only the agent base to use, and the specifier runs no recipe (#3705). The
admission names the agent base for the cordoned writer as well: the
admission's image field is set even though that launch starts no image. The
conformance proof is the agent base's, so a warded specifier admission holds
with `ErrImageNotProved` until it is proved.

A composition serves one static image, so a composition for one no-image
project would run any other image project it served on the agent base. The
installed daemon composes for one enabled project, and the refusals below
keep this composition out of it, so this is not reachable now. #3627 and
#3213 must select the image per project before they lift the refusals.

## Why the Tip Watch Stays, and the Refusals Stay

With no upkeep, the upkeep trigger refuses every repository, which would
report a failed tip observation on every pass. Chose a tip-advance function
that does nothing for a no-image composition over dropping the tip watch or
loosening `tipAdvanced`: the watch feeds `storedRepositoryTip`, which the
scheduled conformance proofs use as their base.

`storedDriverConfig`'s `ErrNoProjectImage`, `StoredProjectAuthority`'s
refusal, and `errNoVerificationRoom` all remain, so the installed daemon
still serves driverless for a no-image project, with a card that names
#3627. Composition is reachable only from tests until then.

## Left for #3627

Three reads still treat an admission's image as a project image: the
remediation source identity, the handoff stop account's image reference, and
the re-entry rebuild reads. #3689's notes name them, they fail closed, and
they are unreachable while the refusals hold.

An image project that converts to no image can leave an open image-upkeep
card, because no upkeep is composed to conclude it. Converting is a non-goal
here, and nothing composes such a project until #3627.

## Refute-First Findings

Two fresh-context reviewers tried to prove the change wrong, the second
after the first one's fixes, and mutation checks broke the new guards in
turn.

- **A `-recipe` file could bind a recipe the commit doesn't hold: confirmed,
  fixed.** The flag is refused and `-source` required.
- **A re-review hid a changed recipe: confirmed, fixed.** It lists
  `recipe_binding.recipe_digest` with both values. The approval digest
  already bound the new recipe.
- **The settings refusals came after the installation request: confirmed,
  fixed.** The command checks first.
- **The bump's skip log named the wrong cause with no image: confirmed,
  fixed.**
- **A configuration with a binding and a warded `writer_class` validates:
  confirmed, allowed.** Admission refuses the writer (`ResolveWriterClass`),
  and the settings gate refuses the pair; the comment now says so.
- **Replacing the digest's version string fails no test: confirmed,
  allowed.** The two digests also differ in shape, so neither change alone
  lets one kind stand in for the other.
- **A review with no active profile hid a changed recipe, and a stored
  `base_ref` other than `-base-ref` passed: confirmed, fixed.**
- **An open upkeep card outlives a conversion to no image: confirmed,
  allowed.** Unreachable until #3627, which the section above and its issue
  name.
- **`-repository-id` could name another repository than `owner/name`:
  disproved.** Each onboarding token requires GitHub's grant to name both.
- **The image path's digest or result changed: disproved.** The digest is
  pinned to `origin/main`'s value.
- **Removing the settings refusals, the repository-row check, the
  equal-binding skip, the moved-tip commit, the readiness skip, the tip
  watch's no-op, the upkeep skip, the agent base as ward image, the host
  check, the pre-installation check, or the no-build branch goes unnoticed:
  disproved.** Each removal failed a test.

Revisit when #3627 builds a no-image verification room and lifts the
refusals.
