# A Person Adopts a Swift Manifest Change on a Card

## Bottom Line

Chose to answer a `swift_package_delta` image-upkeep refusal with the
existing image-policy adoption card over narrowing the
`swift_dependency_changed` clause, because no rule can prove a
`Package.swift` change dependency-free from the files alone (#4316, plan
revision 148). The card binds the refusal record, the tip's Swift package
directory, and the SHA-256 digests of its `Package.swift` and
`Package.resolved`. Approving it records that exact pair for the
repository, and only image upkeep honors an adopted pair.

## Why a Card, Not a Narrower Clause

- `Package.swift` is Swift code. Its declared dependencies can't be read
  without running it, and the image bakes a closure that includes
  platform-conditional packages `Package.resolved` doesn't pin
  (`devlog/2026-11-08-1653-swift-project-images.md`). A comment-only edit,
  such as #4084's, looks the same to the gate as a dependency change.
- Re-onboarding `prod` for every manifest change breaks revision 98's
  commitment that the normal loop is a person tapping a card.
- The rule that no rebuild bounds a Swift dependency change by itself
  stays: an adopted pair comes only from a person's approval.

## How the Binding Holds

- **Exact pair.** The gate skips the Swift "changes" finding only when the
  tip's directory and both digests equal an adopted pair. Another
  directory or either digest differing raises a new card.
- **Unsupported inputs never ride an approval.** A mirrors file,
  `.swiftpm/config`, an unsupported pin, or an unreadable manifest keeps
  its finding whatever is adopted, and derivation returns no card for a
  tip with any unsupported input.
- **Upkeep only.** `EvaluateRebuild` and the repair-verification path pass
  no adopted pairs, so a writer's candidate that changes a Swift manifest
  still stops at publication.
- **Stable identities.** The new fields are `omitempty` in the
  parameters, the adoption, and its canonical encoding, so every existing
  proposal digest and adoption ID is unchanged; the domain goldens prove it.
- **Which manifests changed** is computed when the facts are served, from
  the image the refusal was measured from, not stored on the card.

## Refute-First Findings

- **Confirmed and fixed: an adopted pair rode a later policy card.** If a
  pair was adopted but no image was built yet, and a later tip kept the
  pair and changed the recipe, the gate correctly classed the refusal
  `policy`, but derivation still put the pair on the card, and
  `GateImagePolicyAdoption` refused Swift manifests on a `policy` refusal.
  The pass failed and the settled refusal never proposed again.
  Derivation now leaves out a pair already adopted;
  `TestImageUpkeepLeavesAnAdoptedSwiftPairOffALaterRecipeCard` fails
  without that.
- **Confirmed and fixed: a version-specific manifest got a card.** The
  builder refuses any `Package@swift*` entry in the package directory, but
  the gate's input scan never lists the directory, so a tip that added one
  beside a manifest change raised a card whose approval could only end in a
  build failure, classed `host_fault` and retried every pass. Derivation
  now lists the package directory at the tip and raises no card when one
  is there. The gate's scan stays as it was, so admission doesn't change
  here.
- **Disproved by a check: the recipe has the same gap.** The recipe clause
  always compares the tip with the image's build commit, so a card for a
  `recipe_changed` refusal names it; adopted registry hosts already feed
  both the gate and derivation.
- **Allowed by decision: the card shows digests, not the manifest diff.**
  The issue's non-goals keep the diff off the card; the person reads it on
  the forge, and the card names the changed files and the exact digests
  the approval binds. No registry set bounds the hosts a new pin names
  (#1793), so the person's reading of the diff is the only check on them.

## Revisit When

A Swift dependency fetch is bounded by a host list (#1793) or SwiftPM can
report a manifest's dependency graph without running untrusted code; then
narrowing the clause may become provable.
